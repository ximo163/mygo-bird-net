package relay

import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"birdnet/internal/identity"
)

// Options 是中继服务的可调参数；零值字段取默认。
type Options struct {
	TTL         time.Duration // 消息保留时长（默认 7 天）
	MaxBytes    int           // 每邮箱字节配额（默认 64 MiB）
	MaxMessages int           // 每邮箱条数配额（默认 10,000）
	// 基础限流：每个远端 IP 的令牌桶（容量 Burst，每秒补 Rate 个）。
	// 覆盖注册、认证尝试与提交；<=0 取默认（30/5s）。
	Rate  int
	Burst int
}

func (o Options) withDefaults() Options {
	if o.TTL <= 0 {
		o.TTL = DefaultTTL
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	if o.MaxMessages <= 0 {
		o.MaxMessages = DefaultMaxMessages
	}
	if o.Rate <= 0 {
		o.Rate = 30
	}
	if o.Burst <= 0 {
		o.Burst = 5
	}
	return o
}

// Server 是独立密文中继：TLS 之上的 JSONL 服务，只管邮箱、能力与密文队列。
type Server struct {
	opts    Options
	id      *identity.Identity
	store   *store
	pin     string
	mu      sync.Mutex
	ln      net.Listener
	conns   map[net.Conn]struct{}
	closed  bool
	rateMu  sync.Mutex
	buckets map[string]*bucket
}

// NewServer 在 dataDir 下加载/生成中继身份（identity.json，与客户端同一套
// internal/identity）并打开密文队列（relay.db）。客户端钉扎的是身份证书
// SPKI 的 SHA-256——同一身份文件重启后 pin 不变。
func NewServer(dataDir string, opts Options) (*Server, error) {
	id, err := identity.Load(dataDir)
	if err != nil {
		return nil, fmt.Errorf("加载中继身份失败: %w", err)
	}
	pin, err := PinFromDER(id.CertificateDER())
	if err != nil {
		return nil, err
	}
	opts = opts.withDefaults()
	st, err := openStore(dataDir, opts.TTL)
	if err != nil {
		return nil, err
	}
	return &Server{
		opts: opts, id: id, store: st, pin: pin,
		conns: map[net.Conn]struct{}{}, buckets: map[string]*bucket{},
	}, nil
}

// Pin 返回本中继的 SPKI SHA-256 pin（hex），运营商把它分发给用户（粘贴/扫码）。
func (s *Server) Pin() string { return s.pin }

// Addr 返回当前监听地址，未监听时为空。
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// Listen 开始在 addr（host:port）上服务。
func (s *Server) Listen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("中继监听失败: %w", err)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = ln.Close()
		return errors.New("中继已关闭")
	}
	s.ln = ln
	s.mu.Unlock()
	go s.acceptLoop(ln)
	return nil
}

// Close 停监听、断全部连接并关闭数据库。可重复调用。
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	ln := s.ln
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	_ = s.store.Close()
}

func (s *Server) acceptLoop(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return // 监听关闭即退出
		}
		go s.serveConn(conn)
	}
}

// bucket 是单 IP 的简单令牌桶。
type bucket struct {
	tokens float64
	last   time.Time
}

// allow 做基础限流：每个 IP 每秒补 Rate 个令牌、容量 Burst，注册/认证/提交/撤回各耗一个。
func (s *Server) allow(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	b := s.buckets[host]
	if b == nil {
		b = &bucket{tokens: float64(s.opts.Burst), last: nowFunc()}
		s.buckets[host] = b
	}
	now := nowFunc()
	b.tokens += now.Sub(b.last).Seconds() * float64(s.opts.Rate)
	if b.tokens > float64(s.opts.Burst) {
		b.tokens = float64(s.opts.Burst)
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// serveConn 处理一条客户端连接：TLS 握手（中继不要求客户端证书——客户端是
// 匿名的，认证在应用层用邮箱/能力做）→ 下发 auth-challenge → 循环读帧分发。
func (s *Server) serveConn(raw net.Conn) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = raw.Close()
		return
	}
	s.conns[raw] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, raw)
		s.mu.Unlock()
		_ = raw.Close()
	}()

	// 客户端不提供证书：isServer=false 即 ClientAuth=NoClientCert，
	// 证书校验与 pin 在客户端一侧做。
	cfg := s.id.TLSConfig("", false)
	conn := tls.Server(raw, cfg)
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := conn.Handshake(); err != nil {
		return
	}
	r := bufio.NewReaderSize(conn, 1<<16)
	w := &lockedWriter{w: conn}

	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return
	}
	challengeID := newMsgID()
	if err := writeFrame(w, &Frame{Type: TypeAuthChallenge, ID: challengeID, Nonce: nonce}); err != nil {
		return
	}
	var authedHandle string // 本连接已认证的邮箱（owner），空 = 未认证

	for {
		// 滑动读超时：沉默 2 分钟的连接清掉（轮询连接本来就该持续有流量），
		// 避免半死连接占着 goroutine。
		_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
		f, err := readFrame(r)
		if err != nil {
			return
		}
		reply := s.dispatch(f, nonce, &authedHandle, raw.RemoteAddr().String())
		if reply != nil {
			if err := writeFrame(w, reply); err != nil {
				return
			}
		}
	}
}

// dispatch 处理一帧并生成应答。需要认证的帧校验 authedHandle；submit/cancel
// 走 capability（投递者不是邮箱主人，不认证邮箱）。
func (s *Server) dispatch(f *Frame, nonce []byte, authed *string, remote string) *Frame {
	result := func(ok bool, errMsg, hint string) *Frame {
		return &Frame{Type: TypeResult, ID: f.ID, OK: ok, Err: errMsg, Hint: hint, Handle: *authed}
	}
	switch f.Type {
	case TypePing:
		return result(true, "", "")
	case TypeRegisterInbox:
		if !s.allow(remote) {
			return result(false, "请求过于频繁，稍后再试", "")
		}
		if err := s.store.registerInbox(f.Handle, f.SecretHash, f.CapHash); err != nil {
			return result(false, err.Error(), "")
		}
		return result(true, "", "")
	case TypeAuthResponse:
		if !s.allow(remote) {
			return result(false, "请求过于频繁，稍后再试", "")
		}
		if f.Handle == "" || f.HMAC == "" {
			return result(false, "认证字段不完整", "")
		}
		if err := s.store.verifyAuth(f.Handle, nonce, f.HMAC); err != nil {
			return result(false, err.Error(), "")
		}
		*authed = f.Handle
		return result(true, "", "")
	case TypeSubmit:
		if !s.allow(remote) {
			return result(false, "请求过于频繁，稍后再试", "")
		}
		if len(f.Envelope) == 0 {
			return result(false, "submit 缺少信封", "")
		}
		// 中继只接受已密封的应用层信封：字段白名单之外（明文业务帧的
		// type/text/fileName/relPath 等）一律拒绝，不做明文搬运工。
		if err := ValidateEnvelope(f.Envelope); err != nil {
			return result(false, "拒绝非密文内容："+err.Error(), "")
		}
		if !s.store.capValid(f.Handle, f.Capability) {
			return result(false, ErrCapability.Error(), "")
		}
		digest := f.Digest
		if digest == "" {
			digest = DigestOf(f.Envelope)
		}
		err := s.store.submit(f.Handle, f.MsgID, f.Envelope, digest, s.opts.MaxBytes, s.opts.MaxMessages)
		if err != nil {
			if errors.Is(err, ErrDuplicateMsg) {
				// 幂等投递：重复提交不产生第二条，按成功应答。
				return result(true, "", "")
			}
			return result(false, err.Error(), "")
		}
		return result(true, "", "")
	case TypePoll:
		if *authed == "" || f.Handle != *authed {
			return result(false, "poll 需要先完成邮箱认证", "")
		}
		msgs, err := s.store.poll(f.Handle, f.Limit)
		if err != nil {
			return result(false, err.Error(), "")
		}
		return &Frame{Type: TypeMessages, ID: f.ID, Messages: msgs}
	case TypeAck:
		if *authed == "" || f.Handle != *authed {
			return result(false, "ack 需要先完成邮箱认证", "")
		}
		if err := s.store.ack(f.Handle, f.MsgIDs); err != nil {
			return result(false, err.Error(), "")
		}
		return result(true, "", "")
	case TypeCancel:
		if !s.allow(remote) {
			return result(false, "请求过于频繁，稍后再试", "")
		}
		if !s.store.capValid(f.Handle, f.Capability) {
			return result(false, ErrCapability.Error(), "")
		}
		if err := s.store.cancel(f.Handle, f.MsgID); err != nil {
			return result(false, err.Error(), "")
		}
		return result(true, "", "")
	case TypeRevoke:
		if *authed == "" || f.Handle != *authed {
			return result(false, "revoke 需要先完成邮箱认证", "")
		}
		switch f.Action {
		case "rotate-capability":
			if err := s.store.rotateCapability(f.Handle, f.CapHash); err != nil {
				return result(false, err.Error(), "")
			}
			return result(true, "", "")
		case "delete-inbox":
			if err := s.store.deleteInbox(f.Handle); err != nil {
				return result(false, err.Error(), "")
			}
			*authed = ""
			return result(true, "", "")
		default:
			return result(false, "未知的 revoke 动作", "支持 rotate-capability / delete-inbox")
		}
	case TypeGroupAdmin:
		// 群聊阶段（阶段 4）启用；显式返回未实现而不是静默成功。
		return result(false, "group-admin 尚未启用", "群管理中继在群聊阶段实现")
	default:
		return result(false, "未知帧类型", "")
	}
}

// lockedWriter 串行化写端（应答只从分发循环写，但保留与客户端一致的习惯）。
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// writeFrame 写一行 JSONL 帧。
func writeFrame(w io.Writer, f *Frame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

// readFrame 读一行 JSONL 帧，超 MaxFrameBytes 拒绝。
func readFrame(r *bufio.Reader) (*Frame, error) {
	var out []byte
	for {
		chunk, err := r.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > MaxFrameBytes {
			return nil, errors.New("帧过大")
		}
		if err == nil {
			break
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF && len(out) > 0 {
			break
		}
		return nil, err
	}
	var f Frame
	if err := json.Unmarshal(out, &f); err != nil {
		return nil, fmt.Errorf("帧解析失败: %w", err)
	}
	return &f, nil
}

// newMsgID 生成随机消息 ID（服务端内部使用；投递的消息 ID 由投递者给定）。
func newMsgID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
