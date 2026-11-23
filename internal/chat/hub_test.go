package chat

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"birdnet/internal/proto"
)

// newTestHub 在临时目录里创建一个自动同意连接请求的枢纽。
// 设备名由身份文件随机生成（name 参数不再使用）。
func newTestHub(t *testing.T) (*Hub, string) {
	t.Helper()
	dir := t.TempDir()
	h, err := NewHub(dir)
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	h.ConsentHook = func(req PairRequest) bool { return true }
	t.Cleanup(h.StopListen)
	return h, dir
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func TestLocalSession(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)

	port, err := bob.Listen(0)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	c, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), bob.Fingerprint())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if c.FP != bob.Fingerprint() {
		t.Fatalf("对端指纹不符: %s", c.FP)
	}
	waitFor(t, 5*time.Second, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "Bob 未见 Alice 上线")

	// 文本消息
	if _, err := alice.SendText(bob.Fingerprint(), "你好，BirdNet"); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	var got []Msg
	waitFor(t, 5*time.Second, func() bool {
		got = bob.Store().History(alice.Fingerprint(), 10)
		for _, m := range got {
			if m.Dir == "in" && m.Kind == "text" && m.Text == "你好，BirdNet" {
				return true
			}
		}
		return false
	}, "Bob 未收到文本消息")

	// 发出的消息也应记录在 Alice 侧
	out := alice.Store().History(bob.Fingerprint(), 10)
	if len(out) == 0 || out[0].Dir != "out" || out[0].Text != "你好，Bob" && out[0].Text != "你好，BirdNet" {
		t.Fatalf("Alice 的发件记录不对: %+v", out)
	}

	// 文件传输（大于一个分块）
	payload := make([]byte, 200*1024+137)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "报表数据.bin")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := alice.SendFile(bob.Fingerprint(), src); err != nil {
		t.Fatalf("SendFile: %v", err)
	}
	var recvPath string
	waitFor(t, 10*time.Second, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 20) {
			if m.Dir == "in" && m.Kind == "file" && m.Size == int64(len(payload)) && m.Path != "" {
				recvPath = m.Path
				return true
			}
		}
		return false
	}, "Bob 未收到文件")
	data, err := os.ReadFile(recvPath)
	if err != nil {
		t.Fatalf("读取收到的文件: %v", err)
	}
	if !bytes.Equal(data, payload) {
		t.Fatalf("文件内容不一致：发送 %d 字节，收到 %d 字节", len(payload), len(data))
	}

	// 断开
	bob.Disconnect(alice.Fingerprint())
	waitFor(t, 5*time.Second, func() bool { return !alice.IsOnline(bob.Fingerprint()) }, "Alice 未见 Bob 离线")
}

func TestFingerprintMismatch(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	// 期望指纹与真实不符：握手应失败。
	wrong := bob.Fingerprint()
	wrongBytes := []byte(wrong)
	wrongBytes[0] ^= 0xff
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), string(wrongBytes)); err == nil {
		t.Fatal("指纹不匹配的连接竟然成功了")
	}
}

func TestRefuseConnection(t *testing.T) {
	alice, _ := newTestHub(t)
	dir := t.TempDir()
	bob, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bob.StopListen)
	bob.ConsentHook = func(req PairRequest) bool { return false }
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	c, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), "")
	// 拒绝后连接关闭：Alice 端应报错（读不到对方 hello）。
	if err == nil && c.FP == bob.Fingerprint() {
		t.Fatal("被拒绝的连接不应建立")
	}
}

func TestContactPersistence(t *testing.T) {
	_, dir := newTestHub(t)
	// 用一个非本机的假指纹（本机指纹的联系人会被自连清理删掉，属预期行为）。
	fp := "11" + fmt.Sprintf("%062d", 0)
	h1 := newHubStore(t, dir)
	_ = h1.Store().SaveContact(Contact{FP: fp, Name: "老王", Addr: "192.168.1.2:27950"})
	// 重新打开同一个目录，联系人应还在。
	h2, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h2.StopListen)
	list := h2.Store().ListContacts()
	if len(list) != 1 || list[0].Name != "老王" {
		t.Fatalf("联系人未持久化: %+v", list)
	}
}

// newHubStore 创建一个仅用于存储测试的枢纽。
func newHubStore(t *testing.T, dir string) *Hub {
	t.Helper()
	h, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.StopListen)
	return h
}

func TestHistoryLimitAndClear(t *testing.T) {
	h, dir := newTestHub(t)
	fp := "ab" + fmt.Sprintf("%062d", 0)
	for i := 0; i < 10; i++ {
		h.Store().AppendMsg(fp, Msg{Dir: "out", Kind: "text", Text: fmt.Sprint(i)})
	}
	got := h.Store().History(fp, 3)
	if len(got) != 3 || got[0].Text != "7" || got[2].Text != "9" {
		t.Fatalf("最近 3 条应为 7/8/9: %+v", got)
	}
	h.Store().ClearHistory(fp)
	if got := h.Store().History(fp, 10); len(got) != 0 {
		t.Fatalf("清空后仍有记录: %+v", got)
	}
	_ = dir
}

func TestProtoFrameRoundtrip(t *testing.T) {
	var buf bytes.Buffer
	f := &proto.Frame{
		Type: proto.TypeFileChunk, ID: "abc123",
		FileName: "测试 文件.txt", FileSize: 123456,
		Data: []byte{0, 1, 2, 250, 251, 252}, Seq: 7,
	}
	if err := proto.Write(&buf, f); err != nil {
		t.Fatal(err)
	}
	got, err := proto.Read(bufio.NewReader(&buf))
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != f.Type || got.ID != f.ID || got.FileName != f.FileName ||
		got.FileSize != f.FileSize || got.Seq != f.Seq || !bytes.Equal(got.Data, f.Data) {
		t.Fatalf("帧往返不一致: %+v vs %+v", got, f)
	}
}

func TestLocalIPs(t *testing.T) {
	ips := LocalIPs()
	t.Logf("局域网 IP: %v", ips)
	// 无网络环境下可能为空，不做强断言。
}

func TestResponderSavesContact(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), ""); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	// 同意方（Bob）也应在联系人列表里看到 Alice。
	waitFor(t, 5*time.Second, func() bool {
		for _, c := range bob.Store().ListContacts() {
			if c.FP == alice.Fingerprint() {
				return true
			}
		}
		return false
	}, "同意方未保存联系人")
}

func TestCancelConnectWhileWaitingConsent(t *testing.T) {
	alice, _ := newTestHub(t)
	dir := t.TempDir()
	bob, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bob.StopListen)
	release := make(chan struct{})
	bob.ConsentHook = func(req PairRequest) bool {
		<-release // 挂起同意流程，模拟用户一直不答复
		return false
	}
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		c   Contact
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), "")
		done <- result{c, err}
	}()
	time.Sleep(300 * time.Millisecond) // 等连接进入等待同意状态
	alice.CancelConnect()
	close(release)
	select {
	case r := <-done:
		if r.err == nil || !strings.Contains(r.err.Error(), "取消") {
			t.Fatalf("取消后应返回取消错误, got: %v", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消后 Connect 未返回")
	}
}

func TestRenamePropagation(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), ""); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "上线")

	// Bob 先给 Alice 设个备注，之后改名不应覆盖备注。
	bob.Store().SaveContact(Contact{FP: alice.Fingerprint(), Alias: "老A"})

	alice.SetName("Alicia")
	waitFor(t, 5*time.Second, func() bool {
		for _, c := range bob.Store().ListContacts() {
			if c.FP == alice.Fingerprint() && c.Name == "Alicia" {
				return true
			}
		}
		return false
	}, "Bob 未收到 Alice 的新设备名")
	for _, c := range bob.Store().ListContacts() {
		if c.FP == alice.Fingerprint() && c.Alias != "老A" {
			t.Fatalf("备注被改名覆盖: %+v", c)
		}
	}
}

func TestKnownContactAutoAccept(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	// 第一次：走同意流程（ConsentHook）建立好友关系。
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), ""); err != nil {
		t.Fatalf("第一次连接失败: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "第一次上线")

	// 断开后取消同意钩子：已是好友的再次连接应自动同意，不再弹请求。
	alice.Disconnect(bob.Fingerprint())
	waitFor(t, 5*time.Second, func() bool { return !bob.IsOnline(alice.Fingerprint()) }, "离线")
	bob.ConsentHook = nil
	prompts := 0
	bob.OnPairRequest = func(req PairRequest) { prompts++ }

	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), ""); err != nil {
		t.Fatalf("重连失败: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "重连上线")
	time.Sleep(200 * time.Millisecond) // 给可能误发的请求留时间
	if prompts != 0 {
		t.Fatalf("已是好友不应再弹同意请求，弹了 %d 次", prompts)
	}
}

func TestSendFolder(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), ""); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "上线")

	// 构造一个多层文件夹。
	root := filepath.Join(t.TempDir(), "项目资料")
	if err := os.MkdirAll(filepath.Join(root, "子目录"), 0o755); err != nil {
		t.Fatal(err)
	}
	note := "hello folder"
	if err := os.WriteFile(filepath.Join(root, "说明.txt"), []byte(note), 0o600); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte{7}, 4096)
	if err := os.WriteFile(filepath.Join(root, "子目录", "数据.bin"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	// 符号链接应被跳过（Windows 上可能无权限创建，忽略失败）。
	_ = os.Symlink(filepath.Join(root, "说明.txt"), filepath.Join(root, "链接.txt"))

	if err := alice.SendFolder(bob.Fingerprint(), root); err != nil {
		t.Fatalf("SendFolder: %v", err)
	}
	var zipPath string
	waitFor(t, 10*time.Second, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 20) {
			if m.Dir == "in" && m.Kind == "file" && strings.HasSuffix(m.Name, "资料.zip") && m.Path != "" {
				zipPath = m.Path
				return true
			}
		}
		return false
	}, "Bob 未收到文件夹压缩包")

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("收到的不是有效 zip: %v", err)
	}
	defer zr.Close()
	var (
		noteOK, dataOK bool
		linked         bool
	)
	for _, f := range zr.File {
		switch f.Name {
		case "项目资料/说明.txt":
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			noteOK = string(b) == note
		case "项目资料/子目录/数据.bin":
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			dataOK = bytes.Equal(b, big)
		case "项目资料/链接.txt":
			linked = true
		}
	}
	if !noteOK {
		t.Error("zip 内缺少内容正确的 项目资料/说明.txt")
	}
	if !dataOK {
		t.Error("zip 内缺少内容正确的 项目资料/子目录/数据.bin")
	}
	if linked {
		t.Error("符号链接不应被卷进压缩包")
	}
}

// TestSelfConnectRejected 连自己的 IP:端口应报错，且不产生联系人。
func TestSelfConnectRejected(t *testing.T) {
	h, _ := newTestHub(t)
	port, err := h.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Connect(fmt.Sprintf("127.0.0.1:%d", port), ""); err == nil {
		t.Fatal("连自己不应该成功")
	} else if !strings.Contains(err.Error(), "自己") {
		t.Fatalf("错误提示应说明是连自己: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	for _, c := range h.Store().ListContacts() {
		if c.FP == h.Fingerprint() {
			t.Fatalf("不应保存自己为联系人: %+v", c)
		}
	}
}

// TestRandomDeviceName 首次运行随机命名（不重复、不叫「我的设备」），
// 重开同一目录名字不变；改名后也持久化。
func TestRandomDeviceName(t *testing.T) {
	dir := t.TempDir()
	h1, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := NewHub(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if h1.Name() == "" || h1.Name() == "我的设备" || h2.Name() == "我的设备" {
		t.Fatalf("设备名应为随机生成: %q / %q", h1.Name(), h2.Name())
	}
	if h1.Name() == h2.Name() {
		t.Fatalf("两台设备的随机名不应相同: %q", h1.Name())
	}
	// 重开同一目录：名字保持。
	h3, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	if h3.Name() != h1.Name() {
		t.Fatalf("重开目录后设备名变了: %q -> %q", h1.Name(), h3.Name())
	}
	// 改名持久化。
	h3.SetName("信鸽工作站")
	h4, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	if h4.Name() != "信鸽工作站" {
		t.Fatalf("改名未持久化: %q", h4.Name())
	}
}
