package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"birdnet/internal/chat"

	"github.com/egoist/mygo/ui"
)

// TestViewLoading hub 未就绪时显示初始化状态，不 panic。
func TestViewLoading(t *testing.T) {
	a := &application{}
	tt := ui.NewTester(a.view, 800, 600)
	if !tt.HasText("正在初始化…") {
		t.Errorf("texts = %q", tt.Texts())
	}
}

// TestViewSidebar hub 就绪后显示侧栏与占位聊天区。
func TestViewSidebar(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub, isMobile: false}
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"添加好友", "选择一个联系人开始聊天"} {
		if !tt.HasText(want) {
			t.Errorf("缺少文本 %q，实际 %q", want, tt.Texts())
		}
	}
	// 设备名应随机生成并显示在侧栏（不再固定「我的设备」）。
	if hub.Name() == "" || hub.Name() == "我的设备" {
		t.Errorf("设备名应随机生成，实际 %q", hub.Name())
	}
	if !tt.HasText(hub.Name()) {
		t.Errorf("侧栏应显示设备名 %q，实际 %q", hub.Name(), tt.Texts())
	}
}

// TestContactsLoadedAtStartup 重启后联系人列表应立即显示已保存的联系人，
// 不必等收到消息或连接状态变化才刷新。
func TestContactsLoadedAtStartup(t *testing.T) {
	dir := t.TempDir()
	s, err := chat.NewStore(dir, "owner-fp-startup-test")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const fp = "a3f32d1ed21819545f323b7fd8463f52bb3fb3fb61d6b41cf8e3c2acaa45203b"
	if err := s.SaveContact(chat.Contact{FP: fp, Name: "重启前的好友", Addr: "192.168.1.9:27950"}); err != nil {
		t.Fatal(err)
	}
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	// 模拟 run() 里 WhenReady 初始化完成后的第一个界面帧。
	a := &application{}
	a.attachHub(hub)
	tt := ui.NewTester(a.view, 800, 600)
	if !tt.HasText("重启前的好友") {
		t.Errorf("启动时联系人列表应显示已保存的联系人，实际 texts = %q", tt.Texts())
	}
}

// TestFileRowReveal 文件消息旁应有「打开所在文件夹」按钮（收发双方都有），
// 且输入区有发送文件夹入口。
func TestFileRowReveal(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub, isMobile: false}
	a.current = "ab" + strings.Repeat("0", 62)
	a.msgs = []msgView{
		{Msg: chat.Msg{Dir: "in", Kind: "file", Name: "报表.xlsx", Path: `C:\temp\报表.xlsx`, Size: 123, At: time.Now().Format(time.RFC3339)}, id: 1},
		{Msg: chat.Msg{Dir: "out", Kind: "file", Name: "原稿.pdf", Path: `C:\docs\原稿.pdf`, Size: 456, At: time.Now().Format(time.RFC3339)}, id: 2},
	}
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"报表.xlsx", "原稿.pdf", "打开所在文件夹", "发送文件夹"} {
		if !tt.HasText(want) {
			t.Errorf("缺少文本/标签 %q，实际 %q", want, tt.Texts())
		}
	}
	// 聊天打开时，消息区是投放目标：拖文件进来应被接收。
	if !tt.DropFiles(400, 300, `C:\temp\报表.xlsx`) {
		t.Error("聊天打开时消息区应接收拖放的文件")
	}
}

// TestFileRowCopyPath 文件气泡上「打开所在文件夹」旁并排有「复制路径」按钮
// （收发双方都有）：点击把该文件的完整路径写进剪贴板，并出「已复制」提示。
func TestFileRowCopyPath(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub, isMobile: false}
	a.current = "ab" + strings.Repeat("0", 62)
	recvPath := `C:\temp\报表.xlsx`
	a.msgs = []msgView{
		{Msg: chat.Msg{Dir: "in", Kind: "file", Name: "报表.xlsx", Path: recvPath, Size: 123, At: time.Now().Format(time.RFC3339)}, id: 1},
		{Msg: chat.Msg{Dir: "out", Kind: "file", Name: "原稿.pdf", Path: `C:\docs\原稿.pdf`, Size: 456, At: time.Now().Format(time.RFC3339)}, id: 2},
	}
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"报表.xlsx", "原稿.pdf", "复制路径", "打开所在文件夹"} {
		if !tt.HasText(want) {
			t.Errorf("缺少文本/标签 %q，实际 %q", want, tt.Texts())
		}
	}
	// 点渲染在最前的那条（收到的报表.xlsx）的「复制路径」：完整路径应进剪贴板。
	if err := tt.Click("复制路径"); err != nil {
		t.Fatalf("点击复制路径失败: %v", err)
	}
	tt.Frame()
	if got := tt.Clipboard(); got != recvPath {
		t.Errorf("剪贴板应为完整路径 %q，实际 %q", recvPath, got)
	}
	if !tt.HasText("已复制") {
		t.Errorf("点击后应有「已复制」提示，实际 %q", tt.Texts())
	}
}

// TestMessageTimeAndDateChip 消息显示时分秒，且每天第一条上方有年月日胶囊。
func TestMessageTimeAndDateChip(t *testing.T) {
	if got := timeLabel("2026-11-23T09:05:07+08:00"); got != "09:05:07" {
		t.Errorf("timeLabel 应显示时分秒，实际 %q", got)
	}
	if got := dateLabel("2026-11-23T09:05:07+08:00"); got != "2026年11月23日" {
		t.Errorf("dateLabel 实际 %q", got)
	}
	if dayKey("2026-11-23T09:05:07+08:00") == dayKey("2026-11-24T09:05:07+08:00") {
		t.Error("不同日期的 dayKey 不应相同")
	}

	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub, isMobile: false}
	a.current = "ab" + strings.Repeat("0", 62)
	a.msgs = []msgView{
		{Msg: chat.Msg{Dir: "in", Kind: "text", Text: "昨天的消息", At: "2026-11-22T20:11:02+08:00"}, id: 1},
		{Msg: chat.Msg{Dir: "in", Kind: "text", Text: "今天的消息", At: "2026-11-23T09:05:07+08:00"}, id: 2},
		{Msg: chat.Msg{Dir: "out", Kind: "text", Text: "今天稍后", At: "2026-11-23T09:06:13+08:00"}, id: 3},
	}
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"2026年11月22日", "2026年11月23日", "20:11:02", "09:05:07", "09:06:13"} {
		if !tt.HasText(want) {
			t.Errorf("缺少文本 %q，实际 %q", want, tt.Texts())
		}
	}
	// 同一天只有第一条上方有日期胶囊：文本只应出现一次。
	texts := tt.Texts()
	count := 0
	for _, s := range texts {
		if s == "2026年11月23日" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("当天日期胶囊应只出现 1 次，实际 %d 次", count)
	}
}

// TestDropWithoutContact 没选联系人时拖文件进来应提示而不是崩溃。
func TestDropWithoutContact(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub, isMobile: false}
	tt := ui.NewTester(a.view, 800, 600)
	// 占位聊天区没有投放目标，DropFiles 应返回 false（没有元素接收）。
	if tt.DropFiles(400, 300, `C:\temp\a.txt`) {
		t.Error("未打开聊天时不应有投放目标")
	}
}

// TestAnimatedModalsRender 设置与同名弹窗改用 DialogBase + 过渡后仍能正常
// 渲染（headless 下不会 panic，且关键文案都在）。
func TestAnimatedModalsRender(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub, conflictPolicy: chat.ConflictAsk}

	a.showSettings = true
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"设置", "收到同名文件 / 文件夹时", "自动加尾缀（默认）", "每次询问"} {
		if !tt.HasText(want) {
			t.Errorf("设置弹窗缺少 %q，实际 %q", want, tt.Texts())
		}
	}
	a.showSettings = false

	req := chat.ConflictRequest{Name: "资料.zip", Size: 4096, Path: `D:\downloads\资料.zip`}
	a.conflictReq = &req
	a.conflictCh = make(chan chat.ConflictDecision, 1)
	a.showConflict = true
	tt2 := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"收到同名文件", "覆盖 / 复用", "断点续传", "新尾缀存放"} {
		if !tt2.HasText(want) {
			t.Errorf("同名弹窗缺少 %q，实际 %q", want, tt2.Texts())
		}
	}
	// 点「覆盖 / 复用」应把选择送回等待中的接收 goroutine。
	// 先把 channel 存下来：answerConflict 会把 a.conflictCh 清空。
	ch := a.conflictCh
	if err := tt2.Click("覆盖 / 复用"); err != nil {
		t.Errorf("点击覆盖按钮失败: %v", err)
	}
	tt2.Frame()
	select {
	case d := <-ch:
		if d.Action != "overwrite" {
			t.Errorf("点了覆盖却回了 %q", d.Action)
		}
	default:
		t.Error("点击后没有回话")
	}
}

// TestModalEntranceAnimation 验证弹窗打开时确实在播动画，而不只是渲染出来。
// 面板从 Y+8/缩放 0.94/半透明 起步，Snappy 弹簧把它拉回原位，因此推进时间
// 前后画面像素必然不同；动画收敛后再推进，画面应稳定。这样能挡住「写了动画
// 代码但框架判定跳过、实际硬切」的回归（mygo v0.10 的 Transition 有此坑）。
func TestModalEntranceAnimation(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub}
	a.showSettings = true
	a.nick = hub.Name()
	a.port = "27950"
	tt := ui.NewTester(a.view, 900, 700)

	if !tt.HasText("设置") {
		t.Fatalf("设置弹窗未渲染，texts = %q", tt.Texts())
	}
	// 首帧画面（面板还在起始姿态）。
	first := append([]byte(nil), tt.Image().Pix...)

	// 推进到动画中途：位置/透明度在变，像素应不同。
	tt.Advance(60 * time.Millisecond)

	mid := append([]byte(nil), tt.Image().Pix...)
	if bytes.Equal(first, mid) {
		t.Error("面板打开后 60ms 画面像素未变化：入场动画没有播")
	}

	// 再推进到动画收敛，确认面板仍在（不因动画中途被移除）。
	tt.Advance(500 * time.Millisecond)
	if !tt.HasText("设置") {
		t.Error("动画结束后设置弹窗不见了")
	}
}

// TestPortOccupiedDialog 验证端口占用弹窗：渲染提示、点「使用此端口」回传
// 用户输入的端口、关掉弹窗回传 0（换随机端口，避免协商 goroutine 死锁）。
func TestPortOccupiedDialog(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub}

	a.portMsg = "端口 27950 已被占用，请换一个端口"
	a.portInput = "28000"
	ch := make(chan int, 1)
	a.portCh = ch
	a.showPort = true

	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"监听端口被占用", "27950 已被占用", "使用此端口", "换一个随机端口"} {
		if !tt.HasText(want) {
			t.Errorf("端口弹窗缺少 %q，实际 %q", want, tt.Texts())
		}
	}
	// 点「使用此端口」应把输入框里的端口送回协商 goroutine。
	if err := tt.Click("使用此端口"); err != nil {
		t.Fatalf("点击使用此端口失败: %v", err)
	}
	tt.Frame()
	select {
	case p := <-ch:
		if p != 28000 {
			t.Errorf("点了使用此端口却回了 %d", p)
		}
	default:
		t.Error("点击后没有回话")
	}
	if a.showPort {
		t.Error("点确认后弹窗应关闭")
	}

	// 再测关掉弹窗：应回传 0。
	ch2 := make(chan int, 1)
	a.portCh = ch2
	a.showPort = true
	tt2 := ui.NewTester(a.view, 800, 600)
	a.showPort = false // 模拟点背景/Esc 关掉
	tt2.Frame()
	select {
	case p := <-ch2:
		if p != 0 {
			t.Errorf("关掉弹窗应回 0（随机端口），实际 %d", p)
		}
	default:
		t.Error("关掉弹窗后没有回话")
	}
}

// TestListenPortPersist 验证固定监听端口写入 settings.json 后重启仍在。
func TestListenPortPersist(t *testing.T) {
	dir := t.TempDir()
	h, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	s := h.Settings()
	s.ListenPort = 28050
	if err := h.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	h2, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Close()
	if h2.Settings().ListenPort != 28050 {
		t.Fatalf("监听端口未持久化: %+v", h2.Settings())
	}
}

// TestBubbleContextMenuCopy 右键消息气泡可复制整条消息：文本取原文，
// 文件/文件夹取保存路径。
func TestBubbleContextMenuCopy(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub, isMobile: false}
	a.current = "ab" + strings.Repeat("0", 62)
	a.msgs = []msgView{
		{Msg: chat.Msg{Dir: "out", Kind: "text", Text: "这条消息要完整复制", At: "2026-11-23T09:06:13+08:00"}, id: 1},
		{Msg: chat.Msg{Dir: "in", Kind: "file", Name: "报告.pdf", Path: `D:/recv/报告.pdf`, Size: 1024, At: "2026-11-23T09:07:00+08:00"}, id: 2},
	}
	tt := ui.NewTester(a.view, 800, 600)

	// 文本消息：右键气泡 → 复制消息 → 剪贴板为完整原文。
	if err := tt.RightClick("这条消息要完整复制"); err != nil {
		t.Fatalf("右键文本气泡失败: %v", err)
	}
	if menu := tt.Menu(); len(menu) == 0 {
		t.Fatal("右键文本气泡后没有出现右键菜单")
	}
	if err := tt.ChooseMenuItem("复制消息"); err != nil {
		t.Fatalf("右键菜单里没有「复制消息」: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if got := tt.Clipboard(); got != "这条消息要完整复制" {
		t.Errorf("剪贴板应为整条消息，实际 %q", got)
	}

	// 文件消息：复制保存路径。
	if err := tt.RightClick("报告.pdf"); err != nil {
		t.Fatalf("右键文件气泡失败: %v", err)
	}
	if err := tt.ChooseMenuItem("复制消息"); err != nil {
		t.Fatalf("右键菜单里没有「复制消息」: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if got := tt.Clipboard(); got != `D:/recv/报告.pdf` {
		t.Errorf("文件消息应复制路径，实际 %q", got)
	}
}

// TestFolderPendingBubble 发送文件夹时立即出现占位气泡：排队显示「等待
// 发送」，传输中气泡自身显示进度（发送中 N%），完成后按 ID 原位替换成
// 正式气泡（不重复）；失败时显示「发送失败」。
func TestFolderPendingBubble(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub, isMobile: false}
	fp := "ab" + strings.Repeat("0", 62)
	a.current = fp
	tt := ui.NewTester(a.view, 800, 600)

	pending := chat.Msg{ID: "folder-1", Dir: "out", Kind: "folder", Name: "项目资料",
		Path: `D:/x/项目资料`, Size: 3000, At: "2026-11-23T14:00:00+08:00", Pending: true}
	a.appendMsg(fp, pending)
	tt.Frame()
	if !tt.HasText("等待发送") {
		t.Errorf("占位气泡应显示「等待发送」，实际 %q", tt.Texts())
	}

	// 传输进行中：气泡本身显示进度。
	a.progress = &chat.Progress{FP: fp, ID: "folder-1", Name: "项目资料", Sent: 1500, Total: 3000, Dir: "out"}
	tt.Frame()
	if !tt.HasText("发送中 50%") {
		t.Errorf("传输中应显示「发送中 50%%」，实际 %q", tt.Texts())
	}

	// 完成：原位替换成正式气泡，不重复、无进度字样。
	final := pending
	final.Pending = false
	before := len(a.msgs)
	a.appendMsg(fp, final)
	tt.Frame()
	if len(a.msgs) != before {
		t.Errorf("完成消息应原位替换而非新增: %d -> %d", before, len(a.msgs))
	}
	if tt.HasText("发送中 50%") || tt.HasText("等待发送") {
		t.Error("完成后不应再显示进度字样")
	}
	if !tt.HasText("打开所在文件夹") {
		t.Error("完成的文件夹气泡内应有「打开所在文件夹」按钮")
	}

	// 失败：占位气泡换成「发送失败」样式。
	fail := pending
	fail.Failed = true
	a.appendMsg(fp, fail)
	tt.Frame()
	if !tt.HasText("发送失败") {
		t.Errorf("失败后应显示「发送失败」，实际 %q", tt.Texts())
	}
}
