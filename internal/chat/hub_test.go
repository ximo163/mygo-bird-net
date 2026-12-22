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
	"sync/atomic"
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
	t.Cleanup(h.Close)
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

// 回环集成测试的等待时限分三档。空载时这些条件几十毫秒到一两秒就满足，
// 但 CI 容器里测试常与打包等重负载并发——CPU 饥饿下每次 goroutine 调度、
// 每段 TLS/分块往返都被成倍拉长（issue #17：空载 ~8s 的整包在高负载下
// 跑过 316s）。时限的唯一职责是兜死锁，不是卡负载，所以一律按「负载下
// 也有余量」给足：放宽只影响真死锁的报错速度，不影响真实回归的检出。
const (
	waitQuick  = 30 * time.Second  // 状态翻转、握手、文本收发
	waitXfer   = 60 * time.Second  // 文件/文件夹传输完成
	waitResume = 120 * time.Second // 断点续传全链路（重连对账 + 多轮应答 + 大量分块）
)

// fastRelayTicks 把中继轮询/投递/退避的间隔换成毫秒级并注册恢复：
// 离线消息经中继送达的路径上间隔占主导（默认轮询 5s、退避封顶 30s），
// 不缩短的话留给负载抖动的余量全被固定间隔吃掉。必须在创建/配置 Hub
// （startRelayLoops 读取这些值）之前调用。
func fastRelayTicks(t *testing.T) {
	t.Helper()
	oldPoll, oldTick := relayPollInterval, relayOutboxTick
	oldMin, oldMax := relayBackoffMin, relayBackoffMax
	relayPollInterval, relayOutboxTick = 100*time.Millisecond, 100*time.Millisecond
	relayBackoffMin, relayBackoffMax = 50*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() {
		relayPollInterval, relayOutboxTick = oldPoll, oldTick
		relayBackoffMin, relayBackoffMax = oldMin, oldMax
	})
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
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "Bob 未见 Alice 上线")

	// 文本消息
	if _, err := alice.SendText(bob.Fingerprint(), "你好，BirdNet"); err != nil {
		t.Fatalf("SendText: %v", err)
	}
	var got []Msg
	waitFor(t, waitQuick, func() bool {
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
	waitFor(t, waitXfer, func() bool {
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
	waitFor(t, waitQuick, func() bool { return !alice.IsOnline(bob.Fingerprint()) }, "Alice 未见 Bob 离线")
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
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "首次上线")

	// 用第二条连接顶掉旧会话；旧会话的 readLoop 退出时不应上报离线。
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), bob.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "顶掉后仍应在线")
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
	t.Cleanup(bob.Close)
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
	t.Cleanup(h2.Close)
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
	t.Cleanup(h.Close)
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
	waitFor(t, waitQuick, func() bool {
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
	t.Cleanup(bob.Close)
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
	// 等连接确实进入等待同意状态再取消（对端已收到 hello、挂上同意请求）。
	// 固定 sleep 在 CPU 饥饿下可能还没轮到连接 goroutine 跑——提前取消会
	// 落空在 beginOutbound 之前，Connect 永远等不到答复，测试反而超时。
	waitFor(t, waitQuick, func() bool {
		bob.pendMu.Lock()
		defer bob.pendMu.Unlock()
		return len(bob.pending) > 0
	}, "连接未进入等待同意状态")
	alice.CancelConnect()
	close(release)
	select {
	case r := <-done:
		if r.err == nil || !strings.Contains(r.err.Error(), "取消") {
			t.Fatalf("取消后应返回取消错误, got: %v", r.err)
		}
	case <-time.After(waitQuick):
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
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "上线")

	// Bob 先给 Alice 设个备注，之后改名不应覆盖备注。设备注必须照生产
	// renameCurrent（actions.go）的形状写：取整条旧记录、只改 Alias 再
	// 写回——SaveContact 是整行 UPSERT、空值也覆盖，只带 FP/Alias 的
	// 写法会把握手落盘的可重连地址连同旧 AddedAt 一起抹掉（#33 rename
	// 帧、#37 Respond/connect 同族坑；本夹具原来正是这么写的，issue #42）。
	old, ok := contactOf(bob.Store(), alice.Fingerprint())
	if !ok {
		t.Fatal("配对后 Bob 通讯录里没有 Alice")
	}
	old.Alias = "老A"
	if err := bob.Store().SaveContact(old); err != nil {
		t.Fatalf("设置备注: %v", err)
	}

	// 夹具守卫（issue #42）：设备注不得顺手抹掉可重连地址——自动重连
	// 唯一依赖的持久化状态就是它。这句在旧夹具形状（只带 FP/Alias 的
	// 整行 UPSERT）下必须当场红：谁把写法改回去，报错就指向夹具本身，
	// 而不是等日后在这条测试上补重连断言时，才撞上「看起来毫无问题的
	// 夹具」的神秘失败。
	if got, _ := contactOf(bob.Store(), alice.Fingerprint()); got.Addr == "" {
		t.Fatalf("设备注夹具把 Bob 通讯录里 Alice 的可重连地址抹掉了: %+v", got)
	}

	alice.SetName("Alicia")
	waitFor(t, waitQuick, func() bool {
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
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "第一次上线")

	// 断开后取消同意钩子：已是好友的再次连接应自动同意，不再弹请求。
	alice.Disconnect(bob.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !bob.IsOnline(alice.Fingerprint()) }, "离线")
	bob.ConsentHook = nil
	prompts := 0
	bob.OnPairRequest = func(req PairRequest) { prompts++ }

	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), ""); err != nil {
		t.Fatalf("重连失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "重连上线")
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
	waitFor(t, waitQuick, func() bool { return alice.IsOnline(bob.Fingerprint()) }, "Alice 首次上线")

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
	bob.Close()
	bob.Disconnect(alice.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !alice.IsOnline(bob.Fingerprint()) }, "Alice 未见 Bob 离线")

	// 模拟 Bob 用同一身份目录重启（指纹与好友关系都在），重新监听同一端口。
	bob2, err := NewHub(bobDir)
	if err != nil {
		t.Fatalf("Bob 重启失败: %v", err)
	}
	bob2.ConsentHook = nil // 走真实流程：已是好友应自动同意
	prompts := 0
	bob2.OnPairRequest = func(req PairRequest) { prompts++ }
	defer bob2.Close()
	if _, err := bob2.Listen(bobPort); err != nil {
		t.Fatalf("Bob 重启后监听失败: %v", err)
	}

	// Alice 开启自动重连（无需用户重新扫码输地址）。
	alice.StartAutoReconnect(150 * time.Millisecond)
	defer alice.StopAutoReconnect()

	waitFor(t, waitXfer, func() bool {
		return alice.IsOnline(bob.Fingerprint()) && bob2.IsOnline(alice.Fingerprint())
	}, "自动重连后双方未恢复在线")

	// 重连后能正常发消息。
	if _, err := alice.SendText(bob.Fingerprint(), "重连后依然可达"); err != nil {
		t.Fatalf("重连后 SendText 失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool {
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

// TestRestartSameDirRestoresBothSides 是 issue #33 场景的对照组：A 退出应用后
// 在同一数据目录原地重启，只要通讯录地址完好，双向在线状态就该恢复，A 给 B
// 发消息也应走直连会话正常送达——不能落进离线路径报「没有对方的中继收件地址
// 或加密材料」（无中继部署下这句报错的前提正是 sessionOf==nil，即会话没恢复）。
// 本测试不含任何会破坏持久化状态的操作（main 上即应通过）：它钉住「重启 →
// 重连」机器本身无恙，从而把 TestRestartReconnectAfterRename 的失败隔离到
// 「改名抹掉了 contacts.addr」这一层。两侧接线与 app.go startListening 完全
// 一致：Listen(持久化端口) 成功后 AnnouncePort + StartAutoReconnect；配对完成
// 后没有 ConsentHook，重连必须走「已是好友自动同意」。
func TestRestartSameDirRestoresBothSides(t *testing.T) {
	alice, aliceDir := newTestHub(t)
	bob, _ := newTestHub(t)

	// wireApp 复刻 app.go startListening 的启动顺序：监听 → 持久化端口 →
	// 广播地址 → 启动自动重连。
	wireApp := func(h *Hub) int {
		port := h.Settings().ListenPort
		if port <= 0 {
			t.Fatalf("监听端口未持久化")
		}
		got, err := h.Listen(port)
		if err != nil {
			t.Fatalf("Listen: %v", err)
		}
		if s := h.Settings(); s.ListenPort != got {
			s.ListenPort = got
			if err := h.SaveSettings(s); err != nil {
				t.Fatalf("SaveSettings: %v", err)
			}
		}
		h.AnnouncePort()
		h.StartAutoReconnect(100 * time.Millisecond)
		return got
	}

	// 双方首次启动：各自监听并持久化端口（此处随机端口，与固定端口同语义）。
	if _, err := alice.Listen(0); err != nil {
		t.Fatalf("Alice Listen: %v", err)
	}
	if err := alice.SaveSettings(Settings{ConflictPolicy: ConflictSuffix, ListenPort: alice.Listening()}); err != nil {
		t.Fatalf("Alice SaveSettings: %v", err)
	}
	if _, err := bob.Listen(0); err != nil {
		t.Fatalf("Bob Listen: %v", err)
	}
	if err := bob.SaveSettings(Settings{ConflictPolicy: ConflictSuffix, ListenPort: bob.Listening()}); err != nil {
		t.Fatalf("Bob SaveSettings: %v", err)
	}
	alice.AnnouncePort()
	bob.AnnouncePort()
	alice.StartAutoReconnect(100 * time.Millisecond)
	bob.StartAutoReconnect(100 * time.Millisecond)

	// 首次配对：Alice 扫 Bob 的二维码拨号（hello 带上各自的监听端口）。
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", bob.Listening()), bob.Fingerprint()); err != nil {
		t.Fatalf("首次连接失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool {
		return alice.IsOnline(bob.Fingerprint()) && bob.IsOnline(alice.Fingerprint())
	}, "首次配对后双方应在线")

	// 双方保存的可重连地址必须带端口（自动重连只认 ip:port）。
	for _, c := range alice.Store().ListContacts() {
		if c.FP == bob.Fingerprint() && !strings.Contains(c.Addr, ":") {
			t.Fatalf("Alice 保存的 Bob 地址不带端口: %q", c.Addr)
		}
	}
	for _, c := range bob.Store().ListContacts() {
		if c.FP == alice.Fingerprint() && !strings.Contains(c.Addr, ":") {
			t.Fatalf("Bob 保存的 Alice 地址不带端口: %q", c.Addr)
		}
	}

	// 配对完成后按真实应用运行：没有 ConsentHook，重连只能走好友自动同意。
	var prompts atomic.Int32
	alice.ConsentHook = nil
	bob.ConsentHook = nil
	countPrompt := func(PairRequest) { prompts.Add(1) }
	alice.OnPairRequest = countPrompt
	bob.OnPairRequest = countPrompt

	// 模拟 A 退出应用：停监听/关库（进程退出）并断开会话连接（socket 随进程消亡）。
	alice.Close()
	alice.Disconnect(bob.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !bob.IsOnline(alice.Fingerprint()) }, "B 侧应看到 A 离线")

	// A 原地重启：同一数据目录、同一持久化端口，接线同 app.startListening。
	alice2, err := NewHub(aliceDir)
	if err != nil {
		t.Fatalf("A 重启失败: %v", err)
	}
	defer alice2.Close()
	alice2.ConsentHook = nil
	alice2.OnPairRequest = countPrompt
	wireApp(alice2)

	// 缺陷一：双向在线状态都应恢复（B 侧显示 A 在线；A 侧显示 B 在线）。
	waitFor(t, waitXfer, func() bool {
		return alice2.IsOnline(bob.Fingerprint()) && bob.IsOnline(alice2.Fingerprint())
	}, "A 重启后双向在线状态未恢复")

	// 缺陷二：A 给 B 发消息应走直连会话正常送达；会话缺失时这里会报
	// 「没有对方的中继收件地址或加密材料」——正是 issue 的第二个症状。
	if _, err := alice2.SendText(bob.Fingerprint(), "重启后第一条"); err != nil {
		t.Fatalf("重启后 A 发消息失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 10) {
			if m.Dir == "in" && m.Text == "重启后第一条" {
				return true
			}
		}
		return false
	}, "B 未收到重启后 A 发的直连消息")

	// 反向同样应恢复：B 给 A 发消息。
	if _, err := bob.SendText(alice.Fingerprint(), "欢迎回来"); err != nil {
		t.Fatalf("重启后 B 发消息失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool {
		for _, m := range alice2.Store().History(bob.Fingerprint(), 10) {
			if m.Dir == "in" && m.Text == "欢迎回来" {
				return true
			}
		}
		return false
	}, "A 未收到重启后 B 发的直连消息")

	if n := prompts.Load(); n != 0 {
		t.Fatalf("好友重连不应弹同意请求，弹了 %d 次", n)
	}
}

// TestRestartReconnectAfterRename 复现 issue #33 的根因：对端改设备名时，本机
// 处理 rename 帧曾用只有 Name 的联系人记录整行 UPSERT，把通讯录里唯一持久化的
// 可重连地址 contacts.addr 抹成空。改名当下双方在线、消息照常（活动会话不依赖
// 地址），坏处要等下次重启才爆发：自动重连与 AnnouncePort 都跳过空地址联系人，
// 双方谁也拨不出谁——A 重启后 B 看不到 A、A 也看不到 B，双向在线状态永远卡死
// （缺陷一）；给对方发消息因没有活动会话落进离线路径，无中继部署下报「没有对方
// 的中继收件地址或加密材料」（缺陷二，缺陷一的下游症状）。两侧都改过名 → 两侧
// 通讯录地址都被抹，正是双向同时卡死的路径；只一侧被抹本可由另一侧拨号自愈。
// 修复后改名只更新 Name，地址保留，重启即恢复直连。
func TestRestartReconnectAfterRename(t *testing.T) {
	alice, aliceDir := newTestHub(t)
	bob, _ := newTestHub(t)

	// wireApp 复刻 app.go startListening 的启动顺序：监听 → 持久化端口 →
	// 广播地址 → 启动自动重连。
	wireApp := func(h *Hub) int {
		port := h.Settings().ListenPort
		if port <= 0 {
			t.Fatalf("监听端口未持久化")
		}
		got, err := h.Listen(port)
		if err != nil {
			t.Fatalf("Listen: %v", err)
		}
		if s := h.Settings(); s.ListenPort != got {
			s.ListenPort = got
			if err := h.SaveSettings(s); err != nil {
				t.Fatalf("SaveSettings: %v", err)
			}
		}
		h.AnnouncePort()
		h.StartAutoReconnect(100 * time.Millisecond)
		return got
	}

	addrOf := func(store *Store, fp string) string {
		for _, c := range store.ListContacts() {
			if c.FP == fp {
				return c.Addr
			}
		}
		return ""
	}
	nameOf := func(store *Store, fp string) string {
		for _, c := range store.ListContacts() {
			if c.FP == fp {
				return c.Name
			}
		}
		return ""
	}

	// 双方首次启动：监听并持久化端口，之后按真实应用广播地址、启动自动重连。
	for _, h := range []*Hub{alice, bob} {
		if _, err := h.Listen(0); err != nil {
			t.Fatalf("Listen: %v", err)
		}
		if err := h.SaveSettings(Settings{ConflictPolicy: ConflictSuffix, ListenPort: h.Listening()}); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}
		h.AnnouncePort()
		h.StartAutoReconnect(100 * time.Millisecond)
	}

	// 首次配对：Alice 扫 Bob 的二维码拨号，双方保存带端口的可重连地址。
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", bob.Listening()), bob.Fingerprint()); err != nil {
		t.Fatalf("首次连接失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool {
		return alice.IsOnline(bob.Fingerprint()) && bob.IsOnline(alice.Fingerprint())
	}, "首次配对后双方应在线")
	if a := addrOf(alice.Store(), bob.Fingerprint()); !strings.Contains(a, ":") {
		t.Fatalf("Alice 保存的 Bob 地址不带端口: %q", a)
	}
	if a := addrOf(bob.Store(), alice.Fingerprint()); !strings.Contains(a, ":") {
		t.Fatalf("Bob 保存的 Alice 地址不带端口: %q", a)
	}

	// 双方各自改设备名（对应数据目录里早前会话留下的改名），等改名帧到达对端。
	alice.SetName("A 的台式机")
	bob.SetName("B 的笔记本")
	waitFor(t, waitQuick, func() bool {
		return nameOf(alice.Store(), bob.Fingerprint()) == "B 的笔记本" &&
			nameOf(bob.Store(), alice.Fingerprint()) == "A 的台式机"
	}, "改名帧未到达对端")

	// 核心回归点：改名只许更新 Name，绝不能抹掉通讯录里的可重连地址——
	// 它是自动重连唯一依赖的持久化状态，抹掉后重启双方永远拨不出对方。
	if a := addrOf(alice.Store(), bob.Fingerprint()); !strings.Contains(a, ":") {
		t.Fatalf("Alice 通讯录里 Bob 的可重连地址被 Bob 改名抹掉: %q", a)
	}
	if a := addrOf(bob.Store(), alice.Fingerprint()); !strings.Contains(a, ":") {
		t.Fatalf("Bob 通讯录里 Alice 的可重连地址被 Alice 改名抹掉: %q", a)
	}

	// 之后进入 issue 的字面场景：A 下线退出，B 正确看到 A 离线。
	var prompts atomic.Int32
	alice.ConsentHook = nil
	bob.ConsentHook = nil
	countPrompt := func(PairRequest) { prompts.Add(1) }
	alice.OnPairRequest = countPrompt
	bob.OnPairRequest = countPrompt

	alice.Close()
	alice.Disconnect(bob.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !bob.IsOnline(alice.Fingerprint()) }, "B 侧应看到 A 离线")

	// A 同目录原地重启，接线同 app.startListening。
	alice2, err := NewHub(aliceDir)
	if err != nil {
		t.Fatalf("A 重启失败: %v", err)
	}
	defer alice2.Close()
	alice2.ConsentHook = nil
	alice2.OnPairRequest = countPrompt
	wireApp(alice2)

	// 缺陷一：双向在线状态都应恢复。
	waitFor(t, waitXfer, func() bool {
		return alice2.IsOnline(bob.Fingerprint()) && bob.IsOnline(alice2.Fingerprint())
	}, "A 改名后重启，双向在线状态未恢复")

	// 缺陷二：A 给 B 发消息应走直连会话送达——会话没恢复时才会报
	// 「没有对方的中继收件地址或加密材料」（issue 的第二个症状）。
	if _, err := alice2.SendText(bob.Fingerprint(), "重启后第一条"); err != nil {
		t.Fatalf("重启后 A 发消息失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 10) {
			if m.Dir == "in" && m.Text == "重启后第一条" {
				return true
			}
		}
		return false
	}, "B 未收到重启后 A 发的直连消息")

	// 反向：B 给 A 发消息同样应直连送达。
	if _, err := bob.SendText(alice.Fingerprint(), "欢迎回来"); err != nil {
		t.Fatalf("重启后 B 发消息失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool {
		for _, m := range alice2.Store().History(bob.Fingerprint(), 10) {
			if m.Dir == "in" && m.Text == "欢迎回来" {
				return true
			}
		}
		return false
	}, "A 未收到重启后 B 发的直连消息")

	if n := prompts.Load(); n != 0 {
		t.Fatalf("好友重连不应弹同意请求，弹了 %d 次", n)
	}
}

// contactOf 取通讯录里某指纹的联系人记录。
func contactOf(store *Store, fp string) (Contact, bool) {
	for _, c := range store.ListContacts() {
		if c.FP == fp {
			return c, true
		}
	}
	return Contact{}, false
}

// addedAtSentinel 模拟「很久以前加的好友」：SaveContact 只在 AddedAt 为空时
// 填当前时间、显式值原样落盘，把记录改写成这个哨兵时间再重连，重连路径有没有
// 把加好友时间带回原值一比就见分晓。
const addedAtSentinel = "2020-01-01T00:00:00Z"

// TestRespondKeepsAddedAtOnReconnect 是 issue #37 的同意入册路径守卫：已是好友
// 的对端重新拨进来时，入站自动同意走 Respond，那里保存联系人只带回了
// Name/Alias——而 SaveContact 是整行 UPSERT、见空值就填当前时间，老好友每
// 重连一次「加好友时间」AddedAt 就被重置成本次连接时间（与 #33 rename 抹
// addr 同族：更新个别字段的路径必须带回其余持久化字段）。把 Bob 侧记录改写
// 成哨兵时间再让 Alice 重拨，重连后必须仍是哨兵值。
func TestRespondKeepsAddedAtOnReconnect(t *testing.T) {
	alice, bob := connectedHubs(t)
	port := bob.Listening()

	old, ok := contactOf(bob.Store(), alice.Fingerprint())
	if !ok {
		t.Fatal("配对后 Bob 通讯录里没有 Alice")
	}
	old.AddedAt = addedAtSentinel
	if err := bob.Store().SaveContact(old); err != nil {
		t.Fatalf("改写 AddedAt: %v", err)
	}

	// 断开后重拨：Bob 侧已是好友，入站自动同意重新走 Respond 保存联系人。
	alice.Disconnect(bob.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !bob.IsOnline(alice.Fingerprint()) }, "Bob 侧应看到 Alice 离线")
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), bob.Fingerprint()); err != nil {
		t.Fatalf("重连失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "重连上线")

	// 核心回归点：同意入册不得改写加好友时间（Respond 里保存联系人先于
	// registerSession，见到上线即已落盘）。
	got, ok := contactOf(bob.Store(), alice.Fingerprint())
	if !ok {
		t.Fatal("重连后 Bob 通讯录里没有 Alice")
	}
	if got.AddedAt != addedAtSentinel {
		t.Fatalf("同意入册路径重连把加好友时间重置了: AddedAt=%q，应保持哨兵值 %q", got.AddedAt, addedAtSentinel)
	}
}

// TestConnectKeepsAddedAtOnReconnect 是 issue #37 的拨号路径守卫：已有联系人
// 重新拨号时，connect 保存联系人同样只带回了 Name/Alias，拨号方通讯录里的
// 「加好友时间」每次重连都被 SaveContact 填成当前时间。把 Alice 侧记录改写
// 成哨兵时间再重拨，重连后必须仍是哨兵值。
func TestConnectKeepsAddedAtOnReconnect(t *testing.T) {
	alice, bob := connectedHubs(t)
	port := bob.Listening()

	old, ok := contactOf(alice.Store(), bob.Fingerprint())
	if !ok {
		t.Fatal("配对后 Alice 通讯录里没有 Bob")
	}
	old.AddedAt = addedAtSentinel
	if err := alice.Store().SaveContact(old); err != nil {
		t.Fatalf("改写 AddedAt: %v", err)
	}

	// 断开后 Alice 重新拨号（主动重连走 connect）。
	alice.Disconnect(bob.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !alice.IsOnline(bob.Fingerprint()) }, "Alice 侧应看到 Bob 离线")
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), bob.Fingerprint()); err != nil {
		t.Fatalf("重连失败: %v", err)
	}

	// 核心回归点：connect 里保存联系人先于返回，Connect 返回即可断言。
	got, ok := contactOf(alice.Store(), bob.Fingerprint())
	if !ok {
		t.Fatal("重连后 Alice 通讯录里没有 Bob")
	}
	if got.AddedAt != addedAtSentinel {
		t.Fatalf("拨号路径重连把加好友时间重置了: AddedAt=%q，应保持哨兵值 %q", got.AddedAt, addedAtSentinel)
	}
}

// TestReconnectStopsOnFingerprintChange 同一 IP/端口出现新身份时：
// 后台自动重连撞上指纹不匹配，必须停止对该联系人的反复拨号并提示用户
// 重新确认（不静默重试，更不静默信任新身份）；原联系人记录保留待确认。
func TestReconnectStopsOnFingerprintChange(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	bobPort, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", bobPort), bob.Fingerprint()); err != nil {
		t.Fatalf("首次连接失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool { return alice.IsOnline(bob.Fingerprint()) }, "首次上线")

	// Bob「关机」，同一端口换一个全新身份的设备上线（相当于重装/换机）。
	bobFP := bob.Fingerprint()
	bob.Close()
	bob.Disconnect(alice.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !alice.IsOnline(bobFP) }, "未见离线")
	newcomer, _ := newTestHub(t)
	if newcomer.Fingerprint() == bobFP {
		t.Fatal("新身份竟与旧指纹相同")
	}
	if _, err := newcomer.Listen(bobPort); err != nil {
		t.Fatalf("新设备监听失败: %v", err)
	}

	// 自动重连撞上指纹不匹配：应提示一次重新确认，然后停止拨号。
	var mu sync.Mutex
	var notices []string
	alice.OnNotice = func(text string) {
		mu.Lock()
		notices = append(notices, text)
		mu.Unlock()
	}
	alice.StartAutoReconnect(100 * time.Millisecond)
	defer alice.StopAutoReconnect()

	waitFor(t, waitXfer, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, n := range notices {
			if strings.Contains(n, "指纹不匹配") {
				return true
			}
		}
		return false
	}, "新身份出现时应提示重新确认")

	// 静止等待多个重连周期：提示只来一次，说明已经停止反复拨号；
	// 伪造身份的设备绝不能被当成旧好友建立会话。
	time.Sleep(700 * time.Millisecond)
	mu.Lock()
	hits := 0
	for _, n := range notices {
		if strings.Contains(n, "指纹不匹配") {
			hits++
		}
	}
	mu.Unlock()
	if hits != 1 {
		t.Fatalf("停连提示应恰好一次（重复拨号会反复提示），实际 %d 次", hits)
	}
	if alice.IsOnline(bobFP) {
		t.Fatal("绝不能与新身份建立旧指纹的会话")
	}
	found := false
	for _, c := range alice.Store().ListContacts() {
		if c.FP == bobFP {
			found = true
		}
	}
	if !found {
		t.Fatal("原联系人应保留，等待用户重新确认或删除")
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
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "上线")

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
	waitFor(t, waitXfer, func() bool {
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
	waitFor(t, waitXfer, func() bool {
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
	defer h1.Close()
	h2, err := NewHub(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close()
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
	defer h3.Close()
	if h3.Name() != h1.Name() {
		t.Fatalf("重开目录后设备名变了: %q -> %q", h1.Name(), h3.Name())
	}
	// 改名持久化。
	h3.SetName("信鸽工作站")
	h4, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h4.Close()
	if h4.Name() != "信鸽工作站" {
		t.Fatalf("改名未持久化: %q", h4.Name())
	}
}

// connectedHubs 建一对已连接、自动同意的枢纽。
func connectedHubs(t *testing.T) (*Hub, *Hub) {
	t.Helper()
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), bob.Fingerprint()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "上线")
	return alice, bob
}

// TestDiskFullRejectsWholeFolder 空间不足时接收方整包拒绝：发送方报错，
// 接收方连根目录都不建，绝不留一半文件。
func TestDiskFullRejectsWholeFolder(t *testing.T) {
	alice, bob := connectedHubs(t)

	dir := filepath.Join(t.TempDir(), "大资料")
	if err := os.MkdirAll(filepath.Join(dir, "子目录"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "子目录", "a.bin"), bytes.Repeat([]byte{3}, 8192), 0o600); err != nil {
		t.Fatal(err)
	}

	old := diskFree
	diskFree = func(string) int64 { return 1024 }
	defer func() { diskFree = old }()

	before, _ := os.ReadDir(bob.Store().DownloadsDir())
	if err := alice.SendFolder(bob.Fingerprint(), dir); err == nil || !strings.Contains(err.Error(), "空间不足") {
		t.Fatalf("空间不足时应整包拒绝，得到 err=%v", err)
	}
	time.Sleep(200 * time.Millisecond)
	after, _ := os.ReadDir(bob.Store().DownloadsDir())
	if len(after) != len(before) {
		t.Fatalf("被拒绝后不应留下任何目录/文件：before=%d after=%d", len(before), len(after))
	}
}

// TestFileResume 半成品文件保留下来后，重传只补缺口且覆盖原路径。
func TestFileResume(t *testing.T) {
	alice, bob := connectedHubs(t)

	payload := bytes.Repeat([]byte("birdnet-resume-"), 20000) // ~280 KB，跨多个分块
	src := filepath.Join(t.TempDir(), "续传.bin")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(bob.Store().DownloadsDir(), "续传.bin")
	half := len(payload) / 3
	if err := os.WriteFile(target, payload[:half], 0o600); err != nil {
		t.Fatal(err)
	}

	if err := bob.SaveSettings(Settings{ConflictPolicy: ConflictAsk}); err != nil {
		t.Fatal(err)
	}
	bob.OnConflict = func(req ConflictRequest) ConflictDecision {
		return ConflictDecision{Action: "resume"}
	}

	if err := alice.SendFile(bob.Fingerprint(), src); err != nil {
		t.Fatalf("续传失败: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		got, err := os.ReadFile(target)
		return err == nil && bytes.Equal(got, payload)
	}, "续传后文件应完整")

	// 不能另存成「续传 (1).bin」，必须复用原路径，也没有多余文件。
	entries, _ := os.ReadDir(bob.Store().DownloadsDir())
	if len(entries) != 1 || entries[0].Name() != "续传.bin" {
		t.Fatalf("续传不应另存或改动其它文件: %+v", entries)
	}
}

// TestResumeWrongPrefixFallsBackToFull 对端同名文件只是碰巧一样长、内容不同，
// 前缀校验失败要退回全量发送，不能续出错内容。
func TestResumeWrongPrefixFallsBackToFull(t *testing.T) {
	alice, bob := connectedHubs(t)
	payload := bytes.Repeat([]byte{9}, 200*1024)
	src := filepath.Join(t.TempDir(), "校验.bin")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(bob.Store().DownloadsDir(), "校验.bin")
	if err := os.WriteFile(target, bytes.Repeat([]byte{1}, len(payload)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bob.SaveSettings(Settings{ConflictPolicy: ConflictAsk}); err != nil {
		t.Fatal(err)
	}
	bob.OnConflict = func(ConflictRequest) ConflictDecision { return ConflictDecision{Action: "resume"} }

	if err := alice.SendFile(bob.Fingerprint(), src); err != nil {
		t.Fatalf("发送失败: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		got, err := os.ReadFile(target)
		return err == nil && bytes.Equal(got, payload)
	}, "前缀不一致应全量覆盖为标准内容")
}

// TestOverwriteReusesIdenticalFile 选「覆盖」时，同目录已有完全相同的文件
// 直接复用：原文件不被改写（mtime 不变），也没有多出副本。
func TestOverwriteReusesIdenticalFile(t *testing.T) {
	alice, bob := connectedHubs(t)
	payload := bytes.Repeat([]byte("same"), 4096)
	src := filepath.Join(t.TempDir(), "相同.bin")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(bob.Store().DownloadsDir(), "相同.bin")
	if err := os.WriteFile(target, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := bob.SaveSettings(Settings{ConflictPolicy: ConflictAsk}); err != nil {
		t.Fatal(err)
	}
	bob.OnConflict = func(ConflictRequest) ConflictDecision { return ConflictDecision{Action: "overwrite"} }

	if err := alice.SendFile(bob.Fingerprint(), src); err != nil {
		t.Fatalf("复用发送失败: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		return len(bob.Store().History(alice.Fingerprint(), 10)) >= 1
	}, "应有接收记录")
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("内容相同的文件被重写了，应该直接复用")
	}
	entries, _ := os.ReadDir(bob.Store().DownloadsDir())
	if len(entries) != 1 || entries[0].Name() != "相同.bin" {
		t.Fatalf("复用不应另存副本: %+v", entries)
	}
}

// TestAskNewSuffixKeepsOriginal 选「新尾缀」时原文件保留，另存一份带后缀的。
func TestAskNewSuffixKeepsOriginal(t *testing.T) {
	alice, bob := connectedHubs(t)
	payload := []byte("new suffix please")
	src := filepath.Join(t.TempDir(), "另存.txt")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(bob.Store().DownloadsDir(), "另存.txt")
	if err := os.WriteFile(target, []byte("old content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := bob.SaveSettings(Settings{ConflictPolicy: ConflictAsk}); err != nil {
		t.Fatal(err)
	}
	bob.OnConflict = func(ConflictRequest) ConflictDecision { return ConflictDecision{Action: "suffix"} }

	if err := alice.SendFile(bob.Fingerprint(), src); err != nil {
		t.Fatalf("发送失败: %v", err)
	}
	var saved string
	waitFor(t, waitXfer, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 10) {
			if m.Dir == "in" && m.Kind == "file" && m.Path != target {
				saved = m.Path
				return true
			}
		}
		return false
	}, "应另存为新文件")
	if got, err := os.ReadFile(saved); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("另存内容不对: %q err=%v", got, err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "old content" {
		t.Fatalf("原文件被改动: %q err=%v", got, err)
	}
}

// TestFolderOverwriteReuseKeepsExtraFiles 文件夹选「覆盖」时：整个文件夹
// 只问一次；同目录里内容相同的文件直接复用（mtime 不变），多余文件保留。
func TestFolderOverwriteReuseKeepsExtraFiles(t *testing.T) {
	alice, bob := connectedHubs(t)

	root := filepath.Join(t.TempDir(), "项目资料")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	same := []byte("this file is identical on both sides")
	if err := os.WriteFile(filepath.Join(root, "相同.txt"), same, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "新文件.txt"), []byte("new one"), 0o600); err != nil {
		t.Fatal(err)
	}

	existing := filepath.Join(bob.Store().DownloadsDir(), "项目资料")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	samePath := filepath.Join(existing, "相同.txt")
	if err := os.WriteFile(samePath, same, 0o600); err != nil {
		t.Fatal(err)
	}
	extraPath := filepath.Join(existing, "多余.txt")
	if err := os.WriteFile(extraPath, []byte("do not delete me"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(samePath)

	if err := bob.SaveSettings(Settings{ConflictPolicy: ConflictAsk}); err != nil {
		t.Fatal(err)
	}
	var asks atomic.Int32
	bob.OnConflict = func(req ConflictRequest) ConflictDecision {
		asks.Add(1)
		if !req.Folder {
			t.Error("文件夹传输不应逐文件弹窗")
		}
		return ConflictDecision{Action: "overwrite"}
	}

	if err := alice.SendFolder(bob.Fingerprint(), root); err != nil {
		t.Fatalf("发送文件夹失败: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		_, err := os.Stat(filepath.Join(existing, "新文件.txt"))
		return err == nil
	}, "新文件应送达原文件夹")

	if asks.Load() != 1 {
		t.Fatalf("整个文件夹应只问一次，实际 %d 次", asks.Load())
	}
	after, _ := os.Stat(samePath)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("相同的文件应直接复用，不应重写")
	}
	if got, err := os.ReadFile(extraPath); err != nil || string(got) != "do not delete me" {
		t.Errorf("对端多余文件被改动/清理: %q err=%v", got, err)
	}
	entries, _ := os.ReadDir(bob.Store().DownloadsDir())
	if len(entries) != 1 || entries[0].Name() != "项目资料" {
		t.Fatalf("覆盖不应新建带后缀的文件夹: %+v", entries)
	}
}

// TestSettingsPersist 同名策略写入 settings.json 后重开仍在。
func TestSettingsPersist(t *testing.T) {
	dir := t.TempDir()
	h, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if h.Settings().ConflictPolicy != ConflictSuffix {
		t.Fatalf("默认应为自动加尾缀: %+v", h.Settings())
	}
	if err := h.SaveSettings(Settings{ConflictPolicy: ConflictAsk}); err != nil {
		t.Fatal(err)
	}
	h2, err := NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close()
	if h2.Settings().ConflictPolicy != ConflictAsk {
		t.Fatalf("设置未持久化: %+v", h2.Settings())
	}
}

// TestAddrUpdateOnPortChange 验证：本机换端口后主动通知在线好友，好友通讯录
// 里保存的本机地址更新为新端口（无需重新握手/重新加好友）。
func TestAddrUpdateOnPortChange(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	bobPort, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}

	// 首次配对。
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", bobPort), bob.Fingerprint()); err != nil {
		t.Fatalf("首次连接失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool { return alice.IsOnline(bob.Fingerprint()) }, "Alice 首次上线")

	// Alice 换到新端口（旧会话不受影响，仍是活动的）。
	aliceOldPort := alice.Listening()
	newPort, err := alice.Relisten(0)
	if err != nil {
		t.Fatal(err)
	}
	if newPort == aliceOldPort {
		t.Fatal("换端口后端口没变（随机端口撞车，重试即可）")
	}

	// 换端口后主动通知好友（应用层 changePort 会做这一步）。
	alice.AnnouncePort()

	// Bob 通讯录里 Alice 的地址应更新为新端口。
	want := net.JoinHostPort("127.0.0.1", fmt.Sprint(newPort))
	waitFor(t, waitQuick, func() bool {
		for _, c := range bob.Store().ListContacts() {
			if c.FP == alice.Fingerprint() && c.Addr == want {
				return true
			}
		}
		return false
	}, "Bob 通讯录里 Alice 的地址未更新为新端口")
}

// TestRelistenKeepsOldOnFailure 验证：新端口被占用时 Relisten 失败，且旧的
// 监听与旧会话都不受影响（避免"改端口改到没服务"）。
func TestRelistenKeepsOldOnFailure(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)

	occupied, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	oldPort, err := alice.Listen(0)
	if err != nil {
		t.Fatal(err)
	}

	// 尝试把 Alice 换到被 Bob 占用的端口：应失败。
	if _, err := alice.Relisten(occupied); err == nil {
		t.Fatal("换到被占用端口应失败")
	}
	// 旧监听仍在：地址没变。
	if alice.Listening() != oldPort {
		t.Fatalf("失败后端口应保持 %d，实际 %d", oldPort, alice.Listening())
	}
	// 旧监听确实还能接受连接：用第三方 hub 拨号应能握手成功。
	carol, _ := newTestHub(t)
	if _, err := carol.Connect(fmt.Sprintf("127.0.0.1:%d", oldPort), alice.Fingerprint()); err != nil {
		t.Fatalf("失败换端口后旧监听应仍可用: %v", err)
	}
}

// TestReadReceipt 验证已读回执链路：Alice 发文本（带 ID）→ Bob 收到 →
// Bob 查看后 SendRead → Alice 的聊天记录被标成已读（单对钩→双对钩）。
func TestReadReceipt(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	bobPort, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", bobPort), bob.Fingerprint()); err != nil {
		t.Fatalf("连接失败: %v", err)
	}
	waitFor(t, waitQuick, func() bool { return alice.IsOnline(bob.Fingerprint()) }, "连接未建立")

	m, err := alice.SendText(bob.Fingerprint(), "看看这条")
	if err != nil {
		t.Fatal(err)
	}
	if m.ID == "" {
		t.Fatal("发出的消息应带 ID（回执对账用）")
	}

	// Bob 收到同一 ID 的消息。
	waitFor(t, waitQuick, func() bool {
		for _, mm := range bob.Store().History(alice.Fingerprint(), 10) {
			if mm.Dir == "in" && mm.ID == m.ID {
				return true
			}
		}
		return false
	}, "Bob 未收到带 ID 的消息")

	// Bob 回执已读；Alice 的记录应标成 Read。
	bob.SendRead(alice.Fingerprint(), []string{m.ID})
	waitFor(t, waitQuick, func() bool {
		for _, mm := range alice.Store().History(bob.Fingerprint(), 10) {
			if mm.ID == m.ID && mm.Read {
				return true
			}
		}
		return false
	}, "Alice 的消息未被标记已读")

	// 已读状态应持久化：重开 store 还在。
	alice2, err := NewStore(alice.Store().BaseDir(), alice.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	defer alice2.Close()
	found := false
	for _, mm := range alice2.History(bob.Fingerprint(), 10) {
		if mm.ID == m.ID {
			found = mm.Read
		}
	}
	if !found {
		t.Error("已读状态未持久化")
	}
}

// TestUnreadCounter 未读计数：累加、清零、重启仍在；删除联系人一并清掉。
func TestUnreadCounter(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir, "owner-fp-unread-test")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fp := "abc123"
	s.BumpUnread(fp)
	s.BumpUnread(fp)
	if s.Unread(fp) != 2 {
		t.Fatalf("未读计数应为 2，实际 %d", s.Unread(fp))
	}
	// 重开仍在（持久化）。
	s2, err := NewStore(dir, "owner-fp-unread-test")
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Unread(fp) != 2 {
		t.Fatalf("重启后未读计数丢失: %d", s2.Unread(fp))
	}
	s2.ClearUnread(fp)
	if s2.Unread(fp) != 0 {
		t.Fatal("清零失败")
	}
	// 再重开确认清零也持久化。
	s3, _ := NewStore(dir, "owner-fp-unread-test")
	defer s3.Close()
	if s3.Unread(fp) != 0 {
		t.Fatal("清零未持久化")
	}
}

// TestSendPendingEvents 发出的文件/文件夹在预检通过后立即产生一条
// Pending 占位消息（仅 UI），完成后按同一 ID 发正式消息；占位不落盘。
func TestSendPendingEvents(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), ""); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "上线")

	var mu sync.Mutex
	var events []Msg
	alice.OnMsg = func(ev MsgEvent) {
		mu.Lock()
		defer mu.Unlock()
		if ev.FP == bob.Fingerprint() {
			events = append(events, ev.Msg)
		}
	}

	src := filepath.Join(t.TempDir(), "待传文件夹")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := alice.SendFolder(bob.Fingerprint(), src); err != nil {
		t.Fatalf("SendFolder: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(events) >= 2
	}, "占位与完成消息")

	mu.Lock()
	defer mu.Unlock()
	first, last := events[0], events[len(events)-1]
	if first.ID == "" || first.ID != last.ID {
		t.Errorf("占位与正式消息 ID 应一致: %q vs %q", first.ID, last.ID)
	}
	if !first.Pending || first.Failed {
		t.Errorf("第一条应是 Pending 占位: %+v", first)
	}
	if last.Pending || last.Failed {
		t.Errorf("最后一条应是正式消息: %+v", last)
	}
	if last.Kind != "folder" || last.Name != "待传文件夹" {
		t.Errorf("正式消息应是文件夹: %+v", last)
	}
	// 占位不落盘：发送方历史里只有一个正式记录。
	n := 0
	for _, m := range alice.Store().History(bob.Fingerprint(), 50) {
		if m.Kind == "folder" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("发送方历史应有 1 条文件夹记录，实际 %d", n)
	}
}

// TestHiddenFolderNameKept 点开头的名字（.cargo、.gitignore）是合法名称，
// 传输后应保留原名，而不是回退成「文件夹」/「未命名文件」。
func TestHiddenFolderNameKept(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), ""); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "上线")

	root := filepath.Join(t.TempDir(), ".cargo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte("[registry]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := alice.SendFolder(bob.Fingerprint(), root); err != nil {
		t.Fatalf("SendFolder: %v", err)
	}
	var got Msg
	waitFor(t, waitXfer, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 20) {
			if m.Dir == "in" && m.Kind == "folder" && m.Path != "" {
				got = m
				return true
			}
		}
		return false
	}, "Bob 未收到文件夹消息")
	if got.Name != ".cargo" {
		t.Errorf("文件夹名应保留为 .cargo，实际 %q", got.Name)
	}
	if filepathBase(got.Path) != ".cargo" {
		t.Errorf("落盘目录名应为 .cargo，实际 %q", filepathBase(got.Path))
	}
	if data, err := os.ReadFile(filepath.Join(got.Path, ".gitignore")); err != nil || string(data) != "target\n" {
		t.Errorf(".gitignore 应原样还原: %q, err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(got.Path, "config.toml")); err != nil {
		t.Errorf("config.toml 缺失: %v", err)
	}
}

// TestHiddenFolderRepeatKeepsName 同名再发一次隐藏文件夹（.cargo）时，
// 落盘名应仍是 `.cargo.年月日时分秒`（隐藏名合法、原样保留），
// 而不是回退成「文件夹」；隐藏文件（.gitignore）同理，尾缀为 ` (1)`。
func TestHiddenFolderRepeatKeepsName(t *testing.T) {
	alice, bob := connectedHubs(t)

	root := filepath.Join(t.TempDir(), ".cargo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		if err := alice.SendFolder(bob.Fingerprint(), root); err != nil {
			t.Fatalf("第 %d 次 SendFolder: %v", i+1, err)
		}
	}
	var names []string
	waitFor(t, waitXfer, func() bool {
		names = nil
		for _, m := range bob.Store().History(alice.Fingerprint(), 20) {
			if m.Dir == "in" && m.Kind == "folder" && !m.Pending && m.Path != "" {
				names = append(names, m.Name)
			}
		}
		return len(names) == 2
	}, "Bob 未收到两次文件夹消息")
	for _, n := range names {
		if n != ".cargo" && !strings.HasPrefix(n, ".cargo.") {
			t.Errorf("同名重发后文件夹名应保留 .cargo（可加时间戳尾缀），实际 %q", n)
		}
	}

	// 隐藏文件重发：应变成 `.gitignore (1)`，不是「未命名文件」。
	src := filepath.Join(t.TempDir(), ".gitignore")
	if err := os.WriteFile(src, []byte("target\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := alice.SendFile(bob.Fingerprint(), src); err != nil {
			t.Fatalf("第 %d 次 SendFile: %v", i+1, err)
		}
	}
	var fileNames []string
	waitFor(t, waitXfer, func() bool {
		fileNames = nil
		for _, m := range bob.Store().History(alice.Fingerprint(), 30) {
			if m.Dir == "in" && m.Kind == "file" && !m.Pending && m.Path != "" {
				fileNames = append(fileNames, m.Name)
			}
		}
		return len(fileNames) == 2
	}, "Bob 未收到两次文件")
	for _, n := range fileNames {
		if n != ".gitignore" && !strings.HasPrefix(n, ".gitignore ") {
			t.Errorf("同名重发后文件名应保留 .gitignore（可加 (n) 尾缀），实际 %q", n)
		}
	}
}

// TestFolderProgressEvents 很多小文件组成的文件夹也要有持续进度：
// 节流按整个传输共享，发送方与接收方都会收到多次进度事件；
// 接收方还会先收到 Pending 占位消息、完成时按同一 ID 收到正式消息。
func TestFolderProgressEvents(t *testing.T) {
	alice, bob := connectedHubs(t)

	root := filepath.Join(t.TempDir(), "many")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	const nFiles = 60
	for i := 0; i < nFiles; i++ {
		name := fmt.Sprintf("file-%02d.txt", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte("小文件"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	sentEvents, recvEvents := 0, 0
	alice.OnProgress = func(p Progress) {
		mu.Lock()
		if p.Dir == "out" && !p.Done {
			sentEvents++
		}
		mu.Unlock()
	}
	var bobPending, bobFinal Msg
	bob.OnMsg = func(ev MsgEvent) {
		mu.Lock()
		defer mu.Unlock()
		if ev.Msg.Kind != "folder" {
			return
		}
		if ev.Msg.Pending {
			bobPending = ev.Msg
		} else {
			bobFinal = ev.Msg
		}
	}
	bob.OnProgress = func(p Progress) {
		mu.Lock()
		if p.Dir == "in" && !p.Done {
			recvEvents++
		}
		mu.Unlock()
	}

	if err := alice.SendFolder(bob.Fingerprint(), root); err != nil {
		t.Fatalf("SendFolder: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return bobFinal.ID != ""
	}, "接收完成")

	mu.Lock()
	defer mu.Unlock()
	if sentEvents < 2 {
		t.Errorf("发送方进度事件应 >= 2 次，实际 %d（小文件文件夹必须有持续进度）", sentEvents)
	}
	if recvEvents < 2 {
		t.Errorf("接收方进度事件应 >= 2 次，实际 %d", recvEvents)
	}
	if !bobPending.Pending || bobPending.Dir != "in" || bobPending.Name != "many" {
		t.Errorf("接收方应先收到 in 方向的占位消息: %+v", bobPending)
	}
	if bobFinal.ID == "" || bobFinal.ID != bobPending.ID {
		t.Errorf("正式消息应与占位同 ID: %q vs %q", bobFinal.ID, bobPending.ID)
	}
	if bobFinal.Pending || bobFinal.Path == "" {
		t.Errorf("正式消息应是完成态: %+v", bobFinal)
	}
}

// TestSecondFolderSendAsks 同名策略为 ask 时，第二次发送同名文件夹必须
// 触发一次同名询问（接收方目录已存在）。
func TestSecondFolderSendAsks(t *testing.T) {
	alice, bob := connectedHubs(t)
	if err := bob.SaveSettings(Settings{ConflictPolicy: ConflictAsk}); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(t.TempDir(), "again")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := alice.SendFolder(bob.Fingerprint(), root); err != nil {
		t.Fatalf("第一次发送: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 10) {
			if m.Kind == "folder" {
				return true
			}
		}
		return false
	}, "第一次接收完成")

	var asks atomic.Int32
	bob.OnConflict = func(req ConflictRequest) ConflictDecision {
		asks.Add(1)
		if !req.Folder {
			t.Error("文件夹重名应按整个文件夹询问")
		}
		return ConflictDecision{Action: "suffix"}
	}
	if err := alice.SendFolder(bob.Fingerprint(), root); err != nil {
		t.Fatalf("第二次发送: %v", err)
	}
	waitFor(t, waitXfer, func() bool { return asks.Load() > 0 }, "第二次发送应触发同名询问")
	if asks.Load() != 1 {
		t.Errorf("整个文件夹应只问一次，实际 %d 次", asks.Load())
	}
}

// TestReplyBeforeWaiterNotLost 应答先于等待者注册到达时不得丢失：
// dispatchReply 找不到等待者必须缓冲，awaitReply 注册时要先取缓冲。
// 这是 issue #17 的根因守卫：发送方先写请求再注册等待 channel，两步之间
// 有个窗口——CPU 饥饿下发送 goroutine 恰在窗口里被抢断时，对端应答先于
// 注册到达；修复前 dispatchReply 直接丢弃，发送方挂到 awaitReply 超时
// （续传/进度测试高负载偶发超时即此发作）。
func TestReplyBeforeWaiterNotLost(t *testing.T) {
	h, _ := newTestHub(t)
	// 用生产构造器建会话：测试的是真实初始化路径上的不变量。
	// conn 传 nil 即可——本测试只走内存里的应答分发，不触碰网络。
	s, err := newSession(h, nil, "peer-fp", "peer")
	if err != nil {
		t.Fatalf("newSession: %v", err)
	}
	reply := &proto.Frame{Type: proto.TypeFileReply, ID: "xfer-guard", Action: "send"}
	s.dispatchReply(reply) // 应答先到：模拟「等待者还没注册就到达」的窗口
	done := make(chan error, 1)
	go func() {
		f, err := s.awaitReply("xfer-guard")
		if err != nil {
			done <- err
			return
		}
		if f != reply {
			done <- fmt.Errorf("应答内容不符: %+v", f)
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("先于注册到达的应答被丢弃：awaitReply 挂起（issue #17 根因复发）")
	}
}

// ---- 断点续传（跨重启 / 断线重连后自动继续）----

// TestFolderResumeAfterRestart 接收方关机重启：只要双方还留着同一个传输 ID
// 的任务，重连握手后发送方应自动续传，不需要用户再点一次发送；
// 接收方认领原来的落盘目录（不另存成 .cargo.年月日时分秒），已收完的文件跳过。
func TestFolderResumeAfterRestart(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)

	root := filepath.Join(t.TempDir(), ".cargo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	half := bytes.Repeat([]byte{7}, 300<<10)
	rest := bytes.Repeat([]byte{9}, 300<<10)
	if err := os.WriteFile(filepath.Join(root, "part.bin"), half, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "done.txt"), []byte("已经收完"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 造出「上次中断」的现场：双方各留一条同 ID 任务，接收方磁盘上
	// part.bin 只有一部分、done.txt 完整。
	id := "xfer-folder-restart"
	dest := filepath.Join(bob.Store().DownloadsDir(), ".cargo")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "part.bin"), half[:100<<10], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "done.txt"), []byte("已经收完"), 0o600); err != nil {
		t.Fatal(err)
	}
	total := int64(len(half) + len(rest))
	alice.Store().SaveXfer(Xfer{ID: id, Dir: "out", Kind: "folder", Peer: bob.Fingerprint(), Name: ".cargo", Path: root, Size: total})
	bob.Store().SaveXfer(Xfer{ID: id, Dir: "in", Kind: "folder", Peer: alice.Fingerprint(), Name: ".cargo", Path: dest, Size: total})

	// 上线重连：不调用 SendFolder，靠握手后的任务表交换自动续传。
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), bob.Fingerprint()); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	waitFor(t, waitResume, func() bool {
		got, err := os.ReadFile(filepath.Join(dest, "part.bin"))
		if err != nil || !bytes.Equal(got, half) {
			return false
		}
		for _, m := range bob.Store().History(alice.Fingerprint(), 20) {
			if m.Dir == "in" && m.Kind == "folder" && !m.Pending {
				return true
			}
		}
		return false
	}, "重连后未自动续传完成")

	// 认领原目录：下载目录里只该有 .cargo，没有时间戳副本。
	entries, _ := os.ReadDir(bob.Store().DownloadsDir())
	if len(entries) != 1 || entries[0].Name() != ".cargo" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("续传应认领原目录，实际 downloads=%v", names)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "done.txt")); err != nil || string(got) != "已经收完" {
		t.Errorf("已收完的文件被改写: %q, err=%v", got, err)
	}
	if msgs := bob.Store().History(alice.Fingerprint(), 20); len(msgs) != 1 || msgs[0].Name != ".cargo" {
		t.Errorf("应收敛成一条 .cargo 消息，实际 %+v", msgs)
	}
	// 双方任务表都该清空。
	if left := alice.Store().Xfers(); len(left) != 0 {
		t.Errorf("发送方任务表应清空: %+v", left)
	}
	if left := bob.Store().Xfers(); len(left) != 0 {
		t.Errorf("接收方任务表应清空: %+v", left)
	}
}

// TestFileResumeAfterRestart 单个文件同理：续传认领原来那个半成品文件名，
// 不另存 a (1).txt；对端没有这个任务的发送任务会被清掉（不重发已完成的）。
func TestFileResumeAfterRestart(t *testing.T) {
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)

	payload := bytes.Repeat([]byte("resume-after-restart-"), 20000) // ~440 KB
	src := filepath.Join(t.TempDir(), "报告.bin")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	id := "xfer-file-restart"
	target := filepath.Join(bob.Store().DownloadsDir(), "报告.bin")
	if err := os.WriteFile(target, payload[:1000], 0o600); err != nil {
		t.Fatal(err)
	}
	alice.Store().SaveXfer(Xfer{ID: id, Dir: "out", Kind: "file", Peer: bob.Fingerprint(), Name: "报告.bin", Path: src, Size: int64(len(payload))})
	bob.Store().SaveXfer(Xfer{ID: id, Dir: "in", Kind: "file", Peer: alice.Fingerprint(), Name: "报告.bin", Path: target, Size: int64(len(payload))})
	// 一条早已完成的旧任务：对端不会认领，握手后应被清掉而不是重发。
	alice.Store().SaveXfer(Xfer{ID: "xfer-stale", Dir: "out", Kind: "file", Peer: bob.Fingerprint(), Name: "旧.png", Path: src, Size: 1})

	port, err := bob.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(fmt.Sprintf("127.0.0.1:%d", port), bob.Fingerprint()); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	waitFor(t, waitResume, func() bool {
		got, err := os.ReadFile(target)
		return err == nil && bytes.Equal(got, payload)
	}, "重连后未自动续传完成")

	entries, _ := os.ReadDir(bob.Store().DownloadsDir())
	if len(entries) != 1 || entries[0].Name() != "报告.bin" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("续传不应另存副本，实际 downloads=%v", names)
	}
	waitFor(t, waitQuick, func() bool { return len(alice.Store().Xfers()) == 0 }, "陈旧任务应被清掉")
	// 文件内容写完与聊天记录落盘是两个回调，SQLite 下可能差几毫秒；
	// 先等消息出现再断言条数，避免全量并发跑时偶发读到空列表。
	waitFor(t, waitQuick, func() bool {
		return len(bob.Store().History(alice.Fingerprint(), 20)) == 1
	}, "接收方应记下一条文件消息")
	if msgs := bob.Store().History(alice.Fingerprint(), 20); len(msgs) != 1 || msgs[0].Name != "报告.bin" {
		t.Errorf("应收敛成一条消息，实际 %+v", msgs)
	}
}

// TestFolderResumeAfterInterrupt 真实链路：传到一半断线（接收方中途"关机"），
// 重连后发送方自动接着传，已收完的文件不重传、半成品从断点补。
func TestFolderResumeAfterInterrupt(t *testing.T) {
	alice, bob := connectedHubs(t)

	const nFiles = 200
	root := filepath.Join(t.TempDir(), "工程")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	want := make(map[string][]byte, nFiles)
	for i := 0; i < nFiles; i++ {
		name := fmt.Sprintf("f%03d.txt", i)
		data := bytes.Repeat([]byte{byte('a' + i%26)}, 4096)
		want[name] = data
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 收到一定数量的文件后断线，模拟对方关机。
	addr := fmt.Sprintf("127.0.0.1:%d", bob.Listening())
	var cuts int32
	bob.OnProgress = func(p Progress) {
		if p.Dir == "in" && p.ID != "" && atomic.AddInt32(&cuts, 1) == 120 {
			go bob.Disconnect(alice.Fingerprint())
		}
	}

	if err := alice.SendFolder(bob.Fingerprint(), root); err == nil {
		t.Log("首次发送未被中断（链路太快），后续断言仍然有效")
	} else if left := alice.Store().Xfers(); len(left) != 1 {
		t.Errorf("中断后发送方应保留恰好 1 条待续传任务，实际 %+v", left)
	}

	// 等断线被感知，再重新连回去——相当于对方开机后重新上线。
	waitFor(t, waitXfer, func() bool {
		return !alice.IsOnline(bob.Fingerprint())
	}, "断线未生效")
	if _, err := alice.Connect(addr, bob.Fingerprint()); err != nil {
		t.Fatalf("重连: %v", err)
	}

	// 没有再次调用 SendFolder：靠握手后的任务表交换自动续传。
	dest := filepath.Join(bob.Store().DownloadsDir(), "工程")
	last := filepath.Join(dest, fmt.Sprintf("f%03d.txt", nFiles-1))
	waitFor(t, waitResume, func() bool {
		if st, err := os.Stat(last); err != nil || st.Size() != 4096 {
			return false
		}
		return len(alice.Store().Xfers()) == 0
	}, "重连后未自动续传完成")

	// 全部文件内容正确，且没有另存副本。
	for name, data := range want {
		got, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("文件 %s 未正确续传: len=%d, err=%v", name, len(got), err)
		}
	}
	entries, _ := os.ReadDir(bob.Store().DownloadsDir())
	if len(entries) != 1 || entries[0].Name() != "工程" {
		t.Errorf("续传应认领原目录，实际 %d 个条目", len(entries))
	}
	if left := alice.Store().Xfers(); len(left) != 0 {
		t.Errorf("完成后发送方任务表应清空: %+v", left)
	}
}
