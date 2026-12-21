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
	// 关闭时限按负载留余量：CPU 饥饿下入站 goroutine 被调度到本身是秒级，
	// 这个 deadline 只兜「没断」不卡速度。
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	if _, err := proto.Read(bufio.NewReader(conn)); err == nil {
		t.Fatal("伪造 hello.FP 的连接应被关闭")
	}
	if len(server.Store().ListContacts()) != 0 {
		t.Fatal("伪造身份不应写入联系人")
	}
}

// TestOutboundRejectsForgedHelloFingerprint 出站方向同样强制 hello 自报
// 指纹 == TLS 证书指纹：rogue 服务器出示合法证书并携带完整密钥材料，
// 唯独 hello.FP 撒谎。出站的会话与联系人必须只用证书派生 FP——
// 修复前 Connect 会把伪造 FP 当对端建会话；修复后必须在读 hello 时直接拒绝，
// 不建联系人，也绝不进入应用层密钥协商（rogue 不会收到 key-init）。
func TestOutboundRejectsForgedHelloFingerprint(t *testing.T) {
	alice, _ := newTestHub(t)
	rogueID, err := identity.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	forged := strings.Repeat("ab", 32) // 64 位伪造指纹，与 rogue 证书无关
	gotKeyInit := make(chan bool, 1)
	go func() {
		raw, err := ln.Accept()
		if err != nil {
			gotKeyInit <- false
			return
		}
		defer raw.Close()
		conn := tls.Server(raw, rogueID.TLSConfig("", true))
		if err := conn.Handshake(); err != nil {
			gotKeyInit <- false
			return
		}
		r := bufio.NewReader(conn)
		// 读完客户端 hello（内容不重要），回一个 FP 撒谎但密钥材料真实的 hello。
		if _, err := proto.Read(r); err != nil {
			gotKeyInit <- false
			return
		}
		dh, err := rogueID.SessionHello()
		if err != nil {
			gotKeyInit <- false
			return
		}
		data, err := json.Marshal(dh)
		if err != nil {
			gotKeyInit <- false
			return
		}
		if err := proto.Write(conn, &proto.Frame{
			Type: proto.TypeHello, Name: "rogue", FP: forged,
			ProtocolVersion: proto.ProtocolVersion, Suite: proto.CipherSuite, Hello: data,
		}); err != nil {
			gotKeyInit <- false
			return
		}
		// 修复后客户端应在 hello 校验处直接断开，不会发来 key-init。
		_ = conn.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
		f, err := proto.Read(r)
		gotKeyInit <- err == nil && f.Type == proto.TypeKeyInit
	}()

	c, err := alice.Connect(ln.Addr().String(), "")
	if err == nil {
		t.Fatalf("伪造 hello.FP 的对端竟然建会话成功: %+v", c)
	}
	if !strings.Contains(err.Error(), "自报身份与证书不一致") {
		t.Fatalf("应报「自报身份与证书不一致」，实际: %v", err)
	}
	select {
	case yes := <-gotKeyInit:
		if yes {
			t.Fatal("拒绝伪造身份后不应进入应用层密钥协商")
		}
	case <-time.After(waitQuick):
		t.Fatal("rogue 端收尾超时")
	}
	for _, ct := range alice.Store().ListContacts() {
		if ct.FP == forged {
			t.Fatal("伪造指纹不应写入联系人")
		}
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
	// bye 到达时限按负载留余量（同上行证书绑定测试）。
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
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
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := conn.Handshake(); err != nil {
		return
	}
	_, _ = conn.Write([]byte("x"))
	var one [1]byte
	if _, err := conn.Read(one[:]); err == nil {
		t.Fatal("无证书客户端竟然保持可用")
	}
}
