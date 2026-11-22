// BirdNet —— 局域网点对点聊天与文件传输（原生 UI 版，Windows / Android 双端）。
//
// 界面由 MyGo 的 package ui 直接用 Go 绘制：没有 webview、没有前端构建。
// UI 标准遵循 mygo-music 的官方实践（调色板、SVG 图标、组件动画、隐藏标题栏）。
// 连接方式：不扫描网段，凭对方提供的 ip:端口 直连；首次连接需对方同意；
// 传输全程 TLS 加密（ed25519 指纹校验）。
//
// 文件分工：
//   - app.go        应用状态、生命周期、事件接线
//   - actions.go    连接 / 二维码 / 扫码 / 设置等动作
//   - ui_kit.go     调色板与通用组件（图标按钮、胶囊按钮）
//   - icons.go      24 点网格 SVG 图标集
//   - ui_main.go    根视图与侧栏
//   - ui_chat.go    聊天窗格与气泡
//   - ui_modals.go  全部弹窗
package main

func main() {
	run()
}
