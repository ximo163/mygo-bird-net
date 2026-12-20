package cryptoenvelope

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const Suite = "X25519-HKDF-SHA256-AES-256-GCM"

var (
	domainHello   = []byte("BirdNet hello v1\x00")
	domainNonce   = []byte("BNv")
	domainConfirm = []byte("BNc")
	nowUnix       = func() int64 { return time.Now().Unix() }
)

// Bundle 是设备公开的长期密钥与签名预密钥。
type Bundle struct {
	Fingerprint string `json:"fingerprint"`
	DeviceID    string `json:"deviceId"`
	IdentityKey []byte `json:"identityKey"`
	PrekeyID    uint32 `json:"prekeyId"`
	PrekeyKey   []byte `json:"prekeyKey"`
	ExpiresAt   int64  `json:"expiresAt"`
	Signature   []byte `json:"signature"`
}

// BundleSigningBytes 返回离线 bundle 的规范化签名输入。
func BundleSigningBytes(b Bundle) ([]byte, error) {
	b.Signature = nil
	return json.Marshal(b)
}

// VerifyBundle 用设备 Ed25519 公钥与预期指纹验证 bundle 签名与内容；fp 为空表示不额外钉扎。
func VerifyBundle(b Bundle, fp string, pub ed25519.PublicKey) (Bundle, error) {
	if len(pub) != ed25519.PublicKeySize {
		return Bundle{}, errors.New("Ed25519 公钥长度错误")
	}
	if len(b.IdentityKey) != 32 || len(b.PrekeyKey) != 32 || b.PrekeyID == 0 {
		return Bundle{}, errors.New("密钥 bundle 不完整")
	}
	if b.DeviceID == "" {
		return Bundle{}, errors.New("密钥 bundle 缺少设备 ID")
	}
	if b.ExpiresAt <= nowUnix() {
		return Bundle{}, errors.New("签名预密钥已过期")
	}
	if _, err := x25519Public(b.IdentityKey); err != nil {
		return Bundle{}, err
	}
	if _, err := x25519Public(b.PrekeyKey); err != nil {
		return Bundle{}, err
	}
	sig := b.Signature
	data, err := BundleSigningBytes(b)
	if err != nil {
		return Bundle{}, err
	}
	if !ed25519.Verify(pub, data, sig) {
		return Bundle{}, errors.New("密钥 bundle 签名无效")
	}
	b.Signature = sig
	sum := sha256.Sum256(pub)
	if b.Fingerprint != fmt.Sprintf("%x", sum) || (fp != "" && b.Fingerprint != fp) {
		return Bundle{}, errors.New("bundle 指纹与身份公钥不一致")
	}
	return b, nil
}

// Hello 是密钥协商的公开材料；签名覆盖完整 bundle 与随机 nonce。
type Hello struct {
	Bundle Bundle `json:"bundle"`
	Nonce  []byte `json:"nonce"`
}

func (h Hello) signingBytes() ([]byte, error) {
	if len(h.Nonce) != 32 {
		return nil, errors.New("握手 nonce 长度错误")
	}
	bj, err := BundleSigningBytes(h.Bundle)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(domainHello)+len(bj)+len(h.Nonce))
	out = append(out, domainHello...)
	out = append(out, bj...)
	out = append(out, h.Nonce...)
	return out, nil
}

// VerifyHello 验证 hello 签名。hello 的签名覆盖「去除签名域的完整 bundle +
// nonce」，bundle 内不再单独携带离线签名——该签名已认证 bundle 的全部字段
// （指纹、deviceId、两把 X25519 公钥、过期时间），比单独的 bundle 签名绑得更多。
// 调用方负责把 TLS 证书公钥传进来；这里另外钉住 bundle 自报指纹与签名公钥一致。
func VerifyHello(h Hello, pub ed25519.PublicKey) (Hello, error) {
	data, err := h.signingBytes()
	if err != nil {
		return Hello{}, err
	}
	if len(h.Bundle.Signature) != ed25519.SignatureSize || !ed25519.Verify(pub, data, h.Bundle.Signature) {
		return Hello{}, errors.New("hello 签名无效")
	}
	if _, err := validateBundle(h.Bundle); err != nil {
		return Hello{}, err
	}
	if h.Bundle.Fingerprint == "" || h.Bundle.DeviceID == "" {
		return Hello{}, errors.New("hello 身份字段不完整")
	}
	sum := sha256.Sum256(pub)
	if h.Bundle.Fingerprint != fmt.Sprintf("%x", sum) {
		return Hello{}, errors.New("bundle 指纹与身份公钥不一致")
	}
	return h, nil
}

// HelloSigningBytes 返回 hello 的规范化签名输入。
func HelloSigningBytes(h Hello) ([]byte, error) { return h.signingBytes() }

// Initiator 是发起方密钥协商材料。
type Initiator struct {
	Ephemeral *ecdh.PrivateKey
	Identity  *ecdh.PrivateKey
	SignerPub ed25519.PublicKey
	DH1       []byte
}

// EstablishInitiator 由已验证双向 hello 与发起方 DH 材料派生会话。
func EstablishInitiator(initHello, respHello Hello, in Initiator) (*SessionKey, string, error) {
	if _, err := VerifyHello(initHello, in.SignerPub); err != nil {
		return nil, "", err
	}
	if initHello.Bundle.Fingerprint == respHello.Bundle.Fingerprint || initHello.Bundle.DeviceID == respHello.Bundle.DeviceID {
		return nil, "", errors.New("握手双方身份必须不同")
	}
	ib, err := validateBundle(initHello.Bundle)
	if err != nil {
		return nil, "", err
	}
	rb, err := validateBundle(respHello.Bundle)
	if err != nil {
		return nil, "", err
	}
	if len(in.DH1) != 32 {
		return nil, "", errors.New("DH1 长度错误")
	}
	respID, err := x25519Public(rb.IdentityKey)
	if err != nil {
		return nil, "", err
	}
	respPrekey, err := x25519Public(rb.PrekeyKey)
	if err != nil {
		return nil, "", err
	}
	dh1, err := in.Ephemeral.ECDH(respID)
	if err != nil {
		return nil, "", err
	}
	dh2, err := in.Ephemeral.ECDH(respPrekey)
	if err != nil {
		return nil, "", err
	}
	dh3, err := in.Identity.ECDH(respPrekey)
	if err != nil {
		return nil, "", err
	}
	return deriveSession(ib, rb, initHello, respHello, in.Ephemeral.PublicKey().Bytes(), dh1, dh2, dh3, false)
}

// EstablishResponder 由已验证双向 hello 与 responder 私钥派生会话。
func EstablishResponder(initHello, respHello Hello, ephemeral []byte, identity, prekey *ecdh.PrivateKey, peerPub, selfPub ed25519.PublicKey) (*SessionKey, string, error) {
	if _, err := VerifyHello(initHello, peerPub); err != nil {
		return nil, "", err
	}
	if _, err := VerifyHello(respHello, selfPub); err != nil {
		return nil, "", err
	}
	if initHello.Bundle.Fingerprint == respHello.Bundle.Fingerprint || initHello.Bundle.DeviceID == respHello.Bundle.DeviceID {
		return nil, "", errors.New("握手双方身份必须不同")
	}
	if len(ephemeral) != 32 {
		return nil, "", errors.New("ephemeral 长度错误")
	}
	ib, err := validateBundle(initHello.Bundle)
	if err != nil {
		return nil, "", err
	}
	rb, err := validateBundle(respHello.Bundle)
	if err != nil {
		return nil, "", err
	}
	if ib.Fingerprint == rb.Fingerprint || ib.DeviceID == rb.DeviceID {
		return nil, "", errors.New("握手双方身份必须不同")
	}
	initID, err := x25519Public(ib.IdentityKey)
	if err != nil {
		return nil, "", err
	}
	ephPub, err := x25519Public(ephemeral)
	if err != nil {
		return nil, "", err
	}
	dh1, err := identity.ECDH(ephPub)
	if err != nil {
		return nil, "", err
	}
	dh2, err := prekey.ECDH(ephPub)
	if err != nil {
		return nil, "", err
	}
	dh3, err := prekey.ECDH(initID)
	if err != nil {
		return nil, "", err
	}
	return deriveSession(ib, rb, initHello, respHello, ephemeral, dh1, dh2, dh3, true)
}

func deriveSession(ib, rb Bundle, ih, rh Hello, ephemeral []byte, dh1, dh2, dh3 []byte, responder bool, extra ...[]byte) (*SessionKey, string, error) {
	th := sha256.New()
	th.Write([]byte("BirdNet transcript v1\x00"))
	th.Write([]byte(fmt.Sprintf("%d:%s:", Version, Suite)))
	ibData, err := BundleSigningBytes(ib)
	if err != nil {
		return nil, "", err
	}
	rbData, err := BundleSigningBytes(rb)
	if err != nil {
		return nil, "", err
	}
	th.Write(ih.Nonce)
	th.Write(ibData)
	th.Write(rh.Nonce)
	th.Write(rbData)
	th.Write(ephemeral)
	th.Write([]byte{byte(ib.PrekeyID >> 24), byte(ib.PrekeyID >> 16), byte(ib.PrekeyID >> 8), byte(ib.PrekeyID)})
	th.Write([]byte{byte(rb.PrekeyID >> 24), byte(rb.PrekeyID >> 16), byte(rb.PrekeyID >> 8), byte(rb.PrekeyID)})
	transcript := th.Sum(nil)
	secret := append([]byte{}, dh1...)
	secret = append(secret, dh2...)
	secret = append(secret, dh3...)
	for _, d := range extra {
		secret = append(secret, d...)
	}
	base, err := hkdf.Key(sha256.New, secret, transcript, "BirdNet base v1", 32)
	if err != nil {
		return nil, "", err
	}
	sidSum := sha256.Sum256(append([]byte("BirdNet session v1\x00"), transcript...))
	sid := fmt.Sprintf("%x", sidSum)
	a, err := hkdf.Key(sha256.New, base, sidSum[:], "BirdNet A>B v1", 32)
	if err != nil {
		return nil, "", err
	}
	b, err := hkdf.Key(sha256.New, base, sidSum[:], "BirdNet B>A v1", 32)
	if err != nil {
		return nil, "", err
	}
	if responder {
		return &SessionKey{SendKey: b, RecvKey: a}, sid, nil
	}
	return &SessionKey{SendKey: a, RecvKey: b}, sid, nil
}

func validateBundle(b Bundle) (Bundle, error) {
	if len(b.IdentityKey) != 32 || len(b.PrekeyKey) != 32 || b.PrekeyID == 0 || b.ExpiresAt <= nowUnix() || len(b.Signature) != ed25519.SignatureSize {
		return Bundle{}, errors.New("密钥 bundle 不完整或已过期")
	}
	if _, err := x25519Public(b.IdentityKey); err != nil {
		return Bundle{}, err
	}
	if _, err := x25519Public(b.PrekeyKey); err != nil {
		return Bundle{}, err
	}
	return b, nil
}

func x25519Public(b []byte) (*ecdh.PublicKey, error) {
	if len(b) != 32 {
		return nil, errors.New("X25519 公钥长度错误")
	}
	return ecdh.X25519().NewPublicKey(b)
}

// NewInitiator 生成 fresh ephemeral 与发起方 DH1。
func NewInitiator(identity *ecdh.PrivateKey, signerPub ed25519.PublicKey, responder Bundle) (*Initiator, []byte, error) {
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	respID, err := x25519Public(responder.IdentityKey)
	if err != nil {
		return nil, nil, err
	}
	dh1, err := eph.ECDH(respID)
	if err != nil {
		return nil, nil, err
	}
	return &Initiator{Ephemeral: eph, Identity: identity, SignerPub: signerPub, DH1: dh1}, eph.PublicKey().Bytes(), nil
}

// MACKey 从离线消息密钥派生发送者 MAC 密钥。
func MACKey(key []byte) []byte {
	h := hmac.New(sha256.New, []byte("BirdNet offline MAC v1"))
	h.Write(key)
	return h.Sum(nil)
}
