package main

import "github.com/egoist/mygo/ui"

// 图标都画在 24 点网格上，取文字的颜色：发送/附加等主动作用用实心，
// 其余用 1.75 点描边（与 mygo-music 的官方实践一致）。

func strokeIcon(paths string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round">` + paths + `</svg>`))
}

func fillIcon(paths string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="currentColor">` + paths + `</svg>`))
}

var (
	iconSend = fillIcon(`<path d="M3.4 20.3 21 12 3.4 3.7l.1 6.5L15 12l-11.5 1.8z"/>`)
	iconClip = strokeIcon(`<path d="m21.4 11.1-8.5 8.5a5.5 5.5 0 0 1-7.8-7.8l8.5-8.5a3.7 3.7 0 0 1 5.2 5.2l-8.5 8.5a1.8 1.8 0 0 1-2.6-2.6l7.9-7.8"/>`)
	iconPlus = strokeIcon(`<path d="M12 5v14"/><path d="M5 12h14"/>`)

	// 文件夹：发送文件夹入口与「打开所在文件夹」定位按钮。
	iconFolder     = strokeIcon(`<path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.7-.9L9.6 3.9A2 2 0 0 0 7.9 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/>`)
	iconFolderOpen = strokeIcon(`<path d="M4 20h13.4a2 2 0 0 0 1.9-1.4l2-6.5A1.3 1.3 0 0 0 20 10.5H6.6a2 2 0 0 0-1.9 1.4l-2 6.5"/><path d="M4 20V5a2 2 0 0 1 2-2h4.9a2 2 0 0 1 1.7.9l.8 1.2a2 2 0 0 0 1.7.9H18a2 2 0 0 1 2 2v3"/>`)

	iconQR   = strokeIcon(`<rect x="3" y="3" width="7" height="7" rx="1"/><rect x="14" y="3" width="7" height="7" rx="1"/><rect x="3" y="14" width="7" height="7" rx="1"/><path d="M14 14h3v3h-3z"/><path d="M21 14v.01"/><path d="M14 21v.01"/><path d="M17.5 17.5h.01"/><path d="M21 21v.01"/>`)
	iconScan = strokeIcon(`<path d="M3 7V5a2 2 0 0 1 2-2h2"/><path d="M17 3h2a2 2 0 0 1 2 2v2"/><path d="M21 17v2a2 2 0 0 1-2 2h-2"/><path d="M7 21H5a2 2 0 0 1-2-2v-2"/><circle cx="12" cy="12" r="3.5"/>`)
	iconLink = strokeIcon(`<path d="M10 13a5 5 0 0 0 7.5.5l3-3a5 5 0 0 0-7-7l-1.7 1.7"/><path d="M14 11a5 5 0 0 0-7.5-.5l-3 3a5 5 0 0 0 7 7l1.7-1.7"/>`)
	iconCopy = strokeIcon(`<rect x="8" y="8" width="13" height="13" rx="2"/><path d="M5 16H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2v1"/>`)
	// iconDownload 是分享卡的「下载 / 继续下载」：箭头向下落入托盘。
	iconDownload = strokeIcon(`<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><path d="m7 10 5 5 5-5"/><path d="M12 15V3"/>`)

	iconBack  = strokeIcon(`<path d="m15 18-6-6 6-6"/>`)
	iconMore  = fillIcon(`<circle cx="5" cy="12" r="1.9"/><circle cx="12" cy="12" r="1.9"/><circle cx="19" cy="12" r="1.9"/>`)
	iconX     = strokeIcon(`<path d="M18 6 6 18"/><path d="m6 6 12 12"/>`)
	iconCheck = strokeIcon(`<path d="m5 12 4 4L19 6"/>`)
	// 已读回执：单对钩=已发送，双对钩=对方已读。
	iconChecks = strokeIcon(`<path d="M17 7 7.5 17.5 3.5 13.5"/><path d="m21.5 7.5-9 10"/>`)

	iconSettings = strokeIcon(`<path d="M12.22 2h-.44a2 2 0 0 0-2 2v.18a2 2 0 0 1-1 1.73l-.43.25a2 2 0 0 1-2 0l-.15-.08a2 2 0 0 0-2.73.73l-.22.38a2 2 0 0 0 .73 2.73l.15.1a2 2 0 0 1 1 1.72v.51a2 2 0 0 1-1 1.74l-.15.09a2 2 0 0 0-.73 2.73l.22.38a2 2 0 0 0 2.73.73l.15-.08a2 2 0 0 1 2 0l.43.25a2 2 0 0 1 1 1.73V20a2 2 0 0 0 2 2h.44a2 2 0 0 0 2-2v-.18a2 2 0 0 1 1-1.73l.43-.25a2 2 0 0 1 2 0l.15.08a2 2 0 0 0 2.73-.73l.22-.39a2 2 0 0 0-.73-2.73l-.15-.08a2 2 0 0 1-1-1.74v-.5a2 2 0 0 1 1-1.74l.15-.09a2 2 0 0 0 .73-2.73l-.22-.38a2 2 0 0 0-2.73-.73l-.15.08a2 2 0 0 1-2 0l-.43-.25a2 2 0 0 1-1-1.73V4a2 2 0 0 0-2-2z"/><circle cx="12" cy="12" r="3"/>`)
	iconUserPlus = strokeIcon(`<circle cx="9" cy="8" r="4"/><path d="M2 21a7 7 0 0 1 12.2-4.7"/><path d="M19 8v6"/><path d="M22 11h-6"/>`)
	iconTrash    = strokeIcon(`<path d="M3 6h18"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6"/><path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/>`)
	iconUser     = strokeIcon(`<circle cx="12" cy="8" r="4"/><path d="M4 21a8 8 0 0 1 16 0"/>`)
	// iconUsers 是群聊：两个并肩的人形（群侧栏行 / 建群按钮 / 群头像）。
	iconUsers = strokeIcon(`<circle cx="9" cy="8" r="3.4"/><path d="M2.6 20a6.4 6.4 0 0 1 12.8 0"/><circle cx="17" cy="9" r="2.6"/><path d="M16.5 14.3a5.2 5.2 0 0 1 5 5.7"/>`)

	// iconBird 是空聊天区的占位：一只收翅的小鸟。
	iconBird = strokeIcon(`<path d="M16 7h.01"/><path d="M3.4 18H12a8 8 0 0 0 8-8V7a4 4 0 0 0-7.9-.8"/><path d="M5 10 2 13h7"/><path d="M8 18v3"/><path d="M12 18v3"/><path d="M16 18v3"/>`)
)
