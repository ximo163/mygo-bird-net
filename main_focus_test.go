package main

import (
	"testing"

	"birdnet/internal/chat"

	"github.com/egoist/mygo/ui"
)

// TestFocusAfterEnterSend 复现回车发送后输入框焦点是否保留：
// 聚焦输入框 → 输入文字 → 回车发送 → 再输入，若焦点还在 draft 里能接到新文字。
func TestFocusAfterEnterSend(t *testing.T) {
	dir := t.TempDir()
	hub, err := chat.NewHub(dir, "测试设备")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.StopListen)
	a := &application{hub: hub, isMobile: false}
	a.current = "ab" + string(rune('0'))
	tt := ui.NewTester(a.view, 800, 600)

	// 点击底部输入框获得焦点，输入文字。
	tt.ClickAt(400, 575)
	tt.Type("hello")
	if a.draft != "hello" {
		t.Fatalf("输入未进入 draft: %q", a.draft)
	}
	// 回车发送。
	tt.Key(0, ui.KeyEnter)
	if a.draft != "" {
		t.Fatalf("回车后 draft 应被清空: %q", a.draft)
	}
	// 再输入：焦点若还在输入框，draft 应接到新文字。
	tt.Type("world")
	if a.draft != "world" {
		t.Fatalf("回车发送后输入框失去焦点，draft = %q", a.draft)
	}
}
