// Package relayclient 是中继服务的客户端：固定 SPKI SHA-256 pin 的 TLS 连接、
// 邮箱注册/认证、密文提交/轮询/ACK 与断线退避。
//
// pin 纪律（计划硬要求）：首次配置必须由用户粘贴/扫码 URL+pin 并确认，
// 禁止静默 TOFU——构造 Client 时 pin 为必填，没有「第一次连上什么就信什么」
// 的路径；地址可变（重配 URL 时用户重新确认），pin 不可静默变化。
package relayclient

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"birdnet/internal/relay"
)

// Credentials 是一只邮箱的全部凭证。secret 与 capability 只存客户端本地——
// 中继只存它们的哈希；handle 是路由句柄（随机的，不含身份含义）。
type Credentials struct {
	Handle     string `json:"handle"`
	Secret     string `json:"secret"`
	Capability string `json:"capability"`
}

// GenerateCredentials 生成一组新邮箱凭证（随机句柄 + 随机 secret + 随机 capability）。
func GenerateCredentials() (Credentials, error) {
	rnd := func(n int) (string, error) {
		b := make([]byte, n)
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		return hex.EncodeToString(b), nil
	}
	handle, err := rnd(16)
	if err != nil {
		return Credentials{}, err
	}
	secret, err := rnd(32)
	if err != nil {
		return Credentials{}, err
	}
	cap, err := rnd(32)
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{Handle: handle, Secret: secret, Capability: cap}, nil
}

// ParseURL 解析 bnrelay://host:port/<pin64hex>。pin 必须存在——没有 pin 的 URL
// 等于要求静默信任第一次连上的服务，这是被明确禁止的。
func ParseURL(raw string) (addr, pin string, err error) {
	u := strings.TrimSpace(raw)
	u = strings.TrimPrefix(u, "bnrelay://")
	u = strings.Trim(u, "/")
	i := strings.LastIndex(u, "/")
	if i <= 0 || i == len(u)-1 {
		return "", "", errors.New("中继地址格式应为 bnrelay://主机:端口/<pin>（64 位十六进制）")
	}
	addr, pin = u[:i], strings.ToLower(u[i+1:])
	if !strings.Contains(addr, ":") {
		return "", "", errors.New("中继地址缺少端口")
	}
	if len(pin) != 64 {
		return "", "", errors.New("pin 必须是 64 位十六进制（SPKI 的 SHA-256）")
	}
	if _, err := hex.DecodeString(pin); err != nil {
		return "", "", errors.New("pin 不是合法十六进制")
	}
	return addr, pin, nil
}

// FormatURL 把地址与 pin 拼成可分发的 bnrelay:// URL。
func FormatURL(addr, pin string) string {
	return "bnrelay://" + strings.TrimSuffix(addr, "/") + "/" + strings.ToLower(pin)
}

// ErrPinMismatch 是中继证书 SPKI pin 与配置不符的哨兵错误：服务器换了身份
// （或遭遇中间人）——绝不静默信任新 pin，必须用户重新确认配置。
var ErrPinMismatch = errors.New("中继证书 pin 不匹配")

// Client 是一个中继（地址 + 固定 pin）的客户端。零依赖外部状态。
// 不同连接的方法可并发，同一条 Conn 的方法不可并发（请求-应答串行对账）。
type Client struct {
	addr string
	pin  string
}

// New 构造客户端。pin 为空或非法直接报错——不存在无 pin 的连接路径。
func New(addr, pin string) (*Client, error) {
	pin = strings.ToLower(strings.TrimSpace(pin))
	if len(pin) != 64 {
		return nil, errors.New("中继 pin 必须是 64 位十六进制，禁止无 pin 连接")
	}
	if _, err := hex.DecodeString(pin); err != nil {
		return nil, errors.New("中继 pin 不是合法十六进制")
	}
	if !strings.Contains(addr, ":") {
		return nil, errors.New("中继地址格式应为 主机:端口")
	}
	return &Client{addr: addr, pin: pin}, nil
}

// Addr 返回中继地址。
func (c *Client) Addr() string { return c.addr }

// tlsConfig 构造钉死 SPKI pin 的 TLS 配置：跳过系统 CA，只看叶子证书的
// SubjectPublicKeyInfo 哈希；证书有效期仍然校验。
func (c *Client) tlsConfig() *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // 由 pin 校验代替系统 CA
		MinVersion:         tls.VersionTLS12,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("中继没有提供证书")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return fmt.Errorf("中继证书解析失败: %w", err)
			}
			now := time.Now()
			if now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
				return errors.New("中继证书不在有效期内")
			}
			sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
			if hex.EncodeToString(sum[:]) != c.pin {
				return ErrPinMismatch
			}
			return nil
		},
	}
}

// conn 是一条已认证的连接（或仅提交用的未认证连接）。
type conn struct {
	c   net.Conn
	r   *bufio.Reader
	wmu sync.Mutex
	seq int
}

// dial 建立 TLS 连接并完成 pin 校验，读取服务端下发的 auth-challenge。
func (c *Client) dial(timeout time.Duration) (*conn, []byte, error) {
	raw, err := net.DialTimeout("tcp", c.addr, timeout)
	if err != nil {
		return nil, nil, err
	}
	tlsConn := tls.Client(raw, c.tlsConfig())
	_ = tlsConn.SetDeadline(time.Now().Add(timeout))
	if err := tlsConn.Handshake(); err != nil {
		_ = raw.Close()
		return nil, nil, err
	}
	cc := &conn{c: tlsConn, r: bufio.NewReaderSize(tlsConn, 1<<16)}
	f, err := c.readFrame(cc)
	if err != nil {
		_ = tlsConn.Close()
		return nil, nil, fmt.Errorf("读取认证挑战失败: %w", err)
	}
	if f.Type != relay.TypeAuthChallenge || len(f.Nonce) == 0 {
		_ = tlsConn.Close()
		return nil, nil, errors.New("中继未下发认证挑战")
	}
	return cc, f.Nonce, nil
}

func (c *Client) writeFrame(cc *conn, f *relay.Frame) error {
	cc.wmu.Lock()
	defer cc.wmu.Unlock()
	return writeFrame(cc.c, f)
}

func (c *Client) readFrame(cc *conn) (*relay.Frame, error) {
	return readFrame(cc.r)
}

// roundTrip 在一条连接上写请求、读应答（请求 ID 对账）。中继对每帧都有应答
// （poll 应答为 messages 帧），错序的应答视为连接损坏。
// 单次往返限 30 秒：连接假死（对端无 RST 地消失）时轮询不能永久挂住。
func (c *Client) roundTrip(cc *conn, f *relay.Frame) (*relay.Frame, error) {
	cc.seq++
	f.ID = fmt.Sprintf("c%d", cc.seq)
	_ = cc.c.SetDeadline(time.Now().Add(30 * time.Second))
	if err := c.writeFrame(cc, f); err != nil {
		return nil, err
	}
	resp, err := c.readFrame(cc)
	if err != nil {
		return nil, err
	}
	if resp.ID != f.ID {
		return nil, errors.New("中继应答错序")
	}
	if resp.Type == relay.TypeResult && !resp.OK {
		return resp, errors.New(resp.Err)
	}
	return resp, nil
}

// Register 注册邮箱（幂等：同 handle 且凭证一致时重试不报错）。注册不需要
// 事先认证——register-inbox 本身就是创建邮箱的动作。
func (c *Client) Register(creds Credentials, timeout time.Duration) error {
	cc, _, err := c.dial(timeout)
	if err != nil {
		return err
	}
	defer cc.c.Close()
	_, err = c.roundTrip(cc, &relay.Frame{
		Type:       relay.TypeRegisterInbox,
		Handle:     creds.Handle,
		SecretHash: relay.HashToken(creds.Secret),
		CapHash:    relay.HashToken(creds.Capability),
	})
	return err
}

// Connect 建立一条完成邮箱认证的连接（供轮询/ack/revoke 使用）。
// secret 本身不上线：应答用 HMAC(key=SHA256(secret), nonce)。
func (c *Client) Connect(creds Credentials, timeout time.Duration) (*Conn, error) {
	cc, nonce, err := c.dial(timeout)
	if err != nil {
		return nil, err
	}
	secretHash := relay.HashToken(creds.Secret)
	_, err = c.roundTrip(cc, &relay.Frame{
		Type:   relay.TypeAuthResponse,
		Handle: creds.Handle,
		HMAC:   relay.AuthResponse(secretHash, creds.Handle, nonce),
	})
	if err != nil {
		_ = cc.c.Close()
		return nil, err
	}
	// 认证完成：清除建连时限，长连接交给轮询循环使用。
	_ = cc.c.SetDeadline(time.Time{})
	return &Conn{client: c, cc: cc, handle: creds.Handle}, nil
}

// Conn 是一条已认证的长连接。
type Conn struct {
	client *Client
	cc     *conn
	handle string
}

// Close 关闭连接。
func (cn *Conn) Close() { _ = cn.cc.c.Close() }

// Poll 拉取最多 limit 条排队消息（不确认——处理后需显式 Ack）。
func (cn *Conn) Poll(limit int) ([]relay.Message, error) {
	resp, err := cn.client.roundTrip(cn.cc, &relay.Frame{Type: relay.TypePoll, Handle: cn.handle, Limit: limit})
	if err != nil {
		return nil, err
	}
	if resp.Type != relay.TypeMessages {
		return nil, errors.New("poll 应答类型错误")
	}
	return resp.Messages, nil
}

// Ack 确认已处理的消息 ID（幂等：重复 ack、ack 不存在的 ID 都无效果）。
func (cn *Conn) Ack(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := cn.client.roundTrip(cn.cc, &relay.Frame{Type: relay.TypeAck, Handle: cn.handle, MsgIDs: ids})
	return err
}

// RotateCapability 轮换投递能力令牌（旧令牌立即失效）。
func (cn *Conn) RotateCapability(newCapability string) error {
	_, err := cn.client.roundTrip(cn.cc, &relay.Frame{
		Type: relay.TypeRevoke, Handle: cn.handle, Action: "rotate-capability", CapHash: relay.HashToken(newCapability),
	})
	return err
}

// DeleteInbox 删除邮箱与全部排队消息（不可恢复）。
func (cn *Conn) DeleteInbox() error {
	_, err := cn.client.roundTrip(cn.cc, &relay.Frame{Type: relay.TypeRevoke, Handle: cn.handle, Action: "delete-inbox"})
	return err
}

// Submit 投递一只已密封的信封。投递者凭 capability，不需要邮箱认证——
// 每次提交独立建连（离线投递是例外路径，不值得为它维护连接池）。
// 重复提交同一 msgID 幂等：中继返回成功，队列里仍只有一条。
func (c *Client) Submit(handle, capability, msgID string, envelope []byte, timeout time.Duration) error {
	cc, _, err := c.dial(timeout)
	if err != nil {
		return err
	}
	defer cc.c.Close()
	_, err = c.roundTrip(cc, &relay.Frame{
		Type: relay.TypeSubmit, Handle: handle, Capability: capability, MsgID: msgID, Envelope: envelope,
	})
	return err
}

// Cancel 撤回一条还没投递过的消息（已投递或不存在会报错）。
func (c *Client) Cancel(handle, capability, msgID string, timeout time.Duration) error {
	cc, _, err := c.dial(timeout)
	if err != nil {
		return err
	}
	defer cc.c.Close()
	_, err = c.roundTrip(cc, &relay.Frame{
		Type: relay.TypeCancel, Handle: handle, Capability: capability, MsgID: msgID,
	})
	return err
}

// Ping 检查中继连通与 pin（不改任何状态）。
func (c *Client) Ping(timeout time.Duration) error {
	cc, _, err := c.dial(timeout)
	if err != nil {
		return err
	}
	defer cc.c.Close()
	_, err = c.roundTrip(cc, &relay.Frame{Type: relay.TypePing})
	return err
}

// Backoff 是断线重试的指数退避：从 min 起步翻倍到 max，成功时 Reset。
type Backoff struct {
	min, max time.Duration
	cur      time.Duration
}

// NewBackoff 构造退避器。
func NewBackoff(min, max time.Duration) *Backoff {
	return &Backoff{min: min, max: max, cur: min}
}

// Next 返回本次应等待的时长并推进退避。
func (b *Backoff) Next() time.Duration {
	d := b.cur
	b.cur *= 2
	if b.cur > b.max {
		b.cur = b.max
	}
	return d
}

// Reset 在成功后把退避归零。
func (b *Backoff) Reset() { b.cur = b.min }

// writeFrame / readFrame 是 relay 包未导出帧 IO 的客户端侧副本
// （协议共享定义在 internal/relay，行格式就是 JSONL）。
func writeFrame(w io.Writer, f *relay.Frame) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

func readFrame(r *bufio.Reader) (*relay.Frame, error) {
	var out []byte
	for {
		chunk, err := r.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > relay.MaxFrameBytes {
			return nil, errors.New("帧过大")
		}
		if err == nil {
			break
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return nil, err
	}
	var f relay.Frame
	if err := json.Unmarshal(out, &f); err != nil {
		return nil, fmt.Errorf("帧解析失败: %w", err)
	}
	return &f, nil
}
