package chat

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"birdnet/internal/identity"
	"birdnet/internal/proto"
)

func TestInboundRejectsForgedHelloFingerprint(t *testing.T) {
	server, _ := newTestHub(t)
	port, err := server.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	clientID, err := identity.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn := tls.Client(raw, clientID.TLSConfig(server.Fingerprint(), false))
	if err := conn.Handshake(); err != nil {
		t.Fatal(err)
	}
	if err := proto.Write(conn, &proto.Frame{
		Type: proto.TypeHello, FP: strings.Repeat("0", 64),
		ProtocolVersion: proto.ProtocolVersion, Suite: proto.CipherSuite,
	}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := proto.Read(bufio.NewReader(conn)); err == nil {
		t.Fatal("伪造 hello.FP 的连接应被关闭")
	}
	if len(server.Store().ListContacts()) != 0 {
		t.Fatal("伪造身份不应写入联系人")
	}
}

func TestInboundRejectsUnsupportedProtocol(t *testing.T) {
	server, _ := newTestHub(t)
	port, err := server.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	clientID, err := identity.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn := tls.Client(raw, clientID.TLSConfig(server.Fingerprint(), false))
	if err := conn.Handshake(); err != nil {
		t.Fatal(err)
	}
	if err := proto.Write(conn, &proto.Frame{
		Type: proto.TypeHello, FP: clientID.Fingerprint,
		ProtocolVersion: proto.ProtocolVersion - 1, Suite: proto.CipherSuite,
	}); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	f, err := proto.Read(bufio.NewReader(conn))
	var bye Bye
	decodeErr := json.Unmarshal(f.Bye, &bye)
	if err != nil || f.Type != proto.TypeBye || decodeErr != nil || !strings.Contains(bye.Reason, "升级") || !clientID.VerifyPeer(conn.ConnectionState().PeerCertificates[0], f.Bye, f.Signature) {
		t.Fatalf("旧协议应收到明确 bye，实际 f=%+v err=%v", f, err)
	}
}

func TestInboundRejectsClientWithoutCertificate(t *testing.T) {
	server, _ := newTestHub(t)
	port, err := server.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn := tls.Client(raw, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec // negative test
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := conn.Handshake(); err != nil {
		return
	}
	_, _ = conn.Write([]byte("x"))
	var one [1]byte
	if _, err := conn.Read(one[:]); err == nil {
		t.Fatal("无证书客户端竟然保持可用")
	}
}
