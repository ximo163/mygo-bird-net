package chat

// envelope_wire_test.go —— 应用层密文信封的线上集成测试。
//
// wirePeer 是测试内手工编写的「线上对端」：用真实 TLS 与完整握手（签名 hello、
// X25519 密钥协商、双向 key-confirm）接入被测 Hub。它能读到 Hub 写出的每一行
// 原始线上字节（验证「握手之后线上只见 envelope、不见明文业务字段」），也能
// 注入篡改 / 重放 / 乱序 / 跨会话的信封与明文帧（验证 Hub 的密文边界 fail-closed）。

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"birdnet/internal/cryptoenvelope"
	"birdnet/internal/identity"
	"birdnet/internal/proto"
)

// wirePeer 是一条接到被测 Hub 的受控对端连接。
type wirePeer struct {
	id     *identity.Identity
	conn   *tls.Conn
	r      *bufio.Reader
	key    *cryptoenvelope.SessionKey
	sid    string
	hubFP  string // 被测 Hub 的指纹（证书派生）
	peerFP string // 本端指纹
}

// writeLine 明文写出一帧（握手阶段与「明文注入」负测试用）。
func (p *wirePeer) writeLine(f *proto.Frame) error {
	return proto.Write(p.conn, f)
}

func (p *wirePeer) mustWriteLine(t *testing.T, f *proto.Frame) {
	t.Helper()
	if err := p.writeLine(f); err != nil {
		t.Fatalf("写帧失败: %v", err)
	}
}

// writeRaw 原样写出一段线上字节（重放注入用）。
func (p *wirePeer) writeRaw(line []byte) error {
	_, err := p.conn.Write(line)
	return err
}

func (p *wirePeer) readFrame(t *testing.T) *proto.Frame {
	t.Helper()
	f, err := proto.Read(p.r)
	if err != nil {
		t.Fatalf("读帧失败: %v", err)
	}
	return f
}

// sealFrame 用会话发送密钥密封一帧业务帧（模拟合法对端的发送路径）。
func (p *wirePeer) sealFrame(inner *proto.Frame) (*proto.Frame, error) {
	env, err := cryptoenvelope.SealSession(p.key, p.sid, p.peerFP, p.hubFP, inner)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	return &proto.Frame{Type: proto.TypeEnvelope, Envelope: data}, nil
}

func (p *wirePeer) mustSealFrame(t *testing.T, inner *proto.Frame) *proto.Frame {
	t.Helper()
	f, err := p.sealFrame(inner)
	if err != nil {
		t.Fatalf("SealSession: %v", err)
	}
	return f
}

func (p *wirePeer) writeSealed(t *testing.T, inner *proto.Frame) {
	t.Helper()
	p.mustWriteLine(t, p.mustSealFrame(t, inner))
}

// rawLine 把一帧序列化成线上字节（含换行），用于抓包与重放。
func rawLine(t *testing.T, f *proto.Frame) []byte {
	t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return append(data, '\n')
}

// openEnvelope 解开 Hub 发来的一只信封，返回内部业务帧。
func (p *wirePeer) openEnvelope(f *proto.Frame) (*proto.Frame, error) {
	var env cryptoenvelope.Envelope
	if err := json.Unmarshal(f.Envelope, &env); err != nil {
		return nil, fmt.Errorf("信封解析失败: %w", err)
	}
	plain, err := cryptoenvelope.OpenSession(p.key, p.sid, p.hubFP, p.peerFP, &env)
	if err != nil {
		return nil, fmt.Errorf("OpenSession: %w", err)
	}
	var inner proto.Frame
	if err := json.Unmarshal(plain, &inner); err != nil {
		return nil, fmt.Errorf("内帧解析失败: %w", err)
	}
	return &inner, nil
}

// dialHello 完成 TLS 握手与双向 hello 交换（不含密钥协商），
// 返回协商所需的各方材料。badKeyConfirm 等负测试用它在中途注入。
func dialHello(t *testing.T, hub *Hub, id *identity.Identity) (*wirePeer, cryptoenvelope.Hello, cryptoenvelope.Hello) {
	t.Helper()
	port := hub.Listening()
	if port == 0 {
		t.Fatal("Hub 未在监听")
	}
	raw, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 5*time.Second)
	if err != nil {
		t.Fatalf("拨号失败: %v", err)
	}
	conn := tls.Client(raw, id.TLSConfig(hub.Fingerprint(), false))
	_ = conn.SetDeadline(time.Now().Add(waitQuick))
	if err := conn.Handshake(); err != nil {
		t.Fatalf("TLS 握手失败: %v", err)
	}
	p := &wirePeer{id: id, conn: conn, r: bufio.NewReaderSize(conn, 1<<16), peerFP: id.Fingerprint}

	myDH, err := id.SessionHello()
	if err != nil {
		t.Fatal(err)
	}
	helloData, err := json.Marshal(myDH)
	if err != nil {
		t.Fatal(err)
	}
	p.mustWriteLine(t, &proto.Frame{
		Type: proto.TypeHello, Name: "wire-peer", FP: id.Fingerprint,
		ProtocolVersion: proto.ProtocolVersion, Suite: proto.CipherSuite, Hello: helloData,
	})

	f := p.readFrame(t)
	if f.Type != proto.TypeHello {
		t.Fatalf("Hub 未回 hello（type=%q）", f.Type)
	}
	hubFP, err := identity.FingerprintOfTLS(conn.ConnectionState())
	if err != nil {
		t.Fatal(err)
	}
	if f.FP != hubFP {
		t.Fatalf("Hub hello 指纹与证书不符")
	}
	var hubDH cryptoenvelope.Hello
	if err := json.Unmarshal(f.Hello, &hubDH); err != nil {
		t.Fatalf("Hub 密钥材料解析失败: %v", err)
	}
	hubDH, err = id.VerifySessionHello(hubDH, conn.ConnectionState().PeerCertificates[0])
	if err != nil {
		t.Fatalf("Hub 签名握手校验失败: %v", err)
	}
	p.hubFP = hubFP
	return p, myDH, hubDH
}

// finishKeyAgreement 在 hello 之后完成 X25519 协商与双向 key-confirm（我方为发起方）。
func finishKeyAgreement(t *testing.T, p *wirePeer, myDH, hubDH cryptoenvelope.Hello) {
	t.Helper()
	xkey, err := p.id.SessionSecrets()
	if err != nil {
		t.Fatal(err)
	}
	in, eph, err := cryptoenvelope.NewInitiator(xkey, p.id.PublicKey(), hubDH.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	p.mustWriteLine(t, &proto.Frame{Type: proto.TypeKeyInit, Data: eph})
	key, sid, err := cryptoenvelope.EstablishInitiator(myDH, hubDH, *in)
	if err != nil {
		t.Fatalf("EstablishInitiator: %v", err)
	}
	p.key, p.sid = key, sid
	// 响应方（Hub）的确认先来；随后回发我方确认。
	theirs := p.readFrame(t)
	if theirs.Type != proto.TypeKeyConfirm {
		t.Fatalf("Hub 未发 key-confirm（type=%q）", theirs.Type)
	}
	if err := cryptoenvelope.CheckConfirm(key.RecvKey, sid, p.hubFP, p.peerFP, 0, theirs.Data); err != nil {
		t.Fatalf("Hub key-confirm 校验失败: %v", err)
	}
	mine, err := cryptoenvelope.KeyConfirm(key.SendKey, sid, p.peerFP, p.hubFP, 0)
	if err != nil {
		t.Fatal(err)
	}
	p.mustWriteLine(t, &proto.Frame{Type: proto.TypeKeyConfirm, Data: mine})
}

// dialHub 用新身份接入 Hub 并完成全部握手（TLS + hello + X25519 + key-confirm）。
func dialHub(t *testing.T, hub *Hub) *wirePeer {
	t.Helper()
	id, err := identity.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dialHubAs(t, hub, id)
}

// dialHubAs 用指定身份接入（跨会话重放测试需要同一身份连两次）。
func dialHubAs(t *testing.T, hub *Hub, id *identity.Identity) *wirePeer {
	t.Helper()
	p, myDH, hubDH := dialHello(t, hub, id)
	finishKeyAgreement(t, p, myDH, hubDH)
	return p
}

// expectClosed 断言对端（Hub）在限定时间内关闭了连接：
// 读到帧无所谓（残存的 xfer/ping），但读必须最终以 EOF/对端重置收尾——
// 超时仍未关闭即判定密文边界没有 fail-closed。时限要兜住负载：
// CPU 饥饿下 Hub 的 readLoop 被调度到本身就可能是秒级。
func expectClosed(t *testing.T, p *wirePeer, what string) {
	t.Helper()
	_ = p.conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		if _, err := proto.Read(p.r); err != nil {
			var nerr net.Error
			if errors.As(err, &nerr) && nerr.Timeout() {
				t.Fatalf("%s：连接未关闭（读超时）", what)
			}
			return // EOF / connection reset：对端已断开
		}
	}
}

// countText 统计 Hub 聊天记录里某文本出现的次数。
func countText(h *Hub, fp, text string) int {
	n := 0
	for _, m := range h.Store().History(fp, 100) {
		if m.Dir == "in" && m.Kind == "text" && m.Text == text {
			n++
		}
	}
	return n
}

// TestWireCarriesOnlySealedEnvelopes 抓包面验证：握手完成后 Hub 写出的每一行
// 都必须是 envelope 帧，线上字节里不出现业务明文（消息正文、文件名、文件夹名、
// 相对路径）；同时把信封逐只解开，证明内容确实在信封内（解密恢复出同样的字段）。
func TestWireCarriesOnlySealedEnvelopes(t *testing.T) {
	bob, _ := newTestHub(t)
	if _, err := bob.Listen(0); err != nil {
		t.Fatal(err)
	}
	p := dialHub(t, bob)
	_ = p.conn.SetDeadline(time.Time{})

	waitFor(t, waitQuick, func() bool { return bob.IsOnline(p.peerFP) }, "Hub 未见对端上线")

	// 哨兵字符串：只出现在业务明文里，绝不应出现在线上字节中。
	const (
		sentinelText   = "机密正文-s3cr3t"
		sentinelFile   = "机密路径-报表.bin"
		sentinelFolder = "机密目录"
		sentinelRel    = "子层/机密子文件.bin"
	)

	// 抓包 + 应答循环：读到的每只信封立即解密（严格按序），文件/文件夹预告
	// 一律回 send，让传输走完整条链路。全部写也在这个 goroutine 里，天然有序。
	var mu sync.Mutex
	var lines [][]byte // 握手后 Hub 写出的每一行原始字节
	var inners []*proto.Frame
	loopErr := make(chan error, 1)
	go func() {
		fail := func(err error) { loopErr <- err }
		for {
			line, err := p.r.ReadBytes('\n')
			if err != nil {
				fail(nil) // 连接关闭：正常收尾，不算错误
				return
			}
			var f proto.Frame
			if err := json.Unmarshal(line, &f); err != nil {
				fail(fmt.Errorf("线上出现非 JSON 行: %w", err))
				return
			}
			mu.Lock()
			lines = append(lines, append([]byte(nil), line...))
			mu.Unlock()
			if f.Type != proto.TypeEnvelope {
				continue // 非信封帧由最后的断言抓出来
			}
			inner, err := p.openEnvelope(&f)
			if err != nil {
				fail(err)
				return
			}
			mu.Lock()
			inners = append(inners, inner)
			mu.Unlock()
			var reply *proto.Frame
			switch inner.Type {
			case proto.TypeFileOffer:
				reply = &proto.Frame{Type: proto.TypeFileReply, ID: inner.ID, Action: "send"}
			case proto.TypeFolder:
				if inner.FolderAction == "begin" {
					reply = &proto.Frame{Type: proto.TypeFolderReply, ID: inner.ID, Action: "send"}
				}
			}
			if reply != nil {
				env, err := p.sealFrame(reply)
				if err != nil {
					fail(err)
					return
				}
				if err := p.writeLine(env); err != nil {
					fail(fmt.Errorf("回应答失败: %w", err))
					return
				}
			}
		}
	}()

	// 文本 + 单文件 + 文件夹（含相对路径），三条业务链路全部走一遍。
	if _, err := bob.SendText(p.peerFP, sentinelText); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	payload := bytes.Repeat([]byte{42}, 200*1024) // 跨多个分块
	src := filepath.Join(t.TempDir(), sentinelFile)
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bob.SendFile(p.peerFP, src); err != nil {
		t.Fatalf("SendFile: %v", err)
	}
	root := filepath.Join(t.TempDir(), sentinelFolder)
	if err := os.MkdirAll(filepath.Join(root, "子层"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "子层", "机密子文件.bin"), []byte("folder-body"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bob.SendFolder(p.peerFP, root); err != nil {
		t.Fatalf("SendFolder: %v", err)
	}

	// 等 folder/end 也到齐（SendFolder 返回时它刚写出，抓包 goroutine 可能还没读到）。
	waitFor(t, waitXfer, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, in := range inners {
			if in.Type == proto.TypeFolder && in.FolderAction == "end" {
				return true
			}
		}
		return false
	}, "folder/end 未被抓到")
	_ = p.conn.Close()
	if err := <-loopErr; err != nil {
		t.Fatalf("抓包循环出错: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(lines) == 0 {
		t.Fatal("握手后没有抓到任何行")
	}

	// 断言一：每一行都是 envelope 帧——握手之后线上不存在任何明文业务帧。
	for i, line := range lines {
		var f proto.Frame
		if err := json.Unmarshal(line, &f); err != nil {
			t.Fatalf("第 %d 行不是 JSON: %v", i, err)
		}
		if f.Type != proto.TypeEnvelope || len(f.Envelope) == 0 {
			t.Fatalf("第 %d 行不是 envelope 帧: type=%q line=%.120s", i, f.Type, line)
		}
	}

	// 断言二：线上字节不含任何业务明文哨兵（正文 / 文件名 / 文件夹名 / 相对路径）。
	for _, sentinel := range []string{sentinelText, sentinelFile, sentinelFolder, "机密子文件.bin"} {
		for i, line := range lines {
			if bytes.Contains(line, []byte(sentinel)) {
				t.Fatalf("第 %d 行线上字节泄露明文 %q: %.160s", i, sentinel, line)
			}
		}
	}

	// 断言三：信封确实承载业务——逐只解开后能恢复出三条链路的字段。
	var sawText, sawOffer, sawBegin, sawRel bool
	for _, in := range inners {
		switch {
		case in.Type == proto.TypeText && in.Text == sentinelText:
			sawText = true
		case in.Type == proto.TypeFileOffer && in.FileName == sentinelFile && in.FolderID == "":
			sawOffer = true
		case in.Type == proto.TypeFolder && in.FolderAction == "begin" && in.FolderName == sentinelFolder:
			sawBegin = true
		case in.Type == proto.TypeFileOffer && in.RelPath == sentinelRel:
			sawRel = true
		}
	}
	if !sawText || !sawOffer || !sawBegin || !sawRel {
		t.Fatalf("信封解密后未恢复全部业务字段: text=%v offer=%v begin=%v rel=%v", sawText, sawOffer, sawBegin, sawRel)
	}
}

// TestHubRejectsPlaintextBusinessFrames 握手完成后收到明文业务帧：
// Hub 必须立即断开（密文边界 fail-closed），消息不落库。
func TestHubRejectsPlaintextBusinessFrames(t *testing.T) {
	bob, _ := newTestHub(t)
	if _, err := bob.Listen(0); err != nil {
		t.Fatal(err)
	}
	p := dialHub(t, bob)
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(p.peerFP) }, "上线")

	p.writeLine(&proto.Frame{Type: proto.TypeText, ID: newID(), Text: "明文注入"})
	expectClosed(t, p, "明文业务帧")
	time.Sleep(200 * time.Millisecond)
	if n := countText(bob, p.peerFP, "明文注入"); n != 0 {
		t.Fatalf("明文注入的消息不应落库，实际 %d 条", n)
	}
}

// TestHubRejectsTamperedEnvelope 篡改信封密文（翻转一字节）：AEAD 校验失败，
// Hub 断开且消息不落库。
func TestHubRejectsTamperedEnvelope(t *testing.T) {
	bob, _ := newTestHub(t)
	if _, err := bob.Listen(0); err != nil {
		t.Fatal(err)
	}
	p := dialHub(t, bob)
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(p.peerFP) }, "上线")

	env := p.mustSealFrame(t, &proto.Frame{Type: proto.TypeText, ID: newID(), Text: "篡改目标"})
	var e cryptoenvelope.Envelope
	if err := json.Unmarshal(env.Envelope, &e); err != nil {
		t.Fatal(err)
	}
	if len(e.Data) == 0 {
		t.Fatal("信封密文为空")
	}
	e.Data = append([]byte(nil), e.Data...)
	e.Data[0] ^= 1
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	env.Envelope = data
	_ = p.writeLine(env)

	expectClosed(t, p, "篡改信封")
	time.Sleep(200 * time.Millisecond)
	if n := countText(bob, p.peerFP, "篡改目标"); n != 0 {
		t.Fatalf("被篡改的消息不应落库，实际 %d 条", n)
	}
}

// TestHubRejectsReplayedEnvelope 同一只信封字节原样重发：计数器不连续，
// Hub 断开；且重放不造成重复落库（全库只此一条）。
func TestHubRejectsReplayedEnvelope(t *testing.T) {
	bob, _ := newTestHub(t)
	if _, err := bob.Listen(0); err != nil {
		t.Fatal(err)
	}
	p := dialHub(t, bob)
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(p.peerFP) }, "上线")

	const text = "重放目标"
	raw := rawLine(t, p.mustSealFrame(t, &proto.Frame{Type: proto.TypeText, ID: newID(), Text: text}))
	_ = p.writeRaw(raw)
	// 先等第一份落库，再把一模一样的字节重放一遍。
	waitFor(t, waitQuick, func() bool { return countText(bob, p.peerFP, text) == 1 }, "第一份未落库")
	_ = p.writeRaw(raw)

	expectClosed(t, p, "重放信封")
	time.Sleep(200 * time.Millisecond)
	if n := countText(bob, p.peerFP, text); n != 1 {
		t.Fatalf("重放不得重复落库：期望恰好 1 条，实际 %d 条", n)
	}
}

// TestHubRejectsOutOfOrderEnvelope 跳过 seq 0 直接发 seq 1：计数器空洞，
// Hub 断开，两条消息都不落库。
func TestHubRejectsOutOfOrderEnvelope(t *testing.T) {
	bob, _ := newTestHub(t)
	if _, err := bob.Listen(0); err != nil {
		t.Fatal(err)
	}
	p := dialHub(t, bob)
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(p.peerFP) }, "上线")

	first := p.mustSealFrame(t, &proto.Frame{Type: proto.TypeText, ID: newID(), Text: "乱序-先"})  // seq 0
	second := p.mustSealFrame(t, &proto.Frame{Type: proto.TypeText, ID: newID(), Text: "乱序-后"}) // seq 1
	_ = first                                                                                   // 故意扣下不发
	_ = p.writeLine(second)

	expectClosed(t, p, "乱序信封")
	time.Sleep(200 * time.Millisecond)
	if n := countText(bob, p.peerFP, "乱序-后"); n != 0 {
		t.Fatalf("乱序消息不应落库，实际 %d 条", n)
	}
}

// TestHubRejectsCrossSessionEnvelope 同一身份重连后（新握手、新会话密钥、新 sid），
// 把上一个会话里密封的信封重放进来：sid 不匹配，Hub 断开，消息不落库。
func TestHubRejectsCrossSessionEnvelope(t *testing.T) {
	bob, _ := newTestHub(t)
	if _, err := bob.Listen(0); err != nil {
		t.Fatal(err)
	}
	id, err := identity.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// 第一个会话：密封一帧但不在旧会话里发送，只留字节。
	p1 := dialHubAs(t, bob, id)
	const text = "跨会话重放"
	raw := rawLine(t, p1.mustSealFrame(t, &proto.Frame{Type: proto.TypeText, ID: newID(), Text: text}))
	sid1 := p1.sid
	_ = p1.conn.Close()

	// 同一身份重连：全新握手，sid 必然不同（双方 nonce 都进 transcript）。
	p2 := dialHubAs(t, bob, id)
	if p2.sid == sid1 {
		t.Fatal("两次握手的会话 ID 竟相同（nonce 未进 transcript？）")
	}
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(p2.peerFP) }, "重连上线")
	_ = p2.writeRaw(raw)

	expectClosed(t, p2, "跨会话重放")
	time.Sleep(200 * time.Millisecond)
	if n := countText(bob, p2.peerFP, text); n != 0 {
		t.Fatalf("跨会话重放的消息不应落库，实际 %d 条", n)
	}
}

// TestHubRejectsBadKeyConfirmInbound 入站方向：对端 hello 与 key-init 都合法，
// 唯独 key-confirm 是垃圾字节。Hub（响应方）必须确认失败即断连：
// 会话不入册、联系人落不下。
func TestHubRejectsBadKeyConfirmInbound(t *testing.T) {
	bob, _ := newTestHub(t)
	if _, err := bob.Listen(0); err != nil {
		t.Fatal(err)
	}
	id, err := identity.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, myDH, hubDH := dialHello(t, bob, id)

	// key-init 照发（协商材料本身有效），key-confirm 换成垃圾。
	xkey, err := id.SessionSecrets()
	if err != nil {
		t.Fatal(err)
	}
	in, eph, err := cryptoenvelope.NewInitiator(xkey, id.PublicKey(), hubDH.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	p.mustWriteLine(t, &proto.Frame{Type: proto.TypeKeyInit, Data: eph})
	if _, _, err := cryptoenvelope.EstablishInitiator(myDH, hubDH, *in); err != nil {
		t.Fatal(err)
	}
	_ = p.writeLine(&proto.Frame{Type: proto.TypeKeyConfirm, Data: bytes.Repeat([]byte{0x99}, 48)})

	expectClosed(t, p, "错误 key-confirm")
	time.Sleep(200 * time.Millisecond)
	if bob.IsOnline(id.Fingerprint) {
		t.Fatal("key-confirm 失败的对端不应入册为在线会话")
	}
	for _, c := range bob.Store().ListContacts() {
		if c.FP == id.Fingerprint {
			t.Fatal("key-confirm 失败不应保存联系人")
		}
	}
}

// TestHubRejectsBadKeyConfirmOutbound 出站方向：rogue 服务端 TLS 证书合法、
// hello 与密钥材料全部真实，唯独 key-confirm 是垃圾。Hub（发起方）必须
// 确认失败即断连：Connect 报错、不建会话、不存联系人。
func TestHubRejectsBadKeyConfirmOutbound(t *testing.T) {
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

	rogueDone := make(chan struct{})
	go func() {
		defer close(rogueDone)
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		defer raw.Close()
		conn := tls.Server(raw, rogueID.TLSConfig("", true))
		_ = conn.SetDeadline(time.Now().Add(waitQuick))
		if err := conn.Handshake(); err != nil {
			return
		}
		r := bufio.NewReaderSize(conn, 1<<16)
		if _, err := proto.Read(r); err != nil { // 客户端 hello
			return
		}
		dh, err := rogueID.SessionHello()
		if err != nil {
			return
		}
		data, err := json.Marshal(dh)
		if err != nil {
			return
		}
		if err := proto.Write(conn, &proto.Frame{
			Type: proto.TypeHello, Name: "rogue", FP: rogueID.Fingerprint,
			ProtocolVersion: proto.ProtocolVersion, Suite: proto.CipherSuite, Hello: data,
		}); err != nil {
			return
		}
		ki, err := proto.Read(r) // key-init（材料本身有效）
		if err != nil || ki.Type != proto.TypeKeyInit {
			return
		}
		// 垃圾 key-confirm：Hub 的 CheckConfirm 必须失败并断连。
		_ = proto.Write(conn, &proto.Frame{Type: proto.TypeKeyConfirm, Data: bytes.Repeat([]byte{0x77}, 48)})
		// 读到底：Hub 应很快断开。时限按负载留余量（CPU 饥饿下对端
		// readLoop 被调度到本身是秒级），它只兜「没断」不卡速度。
		_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
		for {
			if _, err := proto.Read(r); err != nil {
				return
			}
		}
	}()

	c, err := alice.Connect(ln.Addr().String(), rogueID.Fingerprint)
	if err == nil {
		t.Fatalf("垃圾 key-confirm 的对端竟然建会话成功: %+v", c)
	}
	if !strings.Contains(err.Error(), "密钥确认") {
		t.Fatalf("错误应指向密钥确认失败，实际: %v", err)
	}
	if alice.IsOnline(rogueID.Fingerprint) {
		t.Fatal("key-confirm 失败的对端不应入册为在线会话")
	}
	for _, ct := range alice.Store().ListContacts() {
		if ct.FP == rogueID.Fingerprint {
			t.Fatal("key-confirm 失败不应保存联系人")
		}
	}
	// rogue goroutine 收尾必须有限期：它若因负载/意外卡住，裸等 channel
	// 会把整个测试挂到全局超时（正是「整包跑几百秒后 FAIL」的形状）。
	select {
	case <-rogueDone:
	case <-time.After(waitQuick):
		t.Fatal("rogue 服务端收尾超时")
	}
}

// TestKeyExchangeHasDeadline 对端完成 hello 与 key-init 后永远不发 key-confirm：
// 密钥协商有时限，Hub 不能永久挂起，超时按确认失败断开。
func TestKeyExchangeHasDeadline(t *testing.T) {
	old := keyExchangeTimeout
	keyExchangeTimeout = 1500 * time.Millisecond
	defer func() { keyExchangeTimeout = old }()

	bob, _ := newTestHub(t)
	if _, err := bob.Listen(0); err != nil {
		t.Fatal(err)
	}
	id, err := identity.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, myDH, hubDH := dialHello(t, bob, id)
	xkey, err := id.SessionSecrets()
	if err != nil {
		t.Fatal(err)
	}
	in, eph, err := cryptoenvelope.NewInitiator(xkey, id.PublicKey(), hubDH.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	p.mustWriteLine(t, &proto.Frame{Type: proto.TypeKeyInit, Data: eph})
	_, _, _ = cryptoenvelope.EstablishInitiator(myDH, hubDH, *in)
	// 然后一言不发：协商时限内 Hub 必须主动断开；若没有时限，读会撞上超时。
	// 等待预算按负载留足：Hub 侧的协商 deadline 走墙钟会按时触发，
	// 但「关闭到达本端」还隔着一次 readLoop 调度，CPU 饥饿下可以是秒级。
	_ = p.conn.SetReadDeadline(time.Now().Add(waitQuick))
	for {
		if _, err := proto.Read(p.r); err != nil {
			var nerr net.Error
			if errors.As(err, &nerr) && nerr.Timeout() {
				t.Fatal("密钥协商无时限：对端沉默后连接仍挂着")
			}
			return // Hub 主动断开
		}
	}
}
