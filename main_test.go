package main

import (
	"testing"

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
	hub, err := chat.NewHub(dir, "测试设备")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.StopListen)
	a := &application{hub: hub, isMobile: false}
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"＋ 添加好友", "选择一个联系人开始聊天", "测试设备"} {
		if !tt.HasText(want) {
			t.Errorf("缺少文本 %q，实际 %q", want, tt.Texts())
		}
	}
}
