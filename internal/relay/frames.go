// Package relay 实现 BirdNet 的独立密文中继服务：TLS 服务、邮箱/能力认证、
// 密文队列（TTL/配额/限流）。中继只见已密封的应用层信封——路由句柄、计数器、
// nonce 与密文，看不到正文、文件名、路径或群名。
//
// 协议为 TLS 之上的 JSONL（与点对点协议同风格，无 WebSocket）。本文件是
// 帧定义与信封校验，同时被 internal/relayclient 复用。
package relay

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// 中继协议帧类型。
const (
	TypeAuthChallenge = "auth-challenge" // 服务端 → 客户端：连接建立后下发认证随机数
	TypeRegisterInbox = "register-inbox" // 客户端：注册邮箱（幂等）
	TypeAuthResponse  = "auth-response"  // 客户端：邮箱持有者的挑战应答
	TypeSubmit        = "submit"         // 任何人凭 capability 投递密文信封
	TypePoll          = "poll"           // 邮箱持有者拉取排队消息
	TypeMessages      = "messages"       // 服务端：poll 的应答消息批
	TypeAck           = "ack"            // 邮箱持有者确认收到（幂等）
	TypeRevoke        = "revoke"         // 邮箱持有者吊销/轮换 capability 或删除邮箱
	TypeCancel        = "cancel"         // 投递者撤回未投递的消息
	TypeGroupAdmin    = "group-admin"    // 群管理（阶段 4 启用，当前返回未实现）
	TypePing          = "ping"           // 保活
	TypeResult        = "result"         // 服务端对请求的应答（id 对应请求帧）
)

// MaxFrameBytes 是中继一行帧的上限：外层信封 JSON 上限 4 MiB，加 base64 之后
// 的膨胀与帧字段开销（约 5.6 MiB），取 6 MiB 留余量。
const MaxFrameBytes = 6 << 20

// MaxEnvelopeBytes 是外层信封 JSON（未 base64 的密文字节数另计）的体积上限。
const MaxEnvelopeBytes = 4 << 20

// Frame 是中继协议的传输单元。多余的业务字段全部省略——中继协议有意
// 不携带任何明文业务内容。
type Frame struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`   // 请求 ID：result 帧原样带回，供调用方对账
	OK   bool   `json:"ok,omitempty"`   // result：是否成功
	Err  string `json:"err,omitempty"`  // result：失败原因
	Hint string `json:"hint,omitempty"` // result：补充提示（如 group-admin 未实现）

	Handle     string    `json:"handle,omitempty"`     // 邮箱句柄（随机 32 位 hex）
	Nonce      []byte    `json:"nonce,omitempty"`      // auth-challenge：服务端下发的认证随机数
	SecretHash string    `json:"secretHash,omitempty"` // register-inbox：secret 的 SHA-256（hex）
	CapHash    string    `json:"capHash,omitempty"`    // register-inbox/revoke：capability 的 SHA-256（hex）
	HMAC       string    `json:"hmac,omitempty"`       // auth-response：挑战应答（hex）
	Capability string    `json:"capability,omitempty"` // submit/cancel：scoped 投递能力令牌
	Envelope   []byte    `json:"envelope,omitempty"`   // submit：已密封的信封 JSON（不是明文业务帧）
	Digest     string    `json:"digest,omitempty"`     // submit：信封的 SHA-256（hex），可省略由服务端算
	MsgID      string    `json:"msgId,omitempty"`      // submit/cancel/ack：消息 ID（投递者给定，幂等键）
	MsgIDs     []string  `json:"msgIds,omitempty"`     // ack：确认收到的消息 ID 列表
	Limit      int       `json:"limit,omitempty"`      // poll：一次最多拉多少条
	Action     string    `json:"action,omitempty"`     // revoke：rotate-capability / delete-inbox
	Messages   []Message `json:"messages,omitempty"`   // messages：poll 拉到的消息批
}

// Message 是 poll 应答里的一条排队消息：只有投递者给定的 ID、信封与摘要。
type Message struct {
	ID       string `json:"id"`
	Envelope []byte `json:"envelope"`
	Digest   string `json:"digest"`
}

// HashToken 计算 secret / capability 这类令牌的存储形式：中继只保存哈希。
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// authDomain 限定挑战应答的用途，防止跨协议重放。
var authDomain = []byte("BirdNet relay auth v1\x00")

// AuthResponse 计算挑战应答：HMAC 的 key 是「secret 的哈希」（即中继存储的值），
// 私钥性的 secret 本身不出客户端设备，线上也不重复出现。
func AuthResponse(secretHashHex, handle string, nonce []byte) string {
	key, err := hex.DecodeString(secretHashHex)
	if err != nil {
		return ""
	}
	return computeAuthHMAC(key, handle, nonce)
}

func computeAuthHMAC(key []byte, handle string, nonce []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write(authDomain)
	m.Write([]byte(handle))
	m.Write([]byte{0})
	m.Write(nonce)
	return hex.EncodeToString(m.Sum(nil))
}

// VerifyAuthResponse 用存储的哈希校验挑战应答（恒定时间比较）。
func VerifyAuthResponse(secretHashHex, handle string, nonce []byte, response string) bool {
	key, err := hex.DecodeString(secretHashHex)
	if err != nil {
		return false
	}
	want, err := hex.DecodeString(computeAuthHMAC(key, handle, nonce))
	if err != nil {
		return false
	}
	got, err := hex.DecodeString(response)
	if err != nil {
		return false
	}
	return hmac.Equal(want, got)
}

// envelopeFields 是合法信封允许出现的全部字段（cryptoenvelope.Envelope 的
// JSON 字段）。出现任何其它字段——尤其是明文业务帧的 type/text/fileName/
// relPath 等——都拒绝，保证中继绝不充当明文业务帧的搬运工。
var envelopeFields = map[string]bool{
	"version": true, "mode": true, "sid": true, "seq": true, "nonce": true,
	"data": true, "mac": true, "ephemeral": true, "signature": true,
}

// ValidateEnvelope 校验 submit 进来的外层确实是一只已密封的应用层信封，
// 而不是明文业务帧或任意 JSON。中继无法验证密文本身（那是端到端的事），
// 但能拒绝一切「不像信封」的东西：字段白名单之外的键、缺版本/模式、
// nonce 长度不对、密文为空。明文 text/file-offer/folder 等帧没有 version/
// mode 且带白名单外字段，在这里全部被拒。
func ValidateEnvelope(blob []byte) error {
	if len(blob) == 0 {
		return errors.New("信封为空")
	}
	if len(blob) > MaxEnvelopeBytes {
		return errors.New("信封超过体积上限")
	}
	var raw map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(blob))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		// DisallowUnknownFields 对 map 目标不生效（map 接受任意键），
		// 这里只是语法检查；字段白名单在下面单独做。
		return fmt.Errorf("信封不是合法 JSON: %w", err)
	}
	for key := range raw {
		if !envelopeFields[key] {
			return fmt.Errorf("信封含非信封字段 %q：疑似明文业务帧，拒绝", key)
		}
	}
	var env struct {
		Version int    `json:"version"`
		Mode    string `json:"mode"`
		Nonce   []byte `json:"nonce"`
		Data    []byte `json:"data"`
	}
	if err := json.Unmarshal(blob, &env); err != nil {
		return fmt.Errorf("信封结构无法解析: %w", err)
	}
	if env.Version != 1 {
		return errors.New("信封版本不受支持")
	}
	if env.Mode == "" {
		return errors.New("信封缺少模式")
	}
	if len(env.Nonce) != 12 {
		return errors.New("信封 nonce 长度错误")
	}
	if len(env.Data) == 0 {
		return errors.New("信封密文为空")
	}
	return nil
}

// DigestOf 计算信封内容的 SHA-256 摘要（hex）。
func DigestOf(blob []byte) string {
	sum := sha256.Sum256(blob)
	return hex.EncodeToString(sum[:])
}

// PinFromDER 计算证书的 SPKI SHA-256 pin（hex）：客户端钉扎中继用的固定身份。
// 钉的是 SubjectPublicKeyInfo 而不是整张证书——同一对密钥重签证书后 pin 不变。
func PinFromDER(der []byte) (string, error) {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return "", fmt.Errorf("证书解析失败: %w", err)
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:]), nil
}
