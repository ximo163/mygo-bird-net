package main

import (
	"strings"
	"testing"
	"time"

	"birdnet/internal/chat"

	"github.com/egoist/mygo/ui"
)

// shareTestApp 造一个带 hub 的测试应用（视图层分享测试的公共前缀）。
func shareTestApp(t *testing.T) *application {
	t.Helper()
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	a := &application{hub: hub, isMobile: false}
	a.current = "ab" + strings.Repeat("0", 62)
	return a
}

// TestSharePickModalRender 分享方式弹窗：每次必选——两种模式都列出、各自的
// 代价与风险提示都在（复制=磁盘代价；链接=在线/源失效/文件夹标记）、待分享
// 清单可见；点「复制分享」启动批次并关闭弹窗、清空批次状态。
func TestSharePickModalRender(t *testing.T) {
	a := shareTestApp(t)
	a.shareFP = a.current
	a.shareItems = []sharePickItem{
		{path: `C:\docs\报表.xlsx`, name: "报表.xlsx"},
		{path: `C:\docs\项目资料`, name: "项目资料", isDir: true},
	}
	a.showShare = true
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"分享方式", "复制分享", "原地链接分享", "报表.xlsx", "项目资料", "每次分享都需重新选择"} {
		if !tt.HasText(want) {
			t.Errorf("分享弹窗缺少 %q，实际 %q", want, tt.Texts())
		}
	}
	// 两种模式的风险提示：复制的磁盘代价；链接的在线要求、源失效与文件夹标记。
	for _, want := range []string{"多占一份磁盘空间", "你必须保持在线", "移动、修改或删除原件会让分享失效", "分享标记"} {
		if !tt.HasText(want) {
			t.Errorf("分享弹窗缺少风险提示 %q，实际 %q", want, tt.Texts())
		}
	}
	// 点「复制分享」：弹窗关闭、批次状态清空（hub 没有连上对方，后台批次
	// 会很快失败——headless 下 toast 不可见，这里只验弹窗状态机）。
	if err := tt.Click("复制分享"); err != nil {
		t.Fatalf("点击复制分享失败: %v", err)
	}
	tt.Frame()
	if a.showShare {
		t.Error("选定模式后分享弹窗应关闭")
	}
	if a.shareItems != nil {
		t.Error("选定模式后批次状态应清空")
	}
}

// TestShareCardInStates 收到的分享卡按下载状态机渲染：未下载显示「下载」、
// active 显示「继续下载」、done 显示「已下载」与打开入口、canceled 显示
// 「已取消」；点「下载」不会 panic（对方不在线时后台报错，headless 不可见）。
func TestShareCardInStates(t *testing.T) {
	a := shareTestApp(t)
	fp := a.current
	at := time.Now().Format(time.RFC3339)
	card := func(id, name string, idx int) msgView {
		return msgView{Msg: chat.Msg{ID: id, Dir: "in", Kind: "share", Name: name, Size: 100, ShareID: id, At: at}, id: idx}
	}
	a.msgs = []msgView{
		card("sh-new", "新分享.zip", 1),
		card("sh-act", "下到一半.zip", 2),
		card("sh-done", "已完成.zip", 3),
		card("sh-cx", "被取消.zip", 4),
	}
	a.inShares = map[string]chat.ShareDownload{
		"sh-act":  {ShareID: "sh-act", Peer: fp, State: chat.ShareStateActive},
		"sh-done": {ShareID: "sh-done", Peer: fp, State: chat.ShareStateDone, Path: `C:\dl\已完成.zip`},
		"sh-cx":   {ShareID: "sh-cx", Peer: fp, State: chat.ShareStateCanceled},
	}
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"新分享.zip", "下到一半.zip", "已完成.zip", "被取消.zip",
		"下载", "继续下载", "已下载", "已取消", "打开所在文件夹"} {
		if !tt.HasText(want) {
			t.Errorf("分享卡缺少 %q，实际 %q", want, tt.Texts())
		}
	}
	// 点未下载卡片的「下载」：走 RequestShare 动作（对方不在线后台报错），不 panic。
	if err := tt.Click("下载"); err != nil {
		t.Fatalf("点击下载失败: %v", err)
	}
	tt.Frame()
}

// TestShareCardOutStates 发出的分享卡按 manifest 缓存渲染：生效中的原地链接
// 带「直链共享中」徽章（应用内可靠标识）与「取消分享」按钮；复制分享标注
// 模式；缓存里找不到的（manifest 已删 = 已取消）只显示「已取消」。
func TestShareCardOutStates(t *testing.T) {
	a := shareTestApp(t)
	at := time.Now().Format(time.RFC3339)
	card := func(id, name string, idx int) msgView {
		return msgView{Msg: chat.Msg{ID: id, Dir: "out", Kind: "share", Name: name, Size: 100, ShareID: id, At: at}, id: idx}
	}
	a.msgs = []msgView{
		card("sh-out-copy", "快照分享.zip", 1),
		card("sh-out-link", "直链文件夹", 2),
		card("sh-out-gone", "已取消的分享.zip", 3),
	}
	a.outShares = map[string]chat.Share{
		"sh-out-copy": {ID: "sh-out-copy", Mode: chat.ShareModeCopy, Name: "快照分享.zip", Kind: "file"},
		"sh-out-link": {ID: "sh-out-link", Mode: chat.ShareModeLink, Name: "直链文件夹", Kind: "folder"},
	}
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"直链共享中", "复制分享", "原地链接", "取消分享", "已取消", "对方点「下载」后才开始传输"} {
		if !tt.HasText(want) {
			t.Errorf("发出的分享卡缺少 %q，实际 %q", want, tt.Texts())
		}
	}
}

// TestShareMarkAskModal 标记失败确认弹窗：显示失败原因、点「仍要继续」回
// true、点「取消这项」回 false、直接关掉弹窗也按 false（不继续）回话——
// 三条路径都不能让分享 goroutine 干等。
func TestShareMarkAskModal(t *testing.T) {
	a := shareTestApp(t)

	// 点「仍要继续」→ true。
	a.markAskName = "项目资料"
	a.markAskErr = "permission denied"
	ch := make(chan bool, 1)
	a.markAskCh = ch
	a.showMarkAsk = true
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"标记分享文件夹失败", "项目资料", "permission denied", "仍要继续", "取消这项"} {
		if !tt.HasText(want) {
			t.Errorf("标记失败弹窗缺少 %q，实际 %q", want, tt.Texts())
		}
	}
	if err := tt.Click("仍要继续"); err != nil {
		t.Fatalf("点击仍要继续失败: %v", err)
	}
	tt.Frame()
	select {
	case cont := <-ch:
		if !cont {
			t.Error("点了仍要继续却回了 false")
		}
	default:
		t.Error("点击后没有回话")
	}

	// 点「取消这项」→ false。
	a.markAskName = "项目资料"
	ch2 := make(chan bool, 1)
	a.markAskCh = ch2
	a.showMarkAsk = true
	tt2 := ui.NewTester(a.view, 800, 600)
	if err := tt2.Click("取消这项"); err != nil {
		t.Fatalf("点击取消这项失败: %v", err)
	}
	tt2.Frame()
	select {
	case cont := <-ch2:
		if cont {
			t.Error("点了取消这项却回了 true")
		}
	default:
		t.Error("点击后没有回话")
	}

	// 直接关掉弹窗（背景 / Esc）：按不继续回话，goroutine 不干等。
	ch3 := make(chan bool, 1)
	a.markAskCh = ch3
	a.showMarkAsk = true
	tt3 := ui.NewTester(a.view, 800, 600)
	a.showMarkAsk = false // 模拟点背景 / Esc 关掉
	tt3.Frame()
	select {
	case cont := <-ch3:
		if cont {
			t.Error("关掉弹窗应回 false（不继续）")
		}
	default:
		t.Error("关掉弹窗后没有回话")
	}
}

// TestShareMsgCopyText 分享卡右键复制取分享名（没有 Text 正文可复制）。
func TestShareMsgCopyText(t *testing.T) {
	m := chat.Msg{Kind: "share", Name: "假期照片"}
	if got := msgCopyText(m); got != "假期照片" {
		t.Errorf("分享卡复制应取分享名，实际 %q", got)
	}
}
