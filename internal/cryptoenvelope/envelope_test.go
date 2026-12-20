package cryptoenvelope

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"testing"
)

type testParty struct {
	fp       string
	deviceID string
	pub      ed25519.PublicKey
	priv     ed25519.PrivateKey
	identity *ecdh.PrivateKey
	prekey   *ecdh.PrivateKey
	hello    Hello
	bundle   Bundle
}

func newTestParty(t *testing.T, id byte) testParty {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	prekey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pub)
	p := testParty{
		fp: fmt.Sprintf("%x", sum), deviceID: fmt.Sprintf("device-%d", id), pub: pub, priv: priv,
		identity: identity, prekey: prekey,
	}
	p.bundle = Bundle{
		Fingerprint: p.fp, DeviceID: p.deviceID, IdentityKey: identity.PublicKey().Bytes(),
		PrekeyID: 1 + uint32(id), PrekeyKey: prekey.PublicKey().Bytes(), ExpiresAt: nowUnix() + 3600,
	}
	data, err := BundleSigningBytes(p.bundle)
	if err != nil {
		t.Fatal(err)
	}
	p.bundle.Signature = ed25519.Sign(priv, data)
	verified, err := VerifyBundle(p.bundle, p.fp, pub)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	p.hello = Hello{Bundle: verified, Nonce: nonce}
	data, err = p.hello.signingBytes()
	if err != nil {
		t.Fatal(err)
	}
	p.hello.Bundle.Signature = ed25519.Sign(priv, data)
	return p
}

func establish(t *testing.T, a, b testParty) (*SessionKey, *SessionKey, string) {
	t.Helper()
	in, ephemeral, err := NewInitiator(a.identity, a.pub, b.hello.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	ak, sid, err := EstablishInitiator(a.hello, b.hello, *in)
	if err != nil {
		t.Fatal(err)
	}
	bk, bsid, err := EstablishResponder(a.hello, b.hello, ephemeral, b.identity, b.prekey, a.pub, b.pub)
	if err != nil {
		t.Fatal(err)
	}
	if sid != bsid {
		t.Fatal("双方 session ID 不一致")
	}
	if !bytes.Equal(ak.SendKey, bk.RecvKey) || !bytes.Equal(bk.SendKey, ak.RecvKey) {
		t.Fatal("双方会话密钥不一致")
	}
	return ak, bk, sid
}

func TestSessionHandshakeAndBidirectionalEnvelope(t *testing.T) {
	a, b := newTestParty(t, 1), newTestParty(t, 2)
	ak, bk, sid := establish(t, a, b)
	env, err := SealSession(ak, sid, a.fp, b.fp, map[string]string{"text": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := OpenSession(bk, sid, a.fp, b.fp, env)
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != `{"text":"hello"}` {
		t.Fatalf("plaintext = %q", plain)
	}
	back, err := SealSession(bk, sid, b.fp, a.fp, "reply")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSession(ak, sid, b.fp, a.fp, back); err != nil {
		t.Fatal(err)
	}
}

func TestSessionRejectsTamperReplayAndWrongContext(t *testing.T) {
	a, b := newTestParty(t, 3), newTestParty(t, 4)
	ak, bk, sid := establish(t, a, b)
	env, err := SealSession(ak, sid, a.fp, b.fp, "secret")
	if err != nil {
		t.Fatal(err)
	}
	tampered := *env
	tampered.Data = append([]byte(nil), env.Data...)
	tampered.Data[0] ^= 1
	if _, err := OpenSession(bk, sid, a.fp, b.fp, &tampered); err == nil {
		t.Fatal("密文篡改必须失败")
	}
	if _, err := OpenSession(bk, sid+"x", a.fp, b.fp, env); err == nil {
		t.Fatal("错误会话 ID 必须失败")
	}
	if _, err := OpenSession(bk, sid, b.fp, b.fp, env); err == nil {
		t.Fatal("错误发送者必须失败")
	}
	if _, err := OpenSession(bk, sid, a.fp, a.fp, env); err == nil {
		t.Fatal("错误接收者必须失败")
	}
	if _, err := OpenSession(bk, sid, a.fp, b.fp, env); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSession(bk, sid, a.fp, b.fp, env); err == nil {
		t.Fatal("重放必须失败")
	}
	next, err := SealSession(ak, sid, a.fp, b.fp, "next")
	if err != nil {
		t.Fatal(err)
	}
	first, err := SealSession(ak, sid, a.fp, b.fp, "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSession(bk, sid, a.fp, b.fp, first); err == nil {
		t.Fatal("乱序必须失败")
	}
	if _, err := OpenSession(bk, sid, a.fp, b.fp, next); err != nil {
		t.Fatal(err)
	}
}

func TestKeyConfirmContextBinding(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	tag, err := KeyConfirm(key, "sid", "a", "b", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckConfirm(key, "sid", "a", "b", 0, tag); err != nil {
		t.Fatal(err)
	}
	if err := CheckConfirm(key, "sid", "b", "a", 0, tag); err == nil {
		t.Fatal("反向身份必须失败")
	}
	if err := CheckConfirm(key, "other", "a", "b", 0, tag); err == nil {
		t.Fatal("错误会话必须失败")
	}
}

// TestKeyConfirmDoesNotReuseTrafficNonce key-confirm 与首个业务信封都发生在
// 会话 seq 0、使用同一个方向密钥：两者必须落在不同的 nonce 空间，否则同 key
// 同 nonce 加密不同明文是灾难性的 GCM nonce 复用（明文异或泄露 + 认证密钥
// 可恢复、后续帧可伪造）。判据：key-confirm 的密文绝不能被当作 seq 0 的
// 业务信封解开——能解开即证明两者同 nonce 同 AAD。
func TestKeyConfirmDoesNotReuseTrafficNonce(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	tag, err := KeyConfirm(key, "sid", "a", "b", 0)
	if err != nil {
		t.Fatal(err)
	}
	sk := &SessionKey{SendKey: key, RecvKey: key}
	asFrame := &Envelope{Version: Version, Mode: "session", SID: "sid", Seq: 0, Nonce: makeNonce(0), Data: tag}
	if _, err := OpenSession(sk, "sid", "a", "b", asFrame); err == nil {
		t.Fatal("key-confirm 与业务信封共用 seq 0 nonce：AES-GCM nonce 复用")
	}
	// 正常路径不受影响：confirm 可校验、seq 0 业务信封照常开合。
	if err := CheckConfirm(key, "sid", "a", "b", 0, tag); err != nil {
		t.Fatal(err)
	}
	env, err := SealSession(sk, "sid", "a", "b", "traffic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSession(sk, "sid", "a", "b", env); err != nil {
		t.Fatal(err)
	}
}

func TestHelloRejectsTamperAndWrongIdentity(t *testing.T) {
	p := newTestParty(t, 5)
	bad := p.hello
	bad.Nonce = append([]byte(nil), p.hello.Nonce...)
	bad.Nonce[0] ^= 1
	if _, err := VerifyHello(bad, p.pub); err == nil {
		t.Fatal("篡改 nonce 必须失败")
	}
	other := newTestParty(t, 6)
	if _, err := VerifyHello(p.hello, other.pub); err == nil {
		t.Fatal("错误身份必须失败")
	}
	bad = p.hello
	bad.Bundle.DeviceID = "changed"
	if _, err := VerifyHello(bad, p.pub); err == nil {
		t.Fatal("篡改 deviceId 必须失败")
	}
}

func TestECIESRoundTripAndNegativeCases(t *testing.T) {
	a, b := newTestParty(t, 7), newTestParty(t, 8)
	plain := []byte("offline secret")
	env, err := SealECIES(b.bundle, a.fp, a.deviceID, b.fp, b.deviceID, plain, func(data []byte) []byte { return ed25519.Sign(a.priv, data) })
	if err != nil {
		t.Fatal(err)
	}
	priv := ECIESPrivate{Identity: b.identity, Prekey: b.prekey}
	got, err := OpenECIES(priv, a.fp, a.deviceID, b.fp, b.deviceID, func(data, sig []byte) bool {
		return ed25519.Verify(a.pub, data, sig)
	}, env)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("ECIES 往返失败: %q, %v", got, err)
	}
	bad := *env
	bad.Data = append([]byte(nil), env.Data...)
	bad.Data[0] ^= 1
	if _, err := OpenECIES(priv, a.fp, a.deviceID, b.fp, b.deviceID, func(_, sig []byte) bool {
		return ed25519.Verify(a.pub, nil, sig)
	}, &bad); err == nil {
		t.Fatal("篡改密文必须失败")
	}
	if _, err := OpenECIES(priv, a.fp, a.deviceID, a.fp, b.deviceID, func(_, _ []byte) bool { return true }, env); err == nil {
		t.Fatal("错误接收者必须失败")
	}
	bad = *env
	bad.Signature = append([]byte(nil), env.Signature...)
	bad.Signature[0] ^= 1
	if _, err := OpenECIES(priv, a.fp, a.deviceID, b.fp, b.deviceID, func(data, sig []byte) bool {
		return ed25519.Verify(a.pub, data, sig)
	}, &bad); err == nil {
		t.Fatal("伪造签名必须失败")
	}
}
