package main

import (
	"testing"
	"time"

	"birdnet/internal/chat"
	"birdnet/internal/relay"
	"birdnet/internal/relayclient"

	"github.com/egoist/mygo/ui"
)

// newRelayUIApp 造一个带真实 hub 的测试应用 + 一个真实回环中继
// （视图层中继配置测试的公共前缀，同 shareTestApp 先例）。
func newRelayUIApp(t *testing.T) (*application, *relay.Server) {
	t.Helper()
	hub, err := chat.NewHub(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hub.Close)
	srv, err := relay.NewServer(t.TempDir(), relay.Options{Rate: 100000, Burst: 100000})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	if err := srv.Listen("127.0.0.1:0"); err != nil {
		t.Fatalf("relay.Listen: %v", err)
	}
	t.Cleanup(srv.Close)
	return &application{hub: hub, isMobile: false}, srv
}

// settleRelayUI 手动补上 a.update 回调会做的事（headless 下 a.win == nil，
// goroutine 里的状态回写被丢掉——同 TestGroupManageModalCreator 对
// OnGroupEvent 的处理：轮询真实效果到手后，手动模拟回调把 UI 状态落定）。
func settleRelayUI(a *application, configured bool) {
	a.relayBusy = false
	a.refreshRelayStatus()
	if configured {
		a.showRelay = false
	}
}

// waitRelayConfigured 轮询真实的 hub 配置状态（中继注册是网络动作）。
func waitRelayConfigured(t *testing.T, a *application, want bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && a.hub.RelayConfigured() != want {
		time.Sleep(20 * time.Millisecond)
	}
	if a.hub.RelayConfigured() != want {
		t.Fatalf("中继配置状态应为 %v", want)
	}
}

// TestRelaySettingsEntry 设置弹窗里的中继行：未配置状态显示、点「配置…」
// 打开中继弹窗并关掉设置弹窗（不叠两个弹窗）。
func TestRelaySettingsEntry(t *testing.T) {
	a, _ := newRelayUIApp(t)
	a.refreshRelayStatus() // 侧栏点设置时会做的一次性缓存重建
	a.showSettings = true
	tt := ui.NewTester(a.view, 800, 600)
	if !tt.HasText("密文中继（离线消息）：未配置") {
		t.Errorf("设置弹窗应显示中继未配置状态，实际 %q", tt.Texts())
	}
	if err := tt.Click("配置…"); err != nil {
		t.Fatalf("点击配置…失败: %v", err)
	}
	tt.Frame()
	if a.showSettings {
		t.Error("打开中继弹窗应先关掉设置弹窗")
	}
	if !a.showRelay {
		t.Error("点「配置…」应打开中继弹窗")
	}
}

// TestRelayModalRenderNotConfigured 未配置状态的中继弹窗：标题、未配置提示、
// URL 输入框与 pin 纪律说明都在；空输入直接点「配置中继」给出行内错误
// （同步校验，不出弹窗）。
func TestRelayModalRenderNotConfigured(t *testing.T) {
	a, _ := newRelayUIApp(t)
	a.openRelayModal()
	tt := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{
		"密文中继", "未配置：对方离线时发不出消息",
		"中继 URL（bnrelay://主机:端口/<pin>，中继启动时打印，由运维者分发）",
		"pin 是中继身份的指纹", "不会静默信任", "配置中继",
	} {
		if !tt.HasText(want) {
			t.Errorf("中继弹窗缺少 %q，实际 %q", want, tt.Texts())
		}
	}
	if tt.HasText("清除配置") {
		t.Error("未配置时不应有清除配置按钮")
	}
	// 空输入提交：同步给出行内错误，弹窗保持打开。
	if err := tt.Click("配置中继"); err != nil {
		t.Fatalf("点击配置中继失败: %v", err)
	}
	tt.Frame()
	if !a.showRelay {
		t.Error("空输入提交后弹窗应保持打开")
	}
	if a.relayErr == "" {
		t.Fatal("空输入提交应给出行内错误")
	}
	tt.Frame()
	if !tt.HasText("请粘贴中继 URL") {
		t.Errorf("行内错误未显示，实际 %q", tt.Texts())
	}
}

// TestRelayModalConfigureE2E 点「配置中继」真实走通：hub 向真实回环中继
// 注册邮箱并持久化配置；随后弹窗按已配置状态渲染（当前 URL、清除入口）。
func TestRelayModalConfigureE2E(t *testing.T) {
	a, srv := newRelayUIApp(t)
	a.openRelayModal()
	a.relayInput = relayclient.FormatURL(srv.Addr(), srv.Pin())
	tt := ui.NewTester(a.view, 800, 600)
	if err := tt.Click("配置中继"); err != nil {
		t.Fatalf("点击配置中继失败: %v", err)
	}
	waitRelayConfigured(t, a, true)
	if _, ok := a.hub.Store().RelayConfig(); !ok {
		t.Fatal("配置应已持久化到 settings 层")
	}
	settleRelayUI(a, true) // 手动补 a.update 回调（headless 丢回写）

	// 重开弹窗：已配置状态渲染当前 URL 与清除入口，不再显示未配置提示。
	a.openRelayModal()
	tt2 := ui.NewTester(a.view, 800, 600)
	for _, want := range []string{"已配置：" + srv.Addr(), "清除配置", "配置中继", "对方离线时"} {
		if !tt2.HasText(want) {
			t.Errorf("已配置弹窗缺少 %q，实际 %q", want, tt2.Texts())
		}
	}
	if tt2.HasText("未配置：对方离线时发不出消息") {
		t.Error("配置后不应再显示未配置提示")
	}
}

// TestRelayModalBusyGuard 配置进行中（relayBusy）的防重复：按钮变成
// 「配置中…」并禁用（视觉反馈）；动作层再收到点击/调用也被挡下，不发起新
// 动作。pin 不同的重配被 hub 拒绝、必须先显式清除，是核心层行为，由
// internal/chat 的 TestConfigureRelayPinImmutable 覆盖（弹窗把 hub 的错误
// 原样显示——错误态渲染由空输入用例覆盖）。
func TestRelayModalBusyGuard(t *testing.T) {
	a, srv := newRelayUIApp(t)
	a.openRelayModal()
	a.relayInput = relayclient.FormatURL(srv.Addr(), srv.Pin())
	tt := ui.NewTester(a.view, 800, 600)

	// busy 视觉状态：按钮变「配置中…」，不再显示「配置中继」。
	a.relayBusy = true
	tt.Frame()
	if !tt.HasText("配置中…") {
		t.Errorf("busy 时按钮应显示「配置中…」，实际 %q", tt.Texts())
	}
	if tt.HasText("配置中继") {
		t.Error("busy 时不应再显示「配置中继」")
	}
	// 动作层守卫：busy 期间直接调用也不发起动作（Disabled 挡点击之外的
	// 第二道防线）。
	a.configureRelay()
	if a.hub.RelayConfigured() {
		t.Fatal("busy 期间的动作调用不应触发配置")
	}
	// busy 解除后正常配置落地。
	a.relayBusy = false
	tt.Frame()
	if err := tt.Click("配置中继"); err != nil {
		t.Fatalf("点击配置中继失败: %v", err)
	}
	waitRelayConfigured(t, a, true)
	settleRelayUI(a, true) // 手动补 a.update 回调（headless 丢回写）
	if cfg, ok := a.hub.Store().RelayConfig(); !ok || cfg.Pin != srv.Pin() || cfg.URL != srv.Addr() {
		t.Fatalf("配置应记录真实中继的地址与 pin，实际 %+v ok=%v", cfg, ok)
	}
}

// TestRelayModalClear 点「清除配置」真实清掉 hub 的中继配置，弹窗回到
// 未配置状态。
func TestRelayModalClear(t *testing.T) {
	a, srv := newRelayUIApp(t)
	if err := a.hub.ConfigureRelay(relayclient.FormatURL(srv.Addr(), srv.Pin())); err != nil {
		t.Fatalf("先配置真实中继: %v", err)
	}
	a.openRelayModal()
	tt := ui.NewTester(a.view, 800, 600)
	if err := tt.Click("清除配置"); err != nil {
		t.Fatalf("点击清除配置失败: %v", err)
	}
	waitRelayConfigured(t, a, false)
	settleRelayUI(a, false) // 手动补 a.update 回调（headless 丢回写）

	a.openRelayModal()
	tt2 := ui.NewTester(a.view, 800, 600)
	if !tt2.HasText("密文中继") || !tt2.HasText("未配置：对方离线时发不出消息") {
		t.Errorf("清除后弹窗应回到未配置状态，实际 %q", tt2.Texts())
	}
	if tt2.HasText("清除配置") {
		t.Error("清除后不应再有清除配置按钮")
	}
}
