// Package identity 生成并保存本机身份：一对 ed25519 密钥，
// 以及由它生成的自签名 TLS 证书。指纹（公钥的 SHA-256）
// 用于在局域网内标识与校验对端身份。
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

// Identity 是本机的长期身份。
type Identity struct {
	priv        ed25519.PrivateKey
	cert        tls.Certificate
	Fingerprint string // 公钥 SHA-256 的十六进制，64 个字符
	DeviceName  string // 设备名（首次运行随机生成，之后可改）
	dir         string // 保存位置，供写回用
}

// identityFile 是保存在磁盘上的身份文件。
type identityFile struct {
	PrivateKey string `json:"privateKey"`
	DeviceName string `json:"deviceName,omitempty"`
}

// Load 读取 dir/identity.json，不存在则生成新身份并保存。
// 设备名缺失时随机生成一个（LocalSend 风格：形容词-名词-编号），
// 避免所有新装设备都叫同一个名字、分不清谁是谁。
func Load(dir string) (*Identity, error) {
	path := filepath.Join(dir, "identity.json")
	needSave := false
	if data, err := os.ReadFile(path); err == nil {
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
		if needSave {
			if err := id.save(); err != nil {
				return nil, err
			}
		}
		return id, nil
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
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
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
				return fmt.Errorf("对端指纹不匹配：期望 %s，实际 %s（可能遭遇中间人）", Short(expectFP), Short(peerFP))
			}
			return nil
		},
	}
}

// save 把身份写回磁盘。
func (id *Identity) save() error {
	pemBytes, _ := x509.MarshalPKCS8PrivateKey(id.priv)
	f := identityFile{
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pemBytes})),
		DeviceName: id.DeviceName,
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(id.dir, "identity.json"), data, 0o600)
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

// nameAdjectives 与 nameNouns 用于生成默认设备名（LocalSend 风格：
// 形容词-名词-编号，如 Swift-Falcon-37），让新设备开箱即互相区分。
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
