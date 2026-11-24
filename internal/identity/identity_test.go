package identity

import (
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"
)

func testIdentity(t *testing.T) *Identity {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := newIdentity(priv)
	if err != nil {
		t.Fatal(err)
	}
	if id.Fingerprint == "" || id.cert.Certificate == nil || len(pub) != ed25519.PublicKeySize {
		t.Fatal("身份生成不完整")
	}
	return id
}

func TestTLSConfigRequiresClientCertificateOnServer(t *testing.T) {
	id := testIdentity(t)
	if got := id.TLSConfig("", true).ClientAuth; got != tls.RequireAnyClientCert {
		t.Fatalf("server ClientAuth = %v, want RequireAnyClientCert", got)
	}
	if got := id.TLSConfig("", false).ClientAuth; got != tls.NoClientCert {
		t.Fatalf("client ClientAuth = %v, want NoClientCert", got)
	}
}

func TestTLSConfigRejectsMissingCertificateAndInvalidFingerprint(t *testing.T) {
	id := testIdentity(t)
	verify := id.TLSConfig("", false).VerifyPeerCertificate
	if err := verify(nil, nil); err == nil {
		t.Fatal("缺少对端证书必须失败")
	}
	if err := id.TLSConfig("short", false).VerifyPeerCertificate(id.cert.Certificate, nil); err == nil {
		t.Fatal("错误指纹必须失败，且不能 panic")
	}
	if err := verify(id.cert.Certificate, nil); err != nil {
		t.Fatalf("合法证书被拒绝: %v", err)
	}
}

func TestTLSConfigRejectsExpiredCertificate(t *testing.T) {
	id := testIdentity(t)
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "expired"},
		NotBefore:    time.Now().Add(-2 * time.Hour),
		NotAfter:     time.Now().Add(-time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(nil, tpl, tpl, id.priv.Public(), id.priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := id.TLSConfig("", false).VerifyPeerCertificate([][]byte{der}, nil); err == nil {
		t.Fatal("过期证书必须失败")
	}
}

func TestTLSMutualAuthentication(t *testing.T) {
	serverID, clientID := testIdentity(t), testIdentity(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	done := make(chan error, 1)
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer raw.Close()
		conn := tls.Server(raw, serverID.TLSConfig(clientID.Fingerprint, true))
		if err := conn.Handshake(); err != nil {
			done <- err
			return
		}
		if _, err := FingerprintOfTLS(conn.ConnectionState()); err != nil {
			done <- err
			return
		}
		done <- nil
	}()

	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn := tls.Client(raw, clientID.TLSConfig(serverID.Fingerprint, false))
	if err := conn.Handshake(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("TLS mutual authentication timed out")
	}
}

func TestTLSServerRejectsClientWithoutCertificate(t *testing.T) {
	serverID := testIdentity(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer raw.Close()
		conn := tls.Server(raw, serverID.TLSConfig("", true))
		done <- conn.Handshake()
	}()

	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec // negative test
	if err := conn.Handshake(); err != nil {
		return
	}
	// TLS 1.3 可能先完成 client Finished；主动写数据以等待服务端拒绝，
	// 避免仅在客户端看到握手成功就误判服务端接受了无证书连接。
	_, _ = conn.Write([]byte("x"))
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var one [1]byte
	if _, err := conn.Read(one[:]); err == nil {
		t.Fatal("无客户端证书的连接竟然保持可用")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("服务端必须拒绝无证书客户端")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("negative TLS test timed out")
	}
}

func TestIdentityPersistsPrivateKey(t *testing.T) {
	dir := t.TempDir()
	id, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(dir)
	if err != nil || loaded.Fingerprint != id.Fingerprint {
		t.Fatalf("身份重载失败: %v", err)
	}
}
