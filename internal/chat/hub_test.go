package chat

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// TestStaleSessionCleanupNoFalseOffline 旧会话被新连接顶掉后，其清理不应
// 上报离线（否则交叉重连时界面会从在线误翻回离线）。
func TestStaleSessionCleanupNoFalseOffline(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	offline := 0
	bob.OnConnState = func(st ConnState) {
		if !st.Online {
			mu.Lock()
			offline++
			mu.Unlock()
		}
	}

	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), bob.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "首次上线")

	// 用第二条连接顶掉旧会话；旧会话的 readLoop 退出时不应上报离线。
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), bob.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "顶掉后仍应在线")
	time.Sleep(400 * time.Millisecond) // 等旧会话清理跑完

	mu.Lock()
	got := offline
	mu.Unlock()
	if got != 0 {
		t.Fatalf("旧会话清理不应上报离线，实际上报 %d 次", got)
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

// TestAutoReconnectAfterPeerRestart 复现用户场景：对方下线（进程重启）后重新上线，
// 本机应通过自动重连恢复会话、显示在线并能发消息，且不再弹同意请求。
func TestAutoReconnectAfterPeerRestart(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, bobDir := newTestHub(t)
	bobPort, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}

	// 首次配对：Alice 拨号 Bob，双方保存好友。
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", bobPort), bob.Fingerprint()); err != nil {
		t.Fatalf("首次连接失败: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { return alice.IsOnline(bob.Fingerprint()) }, "Alice 首次上线")

	// 验证 hello 交换了监听端口：双方通讯录都保存了带端口的可重连地址。
	for _, c := range alice.Store().ListContacts() {
		if c.FP == bob.Fingerprint() && c.Addr != net.JoinHostPort("127.0.0.1", fmt.Sprint(bobPort)) {
			t.Fatalf("Alice 保存的 Bob 地址应带监听端口，实际 %q", c.Addr)
		}
	}
	for _, c := range bob.Store().ListContacts() {
		if c.FP == alice.Fingerprint() && c.Addr == "" {
			t.Fatal("Bob 未保存 Alice 地址")
		}
	}

	// 模拟 Bob 进程退出：停监听 + 断开，Alice 侧应转为离线。
	bob.StopListen()
	bob.Disconnect(alice.Fingerprint())
	waitFor(t, 5*time.Second, func() bool { return !alice.IsOnline(bob.Fingerprint()) }, "Alice 未见 Bob 离线")

	// 模拟 Bob 用同一身份目录重启（指纹与好友关系都在），重新监听同一端口。
	bob2, err := NewHub(bobDir)
	if err != nil {
		t.Fatalf("Bob 重启失败: %v", err)
	}
	bob2.ConsentHook = nil // 走真实流程：已是好友应自动同意
	prompts := 0
	bob2.OnPairRequest = func(req PairRequest) { prompts++ }
	defer bob2.StopListen()
	if _, err := bob2.Listen(bobPort); err != nil {
		t.Fatalf("Bob 重启后监听失败: %v", err)
	}

	// Alice 开启自动重连（无需用户重新扫码输地址）。
	alice.StartAutoReconnect(150 * time.Millisecond)
	defer alice.StopAutoReconnect()

	waitFor(t, 10*time.Second, func() bool {
		return alice.IsOnline(bob.Fingerprint()) && bob2.IsOnline(alice.Fingerprint())
	}, "自动重连后双方未恢复在线")

	// 重连后能正常发消息。
	if _, err := alice.SendText(bob.Fingerprint(), "重连后依然可达"); err != nil {
		t.Fatalf("重连后 SendText 失败: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		for _, m := range bob2.Store().History(alice.Fingerprint(), 10) {
			if m.Dir == "in" && m.Text == "重连后依然可达" {
				return true
			}
		}
		return false
	}, "Bob 重启后未收到重连消息")

	time.Sleep(200 * time.Millisecond)
	if prompts != 0 {
		t.Fatalf("已是好友重连不应弹同意请求，弹了 %d 次", prompts)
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
	// 空子目录也应还原。
	if err := os.MkdirAll(filepath.Join(root, "空目录"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 符号链接应被跳过（Windows 上可能无权限创建，忽略失败）。
	_ = os.Symlink(filepath.Join(root, "说明.txt"), filepath.Join(root, "链接.txt"))

	if err := alice.SendFolder(bob.Fingerprint(), root); err != nil {
		t.Fatalf("SendFolder: %v", err)
	}
	var folderPath string
	waitFor(t, 10*time.Second, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 20) {
			if m.Dir == "in" && m.Kind == "folder" && m.Name == "项目资料" && m.Path != "" {
				folderPath = m.Path
				return true
			}
		}
		return false
	}, "Bob 未收到文件夹消息")

	// 按原目录结构还原，而不是 zip。
	if got, err := os.ReadFile(filepath.Join(folderPath, "说明.txt")); err != nil || string(got) != note {
		t.Errorf("说明.txt 内容不对: %q, err=%v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(folderPath, "子目录", "数据.bin")); err != nil || !bytes.Equal(got, big) {
		t.Errorf("子目录/数据.bin 内容不对: len=%d, err=%v", len(got), err)
	}
	if st, err := os.Stat(filepath.Join(folderPath, "空目录")); err != nil || !st.IsDir() {
		t.Errorf("空子目录未还原: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(folderPath, "链接.txt")); err == nil {
		t.Error("符号链接不应被传输")
	}
	if _, err := os.Stat(filepath.Join(folderPath, "项目资料.zip")); err == nil {
		t.Error("不应再生成 zip 文件")
	}

	// 同名再发一次：落盘名应带 .年月日时分秒 后缀，不覆盖前一次。
	if err := alice.SendFolder(bob.Fingerprint(), root); err != nil {
		t.Fatalf("第二次 SendFolder: %v", err)
	}
	var folderPath2 string
	waitFor(t, 10*time.Second, func() bool {
		msgs := bob.Store().History(alice.Fingerprint(), 20)
		if len(msgs) < 2 {
			return false
		}
		for _, m := range msgs {
			if m.Dir == "in" && m.Kind == "folder" && strings.HasPrefix(m.Name, "项目资料.") && m.Path != "" && m.Path != folderPath {
				folderPath2 = m.Path
				return true
			}
		}
		return false
	}, "同名文件夹应有时间戳后缀")
	if _, err := os.Stat(filepath.Join(folderPath2, "子目录", "数据.bin")); err != nil {
		t.Errorf("第二次接收的文件夹内容缺失: %v", err)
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
