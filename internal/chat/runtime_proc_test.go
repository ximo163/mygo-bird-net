package chat

// 阶段 6 运行时验收（issue #9，plans/resilient-shimmying-steele.md「运行时验证」
// 节）：在隔离目录里起**真实进程**——三个客户端核心进程（各自的隔离数据目录、
// 真实身份/Store/TLS 监听，NewHub 接线与 main 的 run() 同一形状）+ 真实中继程序
// 进程（仓外构建的 cmd/birdnet-relay 二进制，数据走它自己的默认布局：exe 同级
// BirdNetData/）。覆盖场景：两两配对、建群邀请、在线群消息直连、成员真掉线
// （杀进程）后离线群消息经真实中继暂存、同目录重启恢复并从中继取回离线消息
// （自动重连走真实路径）、创建者退出后群继续、分享卡→显式下载全链路，最后扫描
// 中继真盘数据库与运行日志的明文哨兵、断言各隔离目录的磁盘布局。
//
// 「用真实界面完成」只能在有显示环境的桌面端核实（headless 容器没有 X/Wayland，
// 也非 Windows）：界面层行为由 main 包 headless 视图测试覆盖，与本测的核心层
// 进程验收互补；其余桌面端项（%APPDATA% 运行时断言、GUI 冒烟）收尾 unverified
// 有登记。
//
// 子进程模式是 go test 标准的 re-exec 手法（同 net/http 的 TestHelperProcess）：
// 客户端子进程就是本测试二进制本身，`-test.run` 只跑 TestRuntimeClientProcess，
// 未设环境变量时该测试自跳过，不干扰常规 `go test ./...` 的直跑。

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	rtPrefix = "RT1 " // 子进程应答行的行首标记（go test 框架输出混不进来）

	rtEnvRoot  = "BIRDNET_RT_ROOT"  // 客户端隔离目录（内含 BirdNetData/ 与 downloads/）
	rtEnvPort  = "BIRDNET_RT_PORT"  // 固定监听端口（重启后地址不变，自动重连才找得到）
	rtEnvName  = "BIRDNET_RT_NAME"  // 设备名（诊断可读）
	rtEnvRelay = "BIRDNET_RT_RELAY" // 中继 bnrelay:// URL（启动即配置，先配后配对）

	// 应答/翻转/送达时限：与 hub_test.go 同理，时限只兜死锁，空载下条件
	// 毫秒到秒级满足；CI 高负载下也要有余量。
	rtReplyTO   = 30 * time.Second
	rtFlipTO    = 30 * time.Second
	rtDeliverTO = 60 * time.Second

	// 场景哨兵：全部走真实业务链路，任何一处明文泄漏（中继库/日志）当场红。
	rtGroupTitle    = "六阶段运行时验收群RT0"
	rtOnlineMsg     = "RT直连群消息7f2a：在线成员应直接收到"
	rtOfflineMsg    = "RT离线群消息9c1d：掉线成员应经中继取回"
	rtAfterLeaveMsg = "RT发送者退出后继续群聊5b6e"
	rtShareName     = "山行计划RT.txt"
	rtShareBody     = "RT分享内容哨兵b83m：正文与文件名都不该进中继库"
)

// rtCommand 是父进程发给客户端子进程的一行命令。
type rtCommand struct {
	ID      int      `json:"id"`
	Op      string   `json:"op"`
	Addr    string   `json:"addr,omitempty"`
	FP      string   `json:"fp,omitempty"`
	Title   string   `json:"title,omitempty"`
	Group   string   `json:"group,omitempty"`
	Text    string   `json:"text,omitempty"`
	Conv    string   `json:"conv,omitempty"`
	Share   string   `json:"share,omitempty"`
	Path    string   `json:"path,omitempty"`
	Mode    string   `json:"mode,omitempty"`
	Members []string `json:"members,omitempty"`
	Limit   int      `json:"limit,omitempty"`
}

// TestRuntimeClientProcess 客户端子进程体（re-exec 目标）。没有 BIRDNET_RT_ROOT
// 时自跳过——只有 TestRuntimeThreeClientsRelayScenario 会带着环境变量启动它。
func TestRuntimeClientProcess(t *testing.T) {
	root := os.Getenv(rtEnvRoot)
	if root == "" {
		t.Skip("仅由 TestRuntimeThreeClientsRelayScenario 以子进程方式驱动（BIRDNET_RT_ROOT 未设）")
	}
	// 中继轮询/退避缩到毫秒级（同 fastRelayTicks 的理由：离线送达路径上固定
	// 间隔占主导）。子进程寿命即场景长度，无需恢复原值。
	relayPollInterval, relayOutboxTick = 100*time.Millisecond, 100*time.Millisecond
	relayBackoffMin, relayBackoffMax = 50*time.Millisecond, 500*time.Millisecond

	// 与 main 的 run() 同一接线形状：结构化数据进 BirdNetData/、下载进
	// downloads/（Windows 布局的跨平台等价形态，NewStore 对显式传参不分 GOOS）。
	h, err := NewHub(filepath.Join(root, "BirdNetData"), filepath.Join(root, "downloads"))
	if err != nil {
		t.Fatalf("子进程 NewHub: %v", err)
	}
	defer h.Close()
	h.ConsentHook = func(PairRequest) bool { return true } // 自动同意（配对无需界面）
	if n := os.Getenv(rtEnvName); n != "" {
		h.SetName(n)
	}
	if u := os.Getenv(rtEnvRelay); u != "" {
		if err := h.ConfigureRelay(u); err != nil {
			t.Fatalf("子进程配置中继: %v", err)
		}
	}
	port, err := strconv.Atoi(os.Getenv(rtEnvPort))
	if err != nil || port <= 0 {
		t.Fatalf("端口环境变量无效: %q", os.Getenv(rtEnvPort))
	}
	if _, err := h.Listen(port); err != nil {
		t.Fatalf("子进程 Listen(%d): %v", port, err)
	}
	h.StartAutoReconnect(200 * time.Millisecond) // 重启恢复走真实自动重连路径

	var outMu sync.Mutex
	emit := func(m map[string]any) {
		b, err := json.Marshal(m)
		if err != nil {
			return
		}
		outMu.Lock()
		_, _ = fmt.Fprintf(os.Stdout, "%s%s\n", rtPrefix, b)
		outMu.Unlock()
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		var c rtCommand
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			emit(map[string]any{"id": 0, "ok": false, "err": "命令解析失败: " + err.Error()})
			continue
		}
		if c.Op == "exit" {
			emit(map[string]any{"id": c.ID, "ok": true})
			return
		}
		emit(rtChildReply(h, c))
	}
	// stdin EOF：父进程已结束，跟着退出，不留孤儿进程。
}

// rtChildReply 执行一条命令并生成应答（不含 exit，那在调用点处理）。
func rtChildReply(h *Hub, c rtCommand) map[string]any {
	reply := func(m map[string]any) map[string]any {
		m["id"] = c.ID
		return m
	}
	fail := func(err error) map[string]any {
		return reply(map[string]any{"ok": false, "err": err.Error()})
	}
	switch c.Op {
	case "hello":
		return reply(map[string]any{"ok": true, "fp": h.Fingerprint()})
	case "connect":
		if _, err := h.Connect(c.Addr, c.FP); err != nil {
			return fail(err)
		}
		return reply(map[string]any{"ok": true})
	case "relay-peer":
		_, ok := h.Store().RelayPeer(c.FP)
		return reply(map[string]any{"ok": true, "has": ok})
	case "groups":
		ids := []string{}
		for _, g := range h.Groups() {
			ids = append(ids, g.ID)
		}
		return reply(map[string]any{"ok": true, "ids": ids})
	case "group-create":
		g, err := h.CreateGroup(c.Title, c.Members)
		if err != nil {
			return fail(err)
		}
		return reply(map[string]any{"ok": true, "group": g.ID})
	case "group-send":
		if _, err := h.SendGroupText(c.Group, c.Text); err != nil {
			return fail(err)
		}
		return reply(map[string]any{"ok": true})
	case "leave-group":
		if err := h.LeaveGroup(c.Group); err != nil {
			return fail(err)
		}
		return reply(map[string]any{"ok": true})
	case "history":
		limit := c.Limit
		if limit <= 0 {
			limit = 200
		}
		ms := []map[string]any{}
		for _, m := range h.Store().History(c.Conv, limit) {
			ms = append(ms, map[string]any{
				"dir": m.Dir, "kind": m.Kind, "text": m.Text,
				"name": m.Name, "share": m.ShareID, "sender": m.SenderFP,
			})
		}
		return reply(map[string]any{"ok": true, "msgs": ms})
	case "online":
		return reply(map[string]any{"ok": true, "online": h.IsOnline(c.FP)})
	case "share-create":
		sh, err := h.CreateShare(c.FP, c.Path, c.Mode, true)
		if err != nil {
			return fail(err)
		}
		return reply(map[string]any{"ok": true, "share": sh.ID})
	case "share-request":
		if err := h.RequestShare(c.FP, c.Share); err != nil {
			return fail(err)
		}
		return reply(map[string]any{"ok": true})
	default:
		return reply(map[string]any{"ok": false, "err": "未知命令: " + c.Op})
	}
}

// ---- 父进程侧：子进程封装 ----

// rtClient 是父进程眼里的一名客户端子进程。callMu 把「写命令→等应答」串行化，
// pump goroutine 负责行拆分、应答按 id 分发与进程收割（Wait）。
type rtClient struct {
	t     *testing.T
	name  string
	fp    string
	cmd   *exec.Cmd
	stdin io.WriteCloser

	callMu sync.Mutex
	nextID int

	pendMu sync.Mutex
	pend   map[int]chan map[string]any
	exited atomic.Bool

	logMu sync.Mutex
	log   []string
}

// rtLogCap 子进程日志保留上限（诊断用途，够看尾部即可）。
const rtLogCap = 400

func (c *rtClient) appendLog(line string) {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	c.log = append(c.log, line)
	if len(c.log) > rtLogCap {
		c.log = c.log[len(c.log)-rtLogCap:]
	}
}

func (c *rtClient) logTail() string {
	c.logMu.Lock()
	defer c.logMu.Unlock()
	return strings.Join(c.log, "\n")
}

// rtPump 把子进程 stdout 逐行拆给日志与应答分发；读完后收割进程并唤醒全部
// 等待者（子进程崩了就别让命令等到超时）。
func rtPump(c *rtClient, r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		c.appendLog(line)
		rest, ok := strings.CutPrefix(line, rtPrefix)
		if !ok {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(rest), &m); err != nil {
			continue
		}
		idf, ok := m["id"].(float64)
		if !ok {
			continue
		}
		id := int(idf)
		c.pendMu.Lock()
		ch := c.pend[id]
		delete(c.pend, id)
		c.pendMu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
	_ = sc.Err()
	_ = c.cmd.Wait()
	c.exited.Store(true)
	c.pendMu.Lock()
	for _, ch := range c.pend {
		ch <- map[string]any{"ok": false, "err": "客户端子进程已退出"}
	}
	c.pend = map[int]chan map[string]any{}
	c.pendMu.Unlock()
}

// rtCall 发一条命令并等它的应答（每个客户端一次一条，串行）。
func (c *rtClient) call(op string, args map[string]any) map[string]any {
	c.t.Helper()
	c.callMu.Lock()
	defer c.callMu.Unlock()
	if c.exited.Load() {
		c.t.Fatalf("客户端 %s 已退出，无法执行 %s", c.name, op)
	}
	c.nextID++
	id := c.nextID
	ch := make(chan map[string]any, 1)
	c.pendMu.Lock()
	c.pend[id] = ch
	c.pendMu.Unlock()
	if args == nil {
		args = map[string]any{}
	}
	args["id"] = id
	args["op"] = op
	line, err := json.Marshal(args)
	if err != nil {
		c.t.Fatalf("序列化命令失败（%s）: %v", op, err)
	}
	if _, err := c.stdin.Write(append(line, '\n')); err != nil {
		c.t.Fatalf("客户端 %s 写命令失败（%s）: %v\n子进程日志尾部：\n%s", c.name, op, err, c.logTail())
	}
	select {
	case m := <-ch:
		return m
	case <-time.After(rtReplyTO):
		c.t.Fatalf("客户端 %s 应答 %s 超时（%v）\n子进程日志尾部：\n%s", c.name, op, rtReplyTO, c.logTail())
	}
	return nil
}

// rtMust 要求命令成功，失败即带子进程日志终止。
func (c *rtClient) must(op string, args map[string]any) map[string]any {
	c.t.Helper()
	m := c.call(op, args)
	if m["ok"] != true {
		c.t.Fatalf("客户端 %s 执行 %s 失败: %v\n子进程日志尾部：\n%s", c.name, op, m["err"], c.logTail())
	}
	return m
}

// ---- 父进程侧：轮询式状态读取（waitFor 的条件函数用） ----

func rtOnline(c *rtClient, fp string) bool {
	m := c.call("online", map[string]any{"fp": fp})
	return m["ok"] == true && m["online"] == true
}

func rtHasRelayPeer(c *rtClient, fp string) bool {
	m := c.call("relay-peer", map[string]any{"fp": fp})
	return m["ok"] == true && m["has"] == true
}

func rtGroupIDsHas(c *rtClient, groupID string) bool {
	m := c.call("groups", nil)
	if m["ok"] != true {
		return false
	}
	ids, _ := m["ids"].([]any)
	for _, it := range ids {
		if s, ok := it.(string); ok && s == groupID {
			return true
		}
	}
	return false
}

// rtHistory 遍历某会话历史（轮询条件用），match 返回 true 即算命中。
func rtHistory(c *rtClient, conv string, match func(m map[string]any) bool) bool {
	m := c.call("history", map[string]any{"conv": conv, "limit": 200})
	if m["ok"] != true {
		return false
	}
	msgs, _ := m["msgs"].([]any)
	for _, it := range msgs {
		if mm, ok := it.(map[string]any); ok && match(mm) {
			return true
		}
	}
	return false
}

func rtHistoryHas(c *rtClient, conv, text string) bool {
	return rtHistory(c, conv, func(m map[string]any) bool { return m["text"] == text })
}

func rtHistoryHasFrom(c *rtClient, conv, text, senderFP string) bool {
	return rtHistory(c, conv, func(m map[string]any) bool {
		return m["text"] == text && m["sender"] == senderFP && m["dir"] == "in"
	})
}

func rtHistoryHasShare(c *rtClient, conv, shareID string) bool {
	return rtHistory(c, conv, func(m map[string]any) bool {
		return m["kind"] == "share" && m["share"] == shareID
	})
}

// ---- 父进程侧：进程与资源 ----

func rtWaitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("运行时验收等待超时：%s", what)
}

func rtAddr(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }

func rtFreePorts(t *testing.T, n int) []int {
	t.Helper()
	ports := make([]int, n)
	for i := range ports {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("选端口失败: %v", err)
		}
		ports[i] = ln.Addr().(*net.TCPAddr).Port
		ln.Close()
	}
	return ports
}

// rtRepoRoot 从测试工作目录（internal/chat）向上找 go.mod 所在的仓库根。
func rtRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("找不到仓库根：从 internal/chat 向上没有 go.mod")
		}
		dir = parent
	}
}

// rtBuildRelay 在测试临时目录里构建真实中继程序（构建到仓外，不落任何仓内产物）。
func rtBuildRelay(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建中继目录失败: %v", err)
	}
	bin := filepath.Join(dir, "birdnet-relay")
	if runtime.GOOS == "windows" {
		bin += ".exe" // 没有后缀 Windows 不认作可执行文件
	}
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/birdnet-relay")
	cmd.Dir = rtRepoRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("构建 cmd/birdnet-relay 失败: %v\n%s", err, out)
	}
	return bin
}

// rtLog 收集一个进程的输出行（诊断与哨兵扫描共用）。
type rtLog struct {
	mu    sync.Mutex
	lines []string
}

func rtScanLines(r io.Reader, onLine func(string)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		onLine(sc.Text())
	}
}

func rtAppendTo(lg *rtLog) func(string) {
	return func(line string) {
		lg.mu.Lock()
		lg.lines = append(lg.lines, line)
		lg.mu.Unlock()
	}
}

func (lg *rtLog) join() string {
	lg.mu.Lock()
	defer lg.mu.Unlock()
	return strings.Join(lg.lines, "\n")
}

// rtStartRelay 把真实中继程序作为进程启动（数据目录刻意不传：验证它自己的
// 默认布局——exe 同级 BirdNetData/）。返回进程句柄、解析好的分发 URL 与运行日志。
func rtStartRelay(t *testing.T, bin string) (cmd *exec.Cmd, url string, log *rtLog) {
	t.Helper()
	cmd = exec.Command(bin, "-listen", "127.0.0.1:0", "-rate", "100000", "-burst", "100000")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("中继 stdout 管道: %v", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("中继 stderr 管道: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动中继进程: %v", err)
	}
	lg := &rtLog{}
	urlc := make(chan string, 1)
	go rtScanLines(stdout, func(line string) {
		rtAppendTo(lg)(line)
		if v, ok := strings.CutPrefix(line, "  分发 URL: "); ok {
			select {
			case urlc <- strings.TrimSpace(v):
			default:
			}
		}
	})
	go rtScanLines(stderr, rtAppendTo(lg))
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	select {
	case u := <-urlc:
		if !strings.HasPrefix(u, "bnrelay://") {
			t.Fatalf("中继分发 URL 异常: %q", u)
		}
		return cmd, u, lg
	case <-time.After(30 * time.Second):
		t.Fatalf("中继 30s 内未打印分发 URL\n中继日志:\n%s", lg.join())
	}
	return nil, "", nil
}

// rtStartClient 启动一个客户端子进程（隔离目录 + 固定端口）。重启（同一
// root/port 再调一次）即真实「同数据目录重启」路径。
func rtStartClient(t *testing.T, root, name string, port int, relayURL string) *rtClient {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRuntimeClientProcess$")
	cmd.Env = append(os.Environ(),
		rtEnvRoot+"="+root,
		rtEnvPort+"="+strconv.Itoa(port),
		rtEnvName+"="+name,
		rtEnvRelay+"="+relayURL,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("客户端 stdin 管道: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("客户端 stdout 管道: %v", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatalf("客户端 stderr 管道: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动客户端子进程: %v", err)
	}
	c := &rtClient{t: t, name: name, cmd: cmd, stdin: stdin, pend: map[int]chan map[string]any{}}
	go rtPump(c, stdout)
	go rtScanLines(stderr, c.appendLog) // 子进程测试框架的失败输出也进诊断日志
	// 收尾兜底：测试失败路径也要把子进程收干净（kill 对已退出进程是 no-op 错误）。
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
	})
	// 第一条命令同时是就绪信号：子进程把 Hub 建好、监听起来之后才会读 stdin。
	hello := c.must("hello", nil)
	c.fp, _ = hello["fp"].(string)
	if c.fp == "" {
		t.Fatalf("客户端 %s 未回报指纹", name)
	}
	return c
}

// rtExit 让客户端优雅退出（Close：关库、checkpoint WAL），再等进程落地。
func rtExit(c *rtClient) {
	c.t.Helper()
	c.must("exit", nil)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && !c.exited.Load() {
		time.Sleep(20 * time.Millisecond)
	}
	if !c.exited.Load() {
		_ = c.cmd.Process.Kill()
	}
}

// TestRuntimeThreeClientsRelayScenario 运行时验收主测：三客户端 + 真实中继，
// 隔离目录起进程，全链路真进程真网络真磁盘。
func TestRuntimeThreeClientsRelayScenario(t *testing.T) {
	root := t.TempDir()

	// 1) 真实中继程序：仓外构建、隔离目录里作为真实进程跑（默认 exe 同级
	//    BirdNetData/ 布局，正是要验收的形状）。
	relayDir := filepath.Join(root, "relay")
	relayBin := rtBuildRelay(t, relayDir)
	relayCmd, relayURL, relayLog := rtStartRelay(t, relayBin)
	relayData := filepath.Join(relayDir, "BirdNetData")

	// 2) 三个真实客户端进程（各自隔离目录；端口固定，重启后地址不变）。
	ports := rtFreePorts(t, 3)
	dirA := filepath.Join(root, "clientA")
	dirB := filepath.Join(root, "clientB")
	dirC := filepath.Join(root, "clientC")
	a := rtStartClient(t, dirA, "甲RT0", ports[0], relayURL)
	b := rtStartClient(t, dirB, "乙RT0", ports[1], relayURL)
	c := rtStartClient(t, dirC, "丙RT0", ports[2], relayURL)
	fpB, fpC := b.fp, c.fp

	// 3) 两两直连配对（真实 TLS + X25519 握手），并等离线投递材料
	//    （relay-info：邮箱句柄与 ECIES 公开材料）双向缓存好。
	a.must("connect", map[string]any{"addr": rtAddr(ports[1]), "fp": fpB})
	a.must("connect", map[string]any{"addr": rtAddr(ports[2]), "fp": fpC})
	b.must("connect", map[string]any{"addr": rtAddr(ports[2]), "fp": fpC})
	for _, pair := range [][2]*rtClient{{a, b}, {a, c}, {b, c}} {
		x, y := pair[0], pair[1]
		rtWaitFor(t, rtFlipTO, x.name+" 与 "+y.name+" 交换 relay-info", func() bool {
			return rtHasRelayPeer(x, y.fp) && rtHasRelayPeer(y, x.fp)
		})
	}

	// 4) 建群 + 邀请（两名成员都真实入册）。
	g := a.must("group-create", map[string]any{"title": rtGroupTitle, "members": []string{fpB, fpC}})
	groupID, _ := g["group"].(string)
	if groupID == "" {
		t.Fatalf("建群未返回群 ID: %v", g)
	}
	rtWaitFor(t, rtDeliverTO, "乙收到入群状态", func() bool { return rtGroupIDsHas(b, groupID) })
	rtWaitFor(t, rtDeliverTO, "丙收到入群状态", func() bool { return rtGroupIDsHas(c, groupID) })

	// 5) 在线群消息：直连送达两名成员，发送者归属正确。
	a.must("group-send", map[string]any{"group": groupID, "text": rtOnlineMsg})
	rtWaitFor(t, rtDeliverTO, "乙收到在线群消息", func() bool { return rtHistoryHas(b, groupID, rtOnlineMsg) })
	rtWaitFor(t, rtDeliverTO, "丙收到在线群消息", func() bool { return rtHistoryHas(c, groupID, rtOnlineMsg) })

	// 6) 丙真掉线（SIGKILL 模拟断电），甲乙应感知离线。
	_ = c.cmd.Process.Kill()
	rtWaitFor(t, rtFlipTO, "甲感知丙离线", func() bool { return !rtOnline(a, fpC) })
	rtWaitFor(t, rtFlipTO, "乙感知丙离线", func() bool { return !rtOnline(b, fpC) })

	// 7) 掉线期间的群消息：乙直连收到；丙那份经真实中继进程暂存。
	a.must("group-send", map[string]any{"group": groupID, "text": rtOfflineMsg})
	rtWaitFor(t, rtDeliverTO, "乙收到掉线期间的群消息", func() bool { return rtHistoryHas(b, groupID, rtOfflineMsg) })

	// 8) 丙重启（同数据目录、同端口）：真实重启恢复——自动重连把会话修回来，
	//    中继轮询把掉线期间的群消息取回（发送者归属仍正确）。
	c2 := rtStartClient(t, dirC, "丙RT0", ports[2], relayURL)
	rtWaitFor(t, rtFlipTO, "甲乙自动重连恢复与丙的会话", func() bool {
		return rtOnline(a, fpC) && rtOnline(b, fpC)
	})
	rtWaitFor(t, rtDeliverTO, "丙经真实中继取回离线群消息", func() bool {
		return rtHistoryHasFrom(c2, groupID, rtOfflineMsg, a.fp)
	})

	// 9) 创建者退出（ownerless）：乙丙继续群聊；甲已退出，不该再收到。
	a.must("leave-group", map[string]any{"group": groupID})
	b.must("group-send", map[string]any{"group": groupID, "text": rtAfterLeaveMsg})
	rtWaitFor(t, rtDeliverTO, "丙收到 ownerless 后的群消息", func() bool { return rtHistoryHas(c2, groupID, rtAfterLeaveMsg) })
	// 负断言：毫秒级投递路径上给 2.5s 宽限仍零到达才算过。
	negDeadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(negDeadline) {
		if rtHistoryHas(a, groupID, rtAfterLeaveMsg) {
			t.Fatal("已退出的创建者收到了退出后的群消息（退出者不该在收件快照里）")
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 10) 分享 → 显式下载（真实跨进程传输）：复制分享先落甲的快照区；乙收到
	//     卡片时磁盘零文件，点「下载」后内容验收落盘。
	srcDir := filepath.Join(root, "share-src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("建分享源目录失败: %v", err)
	}
	srcPath := filepath.Join(srcDir, rtShareName)
	if err := os.WriteFile(srcPath, []byte(rtShareBody), 0o644); err != nil {
		t.Fatalf("写分享源文件失败: %v", err)
	}
	s := a.must("share-create", map[string]any{"fp": fpB, "path": srcPath, "mode": ShareModeCopy})
	shareID, _ := s["share"].(string)
	if shareID == "" {
		t.Fatalf("建分享未返回 ID: %v", s)
	}
	// 复制分享的快照真实存在（甲的 downloads/BirdNetShares/<shareID>/）。
	snap, err := os.ReadFile(filepath.Join(dirA, "downloads", shareRootName, shareID, rtShareName))
	if err != nil || string(snap) != rtShareBody {
		t.Fatalf("复制分享的快照缺失或内容不符: %v", err)
	}
	rtWaitFor(t, rtDeliverTO, "乙收到分享卡", func() bool { return rtHistoryHasShare(b, a.fp, shareID) })
	// 卡到、点下载之前：接收方磁盘零文件（按需分享的硬性要求）。
	if _, err := os.Stat(filepath.Join(dirB, "downloads", rtShareName)); err == nil {
		t.Fatal("点「下载」之前接收方磁盘上不该有任何文件")
	}
	b.must("share-request", map[string]any{"fp": a.fp, "share": shareID})
	rtWaitFor(t, rtDeliverTO, "乙的分享下载落盘", func() bool {
		got, err := os.ReadFile(filepath.Join(dirB, "downloads", rtShareName))
		return err == nil && string(got) == rtShareBody
	})

	// 11) 密文存储验证：杀中继进程（硬杀——WAL/SHM 残留一并保留，扫的
	//     面更大），扫它的真盘 relay.db* 与运行日志——业务明文哨兵一个都
	//     不许出现。
	_ = relayCmd.Process.Kill()
	rtScanSentinels(t, relayData, relayLog, []string{
		rtGroupTitle, rtOnlineMsg, rtOfflineMsg, rtAfterLeaveMsg,
		rtShareName, rtShareBody, srcPath,
		a.fp, fpB, fpC, "甲RT0", "乙RT0", "丙RT0",
	})

	// 12) 磁盘布局验收：三个客户端隔离目录里只有 BirdNetData/ + downloads/；
	//     身份与数据库都在 BirdNetData/ 里。中继（exe 同级 BirdNetData/）同理。
	rtAssertClientLayout(t, dirA)
	rtAssertClientLayout(t, dirB)
	rtAssertClientLayout(t, dirC)
	for _, p := range []string{filepath.Join(relayData, "relay.db"), filepath.Join(relayData, "identity.json")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("中继数据目录缺少 %s: %v", p, err)
		}
	}

	// 13) 收尾：存活子进程优雅退出（关库 checkpoint，不留孤儿进程）。
	for _, cl := range []*rtClient{a, b, c2} {
		rtExit(cl)
	}
}

// rtScanSentinels 扫中继真盘数据库文件（db/-wal/-shm）与运行日志：业务哨兵
// 明文绝不出现（中继只能存密文）。先确认扫描面非空——扫了个寂寞等于假绿。
func rtScanSentinels(t *testing.T, relayData string, relayLog *rtLog, sentinels []string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(relayData, "relay.db*"))
	if err != nil {
		t.Fatalf("列中继数据库失败: %v", err)
	}
	scanned := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("读中继文件 %s 失败: %v", f, err)
		}
		scanned += len(data)
		for _, s := range sentinels {
			if bytes.Contains(data, []byte(s)) {
				t.Errorf("中继文件 %s 出现明文哨兵 %q（中继只能存密文）", f, s)
			}
		}
	}
	logText := relayLog.join()
	scanned += len(logText)
	for _, s := range sentinels {
		if strings.Contains(logText, s) {
			t.Errorf("中继运行日志出现明文哨兵 %q（中继只能存密文）", s)
		}
	}
	if scanned == 0 {
		t.Fatal("哨兵扫描扫了个空：中继库与日志都不在预期位置，扫描无效")
	}
}

// rtAssertClientLayout 断言一个客户端隔离目录的磁盘形状：只有 BirdNetData/
// 与 downloads/ 两个条目，身份与数据库都在 BirdNetData/ 里——与 AGENTS.md
// 规则四的 exe 同级布局一致（客户端核心与 run() 同一接线形状）。
func rtAssertClientLayout(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("读客户端目录失败: %v", err)
	}
	sawData, sawDownloads := false, false
	for _, e := range entries {
		switch e.Name() {
		case "BirdNetData":
			sawData = true
		case "downloads":
			sawDownloads = true
		default:
			t.Errorf("客户端目录 %s 出现布局之外的条目 %q（数据只许落在 BirdNetData/ 与 downloads/）", root, e.Name())
		}
	}
	if !sawData || !sawDownloads {
		t.Errorf("客户端目录 %s 布局不完整：BirdNetData=%v downloads=%v（两者必须都在）", root, sawData, sawDownloads)
	}
	if _, err := os.Stat(filepath.Join(root, "BirdNetData", "identity.json")); err != nil {
		t.Errorf("BirdNetData/identity.json 缺失: %v", err)
	}
	dbs, err := filepath.Glob(filepath.Join(root, "BirdNetData", "birdnet.db*"))
	if err != nil || len(dbs) == 0 {
		t.Errorf("BirdNetData/ 下应有 birdnet.db*: %v", err)
	}
}
