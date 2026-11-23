package chat

import (
	"archive/zip"
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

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
	reconnectStop chan struct{}   // 非 nil 表示重连循环在运行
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

// NewHub 创建枢纽。dataDir 是数据目录；设备名来自身份文件
// （首次运行随机生成，之后可在设置里修改）。
func NewHub(dataDir string) (*Hub, error) {
	id, err := identity.Load(dataDir)
	if err != nil {
		return nil, fmt.Errorf("加载身份失败: %w", err)
	}
	store, err := NewStore(dataDir)
	if err != nil {
		return nil, err
	}
	h := &Hub{
		id:         id,
		store:      store,
		name:       id.DeviceName,
		platform:   runtime.GOOS,
		sessions:    map[string]*session{},
		pending:     map[string]*inbound{},
		reconnecting: map[string]bool{},
		acceptDone:  make(chan struct{}),
	}
	// 清理历史上自连产生的「自己」联系人（指纹等于本机）。
	for _, c := range store.ListContacts() {
		if c.FP == id.Fingerprint {
			_ = store.RemoveContact(c.FP)
		}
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

// inbound 是等待用户同意的来路连接。
type inbound struct {
	id    string
	tls   *tls.Conn
	hello *proto.Frame
}

// acceptInbound 完成 TLS 握手并读取对方 hello，然后等待用户同意。
func (h *Hub) acceptInbound(raw net.Conn) {
	tlsConn := tls.Server(raw, h.id.TLSConfig("", true))
	if err := tlsConn.Handshake(); err != nil {
		_ = raw.Close()
		return
	}
	_ = tlsConn.SetDeadline(time.Now().Add(60 * time.Second))
	r := bufio.NewReaderSize(tlsConn, 1<<16)
	hello, err := proto.Read(r)
	if err != nil || hello.Type != proto.TypeHello || hello.FP == "" {
		_ = tlsConn.Close()
		return
	}
	// 对方是本机自己（扫了自己的二维码等）：回发 bye 明确告知，不弹请求
	// 也不建联系人。
	if hello.FP == h.id.Fingerprint {
		_ = proto.Write(tlsConn, &proto.Frame{Type: proto.TypeBye})
		_ = tlsConn.Close()
		return
	}
	req := &inbound{id: newID(), tls: tlsConn, hello: hello}
	h.pendMu.Lock()
	h.pending[req.id] = req
	h.pendMu.Unlock()

	// 自动同意钩子：测试或自动化场景使用；nil 时走界面同意流程。
	if hook := h.ConsentHook; hook != nil {
		allow := hook(PairRequest{ID: req.id, Name: hello.Name, FP: hello.FP, Addr: tlsConn.RemoteAddr().String()})
		_ = h.Respond(req.id, allow)
		return
	}

	// 已是好友：直接同意，不再重复询问（对方重连时状态也会即时更新）。
	for _, ct := range h.store.ListContacts() {
		if ct.FP == hello.FP {
			go h.Respond(req.id, true)
			return
		}
	}

	// 5 分钟内没有答复就关闭（给用户足够时间注意弹窗）。
	timer := time.AfterFunc(300*time.Second, func() { h.Respond(req.id, false) })
	_ = timer

	if h.OnPairRequest != nil {
		h.OnPairRequest(PairRequest{ID: req.id, Name: hello.Name, FP: hello.FP, Addr: tlsConn.RemoteAddr().String()})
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
	if !allow {
		_ = req.tls.Close()
		return nil
	}
	_ = req.tls.SetDeadline(time.Time{})
	s := newSession(h, req.tls, req.hello.FP, req.hello.Name)
	s.r = bufio.NewReaderSize(req.tls, 1<<16)
	// 回发自己的 hello，完成双向握手（带上监听端口，方便对方日后重连）。
	me := &proto.Frame{Type: proto.TypeHello, Name: h.Name(), FP: h.id.Fingerprint, Platform: h.platform, Port: h.Listening()}
	if err := s.write(me); err != nil {
		_ = req.tls.Close()
		return err
	}
	if !h.registerSession(s) {
		return errors.New("无法注册会话")
	}
	s.start()
	// 同意方也保存联系人，否则对方不会出现在自己的好友列表里。
	// 远端的拨号端口是临时的，但对方在 hello 里报了真正的监听端口，
	// 用它拼出可重连的 ip:port；老版本对端没报端口时退回只留 IP。
	c := Contact{FP: req.hello.FP, Name: req.hello.Name}
	if host, _, err := net.SplitHostPort(req.tls.RemoteAddr().String()); err == nil {
		c.Addr = peerAddr(host, req.hello.Port)
	}
	for _, old := range h.store.ListContacts() {
		if old.FP == c.FP {
			c.Name = old.Name
			c.Alias = old.Alias
			break
		}
	}
	_ = h.store.SaveContact(c)
	return nil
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
	me := &proto.Frame{Type: proto.TypeHello, Name: h.Name(), FP: h.id.Fingerprint, Platform: h.platform, Port: h.Listening()}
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
	if hello.Type == proto.TypeBye || hello.FP == h.id.Fingerprint {
		_ = tlsConn.Close()
		return Contact{}, errors.New("不能添加自己")
	}
	if hello.Type != proto.TypeHello || hello.FP == "" {
		_ = tlsConn.Close()
		return Contact{}, errors.New("对方不是 BirdNet 或版本过旧")
	}

	s := newSession(h, tlsConn, hello.FP, hello.Name)
	s.r = r
	h.registerSession(s)
	s.start()

	c := Contact{FP: hello.FP, Name: hello.Name, Addr: addr}
	// 拨号地址就是对方的监听地址（来自二维码），已是完整 ip:port；
	// 若对方报了监听端口则以「实际连上的 IP + 该端口」为准，更可靠。
	if host, _, err := net.SplitHostPort(tlsConn.RemoteAddr().String()); err == nil {
		c.Addr = peerAddr(host, hello.Port)
		if hello.Port <= 0 {
			c.Addr = addr // 老版本对端没报端口，保留拨号时的完整地址
		}
	}
	// 已有联系人则只更新地址。
	found := false
	for _, old := range h.store.ListContacts() {
		if old.FP == hello.FP {
			c.Name = old.Name
			c.Alias = old.Alias
			found = true
		}
	}
	if !found && hello.Name != "" {
		c.Name = hello.Name
	}
	_ = h.store.SaveContact(c)
	return c, nil
}

// registerSession 登记（并替换同指纹的旧会话）。
func (h *Hub) registerSession(s *session) bool {
	h.mu.Lock()
	old := h.sessions[s.fp]
	h.sessions[s.fp] = s
	h.mu.Unlock()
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

// tryReconnect 对所有离线联系人各发起一次重连尝试，同一指纹同时只跑一个。
func (h *Hub) tryReconnect() {
	for _, ct := range h.store.ListContacts() {
		if ct.Addr == "" || h.IsOnline(ct.FP) {
			continue
		}
		h.reconnectMu.Lock()
		if h.reconnecting[ct.FP] {
			h.reconnectMu.Unlock()
			continue
		}
		h.reconnecting[ct.FP] = true
		h.reconnectMu.Unlock()

		go func(fp, addr string) {
			defer func() {
				h.reconnectMu.Lock()
				delete(h.reconnecting, fp)
				h.reconnectMu.Unlock()
			}()
			_, _ = h.connect(addr, fp, reconnectConsentTimeout)
		}(ct.FP, ct.Addr)
	}
}

// ---- 发送 ----

// SendText 发送文本消息并记录。
func (h *Hub) SendText(fp, text string) (Msg, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Msg{}, errors.New("消息不能为空")
	}
	s := h.sessionOf(fp)
	if s == nil {
		return Msg{}, errors.New("对方不在线，请先连接")
	}
	if err := s.write(&proto.Frame{Type: proto.TypeText, Text: text}); err != nil {
		return Msg{}, err
	}
	m := Msg{Dir: "out", Kind: "text", Text: text, At: time.Now().Format(time.RFC3339)}
	h.store.AppendMsg(fp, m)
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: fp, Msg: m})
	}
	return m, nil
}

// SendFile 发送本地文件 path 给 fp。path 是文件夹时改为打包后发送。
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

// SendFolder 把整个文件夹打包成一个 zip（保留内部目录结构）后发送。
// 接收方收到的就是一个普通的 zip 文件。
func (h *Hub) SendFolder(fp, dir string) error {
	s := h.sessionOf(fp)
	if s == nil {
		return errors.New("对方不在线，请先连接")
	}
	tmp, err := os.CreateTemp("", "birdnet-*.zip")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := zipDir(dir, tmp); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("打包文件夹失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("打包文件夹失败: %w", err)
	}
	st, err := os.Stat(tmpName)
	if err != nil {
		return err
	}
	return h.sendPath(fp, tmpName, filepathBase(strings.TrimRight(dir, `/\`))+".zip", st)
}

// zipDir 把 dir 递归打包进 zip 写出流。只打包普通文件与目录，
// 符号链接等特殊条目跳过，避免把系统里别处的内容卷进来。
func zipDir(dir string, out *os.File) error {
	root := filepathBase(strings.TrimRight(dir, `/\`))
	if root == "" || root == "." || root == ".." {
		root = "folder"
	}
	w := zip.NewWriter(out)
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
		name := root + "/" + filepath.ToSlash(rel)
		if d.IsDir() {
			_, err = w.Create(name + "/")
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		zf, err := w.Create(name)
		if err != nil {
			return err
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		_, err = io.Copy(zf, src)
		_ = src.Close()
		return err
	})
	if err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

// sendPath 实际发送一个本地文件给 fp（SendFile/SendFolder 的公共实现）。
func (h *Hub) sendPath(fp, path, name string, st os.FileInfo) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := h.sessionOf(fp)
	if s == nil {
		return errors.New("对方不在线，请先连接")
	}
	id := newID()
	if err := s.write(&proto.Frame{Type: proto.TypeFileOffer, ID: id, FileName: name, FileSize: st.Size()}); err != nil {
		return err
	}
	buf := make([]byte, proto.ChunkSize)
	var sent int64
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
	if err := s.write(&proto.Frame{Type: proto.TypeFileEnd, ID: id, FileName: name}); err != nil {
		return err
	}
	m := Msg{Dir: "out", Kind: "file", Name: name, Path: path, Size: st.Size(), At: time.Now().Format(time.RFC3339)}
	h.store.AppendMsg(fp, m)
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: fp, Msg: m})
	}
	if h.OnProgress != nil {
		h.OnProgress(Progress{FP: fp, ID: id, Name: name, Sent: st.Size(), Total: st.Size(), Dir: "out", Done: true})
	}
	return nil
}

func (h *Hub) sessionOf(fp string) *session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[fp]
}

// ---- 会话 ----

type session struct {
	hub  *Hub
	fp   string
	name string
	tls  *tls.Conn
	r    *bufio.Reader
	wmu  sync.Mutex

	closed    bool
	recvMu    sync.Mutex
	recvFiles map[string]*recvFile
}

// recvFile 记录一个正在接收的文件。
type recvFile struct {
	file  *os.File
	path  string
	name  string
	size  int64
	got   int64
	last  time.Time
	event Progress
}

func newSession(h *Hub, conn *tls.Conn, fp, name string) *session {
	return &session{hub: h, tls: conn, fp: fp, name: name, recvFiles: map[string]*recvFile{}}
}

func (s *session) start() {
	go s.readLoop()
	go s.pingLoop()
	if s.hub.OnConnState != nil {
		s.hub.OnConnState(ConnState{FP: s.fp, Name: s.name, Online: true})
	}
}

func (s *session) write(f *proto.Frame) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return proto.Write(s.tls, f)
}

func (s *session) closeConn() {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	_ = s.tls.Close()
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
		case proto.TypeText:
			m := Msg{Dir: "in", Kind: "text", Text: frame.Text, At: time.Now().Format(time.RFC3339)}
			s.hub.store.AppendMsg(s.fp, m)
			if s.hub.OnMsg != nil {
				s.hub.OnMsg(MsgEvent{FP: s.fp, Msg: m})
			}
		case proto.TypeFileOffer:
			s.beginRecv(frame)
		case proto.TypeFileChunk:
			s.recvChunk(frame)
		case proto.TypeFileEnd:
			s.endRecv(frame)
		case proto.TypeRename:
			// 对端改了设备名：更新本机记录（保留备注），刷新界面。
			if frame.Name != "" && frame.Name != s.name {
				s.name = frame.Name
				c := Contact{FP: s.fp, Name: frame.Name}
				for _, old := range s.hub.store.ListContacts() {
					if old.FP == s.fp {
						c.Alias = old.Alias
						break
					}
				}
				_ = s.hub.store.SaveContact(c)
				if s.hub.OnConnState != nil {
					s.hub.OnConnState(ConnState{FP: s.fp, Name: frame.Name, Online: true})
				}
			}
		case proto.TypePing, proto.TypeHello:
			// 忽略
		case proto.TypeBye:
			return
		}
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

// beginRecv 收到文件预告：创建下载文件。
func (s *session) beginRecv(f *proto.Frame) {
	if f.ID == "" || f.FileName == "" {
		return
	}
	path := s.hub.store.UniquePath(f.FileName)
	file, err := os.Create(path)
	if err != nil {
		return
	}
	s.recvMu.Lock()
	s.recvFiles[f.ID] = &recvFile{
		file: file, path: path, name: f.FileName, size: f.FileSize,
		event: Progress{FP: s.fp, ID: f.ID, Name: f.FileName, Total: f.FileSize, Dir: "in"},
		last:  time.Now(),
	}
	s.recvMu.Unlock()
}

// recvChunk 写入一个文件分块。
func (s *session) recvChunk(f *proto.Frame) {
	s.recvMu.Lock()
	rf, ok := s.recvFiles[f.ID]
	if !ok {
		s.recvMu.Unlock()
		return
	}
	if len(f.Data) > 0 {
		if _, err := rf.file.Write(f.Data); err != nil {
			_ = rf.file.Close()
			_ = os.Remove(rf.path)
			delete(s.recvFiles, f.ID)
			s.recvMu.Unlock()
			return
		}
		rf.got += int64(len(f.Data))
	}
	if time.Since(rf.last) > 300*time.Millisecond {
		rf.last = time.Now()
		rf.event.Sent = rf.got
		if s.hub.OnProgress != nil {
			s.hub.OnProgress(rf.event)
		}
	}
	s.recvMu.Unlock()
}

// endRecv 文件接收完毕：关闭文件并记入聊天记录。
func (s *session) endRecv(f *proto.Frame) {
	s.recvMu.Lock()
	rf, ok := s.recvFiles[f.ID]
	if !ok {
		s.recvMu.Unlock()
		return
	}
	delete(s.recvFiles, f.ID)
	_ = rf.file.Close()
	s.recvMu.Unlock()

	m := Msg{Dir: "in", Kind: "file", Name: rf.name, Path: rf.path, Size: rf.got, At: time.Now().Format(time.RFC3339)}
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

func (s *session) cleanupRecv() {
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	for id, rf := range s.recvFiles {
		_ = rf.file.Close()
		_ = os.Remove(rf.path)
		delete(s.recvFiles, id)
	}
}

// ---- 工具 ----

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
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
