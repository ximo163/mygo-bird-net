package cryptoenvelope

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	Version = 1
)

// SessionKey 是在线直连的双向密钥与严格递增计数器。
type SessionKey struct {
	SendKey []byte
	RecvKey []byte
	SendSeq uint64
	RecvSeq uint64
}

// Envelope 是 JSON 可编码的应用层密文信封。
type Envelope struct {
	Version   int    `json:"version"`
	Mode      string `json:"mode"`
	SID       string `json:"sid,omitempty"`
	Seq       uint64 `json:"seq"`
	Nonce     []byte `json:"nonce"`
	Data      []byte `json:"data"`
	MAC       []byte `json:"mac,omitempty"`
	Ephemeral []byte `json:"ephemeral,omitempty"`
	Signature []byte `json:"signature,omitempty"`
}

// SealSession 用会话发送密钥加密 canonical JSON。
func SealSession(key *SessionKey, sid, sender, recipient string, frame any) (*Envelope, error) {
	plain, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key.SendKey)
	if err != nil {
		return nil, err
	}
	seq := key.SendSeq
	nonce := makeNonce(seq)
	ct := aead.Seal(nil, nonce, plain, sessionAAD(sid, sender, recipient, seq))
	key.SendSeq++
	return &Envelope{Version: Version, Mode: "session", SID: sid, Seq: seq, Nonce: nonce, Data: ct}, nil
}

// OpenSession 解密并校验会话信封；重复/乱序 counter 被拒绝。
func OpenSession(key *SessionKey, sid, sender, recipient string, env *Envelope) ([]byte, error) {
	if env == nil || env.Version != Version || env.Mode != "session" || env.SID != sid {
		return nil, errors.New("会话信封版本或上下文不匹配")
	}
	if env.Seq != key.RecvSeq {
		return nil, fmt.Errorf("会话计数器不连续：期望 %d，实际 %d", key.RecvSeq, env.Seq)
	}
	if len(env.Nonce) != 12 {
		return nil, errors.New("nonce 长度错误")
	}
	aead, err := newAEAD(key.RecvKey)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, env.Nonce, env.Data, sessionAAD(sid, sender, recipient, env.Seq))
	if err != nil {
		return nil, errors.New("会话密文认证失败")
	}
	key.RecvSeq++
	return plain, nil
}

// KeyConfirm 生成绑定会话与双向身份的认证确认。
func KeyConfirm(key []byte, sid, sender, recipient string, seq uint64) ([]byte, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	nonce := confirmNonce(seq)
	return aead.Seal(nil, nonce, []byte("BirdNet key confirm v1"), sessionAAD(sid, sender, recipient, seq)), nil
}

// CheckConfirm 校验对端 key-confirm 认证标签。
func CheckConfirm(key []byte, sid, sender, recipient string, seq uint64, tag []byte) error {
	aead, err := newAEAD(key)
	if err != nil {
		return err
	}
	nonce := confirmNonce(seq)
	_, err = aead.Open(nil, nonce, tag, sessionAAD(sid, sender, recipient, seq))
	if err != nil {
		return errors.New("对端应用层密钥确认失败")
	}
	return nil
}

func sessionAAD(sid, sender, recipient string, seq uint64) []byte {
	var out bytes.Buffer
	out.WriteString("BirdNet session v1\x00")
	out.WriteString(sender)
	out.WriteByte(0)
	out.WriteString(recipient)
	out.WriteByte(0)
	out.WriteString(sid)
	out.WriteByte(0)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], seq)
	out.Write(b[:])
	return out.Bytes()
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("AES 密钥长度错误")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func makeNonce(seq uint64) []byte {
	nonce := make([]byte, 12)
	copy(nonce, domainNonce)
	binary.BigEndian.PutUint64(nonce[4:], seq)
	return nonce
}

// confirmNonce 是 key-confirm 专用的 nonce 空间。AES-GCM 的 nonce 在同一密钥下
// 绝不能重复：key-confirm 与首个业务信封都发生在会话 seq 0，若与业务帧共用
// 同一 nonce（同 key 同 nonce、不同明文），密文异或会泄露明文关系并摧毁 GCM
// 的认证密钥（可伪造后续帧）。confirm 域与业务帧 nonce 域分离，互不碰撞。
func confirmNonce(seq uint64) []byte {
	nonce := make([]byte, 12)
	copy(nonce, domainConfirm)
	binary.BigEndian.PutUint64(nonce[4:], seq)
	return nonce
}

// SealECIES 用接收方签名 bundle 加密单条离线消息。
func SealECIES(b Bundle, senderFP, senderID, recipientFP, recipientID string, plaintext []byte, sign func([]byte) []byte) (*Envelope, error) {
	if _, err := validateBundle(b); err != nil {
		return nil, err
	}
	if b.Fingerprint != recipientFP || sign == nil {
		return nil, errors.New("离线目标身份不匹配")
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	identity, err := x25519Public(b.IdentityKey)
	if err != nil {
		return nil, err
	}
	prekey, err := x25519Public(b.PrekeyKey)
	if err != nil {
		return nil, err
	}
	dh1, err := eph.ECDH(identity)
	if err != nil {
		return nil, err
	}
	dh2, err := eph.ECDH(prekey)
	if err != nil {
		return nil, err
	}
	senderBytes := []byte(senderFP + "\x00" + senderID + "\x00" + recipientFP + "\x00" + recipientID)
	signature := sign(senderBytes)
	secret := append(append([]byte{}, dh1...), dh2...)
	key, err := hkdf.Key(sha256.New, secret, senderBytes, "BirdNet offline v1", 32)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	ct := aead.Seal(nil, nonce, plaintext, offlineAAD(senderBytes))
	signed := append(append([]byte("BirdNet offline v1\x00"), plaintext...), signature...)
	mac := hmac.New(sha256.New, MACKey(key))
	mac.Write(signed)
	return &Envelope{Version: Version, Mode: "prekey", Seq: uint64(b.PrekeyID), Nonce: nonce, Data: ct, MAC: mac.Sum(nil), Ephemeral: eph.PublicKey().Bytes(), Signature: signature}, nil
}

// ECIESPrivate 是接收方解密材料。
type ECIESPrivate struct {
	Identity *ecdh.PrivateKey
	Prekey   *ecdh.PrivateKey
}

// OpenECIES 解密离线信封并验证发送者 MAC。
func OpenECIES(priv ECIESPrivate, senderFP, senderID, recipientFP, recipientID string, verify func([]byte, []byte) bool, env *Envelope) ([]byte, error) {
	if env == nil || env.Version != Version || env.Mode != "prekey" || len(env.Nonce) != 12 || len(env.Ephemeral) != 32 || verify == nil {
		return nil, errors.New("离线信封格式错误")
	}
	eph, err := x25519Public(env.Ephemeral)
	if err != nil {
		return nil, err
	}
	dh1, err := priv.Identity.ECDH(eph)
	if err != nil {
		return nil, err
	}
	dh2, err := priv.Prekey.ECDH(eph)
	if err != nil {
		return nil, err
	}
	senderBytes := []byte(senderFP + "\x00" + senderID + "\x00" + recipientFP + "\x00" + recipientID)
	secret := append(append([]byte{}, dh1...), dh2...)
	key, err := hkdf.Key(sha256.New, secret, senderBytes, "BirdNet offline v1", 32)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, env.Nonce, env.Data, offlineAAD(senderBytes))
	if err != nil {
		return nil, errors.New("离线密文认证失败")
	}
	if !verify(senderBytes, env.Signature) {
		return nil, errors.New("离线消息 Ed25519 签名无效")
	}
	signed := append(append([]byte("BirdNet offline v1\x00"), plain...), env.Signature...)
	mac := hmac.New(sha256.New, MACKey(key))
	mac.Write(signed)
	if !hmac.Equal(mac.Sum(nil), env.MAC) {
		return nil, errors.New("离线消息发送者认证失败")
	}
	return plain, nil
}

func offlineAAD(senderBytes []byte) []byte {
	return append([]byte("BirdNet offline v1\x00"), senderBytes...)
}
