package main

import (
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
	t.Cleanup(hub.StopListen)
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
	s, err := chat.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	const fp = "a3f32d1ed21819545f323b7fd8463f52bb3fb3fb61d6b41cf8e3c2acaa45203b"
	if err := s.SaveContact(chat.Contact{FP: fp, Name: "重启前的好友", Addr: "192.168.1.9:27950"}); err != nil {
		t.Fatal(err)
	}
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.StopListen)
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
	t.Cleanup(hub.StopListen)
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

// TestDropWithoutContact 没选联系人时拖文件进来应提示而不是崩溃。
func TestDropWithoutContact(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.StopListen)
	a := &application{hub: hub, isMobile: false}
	tt := ui.NewTester(a.view, 800, 600)
	// 占位聊天区没有投放目标，DropFiles 应返回 false（没有元素接收）。
	if tt.DropFiles(400, 300, `C:\temp\a.txt`) {
		t.Error("未打开聊天时不应有投放目标")
	}
}
