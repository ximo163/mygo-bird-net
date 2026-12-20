// Package identity 生成并保存本机身份：一对 ed25519 密钥、
// X25519 应用层密钥、签名预密钥与自签名 TLS 证书。
// 指纹（Ed25519 公钥的 SHA-256）用于标识与校验对端设备。
package identity

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"birdnet/internal/cryptoenvelope"
)

// Identity 是本机的长期身份。
type Identity struct {
	priv        ed25519.PrivateKey
	cert        tls.Certificate
	x25519      *ecdh.PrivateKey
	DeviceID    string // 持久随机设备 ID，区分同一身份文件的不同实例
	PrekeyID    uint32
	prekey      *ecdh.PrivateKey
	prevPrekey  *ecdh.PrivateKey
	prevID      uint32
	prevUntil   time.Time
	PrekeyUntil time.Time
	Fingerprint string // 公钥 SHA-256 的十六进制，64 个字符
	DeviceName  string // 设备名（首次运行随机生成，之后可改）
	dir         string // 保存位置，供写回用
}

// identityFile 是保存在磁盘上的身份文件。
type identityFile struct {
	PrivateKey        string `json:"privateKey"`
	DeviceName        string `json:"deviceName,omitempty"`
	DeviceID          string `json:"deviceId,omitempty"`
	X25519PrivateKey  string `json:"x25519PrivateKey,omitempty"`
	PrekeyID          uint32 `json:"prekeyId,omitempty"`
	PrekeyPrivateKey  string `json:"prekeyPrivateKey,omitempty"`
	PrekeyUntil       string `json:"prekeyUntil,omitempty"`
	PrevPrekeyID      uint32 `json:"prevPrekeyId,omitempty"`
	PrevPrekeyPrivate string `json:"prevPrekeyPrivateKey,omitempty"`
	PrevPrekeyUntil   string `json:"prevPrekeyUntil,omitempty"`
}

const (
	prekeyLifetime = 7 * 24 * time.Hour
	prekeyRenewAt  = 24 * time.Hour
)

// Load 读取 dir/identity.json，不存在则生成新身份并保存。
// 设备名缺失时随机生成一个（LocalSend 风格：形容词-名词-编号），
// 避免所有新装设备都叫同一个名字、分不清谁是谁。
func Load(dir string) (*Identity, error) {
	path := filepath.Join(dir, "identity.json")
	needSave := false
	data, err := os.ReadFile(path)
	if err == nil {
		var f identityFile
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, fmt.Errorf("身份文件损坏: %w", err)
		}
		block, _ := pem.Decode([]byte(f.PrivateKey))
		if block == nil {
			return nil, errors.New("身份文件缺少私钥")
		}
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("私钥解析失败: %w", err)
		}
		priv, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("身份文件不是 ed25519 密钥")
		}
		id, err := newIdentity(priv)
		if err != nil {
			return nil, err
		}
		id.dir = dir
		id.DeviceName = f.DeviceName
		if id.DeviceName == "" {
			id.DeviceName = RandomName()
			needSave = true
		}
		if f.DeviceID != "" {
			id.DeviceID = f.DeviceID
		} else {
			id.DeviceID = randomToken()
			needSave = true
		}
		if f.X25519PrivateKey != "" {
			id.x25519, err = parseX25519Private(f.X25519PrivateKey)
			if err != nil {
				return nil, fmt.Errorf("X25519 私钥解析失败: %w", err)
			}
		} else {
			id.x25519, err = ecdh.X25519().GenerateKey(rand.Reader)
			if err != nil {
				return nil, err
			}
			needSave = true
		}
		if f.PrekeyPrivateKey != "" {
			id.prekey, err = parseX25519Private(f.PrekeyPrivateKey)
			if err != nil {
				return nil, fmt.Errorf("签名预密钥解析失败: %w", err)
			}
			id.PrekeyID = f.PrekeyID
			id.PrekeyUntil, _ = time.Parse(time.RFC3339, f.PrekeyUntil)
		}
		if f.PrevPrekeyPrivate != "" {
			id.prevPrekey, err = parseX25519Private(f.PrevPrekeyPrivate)
			if err != nil {
				return nil, fmt.Errorf("上一签名预密钥解析失败: %w", err)
			}
			id.prevID = f.PrevPrekeyID
			id.prevUntil, _ = time.Parse(time.RFC3339, f.PrevPrekeyUntil)
		}
		now := time.Now()
		if id.prekey == nil || id.PrekeyID == 0 || id.PrekeyUntil.IsZero() || !id.PrekeyUntil.After(now.Add(prekeyRenewAt)) {
			if id.prekey != nil && id.PrekeyUntil.After(now) {
				id.prevPrekey, id.prevID, id.prevUntil = id.prekey, id.PrekeyID, id.PrekeyUntil
			}
			id.prekey, err = ecdh.X25519().GenerateKey(rand.Reader)
			if err != nil {
				return nil, err
			}
			id.PrekeyID = randomUint32()
			id.PrekeyUntil = now.Add(prekeyLifetime)
			needSave = true
		}
		if needSave {
			if err := id.save(); err != nil {
				return nil, err
			}
		}
		return id, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取身份文件失败: %w", err)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	id, err := newIdentity(priv)
	if err != nil {
		return nil, err
	}
	id.dir = dir
	id.DeviceName = RandomName()
	id.DeviceID = randomToken()
	id.x25519, err = ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	id.prekey, err = ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	id.PrekeyID = randomUint32()
	id.PrekeyUntil = time.Now().Add(prekeyLifetime)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := id.save(); err != nil {
		return nil, err
	}
	return id, nil
}

// newIdentity 由私钥构建身份并生成自签名证书。
func newIdentity(priv ed25519.PrivateKey) (*Identity, error) {
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("不是 ed25519 公钥")
	}
	sum := sha256.Sum256(pub)
	fp := hex.EncodeToString(sum[:])

	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "birdnet-" + fp[:12]},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, priv)
	if err != nil {
		return nil, err
	}
	cert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
	}
	return &Identity{priv: priv, cert: cert, Fingerprint: fp}, nil
}

// SignedBundle 返回可发送给对端的长期 X25519 公钥与签名预密钥。
func (id *Identity) SignedBundle() cryptoenvelope.Bundle {
	b := cryptoenvelope.Bundle{
		Fingerprint: id.Fingerprint,
		DeviceID:    id.DeviceID,
		IdentityKey: id.x25519.PublicKey().Bytes(),
		PrekeyID:    id.PrekeyID,
		PrekeyKey:   id.prekey.PublicKey().Bytes(),
		ExpiresAt:   id.PrekeyUntil.Unix(),
	}
	data, err := cryptoenvelope.BundleSigningBytes(b)
	if err != nil {
		return b
	}
	b.Signature = id.Sign(data)
	return b
}

// PublicBundle 用公钥包自己的指纹验证对端签名并返回 bundle。
func (id *Identity) PublicBundle(b cryptoenvelope.Bundle) (cryptoenvelope.Bundle, error) {
	if b.Fingerprint != id.Fingerprint {
		return cryptoenvelope.Bundle{}, errors.New("密钥包指纹与对端身份不一致")
	}
	return cryptoenvelope.VerifyBundle(b, b.Fingerprint, id.PublicKey())
}

// PublicKey 返回设备 Ed25519 公钥，供离线 bundle 验签。
func (id *Identity) PublicKey() ed25519.PublicKey {
	return id.priv.Public().(ed25519.PublicKey)
}

// CertificateDER 返回本机自签证书（叶证书）的 DER 编码。
// 中继服务用它计算客户端钉扎的 SPKI SHA-256 pin。
func (id *Identity) CertificateDER() []byte {
	if len(id.cert.Certificate) == 0 {
		return nil
	}
	return id.cert.Certificate[0]
}

// Sign 用设备 Ed25519 身份签名。
func (id *Identity) Sign(data []byte) []byte {
	return ed25519.Sign(id.priv, data)
}

// Verify 用设备 Ed25519 身份验签。
func (id *Identity) Verify(data, signature []byte) bool {
	return ed25519.Verify(id.priv.Public().(ed25519.PublicKey), data, signature)
}

// VerifyPeer 用已验证 TLS 叶证书的公钥验签。
func (id *Identity) VerifyPeer(cert *x509.Certificate, data, signature []byte) bool {
	if cert == nil {
		return false
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	return ok && ed25519.Verify(pub, data, signature)
}

// SessionHello 生成本次连接 fresh nonce 的签名握手材料。
func (id *Identity) SessionHello() (cryptoenvelope.Hello, error) {
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return cryptoenvelope.Hello{}, err
	}
	b := id.SignedBundle()
	data, err := cryptoenvelope.HelloSigningBytes(cryptoenvelope.Hello{Bundle: b, Nonce: nonce})
	if err != nil {
		return cryptoenvelope.Hello{}, err
	}
	b.Signature = id.Sign(data)
	return cryptoenvelope.Hello{Bundle: b, Nonce: nonce}, nil
}

// VerifySessionHello 用对端证书公钥验证签名握手。
func (id *Identity) VerifySessionHello(h cryptoenvelope.Hello, cert *x509.Certificate) (cryptoenvelope.Hello, error) {
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return cryptoenvelope.Hello{}, errors.New("对端证书不是 ed25519")
	}
	return cryptoenvelope.VerifyHello(h, pub)
}

// SessionSecrets 返回派生在线会话所需的长期 X25519 私钥。
func (id *Identity) SessionSecrets() (*ecdh.PrivateKey, error) {
	if id.x25519 == nil {
		return nil, errors.New("身份缺少 X25519 私钥")
	}
	return id.x25519, nil
}

// PrekeySecrets 返回指定签名预密钥；不存在时拒绝，避免重启后无法解密。
func (id *Identity) PrekeySecrets(keyID uint32) (*ecdh.PrivateKey, error) {
	if id.prekey != nil && id.PrekeyID == keyID && id.PrekeyUntil.After(time.Now()) {
		return id.prekey, nil
	}
	if id.prevPrekey != nil && id.prevID == keyID && id.prevUntil.After(time.Now()) {
		return id.prevPrekey, nil
	}
	return nil, errors.New("签名预密钥不存在或已过期")
}

// FingerprintOfCert 从已验证的对端证书计算设备指纹。
func FingerprintOfCert(cert *x509.Certificate) (string, error) {
	if cert == nil {
		return "", errors.New("对端没有提供证书")
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok {
		return "", errors.New("对端证书不是 ed25519")
	}
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:]), nil
}

// FingerprintOfTLS 从 TLS 连接状态提取已验证叶证书的设备指纹。
func FingerprintOfTLS(state tls.ConnectionState) (string, error) {
	if len(state.PeerCertificates) == 0 {
		return "", errors.New("对端没有提供证书")
	}
	return FingerprintOfCert(state.PeerCertificates[0])
}

// ErrFingerprintMismatch 是对端证书指纹与期望不符的哨兵错误：
// 同一地址出现了新身份（换设备）或遭遇中间人。上层用 errors.Is 识别，
// 后台自动重连据此停止反复拨号并提示用户重新确认。
var ErrFingerprintMismatch = errors.New("对端指纹不匹配")

// TLSConfig 返回用于连接的 TLS 配置。跳过系统证书校验，
// 改由上层用指纹校验对端（expectFP 非空时必须匹配）。
func (id *Identity) TLSConfig(expectFP string, isServer bool) *tls.Config {
	clientAuth := tls.NoClientCert
	if isServer {
		clientAuth = tls.RequireAnyClientCert
	}
	return &tls.Config{
		Certificates:       []tls.Certificate{id.cert},
		ClientAuth:         clientAuth,
		InsecureSkipVerify: true, // 由指纹校验代替
		MinVersion:         tls.VersionTLS12,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("对端没有提供证书")
			}
			cert, err := x509.ParseCertificate(rawCerts[0])
			if err != nil {
				return fmt.Errorf("对端证书解析失败: %w", err)
			}
			now := time.Now()
			if now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
				return errors.New("对端证书不在有效期内")
			}
			peerFP, err := FingerprintOfCert(cert)
			if err != nil {
				return err
			}
			if expectFP != "" && peerFP != expectFP {
				return fmt.Errorf("%w：期望 %s，实际 %s（可能遭遇中间人）", ErrFingerprintMismatch, Short(expectFP), Short(peerFP))
			}
			return nil
		},
	}
}

// save 把身份原子写回磁盘。
func (id *Identity) save() error {
	pemBytes, err := x509.MarshalPKCS8PrivateKey(id.priv)
	if err != nil {
		return err
	}
	xbytes, err := x509.MarshalPKCS8PrivateKey(id.x25519)
	if err != nil {
		return err
	}
	pbytes, err := x509.MarshalPKCS8PrivateKey(id.prekey)
	if err != nil {
		return err
	}
	f := identityFile{
		PrivateKey:       string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pemBytes})),
		DeviceName:       id.DeviceName,
		DeviceID:         id.DeviceID,
		X25519PrivateKey: base64.StdEncoding.EncodeToString(xbytes),
		PrekeyID:         id.PrekeyID,
		PrekeyPrivateKey: base64.StdEncoding.EncodeToString(pbytes),
		PrekeyUntil:      id.PrekeyUntil.Format(time.RFC3339),
		PrevPrekeyID:     id.prevID,
		PrevPrekeyUntil:  id.prevUntil.Format(time.RFC3339),
	}
	if id.prevPrekey != nil {
		prev, err := x509.MarshalPKCS8PrivateKey(id.prevPrekey)
		if err != nil {
			return err
		}
		f.PrevPrekeyPrivate = base64.StdEncoding.EncodeToString(prev)
	}
	if id.prevPrekey == nil || !id.prevUntil.After(time.Now()) {
		f.PrevPrekeyID, f.PrevPrekeyPrivate, f.PrevPrekeyUntil = 0, "", ""
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(id.dir, "identity.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// SetDeviceName 修改设备名并持久化。
func (id *Identity) SetDeviceName(name string) {
	id.DeviceName = name
	_ = id.save()
}

// Short 返回指纹的短格式，用于展示。
func Short(fp string) string {
	if len(fp) > 12 {
		return fp[:12]
	}
	return fp
}

func parseX25519Private(s string) (*ecdh.PrivateKey, error) {
	der, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, err
	}
	priv, ok := key.(*ecdh.PrivateKey)
	if !ok || priv.Curve() != ecdh.X25519() {
		return nil, errors.New("不是 X25519 私钥")
	}
	return priv, nil
}

func randomToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randomUint32() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

// nameAdjectives 与 nameNouns 用于生成默认设备名（LocalSend 风格：
// 形容词-名词-编号，如 Swift-Falcon-37），让新装设备开箱即互相区分。
var (
	nameAdjectives = []string{
		"Swift", "Bright", "Calm", "Brave", "Lucky", "Sunny", "Quiet",
		"Clever", "Bold", "Gentle", "Noble", "Happy", "Royal", "Amber",
	}
	nameNouns = []string{
		"Falcon", "Otter", "Panda", "Eagle", "Dolphin", "Fox", "Wolf",
		"Raven", "Deer", "Tiger", "Heron", "Lynx", "Owl", "Crane",
	}
)

// RandomName 生成一个随机默认设备名。
func RandomName() string {
	a := nameAdjectives[randInt(len(nameAdjectives))]
	n := nameNouns[randInt(len(nameNouns))]
	return fmt.Sprintf("%s-%s-%d", a, n, 10+randInt(90))
}

func randInt(n int) int {
	var b [1]byte
	_, _ = rand.Read(b[:])
	return int(b[0]) % n
}
