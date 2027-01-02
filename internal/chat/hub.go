package chat

import (
	"bufio"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"birdnet/internal/cryptoenvelope"
	"birdnet/internal/identity"
	"birdnet/internal/proto"
)

// ---- 通知回调（都在 goroutine 上触发，界面层需自行切到主线程）----

// PairRequest 表示有人请求与本机建立会话，等待用户同意。
type PairRequest struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	FP   string `json:"fp"`
	Addr string `json:"addr"`
}

// ConnState 表示某个联系人的在线状态变化。
type ConnState struct {
	FP     string `json:"fp"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// MsgEvent 表示一条新消息（收到或发出）。
type MsgEvent struct {
	FP  string
	Msg Msg
}

// Progress 表示文件传输进度。
type Progress struct {
	FP    string
	ID    string
	Name  string
	Sent  int64
	Total int64
	Dir   string // in / out
	Done  bool
}

// Hub 是整个聊天应用的核心：监听、拨号、会话与收发。
type Hub struct {
	mu       sync.Mutex
	id       *identity.Identity
	store    *Store
	name     string
	platform string
	sessions map[string]*session // key: 对端指纹

	// ConsentHook 非空时，来路连接不再询问用户，由该函数决定是否同意
	// （测试与自动化用）。nil 时调用 OnPairRequest 走界面同意流程。
	ConsentHook func(req PairRequest) bool

	// 以下回调在 goroutine 上触发，界面层负责切换到主线程（win.Update）。
	OnPairRequest func(req PairRequest)
	OnConnState   func(st ConnState)
	OnMsg         func(ev MsgEvent)
	OnProgress    func(p Progress)
	// OnRead 在有消息被对方标记已读时触发（goroutine 上）：
	// fp 是已读这些消息的对方，ids 是已读的消息 ID 列表。
	OnRead func(fp string, ids []string)

	// OnConflict 在接收方遇到同名文件/文件夹且设置为「每次询问」时调用。
	// 在 goroutine 上触发；UI 实现应阻塞等待用户点击后返回。
	OnConflict func(req ConflictRequest) ConflictDecision
	// OnNotice 用于把传输被拒等提示送回 UI（在 goroutine 上触发）。
	OnNotice func(text string)
	// OnGroupEvent 在群列表/成员/状态发生变化时触发（goroutine 上）：
	// groupID 是变化的群，界面据此刷新侧栏与群成员面板。
	OnGroupEvent func(groupID string)

	// 群聊（阶段 4）：逐收件人投递状态与「暂时解不开」的群信封暂存，
	// 见 group.go。groupStash 由 relayMu 保护。
	groupDelivery groupDelivery
	groupStash    map[string]*groupStashEntry

	listenMu   sync.Mutex
	listener   net.Listener
	port       int
	acceptDone chan struct{}

	pendMu  sync.Mutex
	pendSeq int
	pending map[string]*inbound

	// 出站连接（等待对方同意期间的取消支持）
	outMu       sync.Mutex
	outConn     net.Conn
	outCanceled bool

	// 后台自动重连：对方下线再上线后恢复会话。
	reconnectMu   sync.Mutex
	reconnecting  map[string]bool // 正在重连中的指纹，防止同一联系人并发重连
	staleIdentity map[string]bool // 保存地址上出现新身份（指纹不匹配）的指纹：
	// 停止对其自动重连，等用户重新确认或对方主动来连重建信任
	reconnectStop chan struct{} // 非 nil 表示重连循环在运行

	// 断点续传：重连后按对方的未完成任务表自动继续发送（见 xfer.go）。
	resumeMu sync.Mutex
	resuming map[string]bool // 正在续传中的指纹，防止多条状态帧并发续传

	// 按需分享（阶段 5，见 share.go）：同一分享对同一接收者的下载服务
	// 同时只跑一趟，重复的 share/request 直接忽略。
	shareMu      sync.Mutex
	shareServing map[string]bool // key: 按接收者派生的传输 ID

	// 密文中继（阶段 3）：轮询本机邮箱 + 离线投递队列的后台循环，见 relay.go。
	relayMu   sync.Mutex
	relayStop chan struct{} // 非 nil 表示中继循环在运行
	relayWG   sync.WaitGroup
	relayConn interface{ Close() } // 轮询长连接，停止时强制中断阻塞中的 Poll
}

// CancelConnect 取消正在进行中的出站连接（等待对方同意时用户点「取消」）。
// 没有进行中的连接时是无害的空操作。
func (h *Hub) CancelConnect() {
	h.outMu.Lock()
	h.outCanceled = true
	c := h.outConn
	h.outConn = nil
	h.outMu.Unlock()
	if c != nil {
		_ = c.Close()
	}
}

func (h *Hub) beginOutbound(c net.Conn) {
	h.outMu.Lock()
	h.outConn = c
	h.outCanceled = false
	h.outMu.Unlock()
}

func (h *Hub) endOutbound() {
	h.outMu.Lock()
	h.outConn = nil
	h.outCanceled = false
	h.outMu.Unlock()
}

func (h *Hub) outboundCanceled() bool {
	h.outMu.Lock()
	defer h.outMu.Unlock()
	return h.outCanceled
}

var errCanceled = errors.New("已取消连接")

// NewHub 创建枢纽。dataDir 是身份、数据库与锁文件的数据目录；设备名来自身份文件
// （首次运行随机生成，之后可在设置里修改）。Windows 可传 downloadsDir 指定 exe 同级
// downloads/；不传时默认放在 dataDir/downloads（测试与非 Windows 平台的行为）。
// run() 在所有平台都带参调用（非 Windows 上是空串），空串等同不传。
func NewHub(dataDir string, windowsDownloads ...string) (*Hub, error) {
	id, err := identity.Load(dataDir)
	if err != nil {
		return nil, fmt.Errorf("加载身份失败: %w", err)
	}
	store, err := NewStore(dataDir, id.Fingerprint, windowsDownloads...)
	if err != nil {
		return nil, err
	}
	h := &Hub{
		id:            id,
		store:         store,
		name:          id.DeviceName,
		platform:      runtime.GOOS,
		sessions:      map[string]*session{},
		pending:       map[string]*inbound{},
		reconnecting:  map[string]bool{},
		staleIdentity: map[string]bool{},
		resuming:      map[string]bool{},
		shareServing:  map[string]bool{},
		acceptDone:    make(chan struct{}),
	}
	// 清理历史上自连产生的「自己」联系人（指纹等于本机）。
	for _, c := range store.ListContacts() {
		if c.FP == id.Fingerprint {
			_ = store.RemoveContact(c.FP)
		}
	}
	// 已配置中继收件地址：重启后继续轮询邮箱与投递离线队列。
	if _, ok := store.RelayConfig(); ok {
		h.startRelayLoops()
	}
	return h, nil
}

// Fingerprint 返回本机指纹。
func (h *Hub) Fingerprint() string { return h.id.Fingerprint }

// Name 返回本机昵称。
func (h *Hub) Name() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.name
}

// SetName 修改本机设备名（持久化到身份文件），并推送给所有在线好友。
func (h *Hub) SetName(name string) {
	h.mu.Lock()
	h.name = name
	sessions := make([]*session, 0, len(h.sessions))
	for _, s := range h.sessions {
		sessions = append(sessions, s)
	}
	h.mu.Unlock()
	h.id.SetDeviceName(name)
	f := &proto.Frame{Type: proto.TypeRename, Name: name}
	for _, s := range sessions {
		go s.write(f)
	}
}

// Store 返回存储（联系人与聊天记录）。
func (h *Hub) Store() *Store { return h.store }

// Settings 返回本机设置。
func (h *Hub) Settings() Settings { return h.store.Settings() }

// SaveSettings 保存本机设置。
func (h *Hub) SaveSettings(v Settings) error { return h.store.SaveSettings(v) }

// askConflict 询问用户如何处理同名。没接 UI（测试/自动化）时按策略兜底。
func (h *Hub) askConflict(req ConflictRequest) ConflictDecision {
	if h.OnConflict != nil {
		return h.OnConflict(req).Valid()
	}
	return ConflictDecision{Action: "suffix"}
}

// notice 把一条提示送到 UI。
func (h *Hub) notice(text string) {
	if text != "" && h.OnNotice != nil {
		h.OnNotice(text)
	}
}

// ---- 监听 ----

// Listen 开始在 port 上监听（port=0 时随机端口），返回实际端口。
func (h *Hub) Listen(port int) (int, error) {
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	if h.listener != nil {
		return h.port, nil
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return 0, fmt.Errorf("监听端口 %d 失败: %w", port, err)
	}
	h.listener = ln
	h.port = ln.Addr().(*net.TCPAddr).Port
	done := make(chan struct{})
	h.acceptDone = done
	go h.acceptLoop(ln, done)
	return h.port, nil
}

// Relisten 更换监听端口：先在新端口上监听成功，再关闭旧 listener。
// 这样即使新端口被占用，旧连接与旧监听也不受影响（避免"改端口改到没服务"）。
// newPort<=0 表示随机端口。返回实际监听端口。
func (h *Hub) Relisten(newPort int) (int, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", newPort))
	if err != nil {
		return 0, fmt.Errorf("监听端口 %d 失败: %w", newPort, err)
	}
	got := ln.Addr().(*net.TCPAddr).Port
	done := make(chan struct{})

	h.listenMu.Lock()
	old := h.listener
	oldDone := h.acceptDone
	h.listener = ln
	h.port = got
	h.acceptDone = done
	h.listenMu.Unlock()

	go h.acceptLoop(ln, done)
	if old != nil {
		_ = old.Close()
		if oldDone != nil {
			close(oldDone)
		}
	}
	return got, nil
}

// StopListen 停止监听，不影响已建立的会话。
func (h *Hub) StopListen() {
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	if h.listener != nil {
		_ = h.listener.Close()
		h.listener = nil
		close(h.acceptDone)
	}
}

// Close 释放枢纽持有的全部资源：停掉自动重连与监听，再关闭数据库。
// 可重复调用；测试用 t.Cleanup(h.Close) 保证临时目录里的 db 句柄被释放
// （Windows 上未关闭的文件会导致 t.TempDir 清理失败）。
func (h *Hub) Close() {
	h.StopAutoReconnect()
	h.StopListen()
	h.stopRelayLoops()
	if h.store != nil {
		_ = h.store.Close()
	}
}

// Listening 返回当前监听端口，未监听时返回 0。
func (h *Hub) Listening() int {
	h.listenMu.Lock()
	defer h.listenMu.Unlock()
	if h.listener == nil {
		return 0
	}
	return h.port
}

func (h *Hub) acceptLoop(ln net.Listener, done chan struct{}) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-done:
				return
			default:
			}
			continue
		}
		go h.acceptInbound(conn)
	}
}

// inbound 是等待用户同意的来路连接。fp 来自 TLS 已验证证书，
// 全程替代 hello 自报的 FP 使用（PairRequest / 会话 key / 联系人）。
type inbound struct {
	id    string
	fp    string
	tls   *tls.Conn
	r     *bufio.Reader // 读 hello 用的 reader：其中可能已缓冲对端流水发来的 key-init，必须带进会话
	hello *proto.Frame
	dh    cryptoenvelope.Hello
	began time.Time   // 连接开始的时刻，见 session.began
	timer *time.Timer // 同意窗口到期即拒绝；答复时停掉，避免挂着整棵会话树跑 300 秒
}

// helloFrame 构造带协议版本与签名密钥材料的本机握手帧。
func (h *Hub) helloFrame() (*proto.Frame, cryptoenvelope.Hello, error) {
	dh, err := h.id.SessionHello()
	if err != nil {
		return nil, cryptoenvelope.Hello{}, err
	}
	data, err := json.Marshal(dh)
	if err != nil {
		return nil, cryptoenvelope.Hello{}, err
	}
	return &proto.Frame{
		Type:            proto.TypeHello,
		Name:            h.Name(),
		FP:              h.id.Fingerprint,
		Platform:        h.platform,
		Port:            h.Listening(),
		ProtocolVersion: proto.ProtocolVersion,
		Suite:           proto.CipherSuite,
		Hello:           data,
	}, dh, nil
}

func supportedHello(f *proto.Frame) bool {
	return f.ProtocolVersion == proto.ProtocolVersion && f.Suite == proto.CipherSuite
}

// verifiedPeerFP 只从 TLS 已验证的叶证书取指纹，绝不信任 hello 自报值。
func verifiedPeerFP(state tls.ConnectionState) (string, error) {
	return identity.FingerprintOfTLS(state)
}

// acceptInbound 完成 TLS 握手并读取对方 hello，然后等待用户同意。
func (h *Hub) acceptInbound(raw net.Conn) {
	began := time.Now()
	tlsConn := tls.Server(raw, h.id.TLSConfig("", true))
	if err := tlsConn.Handshake(); err != nil {
		_ = raw.Close()
		return
	}
	peerFP, err := verifiedPeerFP(tlsConn.ConnectionState())
	if err != nil {
		_ = tlsConn.Close()
		return
	}
	_ = tlsConn.SetDeadline(time.Now().Add(60 * time.Second))
	r := bufio.NewReaderSize(tlsConn, 1<<16)
	hello, err := proto.Read(r)
	if err != nil || hello.Type != proto.TypeHello || hello.FP == "" {
		_ = tlsConn.Close()
		return
	}
	if !supportedHello(hello) {
		b := Bye{FP: peerFP, Reason: "对端协议版本不受支持，请升级 BirdNet"}
		data, _ := json.Marshal(b)
		_ = proto.Write(tlsConn, &proto.Frame{Type: proto.TypeBye, Signature: h.id.Sign(data), Bye: data})
		_ = tlsConn.Close()
		return
	}
	if hello.FP != peerFP {
		_ = tlsConn.Close()
		return
	}
	var dh cryptoenvelope.Hello
	if len(hello.Hello) == 0 {
		_ = tlsConn.Close()
		return
	}
	if err := json.Unmarshal(hello.Hello, &dh); err != nil {
		_ = tlsConn.Close()
		return
	}
	dh, err = h.id.VerifySessionHello(dh, tlsConn.ConnectionState().PeerCertificates[0])
	if err != nil || dh.Bundle.Fingerprint != peerFP {
		_ = tlsConn.Close()
		return
	}
	// 对方是本机自己（扫了自己的二维码等）：回发 bye 明确告知，不弹请求
	// 也不建联系人。
	if peerFP == h.id.Fingerprint {
		b := Bye{FP: peerFP, Reason: "不能添加自己"}
		data, _ := json.Marshal(b)
		_ = proto.Write(tlsConn, &proto.Frame{Type: proto.TypeBye, Signature: h.id.Sign(data), Bye: data})
		_ = tlsConn.Close()
		return
	}
	req := &inbound{id: newID(), fp: peerFP, tls: tlsConn, r: r, hello: hello, dh: dh, began: began}
	h.pendMu.Lock()
	h.pending[req.id] = req
	h.pendMu.Unlock()

	// 自动同意钩子：测试或自动化场景使用；nil 时走界面同意流程。
	if hook := h.ConsentHook; hook != nil {
		allow := hook(PairRequest{ID: req.id, Name: hello.Name, FP: peerFP, Addr: tlsConn.RemoteAddr().String()})
		_ = h.Respond(req.id, allow)
		return
	}

	// 已是好友：直接同意，不再重复询问（对方重连时状态也会即时更新）。
	for _, ct := range h.store.ListContacts() {
		if ct.FP == peerFP {
			go h.Respond(req.id, true)
			return
		}
	}

	// 5 分钟内没有答复就关闭（给用户足够时间注意弹窗）。
	// 计时器存在请求上，答复/到期时停掉——否则每个未答复的入连都挂着一颗
	// 300 秒的定时器（测试里成百上千个入连会拖到超时）。
	req.timer = time.AfterFunc(300*time.Second, func() { h.Respond(req.id, false) })

	if h.OnPairRequest != nil {
		h.OnPairRequest(PairRequest{ID: req.id, Name: hello.Name, FP: peerFP, Addr: tlsConn.RemoteAddr().String()})
	}
}

// Respond 对来路连接请求作出答复：allow=true 同意建立会话。
func (h *Hub) Respond(id string, allow bool) error {
	h.pendMu.Lock()
	req, ok := h.pending[id]
	if ok {
		delete(h.pending, id)
	}
	h.pendMu.Unlock()
	if !ok {
		return errors.New("请求不存在或已处理")
	}
	if req.timer != nil {
		req.timer.Stop()
	}
	if !allow {
		_ = req.tls.Close()
		return nil
	}
	_ = req.tls.SetDeadline(time.Time{})
	s, err := newSession(h, req.tls, req.fp, req.hello.Name)
	if err != nil {
		_ = req.tls.Close()
		return err
	}
	s.began = req.began
	// 沿用 acceptInbound 的 reader：对端流水发来的 key-init 可能已缓冲在里面，
	// 新建 reader 会把这些字节丢掉，密钥协商永远等不到。
	s.r = req.r
	// 回发自己的 hello，完成双向握手（带上监听端口，方便对方日后重连）。
	me, myDH, err := h.helloFrame()
	if err != nil {
		_ = req.tls.Close()
		return err
	}
	if err := s.writeClear(me); err != nil {
		_ = req.tls.Close()
		return err
	}
	// 密钥协商失败时直接断开，会话不入册：避免留下「在线但实际已死」的
	// 僵死会话（readLoop 没启动，没人清理它）。
	if err := s.establishResponder(req.dh, myDH); err != nil {
		_ = req.tls.Close()
		return err
	}
	// 同意方也保存联系人，否则对方不会出现在自己的好友列表里。
	// 远端的拨号端口是临时的，但对方在 hello 里报了真正的监听端口，
	// 用它拼出可重连的 ip:port；老版本对端没报端口时退回只留 IP。
	// 必须在 registerSession/start 之前落库：会话一启动 readLoop 就可能
	// 处理对端的 addr 帧，updatePeerAddr 只更新已在通讯录的记录——
	// 联系人还没落库时收到的地址更新会被静默丢弃。
	c := Contact{FP: req.fp, Name: req.hello.Name}
	if host, _, err := net.SplitHostPort(req.tls.RemoteAddr().String()); err == nil {
		c.Addr = peerAddr(host, req.hello.Port)
	}
	// 已是好友的重连：Name/Alias/AddedAt 都从旧记录带回——SaveContact 是
	// 整行 UPSERT（空值也覆盖），AddedAt 不带回会被填成本次连接时间，
	// 加好友时间就此重置（issue #37，rename 帧处理同族）；Addr 用上面
	// 现算的新地址，比旧值可靠。
	for _, old := range h.store.ListContacts() {
		if old.FP == c.FP {
			c.Name = old.Name
			c.Alias = old.Alias
			c.AddedAt = old.AddedAt
			break
		}
	}
	_ = h.store.SaveContact(c)
	if h.registerSession(s) {
		s.start()
	}
	return nil // 没登记上说明已有更合适的会话：好友已经在线，不算失败
}

// ---- 拨号 ----

// peerAddr 用对端 IP 与它在 hello 里报告的监听端口拼出可重连地址。
// port<=0（老版本对端没报端口）时退回只留 IP，兼容旧联系人数据。
func peerAddr(host string, port int) string {
	if port > 0 {
		return net.JoinHostPort(host, strconv.Itoa(port))
	}
	return host
}

// Connect 主动连接 ip:port。expectFP 非空时校验对方指纹（扫码连接时用）。
// 成功返回对端信息。等待对方同意不设超时，由用户主动取消。
func (h *Hub) Connect(addr string, expectFP string) (Contact, error) {
	return h.connect(addr, expectFP, 0)
}

// connect 是 Connect 与后台重连共用的实现。consentTimeout>0 时限制
// 「等待对方同意」的最长时间（后台重连用，避免永久挂起）；为 0 时不超时。
func (h *Hub) connect(addr string, expectFP string, consentTimeout time.Duration) (Contact, error) {
	if !strings.Contains(addr, ":") {
		return Contact{}, errors.New("地址格式应为 ip:端口")
	}
	began := time.Now()
	raw, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return Contact{}, fmt.Errorf("无法连接 %s: %w", addr, err)
	}
	// 只有手动连接才登记为可取消出站；后台重连不占用它，
	// 否则会顶掉「等待对方同意」弹窗的取消目标。
	manual := consentTimeout == 0
	if manual {
		h.beginOutbound(raw)
		defer h.endOutbound()
	}
	canceled := func() bool { return manual && h.outboundCanceled() }
	tlsConn := tls.Client(raw, h.id.TLSConfig(expectFP, false))
	// TCP 已通，握手和发送 hello 限时 30 秒。
	_ = tlsConn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := tlsConn.Handshake(); err != nil {
		_ = raw.Close()
		if canceled() {
			return Contact{}, errCanceled
		}
		return Contact{}, fmt.Errorf("加密握手失败: %w", err)
	}
	// 发送自己的 hello，再读对方的。
	me, myDH, err := h.helloFrame()
	if err != nil {
		_ = tlsConn.Close()
		return Contact{}, err
	}
	if err := proto.Write(tlsConn, me); err != nil {
		_ = tlsConn.Close()
		if canceled() {
			return Contact{}, errCanceled
		}
		return Contact{}, err
	}
	r := bufio.NewReaderSize(tlsConn, 1<<16)
	// 等待对方同意：手动连接不设超时（由用户主动取消）；后台重连设短超时。
	if consentTimeout > 0 {
		_ = tlsConn.SetDeadline(time.Now().Add(consentTimeout))
	} else {
		_ = tlsConn.SetDeadline(time.Time{})
	}
	hello, err := proto.Read(r)
	if err != nil {
		_ = tlsConn.Close()
		if canceled() {
			return Contact{}, errCanceled
		}
		return Contact{}, errors.New("对方没有完成握手")
	}
	_ = tlsConn.SetDeadline(time.Time{})
	// 连到了自己（IP 是本机）：对方会回发 bye。
	if hello.Type == proto.TypeBye {
		_ = tlsConn.Close()
		peerFP, _ := verifiedPeerFP(tlsConn.ConnectionState())
		var b Bye
		if len(hello.Bye) == 0 || json.Unmarshal(hello.Bye, &b) != nil || b.FP != peerFP || !h.id.VerifyPeer(tlsConn.ConnectionState().PeerCertificates[0], hello.Bye, hello.Signature) {
			return Contact{}, errors.New("对端断开原因与证书身份不一致")
		}
		if b.Reason != "" {
			return Contact{}, errors.New(b.Reason)
		}
		return Contact{}, errors.New("对方已拒绝连接")
	}
	if hello.FP == h.id.Fingerprint {
		_ = tlsConn.Close()
		return Contact{}, errors.New("不能添加自己")
	}
	if hello.Type != proto.TypeHello || hello.FP == "" {
		_ = tlsConn.Close()
		return Contact{}, errors.New("对方不是 BirdNet 或版本过旧")
	}
	if !supportedHello(hello) {
		_ = tlsConn.Close()
		return Contact{}, errors.New("对端协议版本不受支持，请升级 BirdNet")
	}
	peerFP, err := verifiedPeerFP(tlsConn.ConnectionState())
	if err != nil {
		_ = tlsConn.Close()
		return Contact{}, err
	}
	// 出站同样强制 hello 自报指纹 == TLS 已验证证书指纹：会话 key、
	// 联系人身份只用证书派生 FP，不接受 hello 里自报的字符串。
	if hello.FP != peerFP {
		_ = tlsConn.Close()
		return Contact{}, errors.New("对端自报身份与证书不一致")
	}
	if len(hello.Hello) == 0 {
		_ = tlsConn.Close()
		return Contact{}, errors.New("对端缺少应用层密钥材料")
	}
	var peerDH cryptoenvelope.Hello
	if err := json.Unmarshal(hello.Hello, &peerDH); err != nil {
		_ = tlsConn.Close()
		return Contact{}, errors.New("对端密钥材料无效")
	}
	peerDH, err = h.id.VerifySessionHello(peerDH, tlsConn.ConnectionState().PeerCertificates[0])
	if err != nil || peerDH.Bundle.Fingerprint != peerFP {
		_ = tlsConn.Close()
		return Contact{}, errors.New("对端应用层身份校验失败")
	}

	s, err := newSession(h, tlsConn, peerFP, hello.Name)
	if err != nil {
		_ = tlsConn.Close()
		return Contact{}, err
	}
	s.r = r
	s.began, s.outbound = began, true
	// 密钥协商失败时直接断开，会话不入册：避免留下「在线但实际已死」的
	// 僵死会话（readLoop 没启动，没人清理它）。
	if err := s.establishInitiator(myDH, peerDH); err != nil {
		_ = tlsConn.Close()
		return Contact{}, err
	}
	c := Contact{FP: peerFP, Name: hello.Name, Addr: addr}
	// 拨号地址就是对方的监听地址（来自二维码），已是完整 ip:port；
	// 若对方报了监听端口则以「实际连上的 IP + 该端口」为准，更可靠。
	if host, _, err := net.SplitHostPort(tlsConn.RemoteAddr().String()); err == nil {
		c.Addr = peerAddr(host, hello.Port)
		if hello.Port <= 0 {
			c.Addr = addr // 老版本对端没报端口，保留拨号时的完整地址
		}
	}
	// 已有联系人则只更新地址；Name/Alias/AddedAt 从旧记录带回——SaveContact
	// 是整行 UPSERT（空值也覆盖），AddedAt 不带回会被填成本次连接时间
	// （issue #37，rename 帧处理同族）。
	found := false
	for _, old := range h.store.ListContacts() {
		if old.FP == peerFP {
			c.Name = old.Name
			c.Alias = old.Alias
			c.AddedAt = old.AddedAt
			found = true
		}
	}
	if !found && hello.Name != "" {
		c.Name = hello.Name
	}
	// 必须在 registerSession/start 之前落库：会话一启动 readLoop 就可能
	// 处理对端的 addr/rename 帧，它们只更新已在通讯录的记录——
	// 联系人还没落库时收到的更新会被静默丢弃。
	_ = h.store.SaveContact(c)
	if h.registerSession(s) {
		s.start()
	}
	return c, nil // 没登记上说明好友已经通过另一条连接在线，同样算连上
}

// crossWindow 是判定「双方同时互拨」的时间窗：两端登记的先后相差一个网络
// 来回，窗口要盖得住它。
const crossWindow = 5 * time.Second

// replaces 报告新握手完的会话 s 是否该顶掉已登记的 old。登记先后不等于连接
// 先后（登记前要写库，耗时不定），所以不能简单地后来者居上：
//
//   - 同方向的两条：留后开始的那条，迟到的旧连接不得顶掉新连接；
//   - 方向相反且时间交叠（双方同时互拨）：两端都留指纹较小的一方发起的那条。
//     各按先后取舍的话，两端可能各留一条、又各自关掉对方留下的，结果全断。
//
// 调用方持有 h.mu。
func (s *session) replaces(old *session) bool {
	select {
	case <-old.done:
		return true // 已经断开，只是还没清理
	default:
	}
	if s.outbound != old.outbound && s.began.Before(old.registered.Add(crossWindow)) {
		return s.outbound == (s.hub.id.Fingerprint < s.fp)
	}
	return !s.began.Before(old.began)
}

// registerSession 登记会话并关闭被它顶掉的那条。已登记的更合适时
// （见 replaces）反过来关闭 s 并返回 false，调用方不得再启动 s。
func (h *Hub) registerSession(s *session) bool {
	h.mu.Lock()
	old := h.sessions[s.fp]
	if old != nil && !s.replaces(old) {
		h.mu.Unlock()
		s.closeConn()
		return false
	}
	s.registered = time.Now()
	h.sessions[s.fp] = s
	h.mu.Unlock()
	// 会话建立即代表该指纹的身份重新可信（对方携同一身份回来，
	// 或用户已重新确认）：清除「地址上出现新身份」的停连标记，恢复自动重连。
	h.reconnectMu.Lock()
	delete(h.staleIdentity, s.fp)
	h.reconnectMu.Unlock()
	// 缓存对端的离线加密材料（公钥/deviceId/签名 bundle）：离线私聊的
	// ECIES 密封目标与验签材料只在直连握手时刷新（轮换预密钥会过期）。
	h.cachePeerCrypto(s)
	if old != nil {
		old.closeConn()
	}
	return true
}

// removeSession 仅当 map 里仍是这个会话时才移除并上报离线。
// 被新连接顶掉的旧会话清理时不能上报离线，否则界面会误显示离线。
func (h *Hub) removeSession(s *session) {
	h.mu.Lock()
	current := h.sessions[s.fp] == s
	if current {
		delete(h.sessions, s.fp)
	}
	h.mu.Unlock()
	if current && h.OnConnState != nil {
		h.OnConnState(ConnState{FP: s.fp, Name: s.name, Online: false})
	}
}

// IsOnline 返回某联系人是否在线（有活动会话）。
func (h *Hub) IsOnline(fp string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.sessions[fp]
	return ok
}

// OnlineFPs 返回所有在线联系人的指纹。
func (h *Hub) OnlineFPs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.sessions))
	for fp := range h.sessions {
		out = append(out, fp)
	}
	return out
}

// AnnouncePort 在本机监听端口确定或变化后调用，把新地址同步给所有好友：
//   - 在线会话：直接发 addr 帧，对方立即更新通讯录里的本机 ip:port；
//   - 离线好友：主动拨号重连（hello 帧携带新端口，对方据此更新地址），
//     因为已是好友会自动同意，不需要用户介入。
//
// 老版本好友不认识 addr 帧会忽略它，但重连握手仍能更新地址，向后兼容。
func (h *Hub) AnnouncePort() {
	port := h.Listening()
	if port <= 0 {
		return
	}
	frame := &proto.Frame{Type: proto.TypeAddr, Port: port}
	h.mu.Lock()
	sessions := make([]*session, 0, len(h.sessions))
	online := make(map[string]bool, len(h.sessions))
	for fp, s := range h.sessions {
		sessions = append(sessions, s)
		online[fp] = true
	}
	h.mu.Unlock()
	for _, s := range sessions {
		_ = s.write(frame)
	}
	// 离线好友：主动重连，hello 带新端口。与自动重连共用去重表避免并发重复，
	// 也共用「地址上出现新身份则停连」的判定。
	for _, ct := range h.store.ListContacts() {
		if ct.Addr == "" || online[ct.FP] {
			continue
		}
		h.reconnectMu.Lock()
		if h.reconnecting[ct.FP] || h.staleIdentity[ct.FP] {
			h.reconnectMu.Unlock()
			continue
		}
		h.reconnecting[ct.FP] = true
		h.reconnectMu.Unlock()
		go h.reconnectOnce(ct.FP, ct.Addr)
	}
}

// Disconnect 主动断开与某联系人的会话。
func (h *Hub) Disconnect(fp string) {
	h.mu.Lock()
	s := h.sessions[fp]
	h.mu.Unlock()
	if s != nil {
		s.closeConn()
	}
}

// ---- 自动重连 ----

// DefaultReconnectInterval 是自动重连的默认重试间隔。
const DefaultReconnectInterval = 4 * time.Second

// reconnectConsentTimeout 是后台重连等待对方同意的超时。已是好友会秒同意，
// 这个上限只用于对方把我们删了、迟迟不应答时避免 goroutine 永久挂起。
const reconnectConsentTimeout = 8 * time.Second

// StartAutoReconnect 启动后台自动重连：定时检查通讯录里离线的联系人，
// 用保存的 ip:port 尝试重建会话。对方在线时（且已是好友会自动同意），
// 会话恢复并触发 OnConnState(true)，界面随即显示在线、可发消息。
// 重复调用无副作用。
func (h *Hub) StartAutoReconnect(interval time.Duration) {
	if interval <= 0 {
		interval = DefaultReconnectInterval
	}
	h.reconnectMu.Lock()
	if h.reconnectStop != nil {
		h.reconnectMu.Unlock()
		return
	}
	stop := make(chan struct{})
	h.reconnectStop = stop
	h.reconnectMu.Unlock()

	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		h.tryReconnect() // 立即尝试一次，不必等第一个间隔
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				h.tryReconnect()
			}
		}
	}()
}

// StopAutoReconnect 停止后台自动重连。
func (h *Hub) StopAutoReconnect() {
	h.reconnectMu.Lock()
	stop := h.reconnectStop
	h.reconnectStop = nil
	h.reconnectMu.Unlock()
	if stop != nil {
		close(stop)
	}
}

// reconnectOnce 后台重连一次（自动重连与端口变更广播共用），结束后清理并发标记。
// 指纹钉扎下发现保存的地址上出现了新身份（指纹不匹配）时：标记该联系人为
// 「身份待确认」并停止后续自动重连，同时提示用户重新确认——同一地址出现新
// FP 不静默反复拨号，也不静默信任。
func (h *Hub) reconnectOnce(fp, addr string) {
	defer func() {
		h.reconnectMu.Lock()
		delete(h.reconnecting, fp)
		h.reconnectMu.Unlock()
	}()
	_, err := h.connect(addr, fp, reconnectConsentTimeout)
	if !errors.Is(err, identity.ErrFingerprintMismatch) {
		return
	}
	h.reconnectMu.Lock()
	first := !h.staleIdentity[fp]
	h.staleIdentity[fp] = true
	h.reconnectMu.Unlock()
	if !first {
		return
	}
	name := identity.Short(fp)
	for _, c := range h.store.ListContacts() {
		if c.FP == fp {
			name = displayNameFor(c)
			break
		}
	}
	h.notice(fmt.Sprintf("好友 %s 的保存地址上出现了新身份（指纹不匹配，可能换了设备或遭遇中间人），已停止自动重连：请重新扫码配对，或等对方主动连接后重新确认", name))
}

// tryReconnect 对所有离线联系人各发起一次重连尝试，同一指纹同时只跑一个。
func (h *Hub) tryReconnect() {
	for _, ct := range h.store.ListContacts() {
		if ct.Addr == "" || h.IsOnline(ct.FP) {
			continue
		}
		h.reconnectMu.Lock()
		if h.reconnecting[ct.FP] || h.staleIdentity[ct.FP] {
			h.reconnectMu.Unlock()
			continue
		}
		h.reconnecting[ct.FP] = true
		h.reconnectMu.Unlock()

		go h.reconnectOnce(ct.FP, ct.Addr)
	}
}

// ---- 发送 ----

// SendText 发送文本消息并记录。消息带 ID，对方查看会话后回执，本机把
// 对应记录标成已读（气泡上的单对钩变双对钩）。
// 对方不在线时：若手头有它的中继收件地址与加密材料，消息经 ECIES 信封密封后
// 投进它的中继邮箱（中继只见密文）；否则报「没有对方的中继收件地址或加密材料」
// （未部署中继时的按设计落点）。私聊中继是可选项，在线时永远优先直连。
func (h *Hub) SendText(fp, text string) (Msg, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Msg{}, errors.New("消息不能为空")
	}
	id := newID()
	s := h.sessionOf(fp)
	if s == nil {
		return h.sendTextOffline(fp, id, text)
	}
	if err := s.write(&proto.Frame{Type: proto.TypeText, ID: id, Text: text}); err != nil {
		return Msg{}, err
	}
	m := Msg{ID: id, Dir: "out", Kind: "text", Text: text, At: time.Now().Format(time.RFC3339)}
	h.store.AppendMsg(fp, m)
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: fp, Msg: m})
	}
	return m, nil
}

// SendRead 把一批消息 ID 标为已读并回执给对方。ids 为空或对方离线时是空操作。
func (h *Hub) SendRead(fp string, ids []string) {
	if len(ids) == 0 {
		return
	}
	s := h.sessionOf(fp)
	if s == nil {
		return
	}
	_ = s.write(&proto.Frame{Type: proto.TypeRead, IDs: ids})
}

// recvRead 处理对方的已读回执：把本机对应的消息标为已读并通知界面。
func (h *Hub) recvRead(fp string, ids []string) {
	if len(ids) == 0 {
		return
	}
	if n := h.store.MarkMsgsRead(fp, ids); n > 0 && h.OnRead != nil {
		h.OnRead(fp, ids)
	}
}

// SendFile 发送本地文件 path 给 fp。path 是文件夹时按原目录结构发送。
func (h *Hub) SendFile(fp, path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return h.SendFolder(fp, path)
	}
	return h.sendPath(fp, path, filepathBase(path), st)
}

// SendFolder 按原目录结构发送文件夹（不再打包 zip）。
// 流程：先发 folder/begin 声明文件夹名与总大小，再逐个普通文件发
// file-offer（带 FolderID 与相对路径 RelPath）+ 分块 + file-end，
// 最后发 folder/end。接收方据此在下载目录里重建同样的层级。
// 符号链接等特殊文件跳过，避免把系统里别处的内容卷进来。
func (h *Hub) SendFolder(fp, dir string) error {
	s := h.sessionOf(fp)
	if s == nil {
		return errors.New("对方不在线，请先连接")
	}
	dir = strings.TrimRight(dir, `/\`)
	root := filepathBase(dir)
	if root == "" || root == "." || root == ".." {
		root = "folder"
	}
	return h.sendFolderRun(s, fp, dir, root, newID(), "")
}

// sendFolderRun 是 SendFolder 的主体。folderID 由调用方给定：首次发送是新
// ID，**断点续传时沿用上次的 ID**——接收方靠它认领原来的落盘目录，而不是
// 按同名策略另存一份（见 xfer.go）。shareID 非空表示这次发送由分享下载驱动
// （见 share.go）：任务与帧都带上分享标记，且不再落占位/正式消息——分享
// 本身已有分享卡，接收端验收后自会按分享状态机记账。
func (h *Hub) sendFolderRun(s *session, fp, dir, root, folderID, shareID string) error {
	// 先扫描一遍：收集普通文件及其相对路径，同时统计总大小（用于进度与落盘）。
	type entry struct {
		full string
		rel  string
		size int64
	}
	var files []entry
	var dirs []string // 子目录相对路径（含空目录）
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			dirs = append(dirs, rel)
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // 符号链接等跳过
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, entry{p, rel, st.Size()})
		total += st.Size()
		return nil
	})
	if err != nil {
		return fmt.Errorf("读取文件夹失败: %w", err)
	}

	// 开始即登记任务：中途断线/退出后，重连时才有东西可续。
	h.store.SaveXfer(Xfer{ID: folderID, Dir: "out", Kind: "folder", Peer: fp, Name: root, Path: dir, Size: total,
		Route: shareRoute(shareID), ShareID: shareID})

	begin := &proto.Frame{Type: proto.TypeFolder, ID: folderID, FolderName: root, FolderAction: "begin", TotalSize: total, ShareID: shareID}
	if err := s.write(begin); err != nil {
		return err
	}
	// 等接收方预检（磁盘空间 / 同名策略）。空间不足时对方整包拒绝，
	// 这里直接收手，一个目录和文件都不会建，避免传输一半。
	reply, err := s.awaitReply(folderID)
	if err != nil {
		return err
	}
	if reply.Action == "reject" {
		reason := reply.Reason
		if reason == "" {
			reason = "对方拒绝了这次文件夹传输"
		}
		h.store.DropXfer(folderID) // 明确拒绝：不重试（重连时对方也不会认领）
		return errors.New(reason)
	}
	// 预检通过：先给界面一条「传输中」的占位气泡（仅 UI，不落盘），
	// 让用户立刻看到要发的东西并把气泡当进度条用；完成后按同一 ID
	// 原位替换成正式消息，失败则替换成失败样式。分享驱动的发送不走
	// 这套气泡：分享卡已在会话里，消息由接收端的分享状态机记账。
	pending := Msg{ID: folderID, Dir: "out", Kind: "folder", Name: root, Path: dir, Size: total, At: time.Now().Format(time.RFC3339), Pending: true}
	if shareID == "" {
		h.notify(fp, pending)
	}
	// 初始进度事件：气泡立刻进入「发送中」状态。
	if h.OnProgress != nil {
		h.OnProgress(Progress{FP: fp, ID: folderID, Name: root, Sent: 0, Total: total, Dir: "out"})
	}
	last := time.Now()

	err = func() error {
		// 先建目录：空目录里没有文件，必须显式声明才能还原。
		for _, rel := range dirs {
			if err := s.write(&proto.Frame{Type: proto.TypeFolder, ID: folderID, FolderAction: "dir", RelPath: rel}); err != nil {
				return err
			}
		}

		var sent int64
		for _, e := range files {
			if err := h.sendFolderFile(s, fp, folderID, root, shareID, e.full, e.rel, e.size, &sent, total, &last); err != nil {
				return err
			}
		}

		end := &proto.Frame{Type: proto.TypeFolder, ID: folderID, FolderName: root, FolderAction: "end", TotalSize: total, ShareID: shareID}
		return s.write(end)
	}()
	if err != nil {
		// 任务保留：对方会在重连时报出「这个 ID 还没收完」，届时自动续传。
		if shareID == "" {
			h.failPending(fp, pending)
		}
		return err
	}

	h.store.DropXfer(folderID)
	m := pending
	m.Pending = false
	if shareID == "" {
		h.store.AppendMsg(fp, m)
		if h.OnMsg != nil {
			h.OnMsg(MsgEvent{FP: fp, Msg: m})
		}
	}
	if h.OnProgress != nil {
		h.OnProgress(Progress{FP: fp, ID: folderID, Name: root, Sent: total, Total: total, Dir: "out", Done: true})
	}
	return nil
}

// rejectErr 是对端明确拒绝（空间不足等）：文案直接给用户看，同时让调用方
// 知道「重连时对方也不会认领这个任务」，可以立即从任务表里清掉。
type rejectErr struct{ reason string }

func (e *rejectErr) Error() string { return e.reason }

// prepareSend 发出文件预告并等待接收方预检结果。
// 返回 offset>0 表示从该字节续传；skip=true 表示对端已有完全相同的文件，
// 无需再传（接收方会直接复用）。空间不足等拒绝会返回错误，调用方整包收手。
func (h *Hub) prepareSend(s *session, offer *proto.Frame, localPath string) (int64, bool, error) {
	id := offer.ID
	if err := s.write(offer); err != nil {
		return 0, false, err
	}
	reply, err := s.awaitReply(id)
	if err != nil {
		return 0, false, err
	}
	switch reply.Action {
	case "reject":
		reason := reply.Reason
		if reason == "" {
			reason = "对方拒绝了这次传输"
		}
		return 0, false, &rejectErr{reason: reason}
	case "probe":
		// 对端已有同名文件：比对内容。相同就复用；续传模式下比前缀，
		// 前缀不一致说明不是同一个文件，退回从头发，不清理对端任何东西。
		local := hashFile(localPath)
		if local != "" && local == reply.Hash {
			if err := s.write(&proto.Frame{Type: proto.TypeFileSkip, ID: id}); err != nil {
				return 0, false, err
			}
			return 0, true, nil
		}
		if reply.Mode == "resume" && reply.Offset > 0 {
			if prefix := hashFilePrefix(localPath, reply.Offset); prefix != "" && prefix == reply.Hash {
				if err := s.write(&proto.Frame{Type: proto.TypeFileResume, ID: id, Offset: reply.Offset}); err != nil {
					return 0, false, err
				}
				return reply.Offset, false, nil
			}
		}
	}
	return 0, false, nil
}

// shareRoute 返回分享驱动传输的 route 标记（普通传输为空）。
func shareRoute(shareID string) string {
	if shareID == "" {
		return ""
	}
	return RouteShare
}

// sendFolderFile 发送文件夹里的一个普通文件，沿用文件分块协议，
// 但在 offer/end 帧上带 FolderID 与相对路径，接收方据此还原结构。
// progress 为整个文件夹已完成字节（含复用与续传跳过的部分）；last 是
// 整个文件夹共享的进度节流时间点——大量小文件时每个文件几毫秒就传完，
// 若按单文件节流，整个传输一个进度事件都发不出来。
// 分享驱动时（shareID 非空）end 帧额外带上整个文件的 sha256：接收端
// 验收（大小 + 校验和）通过才落成正式文件。
func (h *Hub) sendFolderFile(s *session, fp, folderID, folderName, shareID, full, rel string, size int64, progress *int64, total int64, last *time.Time) error {
	fileID := newID()
	name := filepathBase(rel)
	offer := &proto.Frame{Type: proto.TypeFileOffer, ID: fileID, FileName: name, FileSize: size, FolderID: folderID, RelPath: rel, ShareID: shareID}
	offset, skip, err := h.prepareSend(s, offer, full)
	if err != nil {
		return err
	}
	if skip {
		// 对端复用了已有文件，这部分也算完成，进度条才能走到 100%。
		*progress += size
		h.transferProgress(fp, folderID, folderName, "out", *progress, total, last)
		return nil
	}
	f, err := os.Open(full)
	if err != nil {
		return err
	}
	defer f.Close()
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		*progress += offset
	}
	buf := make([]byte, proto.ChunkSize)
	seq := 0
	for {
		n, err := f.Read(buf)
		if n > 0 {
			seq++
			data := make([]byte, n)
			copy(data, buf[:n])
			if werr := s.write(&proto.Frame{Type: proto.TypeFileChunk, ID: fileID, Data: data, Seq: seq}); werr != nil {
				return werr
			}
			*progress += int64(n)
			h.transferProgress(fp, folderID, folderName, "out", *progress, total, last)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
	}
	end := &proto.Frame{Type: proto.TypeFileEnd, ID: fileID, FileName: name, FolderID: folderID, RelPath: rel, ShareID: shareID}
	if shareID != "" {
		end.Hash = hashFile(full) // 分享下载的验收凭据（声明大小 + 最终 sha256）
	}
	if err := s.write(end); err != nil {
		return err
	}
	// 每个文件完成都无条件推进一次进度：次数受文件数限制，且大量
	// 小文件在 300ms 内传完时只有靠文件边界才能看到进度。
	if h.OnProgress != nil {
		h.OnProgress(Progress{FP: fp, ID: folderID, Name: folderName, Sent: *progress, Total: total, Dir: "out"})
	}
	return nil
}

// transferProgress 按 300ms 节流发一条传输进度事件（发送与接收共用）。
// last 为该传输共享的时间点；文件夹里的许多小文件靠共享节流才能在
// 文件边界处持续刷出进度。
func (h *Hub) transferProgress(fp, id, name, dir string, sent, total int64, last *time.Time) {
	if h.OnProgress == nil || total <= 0 {
		return
	}
	if time.Since(*last) < 300*time.Millisecond {
		return
	}
	*last = time.Now()
	h.OnProgress(Progress{FP: fp, ID: id, Name: name, Sent: sent, Total: total, Dir: dir})
}

// sendPath 实际发送一个本地文件给 fp（SendFile/SendFolder 的公共实现）。
func (h *Hub) sendPath(fp, path, name string, st os.FileInfo) error {
	s := h.sessionOf(fp)
	if s == nil {
		return errors.New("对方不在线，请先连接")
	}
	return h.sendPathRun(s, fp, path, name, st, newID(), "")
}

// sendPathRun 是单个文件的发送主体。id 由调用方给定：首次发送是新 ID，
// 断点续传沿用上次的 ID（接收方靠它认领原来那个半成品文件）。shareID
// 非空表示分享下载驱动（见 share.go）：不落占位/正式消息，end 帧带验收
// 凭据（整个文件的 sha256）。
func (h *Hub) sendPathRun(s *session, fp, path, name string, st os.FileInfo, id, shareID string) error {
	// 开始即登记任务，中途断线/退出后重连可自动续传。
	h.store.SaveXfer(Xfer{ID: id, Dir: "out", Kind: "file", Peer: fp, Name: name, Path: path, Size: st.Size(),
		Route: shareRoute(shareID), ShareID: shareID})

	offer := &proto.Frame{Type: proto.TypeFileOffer, ID: id, FileName: name, FileSize: st.Size(), ShareID: shareID}
	offset, skip, err := h.prepareSend(s, offer, path)
	if err != nil {
		var rej *rejectErr
		if errors.As(err, &rej) {
			h.store.DropXfer(id) // 明确拒绝：不重试
		}
		return err
	}
	if skip {
		h.store.DropXfer(id)
		if shareID == "" {
			recordSentFile(h, fp, id, name, path, st.Size())
		}
		return nil
	}
	// 与文件夹一致：先给界面一条「传输中」的占位气泡（仅 UI，不落盘），
	// 并立刻发一条初始进度让气泡进入「发送中」状态。分享驱动的发送没有
	// 占位气泡：分享卡已在会话里，由接收端的分享状态机记账。
	pending := Msg{ID: id, Dir: "out", Kind: "file", Name: name, Path: path, Size: st.Size(), At: time.Now().Format(time.RFC3339), Pending: true}
	if shareID == "" {
		h.notify(fp, pending)
	}
	if h.OnProgress != nil {
		h.OnProgress(Progress{FP: fp, ID: id, Name: name, Sent: offset, Total: st.Size(), Dir: "out"})
	}
	if err := h.sendFileChunks(s, fp, id, name, path, st, offset, shareID); err != nil {
		// 任务保留：重连后由对方报出的未完成任务表触发续传。
		if shareID == "" {
			h.failPending(fp, pending)
		}
		return err
	}
	h.store.DropXfer(id)
	if shareID == "" {
		recordSentFile(h, fp, id, name, path, st.Size())
	}
	return nil
}

// sendFileChunks 分块发送一个文件的主体：打开、续传定位、逐块 write、
// 最后发 file-end。占位气泡出现后的实际搬运都在这里。分享驱动时 end 帧
// 带上整个文件的 sha256 供接收端验收。
func (h *Hub) sendFileChunks(s *session, fp, id, name, path string, st os.FileInfo, offset int64, shareID string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
	}
	buf := make([]byte, proto.ChunkSize)
	sent := offset
	seq := 0
	lastEvent := time.Now()
	for {
		n, err := f.Read(buf)
		if n > 0 {
			seq++
			data := make([]byte, n)
			copy(data, buf[:n])
			if werr := s.write(&proto.Frame{Type: proto.TypeFileChunk, ID: id, Data: data, Seq: seq}); werr != nil {
				return werr
			}
			sent += int64(n)
			if time.Since(lastEvent) > 300*time.Millisecond {
				lastEvent = time.Now()
				if h.OnProgress != nil {
					h.OnProgress(Progress{FP: fp, ID: id, Name: name, Sent: sent, Total: st.Size(), Dir: "out"})
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
	}
	end := &proto.Frame{Type: proto.TypeFileEnd, ID: id, FileName: name, ShareID: shareID}
	if shareID != "" {
		end.Hash = hashFile(path) // 分享下载的验收凭据（声明大小 + 最终 sha256）
	}
	return s.write(end)
}

// recordSentFile 给发出（或复用）的文件落一条聊天记录与完成进度。
func recordSentFile(h *Hub, fp, id, name, path string, size int64) {
	m := Msg{ID: id, Dir: "out", Kind: "file", Name: name, Path: path, Size: size, At: time.Now().Format(time.RFC3339)}
	h.store.AppendMsg(fp, m)
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: fp, Msg: m})
	}
	if h.OnProgress != nil {
		h.OnProgress(Progress{FP: fp, ID: id, Name: name, Sent: size, Total: size, Dir: "out", Done: true})
	}
}

// notify 给界面推一条消息事件。Pending / Failed 的占位消息只走这里，
// 不落盘——正式记录仍由 AppendMsg 负责。
func (h *Hub) notify(fp string, m Msg) {
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: fp, Msg: m})
	}
}

// failPending 把一条传输中的占位气泡标记为失败（界面换成失败样式），
// 并结束对应的进度条。不落盘。
func (h *Hub) failPending(fp string, m Msg) {
	m.Pending, m.Failed = false, true
	h.notify(fp, m)
	if h.OnProgress != nil {
		h.OnProgress(Progress{FP: fp, ID: m.ID, Name: m.Name, Total: m.Size, Dir: "out", Done: true})
	}
}

func (h *Hub) sessionOf(fp string) *session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[fp]
}

// ---- 会话 ----

type session struct {
	hub          *Hub
	fp           string
	name         string
	tls          *tls.Conn
	r            *bufio.Reader
	wmu          sync.Mutex
	cryptoMu     sync.Mutex
	crypto       *cryptoenvelope.SessionKey
	sessionID    string
	peerHello    cryptoenvelope.Hello
	peerDeviceID string
	identityKey  *ecdh.PrivateKey

	// 同一好友有两条连接时据此取舍，见 replaces。
	began      time.Time // 连接开始（拨号或接入）的时刻
	registered time.Time // 登记上线的时刻，由 Hub.mu 保护
	outbound   bool      // 本机拨出的

	closed    bool
	done      chan struct{} // 连接关闭时关闭，唤醒等待应答的发送方
	recvMu    sync.Mutex
	recvFiles map[string]*recvFile
	recvDirs  map[string]*recvDir // key: FolderID，正在接收的文件夹

	// 发送方等待接收方应答：readLoop 是唯一的读者，收到 reply 后按 ID 分发到这里。
	replyMu sync.Mutex
	replies map[string]chan *proto.Frame
	// earlyReplies 缓冲「等待者还没注册就到达」的应答：发送方先写请求、再
	// 注册等待 channel，两者之间有个窗口——CPU 饥饿下发送 goroutine 恰好
	// 在窗口里被抢断时，对端的应答会先于注册到达。没有这层缓冲，dispatchReply
	// 找不到等待者只能丢弃，发送方就挂到 awaitReply 超时（issue #17 根因：
	// 续传/回环测试高负载偶发超时，实为此丢答复发作的 5 分钟挂起）。
	earlyReplies map[string]*proto.Frame
}

// recvFile 记录一个正在接收的文件。
type recvFile struct {
	file     *os.File
	path     string
	name     string
	size     int64
	got      int64
	last     time.Time
	event    Progress
	folderID string // 非空表示这是某个文件夹里的文件
	mode     string // overwrite / resume：同名策略（file=nil 时等待发送方决定）

	// 分享下载（阶段 5，见 share.go）：shareID 非空时写 <path>.part 暂存，
	// 每个分块校验序号与声明大小、file-end 验收最终 sha256，全部通过才
	// 原子改名为成品；nextSeq 是期望的下一个分块序号（每轮从 1 连续编号，
	// file-resume 后发送方从头再编号，接收端也重置）。
	shareID string
	nextSeq int
}

// partSuffix 是分享下载的暂存文件后缀：验证通过前绝不占用正式文件名，
// 失败/中断留下的半成品也不会被误当成已下载的成品。
const partSuffix = ".part"

// writePath 返回这个文件的实际写入路径：分享下载先写 .part 暂存，验收
// 通过后原子改名；普通传输沿用历史行为直接写正式路径。
func (rf *recvFile) writePath() string {
	if rf.shareID != "" {
		return rf.path + partSuffix
	}
	return rf.path
}

// recvDir 记录一个正在接收的文件夹（按 RelPath 还原结构）。
type recvDir struct {
	id       string
	name     string // 根文件夹名（最终落盘名，可能带时间戳后缀）
	root     string // 落盘根目录绝对路径
	total    int64  // 文件夹总字节数
	received int64  // 本次会话收到的字节（用于统一进度）
	base     int64  // 续传起点：上次已落盘的字节（进度从这里接着走）
	// 任务续传（同一个传输 ID 接着收）：磁盘上已有的字节都算进 base，
	// 复用/续传的字节不再重复计入 received，否则进度会瞬间冲到 100%。
	taskResume bool
	mode       string    // overwrite / resume：文件夹级同名策略
	last       time.Time // 文件夹级进度节流（大量小文件时按文件节流会一个事件都发不出）

	// 分享下载：shareID 非空时文件夹里的每个文件都走 .part 暂存 + 验收；
	// failed 表示有文件没通过校验——folder/end 不按成功处理，分享状态
	// 停留在 active，用户可「继续下载」重来（已验收的文件会被跳过）。
	shareID string
	failed  bool
}

// progress 返回「已处理字节」= 续传起点 + 本次会话收到的字节。
func (rd *recvDir) progress() int64 {
	v := rd.base + rd.received
	if rd.total > 0 && v > rd.total {
		v = rd.total
	}
	return v
}

func newSession(h *Hub, conn *tls.Conn, fp, name string) (*session, error) {
	id, err := h.id.SessionSecrets()
	if err != nil {
		return nil, err
	}
	return &session{
		hub: h, tls: conn, fp: fp, name: name, identityKey: id,
		recvFiles:    map[string]*recvFile{},
		recvDirs:     map[string]*recvDir{},
		replies:      map[string]chan *proto.Frame{},
		earlyReplies: map[string]*proto.Frame{},
		done:         make(chan struct{}),
	}, nil
}

// keyExchangeTimeout 是密钥协商（key-init/key-confirm 交换）的时限：
// 对端不发或拖延确认不能让用户同意后的会话永久挂起——超时按确认失败处理，断开。
// 测试里可替换缩短（同 diskFree 先例）。
var keyExchangeTimeout = 15 * time.Second

// establishInitiator / establishResponder 在业务帧启动前完成 X25519 握手与
// 双向 key-confirm；失败即关闭，不允许明文业务帧进入会话。
func (s *session) establishInitiator(myHello, peerHello cryptoenvelope.Hello) error {
	_ = s.tls.SetDeadline(time.Now().Add(keyExchangeTimeout))
	defer s.tls.SetDeadline(time.Time{})
	in, ephemeral, err := cryptoenvelope.NewInitiator(s.identityKey, s.hub.id.PublicKey(), peerHello.Bundle)
	if err != nil {
		return err
	}
	if err := s.writeClear(&proto.Frame{Type: proto.TypeKeyInit, Data: ephemeral}); err != nil {
		return err
	}
	key, sid, err := cryptoenvelope.EstablishInitiator(myHello, peerHello, *in)
	if err != nil {
		return err
	}
	s.peerHello, s.crypto, s.sessionID = peerHello, key, sid
	mine, err := cryptoenvelope.KeyConfirm(key.SendKey, sid, s.hub.id.Fingerprint, s.fp, 0)
	if err != nil {
		return err
	}
	if err := s.writeClear(&proto.Frame{Type: proto.TypeKeyConfirm, Data: mine}); err != nil {
		return err
	}
	theirs, err := proto.Read(s.r)
	if err != nil {
		return fmt.Errorf("读取对端密钥确认失败: %w", err)
	}
	if theirs.Type != proto.TypeKeyConfirm {
		return fmt.Errorf("对端密钥确认类型错误: %s", theirs.Type)
	}
	if err := cryptoenvelope.CheckConfirm(key.RecvKey, sid, s.fp, s.hub.id.Fingerprint, 0, theirs.Data); err != nil {
		return err
	}
	s.peerDeviceID = peerHello.Bundle.DeviceID
	return nil
}

func (s *session) establishResponder(initHello, myHello cryptoenvelope.Hello) error {
	_ = s.tls.SetDeadline(time.Now().Add(keyExchangeTimeout))
	defer s.tls.SetDeadline(time.Time{})
	prekey, err := s.hub.id.PrekeySecrets(myHello.Bundle.PrekeyID)
	if err != nil {
		return err
	}
	frame, err := proto.Read(s.r)
	if err != nil || frame.Type != proto.TypeKeyInit || len(frame.Data) != 32 {
		return errors.New("对端未发起应用层密钥协商")
	}
	peerPub := s.tls.ConnectionState().PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	key, sid, err := cryptoenvelope.EstablishResponder(initHello, myHello, frame.Data, s.identityKey, prekey, peerPub, s.hub.id.PublicKey())
	if err != nil {
		return err
	}
	s.peerHello, s.crypto, s.sessionID = initHello, key, sid
	mine, err := cryptoenvelope.KeyConfirm(key.SendKey, sid, s.hub.id.Fingerprint, s.fp, 0)
	if err != nil {
		return err
	}
	if err := s.writeClear(&proto.Frame{Type: proto.TypeKeyConfirm, Data: mine}); err != nil {
		return err
	}
	theirs, err := proto.Read(s.r)
	if err != nil {
		return fmt.Errorf("读取对端密钥确认失败: %w", err)
	}
	if theirs.Type != proto.TypeKeyConfirm {
		return fmt.Errorf("对端密钥确认类型错误: %s", theirs.Type)
	}
	s.peerDeviceID = initHello.Bundle.DeviceID
	return cryptoenvelope.CheckConfirm(key.RecvKey, sid, s.fp, s.hub.id.Fingerprint, 0, theirs.Data)
}

func (s *session) writeClear(f *proto.Frame) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return proto.Write(s.tls, f)
}

func (s *session) sendBye(reason string) {
	if s.crypto != nil {
		b := Bye{FP: s.hub.id.Fingerprint, Reason: reason}
		data, err := json.Marshal(b)
		if err != nil {
			return
		}
		_ = s.write(&proto.Frame{Type: proto.TypeBye, Signature: s.hub.id.Sign(data), Bye: data})
		return
	}
	b := Bye{FP: s.hub.id.Fingerprint, Reason: reason}
	data, err := json.Marshal(b)
	if err != nil {
		return
	}
	_ = s.writeClear(&proto.Frame{Type: proto.TypeBye, Signature: s.hub.id.Sign(data), Bye: data})
}

func (s *session) start() {
	go s.readLoop()
	go s.pingLoop()
	// 握手一完成就把「本机没接收完的任务」告诉对方：对方据此自动续传，
	// 不需要用户重新点发送（见 xfer.go）。
	go s.announceXfers()
	// 已配置中继：顺便公告本机的离线收件地址（密文会话内传输，未配置是空操作）。
	go s.announceRelayInfo()
	if s.hub.OnConnState != nil {
		s.hub.OnConnState(ConnState{FP: s.fp, Name: s.name, Online: true})
	}
}

func (s *session) write(f *proto.Frame) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.crypto == nil {
		return errors.New("应用层加密会话尚未建立")
	}
	s.cryptoMu.Lock()
	env, err := cryptoenvelope.SealSession(s.crypto, s.sessionID, s.hub.id.Fingerprint, s.fp, f)
	s.cryptoMu.Unlock()
	if err != nil {
		return err
	}
	data, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return proto.Write(s.tls, &proto.Frame{Type: proto.TypeEnvelope, Envelope: data})
}

func (s *session) closeConn() {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	close(s.done)
	_ = s.tls.Close()
}

// awaitReply 等待接收方对某个传输 ID 的应答。弹窗询问最长等 5 分钟；
// 连接断开立即返回，避免发送方一直挂着。
// 应答先于注册到达时不丢：dispatchReply 会把没有等待者的应答缓冲进
// earlyReplies，这里注册前先取（registration-after-arrival 的窗口见
// 结构体注释）。
func (s *session) awaitReply(id string) (*proto.Frame, error) {
	ch := make(chan *proto.Frame, 1)
	s.replyMu.Lock()
	if f, ok := s.earlyReplies[id]; ok {
		delete(s.earlyReplies, id)
		s.replyMu.Unlock()
		return f, nil
	}
	s.replies[id] = ch
	s.replyMu.Unlock()
	defer func() {
		s.replyMu.Lock()
		delete(s.replies, id)
		delete(s.earlyReplies, id) // 超时/断开后才到的迟来应答一并清掉，防泄漏
		s.replyMu.Unlock()
	}()
	t := time.NewTimer(5 * time.Minute)
	defer t.Stop()
	select {
	case f := <-ch:
		return f, nil
	case <-s.done:
		return nil, errors.New("连接已断开")
	case <-t.C:
		return nil, errors.New("等待对方响应超时")
	}
}

// dispatchReply 把 readLoop 读到的应答交给等待中的发送方；等待者还没注册时
// 缓冲进 earlyReplies 而不是丢弃（见结构体注释：答复必须先于注册可存活，
// 否则发送方会挂到 awaitReply 超时）。
func (s *session) dispatchReply(f *proto.Frame) {
	s.replyMu.Lock()
	defer s.replyMu.Unlock()
	if ch := s.replies[f.ID]; ch != nil {
		select {
		case ch <- f:
		default:
		}
		return
	}
	// 合法早到应答的数量不超过在途等待数（很小）；缓冲满了说明对端在
	// 乱发无人等待的应答，丢掉新的而不是无限占内存。
	if len(s.earlyReplies) < 128 {
		s.earlyReplies[f.ID] = f
	}
}

// updatePeerAddr 处理对端发来的地址变更（TypeAddr）：用 TLS 连接里看到的
// 对端 IP，配上对端新报的监听端口，更新通讯录里的可重连地址。
// 只更新已是好友的记录（能建立会话本身就说明指纹已被信任），保留备注与设备名。
func (s *session) updatePeerAddr(port int) {
	if port <= 0 || port > 65535 {
		return
	}
	host, _, err := net.SplitHostPort(s.tls.RemoteAddr().String())
	if err != nil {
		return
	}
	addr := peerAddr(host, port)
	for _, c := range s.hub.store.ListContacts() {
		if c.FP == s.fp {
			if c.Addr == addr {
				return // 没变化，不必写盘
			}
			c.Addr = addr
			_ = s.hub.store.SaveContact(c)
			s.hub.notice("好友 " + displayNameFor(c) + " 的联系方式已更新")
			return
		}
	}
}

// displayNameFor 返回联系人的显示名（备注优先，其次设备名），供 Hub 层提示用。
func displayNameFor(c Contact) string {
	if c.Alias != "" {
		return c.Alias
	}
	if c.Name != "" {
		return c.Name
	}
	return "好友"
}

func (s *session) readLoop() {
	defer func() {
		s.hub.removeSession(s)
		s.cleanupRecv()
		s.closeConn()
	}()
	for {
		_ = s.tls.SetDeadline(time.Now().Add(90 * time.Second))
		frame, err := proto.Read(s.r)
		if err != nil {
			return
		}
		switch frame.Type {
		case proto.TypeEnvelope:
			if len(frame.Envelope) == 0 {
				return
			}
			var env cryptoenvelope.Envelope
			if err := json.Unmarshal(frame.Envelope, &env); err != nil {
				return
			}
			s.cryptoMu.Lock()
			if s.crypto == nil {
				s.cryptoMu.Unlock()
				return
			}
			plain, err := cryptoenvelope.OpenSession(s.crypto, s.sessionID, s.fp, s.hub.id.Fingerprint, &env)
			s.cryptoMu.Unlock()
			if err != nil {
				return
			}
			var inner proto.Frame
			if err := json.Unmarshal(plain, &inner); err != nil || inner.Type == proto.TypeHello || inner.Type == proto.TypeKeyInit || inner.Type == proto.TypeKeyConfirm || inner.Type == proto.TypeEnvelope {
				return
			}
			s.handleFrame(&inner)
		default:
			// 握手后只接受密文业务帧，明文帧直接断开。
			return
		}
	}
}

// Bye 是签名断开帧，接收方校验其证书身份后才显示原因。
type Bye struct {
	FP     string `json:"fp"`
	Reason string `json:"reason,omitempty"`
}

func (s *session) handleFrame(frame *proto.Frame) {
	switch frame.Type {
	case proto.TypeText:
		// 老版本对端不带 ID：消息照常落盘，只是没有已读回执。
		id := frame.ID
		if id == "" {
			id = newID()
		}
		m := Msg{ID: id, Dir: "in", Kind: "text", Text: frame.Text, At: time.Now().Format(time.RFC3339)}
		s.hub.store.AppendMsg(s.fp, m)
		if s.hub.OnMsg != nil {
			s.hub.OnMsg(MsgEvent{FP: s.fp, Msg: m})
		}
	case proto.TypeRead:
		s.hub.recvRead(s.fp, frame.IDs)
	case proto.TypeFileOffer:
		s.beginRecv(frame)
	case proto.TypeFileReply, proto.TypeFolderReply:
		s.dispatchReply(frame)
	case proto.TypeFileResume:
		s.recvResume(frame)
	case proto.TypeFileSkip:
		s.recvSkip(frame)
	case proto.TypeFileChunk:
		s.recvChunk(frame)
	case proto.TypeFileEnd:
		s.endRecv(frame)
	case proto.TypeFolder:
		s.handleFolder(frame)
	case proto.TypeXfer:
		s.handleXfer(frame)
	case proto.TypeShare:
		// 按需分享（阶段 5）：分享卡 / 下载请求 / 拒绝 / 取消，见 share.go。
		s.handleShare(frame)
	case proto.TypeRelayInfo:
		// 对端公告它在中继上的离线收件地址（密文会话内，身份已认证）。
		s.handleRelayInfo(frame)
	case proto.TypeGroupEnvelope:
		// 群密文信封经直连透传：外层会话信封已经证明对端身份与链路完整性，
		// 内层群信封再按群密钥/签名/成员资格受理（见 group.go）。
		if len(frame.Envelope) == 0 {
			return
		}
		var env cryptoenvelope.Envelope
		if err := json.Unmarshal(frame.Envelope, &env); err != nil {
			return
		}
		s.hub.recvGroupEnvelope(frame.Envelope, &env)
	case proto.TypeGroupState:
		// 群状态（成员快照 + epoch 密钥）：会话信封已认证发送者身份，
		// recvGroupState 里再按「只有创建者可管理」的群语义校验。
		s.hub.recvGroupState(s.fp, frame)
	case proto.TypeRename:
		// 对端改了设备名：更新本机记录（保留备注），刷新界面。
		// Addr 是自动重连唯一依赖的持久化状态，而 SaveContact 是整行
		// UPSERT（空值也覆盖）——改名若不带原地址，一次就把它抹空，
		// 之后重启双方谁也拨不出谁（issue #33）；AddedAt 同理保留。
		if frame.Name != "" && frame.Name != s.name {
			s.name = frame.Name
			c := Contact{FP: s.fp, Name: frame.Name}
			for _, old := range s.hub.store.ListContacts() {
				if old.FP == s.fp {
					c.Alias = old.Alias
					c.Addr = old.Addr
					c.AddedAt = old.AddedAt
					break
				}
			}
			_ = s.hub.store.SaveContact(c)
			if s.hub.OnConnState != nil {
				s.hub.OnConnState(ConnState{FP: s.fp, Name: frame.Name, Online: true})
			}
		}
	case proto.TypeAddr:
		// 对端换了监听端口：用「连接里的对端 IP + 新端口」更新通讯录地址。
		// 只有已是好友（当前会话存在即已建立信任）才接受，且保留备注/设备名。
		s.updatePeerAddr(frame.Port)
	case proto.TypePing:
		// 保活
	case proto.TypeBye:
		if len(frame.Bye) == 0 || len(frame.Signature) != ed25519.SignatureSize {
			return
		}
		var b Bye
		if err := json.Unmarshal(frame.Bye, &b); err != nil || b.FP != s.fp {
			return
		}
		state := s.tls.ConnectionState()
		cert, err := x509.ParseCertificate(state.PeerCertificates[0].Raw)
		if err != nil || !s.hub.id.VerifyPeer(cert, frame.Bye, frame.Signature) {
			return
		}
		s.hub.notice(b.Reason)
		return
	default:
		return
	}
}

func (s *session) pingLoop() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for range t.C {
		if s.isClosed() {
			return
		}
		if err := s.write(&proto.Frame{Type: proto.TypePing}); err != nil {
			return
		}
	}
}

func (s *session) isClosed() bool {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.closed
}

// handleFolder 处理文件夹控制的 begin/end 帧。shareID 非空表示分享驱动：
// begin 只在「本机确实请求过这个分享、且传输 ID 与按本机指纹派生的值一致」
// 时受理（见 share.go），任务记 route=share；end 在全部文件验收通过后才
// 把分享下载置为 done。
func (s *session) handleFolder(f *proto.Frame) {
	switch f.FolderAction {
	case "begin":
		if f.ID == "" {
			return
		}
		share := f.ShareID != ""
		if share && (!s.shareRequested(f.ShareID) || !s.expectShareXfer(f.ShareID, f.ID)) {
			// 没请求过的分享、或传输 ID 与本机派生值不符：整包拒绝，绝不落盘。
			_ = s.write(&proto.Frame{Type: proto.TypeFolderReply, ID: f.ID, Action: "reject", Reason: "没有这个分享的下载请求"})
			return
		}
		name := safeFileName(f.FolderName, "文件夹")
		if !safeNameComponent(name) {
			// 无效文件夹名（Windows 保留名 / ADS 冒号等）：明确拒绝，
			// 发送方立即收手，而不是等 5 分钟应答超时。
			_ = s.write(&proto.Frame{Type: proto.TypeFolderReply, ID: f.ID, Action: "reject", Reason: "无效的文件夹名"})
			return
		}
		total := f.TotalSize
		dir := s.hub.store.DownloadsDir()

		root := filepath.Join(dir, name)
		mode := ""
		resume := false // 是不是接着上次没接完的那一份
		var got int64
		if t, ok := s.hub.store.XferByID(f.ID); ok && t.Dir == "in" && t.Kind == "folder" && t.Peer == s.fp && (t.Route == RouteShare) == share {
			// 续传：这个 ID 是本机上次没收完的任务 → 认领原落盘目录，
			// **不**再走同名策略（否则会另存成 .cargo.年月日时分秒，进度全丢）。
			root = t.Path
			name = filepathBase(root)
			mode = "resume"
			resume = true
			got = dirBytes(root) // 已收部分不再要求空间
		} else if st, err := os.Stat(root); err == nil && st.IsDir() {
			if s.hub.Settings().ConflictPolicy == ConflictAsk {
				d := s.hub.askConflict(ConflictRequest{Name: name, Size: total, Path: root, Folder: true})
				switch d.Action {
				case "overwrite":
					mode = "overwrite" // 同目录里相同文件直接复用，多余文件不动
				case "resume":
					mode = "resume" // 只续传我们自己的文件，不清理多余文件
				default:
					root = s.hub.store.UniqueFolderPath(name)
				}
			} else {
				// 默认策略：同名加 .年月日时分秒 后缀另存。
				root = s.hub.store.UniqueFolderPath(name)
			}
		}

		// 预检：空间不够就整包拒绝，一个目录都不建，避免传一半。
		// 续传时按缺口算（已收的那部分不重复占空间）。
		need := total - got
		if need < 0 {
			need = 0
		}
		if !spaceEnough(dir, need) {
			reason := fmt.Sprintf("磁盘空间不足：需要 %s，可用 %s，已拒绝整个文件夹", humanSize(need), humanSize(max(0, diskFree(dir))))
			_ = s.write(&proto.Frame{Type: proto.TypeFolderReply, ID: f.ID, Action: "reject", Reason: reason})
			s.hub.notice(reason)
			return
		}

		if err := s.write(&proto.Frame{Type: proto.TypeFolderReply, ID: f.ID, Action: "send"}); err != nil {
			return
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			return
		}
		now := time.Now().Format(time.RFC3339)
		// 登记任务：中断/退出后仍是「没收完」，重连时用来认领这份目录。
		s.hub.store.SaveXfer(Xfer{ID: f.ID, Dir: "in", Kind: "folder", Peer: s.fp, Name: filepathBase(root), Path: root, Size: total,
			Route: shareRoute(f.ShareID), ShareID: f.ShareID})
		s.recvMu.Lock()
		s.recvDirs[f.ID] = &recvDir{id: f.ID, name: filepathBase(root), root: root, total: total, base: got, taskResume: resume, mode: mode, shareID: f.ShareID, last: time.Now()}
		s.recvMu.Unlock()
		// 接收也先给一条「传输中」占位气泡（仅 UI，不落盘），folder/end
		// 的正式消息按同一 ID 原位替换。
		s.hub.notify(s.fp, Msg{ID: f.ID, Dir: "in", Kind: "folder", Name: filepathBase(root), Path: root, Size: total, ShareID: f.ShareID, At: now, Pending: true})
		if s.hub.OnProgress != nil {
			s.hub.OnProgress(Progress{FP: s.fp, ID: f.ID, Name: filepathBase(root), Sent: got, Total: total, Dir: "in"})
		}
		if resume {
			s.hub.notice(fmt.Sprintf("继续接收「%s」（上次中断）", filepathBase(root)))
		}
	case "dir":
		// 子目录（含空目录）：在根目录下创建对应层级。
		s.recvMu.Lock()
		rd := s.recvDirs[f.ID]
		s.recvMu.Unlock()
		if rd == nil {
			return
		}
		rel, ok := safeRelPath(f.RelPath)
		if !ok {
			return
		}
		_ = os.MkdirAll(filepath.Join(rd.root, rel), 0o755)
	case "end":
		s.recvMu.Lock()
		rd := s.recvDirs[f.ID]
		delete(s.recvDirs, f.ID)
		s.recvMu.Unlock()
		if rd == nil {
			return
		}
		if rd.shareID != "" && rd.failed {
			// 有文件没通过验收：绝不把这次的文件夹下载当成功——不记正式
			// 消息、不置 done、保留任务，用户可稍后「继续下载」重来
			// （已验收过的文件下次会被直接复用）。
			s.hub.notify(s.fp, Msg{ID: rd.id, Dir: "in", Kind: "folder", Name: rd.name, Path: rd.root, Size: rd.total, ShareID: rd.shareID, At: time.Now().Format(time.RFC3339), Failed: true})
			s.hub.notice(fmt.Sprintf("分享「%s」里有文件未通过校验，未按成功处理；可稍后重新下载", rd.name))
			if s.hub.OnProgress != nil {
				s.hub.OnProgress(Progress{FP: s.fp, ID: rd.id, Name: rd.name, Total: rd.total, Dir: "in", Done: true})
			}
			return
		}
		s.hub.store.DropXfer(rd.id) // 整包收完：任务删除，重连时不再认领
		if rd.shareID != "" {
			s.hub.store.SetShareDone(rd.shareID, s.fp, rd.root)
		}
		m := Msg{Dir: "in", Kind: "folder", ID: f.ID, Name: rd.name, Path: rd.root, Size: rd.total, ShareID: rd.shareID, At: time.Now().Format(time.RFC3339)}
		s.hub.store.AppendMsg(s.fp, m)
		if s.hub.OnMsg != nil {
			s.hub.OnMsg(MsgEvent{FP: s.fp, Msg: m})
		}
		if s.hub.OnProgress != nil {
			s.hub.OnProgress(Progress{FP: s.fp, ID: rd.id, Name: rd.name, Sent: rd.total, Total: rd.total, Dir: "in", Done: true})
		}
	}
}

// safeRelPath 校验并规范化文件夹传输里的相对路径：拒绝 `.` / `..` /
// `..` 前缀 / 绝对路径逃逸，并逐段过 safeNameComponent（Windows 保留名、
// ADS 冒号、控制字符等）。handleFolder 的 dir 帧与 folderRecvPath 共用
// 这一个判定，两处口径不会漂移。
func safeRelPath(relPath string) (string, bool) {
	if relPath == "" {
		return "", false
	}
	rel := filepath.FromSlash(path.Clean(filepath.ToSlash(relPath)))
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	for _, comp := range strings.Split(rel, string(filepath.Separator)) {
		if !safeNameComponent(comp) {
			return "", false
		}
	}
	return rel, true
}

// safeNameComponent 校验单个路径分量名。接收方可能是 Windows，名字按最严
// 平台规矩把关：保留设备名（CON、NUL、COM1-9 等，带扩展名也算）、冒号
// （盘符与 ADS 备用数据流）、Windows 不允许的字符（<>|"?* 与控制字符）、
// 结尾的点/空格一律拒绝。点开头的隐藏名（.git、.gitignore）合法，保留。
func safeNameComponent(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, `:\/<>|"?*`) {
		return false
	}
	for _, r := range name {
		if r < 0x20 {
			return false
		}
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	base := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	switch base {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return false
	}
	return true
}

// folderRecvPath 按 RelPath 在文件夹根目录里还原层级，并校验 "../" 逃逸、
// 绝对路径、Windows 保留名与 ADS 冒号（safeRelPath，与 dir 帧同一口径）。
func folderRecvPath(rd *recvDir, relPath string) (string, bool) {
	if rd == nil {
		return "", false
	}
	rel, ok := safeRelPath(relPath)
	if !ok {
		return "", false
	}
	target := filepath.Join(rd.root, rel)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", false
	}
	return target, true
}

// probeRecvFile 返回接收侧用于与发送方比对的现有文件：分享下载先看
// <target>.part 半成品（fromPart=true，按续传口径比对前缀），没有再看最终
// 名——可能是上一轮已验收完成的文件（相同则发送方直接跳过；不同则整发
// 重下，绝不把半截续进成品）。普通传输沿用历史行为只看最终路径。
// 这是普通传输与分享下载共用的预检口径（提取共享，避免两处各写一套）。
func probeRecvFile(share bool, target string) (string, os.FileInfo, bool, bool) {
	if share {
		if st, err := os.Stat(target + partSuffix); err == nil && st.Mode().IsRegular() {
			return target + partSuffix, st, true, true
		}
	}
	if st, err := os.Stat(target); err == nil && st.Mode().IsRegular() {
		return target, st, false, true
	}
	return "", nil, false, false
}

// beginRecv 收到文件预告：先做空间预检与同名决策，再回复发送方。
// 同名策略为 probe 时不立即创建文件，等发送方比对完 hash 再决定
// 「复用 / 续传 / 从头发」。分享驱动（f.ShareID 非空）额外要求：本机确实
// 请求过这个分享——不满足整包拒绝；独立文件分享还要求传输 ID 与按本机
// 指纹派生的值一致。文件夹内文件的授权由 begin 帧校验（传输 ID=派生值）
// 与本函数里 recvDir 的分享一致性检查承担：文件夹内的文件 ID 是发送方
// 随机生成的，不可能等于派生值。数据写 <落盘路径>.part 暂存，验收
// （大小 + 最终 sha256）通过才原子改名。
func (s *session) beginRecv(f *proto.Frame) {
	if f.ID == "" || f.FileSize < 0 {
		return
	}
	share := f.ShareID != ""
	if share && (!s.shareRequested(f.ShareID) || (f.FolderID == "" && !s.expectShareXfer(f.ShareID, f.ID))) {
		// 没请求过的分享、或独立文件分享的传输 ID 与本机派生值不符：
		// 整包拒绝，绝不落盘。
		_ = s.write(&proto.Frame{Type: proto.TypeFileReply, ID: f.ID, Action: "reject", Reason: "没有这个分享的下载请求"})
		return
	}
	name := f.FileName
	if f.FolderID != "" {
		name = filepathBase(f.RelPath)
	}
	name = safeFileName(name, "未命名文件")
	if !safeNameComponent(name) {
		// 无效文件名（Windows 保留名 / ADS 冒号 / 结尾点空格等）：明确拒绝，
		// 发送方立即收手，而不是等 5 分钟应答超时。
		_ = s.write(&proto.Frame{Type: proto.TypeFileReply, ID: f.ID, Action: "reject", Reason: "无效的文件名"})
		return
	}

	dir := s.hub.store.DownloadsDir()
	var target, mode string
	probe := false
	var existingSize int64
	var existingHash string

	if f.FolderID != "" {
		s.recvMu.Lock()
		rd := s.recvDirs[f.FolderID]
		s.recvMu.Unlock()
		if rd == nil || rd.shareID != f.ShareID {
			// 没有对应的文件夹传输，或文件夹批次的分享归属与本帧不一致
			// （防止同一批次 ID 被跨分享/跨普通传输复用）。
			return
		}
		var ok bool
		target, ok = folderRecvPath(rd, f.RelPath)
		if !ok {
			return
		}
		mode = rd.mode // 文件夹级策略，不再逐文件弹窗
		if mode != "" {
			if p, st, fromPart, ok := probeRecvFile(share, target); ok {
				probe, existingSize = true, st.Size()
				existingHash = hashFile(p)
				if share && !fromPart {
					// 比对的是已验收完成的成品：相同则跳过，不同则整发。
					mode = ""
				}
			}
		}
	} else if t, ok := s.hub.store.XferByID(f.ID); ok && t.Dir == "in" && t.Kind == "file" && t.Peer == s.fp && (t.Route == RouteShare) == share {
		// 续传：这个 ID 是本机上次没收完的文件 → 认领原来那个半成品，
		// 不走同名策略（否则会另存成 a (1).txt，已收的字节白费）。
		target = t.Path
		mode = "resume"
		if p, st, fromPart, ok := probeRecvFile(share, target); ok {
			probe, existingSize = true, st.Size()
			existingHash = hashFile(p)
			if share && !fromPart {
				mode = "" // 已验收的成品：相同则跳过，不同则整发
			}
		}
	} else {
		target = filepath.Join(dir, name)
		if st, err := os.Stat(target); err == nil && st.Mode().IsRegular() {
			if s.hub.Settings().ConflictPolicy == ConflictAsk {
				d := s.hub.askConflict(ConflictRequest{Name: name, Size: f.FileSize, Path: target})
				switch d.Action {
				case "overwrite", "resume":
					mode = d.Action
					probe = true
				default:
					target = s.hub.store.UniquePath(name)
				}
			} else {
				target = s.hub.store.UniquePath(name)
			}
			if probe {
				existingSize, existingHash = st.Size(), hashFile(target)
			}
		}
		// 消息里显示实际落盘名：重名另存后（`a (1).txt`）与线上名不同，
		// 与文件夹气泡一致，避免「气泡名」与「已保存到 …」对不上。
		name = filepathBase(target)
	}

	// 空间不足：整包拒绝，不创建任何文件。续传只按缺口算（已收部分
	// 不再重复占空间），否则快收完的大文件会被误拒。
	need := f.FileSize
	if mode == "resume" {
		need = max(0, f.FileSize-existingSize)
	}
	if !spaceEnough(dir, need) {
		reason := fmt.Sprintf("磁盘空间不足：无法接收 %s（需要 %s）", name, humanSize(need))
		_ = s.write(&proto.Frame{Type: proto.TypeFileReply, ID: f.ID, Action: "reject", Reason: reason})
		s.hub.notice(reason)
		return
	}

	// 单独文件（非文件夹内）也先给一条「传输中」占位气泡（仅 UI，不落
	// 盘）：endRecv / recvSkip 的正式消息按同一 ID 原位替换。
	if f.FolderID == "" {
		// 登记任务：中断/退出后重连时靠这个 ID 认领半成品继续收。
		s.hub.store.SaveXfer(Xfer{ID: f.ID, Dir: "in", Kind: "file", Peer: s.fp, Name: name, Path: target, Size: f.FileSize,
			Route: shareRoute(f.ShareID), ShareID: f.ShareID})
		s.hub.notify(s.fp, Msg{ID: f.ID, Dir: "in", Kind: "file", Name: name, Path: target, Size: f.FileSize, ShareID: f.ShareID, At: time.Now().Format(time.RFC3339), Pending: true})
		if s.hub.OnProgress != nil {
			s.hub.OnProgress(Progress{FP: s.fp, ID: f.ID, Name: name, Sent: existingSize, Total: f.FileSize, Dir: "in"})
		}
	}

	rf := &recvFile{
		path: target, name: name, size: f.FileSize, folderID: f.FolderID, mode: mode,
		shareID: f.ShareID, nextSeq: 1,
		event: Progress{FP: s.fp, ID: f.ID, Name: name, Total: f.FileSize, Dir: "in"},
		last:  time.Now(),
	}
	s.recvMu.Lock()
	s.recvFiles[f.ID] = rf
	s.recvMu.Unlock()

	if probe {
		_ = s.write(&proto.Frame{Type: proto.TypeFileReply, ID: f.ID, Action: "probe", Mode: mode, Offset: existingSize, Hash: existingHash})
		return
	}
	file, err := os.Create(rf.writePath())
	if err != nil {
		s.recvMu.Lock()
		delete(s.recvFiles, f.ID)
		s.recvMu.Unlock()
		return
	}
	s.recvMu.Lock()
	rf.file = file
	s.recvMu.Unlock()
	_ = s.write(&proto.Frame{Type: proto.TypeFileReply, ID: f.ID, Action: "send"})
}

// recvResume 发送方确认前缀一致，从 offset 续传：打开半成品定位到断点。
// 目录里的其它文件一律不动。分享下载的半成品在 <path>.part；file-resume 后
// 发送方的分块序号从头再编号（每轮 seq 从 1 连续递增），期望值同步重置。
func (s *session) recvResume(f *proto.Frame) {
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	rf := s.recvFiles[f.ID]
	if rf == nil || f.Offset < 0 || f.Offset > rf.size {
		return
	}
	file, err := os.OpenFile(rf.writePath(), os.O_WRONLY, 0o644)
	if err != nil {
		// 打不开半成品就别接后续分块：否则 recvChunk 会新建空文件、
		// 把从 offset 开始的数据写到开头，拼出损坏的文件。
		delete(s.recvFiles, f.ID)
		return
	}
	if _, err := file.Seek(f.Offset, io.SeekStart); err != nil {
		_ = file.Close()
		delete(s.recvFiles, f.ID)
		return
	}
	rf.file = file
	rf.got = f.Offset
	if rf.shareID != "" {
		rf.nextSeq = 1
	}
	if rf.folderID != "" {
		if rd := s.recvDirs[rf.folderID]; rd != nil && !rd.taskResume {
			// 任务续传时断点前那部分已算在 base 里，不重复计入。
			rd.received += f.Offset
		}
	}
}

// recvSkip 对端已有内容完全相同的文件：保留原文件直接复用，一个字节都不写。
func (s *session) recvSkip(f *proto.Frame) {
	s.recvMu.Lock()
	rf := s.recvFiles[f.ID]
	if rf != nil {
		delete(s.recvFiles, f.ID)
		if rf.file != nil {
			_ = rf.file.Close()
			rf.file = nil
		}
		rf.got = rf.size
		if rf.folderID != "" {
			if rd := s.recvDirs[rf.folderID]; rd != nil && !rd.taskResume {
				// 复用对端已有文件：任务续传时这些字节已在 base 里。
				rd.received += rf.size
			}
		}
	}
	s.recvMu.Unlock()
	if rf == nil || rf.folderID != "" {
		return // 文件夹内的文件由 folder/end 统一记一条消息
	}
	s.hub.store.DropXfer(rf.event.ID) // 已复用对端文件：任务完成
	if rf.shareID != "" {
		// 复用的正是按分享下载验收过的成品：分享状态机同步置 done。
		s.hub.store.SetShareDone(rf.shareID, s.fp, rf.path)
	}
	m := Msg{ID: rf.event.ID, Dir: "in", Kind: "file", Name: rf.name, Path: rf.path, Size: rf.got, ShareID: rf.shareID, At: time.Now().Format(time.RFC3339)}
	s.hub.store.AppendMsg(s.fp, m)
	if s.hub.OnMsg != nil {
		s.hub.OnMsg(MsgEvent{FP: s.fp, Msg: m})
	}
	p := rf.event
	p.Sent, p.Done = rf.got, true
	if s.hub.OnProgress != nil {
		s.hub.OnProgress(p)
	}
}

// recvDirByID 取一个正在接收的文件夹记录（可能为 nil）。
func (s *session) recvDirByID(id string) *recvDir {
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	return s.recvDirs[id]
}

// failRecv 把一条接收中的占位气泡标记为失败（仅单独文件；文件夹内的
// 单个文件失败不打断整个文件夹）。
func (s *session) failRecv(rf *recvFile) {
	if rf.folderID != "" {
		return
	}
	m := Msg{ID: rf.event.ID, Dir: "in", Kind: "file", Name: rf.name, Path: rf.path, Size: rf.size, ShareID: rf.shareID, Failed: true}
	s.hub.notify(s.fp, m)
	if s.hub.OnProgress != nil {
		s.hub.OnProgress(Progress{FP: s.fp, ID: m.ID, Name: m.Name, Total: m.Size, Dir: "in", Done: true})
	}
}

// failShareRecv 分享下载的一个文件验收失败（序号错乱 / 超出声明大小等，
// recvMu 已持有时调用）：关闭并删除 .part 半成品，绝不让错位内容留在可
// 续传的位置；文件夹里的文件把整个文件夹标记为失败（folder/end 不按成功
// 处理），单独文件按失败气泡提示。
func (s *session) failShareRecv(rf *recvFile, why string) {
	delete(s.recvFiles, rf.event.ID)
	if rf.file != nil {
		_ = rf.file.Close()
		rf.file = nil
	}
	_ = os.Remove(rf.writePath())
	if rf.folderID != "" {
		if rd := s.recvDirs[rf.folderID]; rd != nil {
			rd.failed = true
		}
		return
	}
	s.hub.notify(s.fp, Msg{ID: rf.event.ID, Dir: "in", Kind: "file", Name: rf.name, Path: rf.path, Size: rf.size, ShareID: rf.shareID, Failed: true})
	if s.hub.OnProgress != nil {
		s.hub.OnProgress(Progress{FP: s.fp, ID: rf.event.ID, Name: rf.name, Total: rf.size, Dir: "in", Done: true})
	}
	s.hub.notice(fmt.Sprintf("分享文件「%s」接收失败（%s），已丢弃半成品；可重新下载", rf.name, why))
}

// recvChunk 写入一个文件分块。分享下载的分块先验证再落盘：会话信封的
// AEAD 已认证内容与来源，这里再校验序号连续（每轮从 1 递增）与声明大小，
// 验证不过按失败处理，绝不把错位数据写进暂存文件。
func (s *session) recvChunk(f *proto.Frame) {
	s.recvMu.Lock()
	rf, ok := s.recvFiles[f.ID]
	if !ok {
		s.recvMu.Unlock()
		return
	}
	if len(f.Data) > 0 {
		if rf.shareID != "" {
			if f.Seq != rf.nextSeq {
				s.failShareRecv(rf, fmt.Sprintf("分块序号错乱：期望 %d，收到 %d", rf.nextSeq, f.Seq))
				s.recvMu.Unlock()
				return
			}
			if rf.got+int64(len(f.Data)) > rf.size {
				s.failShareRecv(rf, "累计字节超出声明的文件大小")
				s.recvMu.Unlock()
				return
			}
		}
		// probe 之后发送方决定从头发：这时才创建/截断文件。
		if rf.file == nil {
			file, err := os.OpenFile(rf.writePath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				delete(s.recvFiles, f.ID)
				s.recvMu.Unlock()
				s.failRecv(rf)
				return
			}
			rf.file = file
			rf.got = 0
		}
		if _, err := rf.file.Write(f.Data); err != nil {
			_ = rf.file.Close()
			_ = os.Remove(rf.writePath())
			delete(s.recvFiles, f.ID)
			s.recvMu.Unlock()
			s.failRecv(rf)
			return
		}
		rf.got += int64(len(f.Data))
		if rf.shareID != "" {
			rf.nextSeq++
		}
		if rf.folderID != "" {
			if rd := s.recvDirs[rf.folderID]; rd != nil {
				rd.received += int64(len(f.Data))
			}
		}
	}
	// 进度按 300ms 节流；文件夹按整个文件夹共享节流（rd.last）——
	// 大量小文件时若按单文件节流，整个传输一个进度事件都发不出来。
	if rf.folderID != "" {
		if rd := s.recvDirs[rf.folderID]; rd != nil && time.Since(rd.last) > 300*time.Millisecond {
			rd.last = time.Now()
			if s.hub.OnProgress != nil {
				s.hub.OnProgress(Progress{FP: s.fp, ID: rd.id, Name: rd.name, Sent: rd.progress(), Total: rd.total, Dir: "in"})
			}
		}
	} else if time.Since(rf.last) > 300*time.Millisecond {
		rf.last = time.Now()
		rf.event.Sent = rf.got
		if s.hub.OnProgress != nil {
			s.hub.OnProgress(rf.event)
		}
	}
	s.recvMu.Unlock()
}

// endRecv 文件接收完毕：关闭文件并记入聊天记录。分享下载先验收（收满
// 声明的字节数 + 最终 sha256 与发送方在 file-end 上声明的一致），通过才
// 把 .part 原子改名为成品并置分享下载 done；任何一步不过都不记成功。
func (s *session) endRecv(f *proto.Frame) {
	s.recvMu.Lock()
	rf, ok := s.recvFiles[f.ID]
	if !ok {
		s.recvMu.Unlock()
		return
	}
	delete(s.recvFiles, f.ID)
	if rf.file != nil {
		_ = rf.file.Close()
		rf.file = nil
	}
	s.recvMu.Unlock()

	if rf.shareID != "" {
		if !s.verifyShareRecv(rf, f) {
			return
		}
		if err := os.Rename(rf.writePath(), rf.path); err != nil {
			s.hub.notify(s.fp, Msg{ID: rf.event.ID, Dir: "in", Kind: "file", Name: rf.name, Path: rf.path, Size: rf.size, ShareID: rf.shareID, Failed: true})
			s.hub.notice(fmt.Sprintf("保存分享文件「%s」失败：%v（可重新下载）", rf.name, err))
			return
		}
	}

	// 文件夹内的单个文件不单独产生聊天消息，但在文件边界无条件推进
	// 一次文件夹进度——大量小文件在 300ms 内传完时，只有靠文件边界
	// 才能看到持续进度。
	if rf.folderID != "" {
		if rd := s.recvDirByID(rf.folderID); rd != nil && s.hub.OnProgress != nil {
			s.hub.OnProgress(Progress{FP: s.fp, ID: rd.id, Name: rd.name, Sent: rd.progress(), Total: rd.total, Dir: "in"})
		}
		return
	}
	s.hub.store.DropXfer(rf.event.ID) // 单个文件收完：任务完成
	if rf.shareID != "" {
		s.hub.store.SetShareDone(rf.shareID, s.fp, rf.path)
	}
	m := Msg{ID: rf.event.ID, Dir: "in", Kind: "file", Name: rf.name, Path: rf.path, Size: rf.got, ShareID: rf.shareID, At: time.Now().Format(time.RFC3339)}
	s.hub.store.AppendMsg(s.fp, m)
	if s.hub.OnMsg != nil {
		s.hub.OnMsg(MsgEvent{FP: s.fp, Msg: m})
	}
	p := rf.event
	p.Sent = rf.got
	p.Done = true
	if s.hub.OnProgress != nil {
		s.hub.OnProgress(p)
	}
}

// verifyShareRecv 校验一个分享下载的文件：收满声明的字节数，最终 sha256
// 与发送方在 file-end 上声明的一致（校验对象是 .part 的完整内容，续传的
// 前缀也算在内）。校验失败：删除 .part、占位气泡标失败并提示用户——
// 绝不把半成品当成功；文件夹里的文件把整个文件夹标记为失败，由
// folder/end 统一不按成功处理。
func (s *session) verifyShareRecv(rf *recvFile, f *proto.Frame) bool {
	why := ""
	switch {
	case rf.got != rf.size:
		why = fmt.Sprintf("大小不符：声明 %d 字节，实收 %d", rf.size, rf.got)
	case f.Hash == "":
		why = "发送方未提供校验和"
	default:
		if got := hashFile(rf.writePath()); got != f.Hash {
			why = "内容校验和不符"
		}
	}
	if why == "" {
		return true
	}
	_ = os.Remove(rf.writePath())
	if rf.folderID != "" {
		s.recvMu.Lock()
		if rd := s.recvDirs[rf.folderID]; rd != nil {
			rd.failed = true
		}
		s.recvMu.Unlock()
		s.hub.notice(fmt.Sprintf("分享文件夹里的「%s」未通过校验（%s），已丢弃；可重新下载整个分享", rf.name, why))
		return false
	}
	s.hub.notify(s.fp, Msg{ID: rf.event.ID, Dir: "in", Kind: "file", Name: rf.name, Path: rf.path, Size: rf.size, ShareID: rf.shareID, Failed: true})
	if s.hub.OnProgress != nil {
		s.hub.OnProgress(Progress{FP: s.fp, ID: rf.event.ID, Name: rf.name, Total: rf.size, Dir: "in", Done: true})
	}
	s.hub.notice(fmt.Sprintf("分享文件「%s」未通过校验（%s），已丢弃半成品；可重新下载", rf.name, why))
	return false
}

// cleanupRecv 连接断开时只关闭句柄，**保留半成品文件**：下次传输同一文件
// 时接收方报出已有长度和 hash，发送方校验前缀后从断点续传。目录里对端
// 自己多出来的文件也一律不清理。
func (s *session) cleanupRecv() {
	s.recvMu.Lock()
	// 没走完的传输不会再来正式消息了：收集起来，解锁后标记占位气泡失败。
	var failed []Msg
	for id, rf := range s.recvFiles {
		if rf.file != nil {
			_ = rf.file.Close()
			rf.file = nil
		}
		if rf.folderID == "" {
			failed = append(failed, Msg{ID: rf.event.ID, Dir: "in", Kind: "file", Name: rf.name, Path: rf.path, Size: rf.size, ShareID: rf.shareID, Failed: true})
		}
		delete(s.recvFiles, id)
	}
	for id, rd := range s.recvDirs {
		failed = append(failed, Msg{ID: rd.id, Dir: "in", Kind: "folder", Name: rd.name, Path: rd.root, Size: rd.total, ShareID: rd.shareID, Failed: true})
		delete(s.recvDirs, id)
	}
	s.recvMu.Unlock()
	for _, m := range failed {
		s.hub.notify(s.fp, m)
		if s.hub.OnProgress != nil {
			s.hub.OnProgress(Progress{FP: s.fp, ID: m.ID, Name: m.Name, Total: m.Size, Dir: "in", Done: true})
		}
	}
}

// ---- 工具 ----

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// hashFile 计算文件完整内容的 sha256（hex）。空串表示读不出来。
func hashFile(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// hashFilePrefix 计算文件前 n 个字节的 sha256（hex），用于校验续传的半成品。
func hashFilePrefix(p string, n int64) string {
	if n <= 0 {
		return hex.EncodeToString(sha256.New().Sum(nil))
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyN(h, f, n); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// diskFree 可在测试里替换，模拟磁盘空间不足；正常运行时就是系统调用。
var diskFree = availableBytes

// spaceEnough 判断目标目录剩余空间是否够放 need 字节。预留 1 MiB 给
// 文件系统元数据，避免刚好卡在边界上写失败。取不到空间信息时放行（不误拒）。
func spaceEnough(dir string, need int64) bool {
	free := diskFree(dir)
	if free < 0 {
		return true
	}
	return free >= need+(1<<20)
}

// humanSize 给提示文案用的简短体积描述。
func humanSize(n int64) string {
	switch {
	case n < 1<<20:
		return fmt.Sprintf("%d KB", max(int64(1), n/1024))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	}
}

// safeFileName 取路径最后一段做文件名，挡住空名与 `.`/`..`（避免接收方
// 在下载目录里做出意外条目）。点开头的名字（.cargo、.git、.gitignore）
// 是合法的文件/文件夹名，原样保留——先前把它们也回退成兜底名，导致
// 隐藏文件夹传输后原名丢失。
func safeFileName(name, fallback string) string {
	name = filepath.Base(filepath.ToSlash(name))
	if name == "" || name == "." || name == ".." {
		return fallback
	}
	return name
}

func filepathBase(p string) string {
	i := strings.LastIndexAny(p, `/\`)
	if i >= 0 {
		return p[i+1:]
	}
	return p
}

// LocalIPs 返回本机在局域网中的私有 IPv4 地址。
func LocalIPs() []string {
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			// 只取私有网段（局域网）。
			if isPrivate(ip4) {
				out = append(out, ip4.String())
			}
		}
	}
	return out
}

func isPrivate(ip net.IP) bool {
	private := []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}
	for _, cidr := range private {
		_, network, _ := net.ParseCIDR(cidr)
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
