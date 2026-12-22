package app

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// palette 持有应用的全部颜色，分明暗两套（与 mygo-music 的官方实践一致）。
type palette struct {
	dark     bool
	bg       ui.Color // 内容区背景
	sidebar  ui.Color // 侧栏背景
	text     ui.Color
	muted    ui.Color
	faint    ui.Color
	hairline ui.Color
	hover    ui.Color
	press    ui.Color
	accent   ui.Color
	onAccent ui.Color
	danger   ui.Color
}

// useAccent 让强调色连着它的悬停与按压态一起生效。
func useAccent(t *ui.Theme, p palette) {
	black, white := ui.Hex("#000000"), ui.Hex("#ffffff")
	t.Accent, t.AccentText = p.accent, p.onAccent
	t.AccentHover, t.AccentPressed = p.accent.MixOklab(black, 0.1), p.accent.MixOklab(black, 0.2)
	if p.dark {
		t.AccentHover, t.AccentPressed = p.accent.MixOklab(white, 0.15), p.accent.MixOklab(black, 0.15)
	}
}

// paletteFor 按明暗外观返回调色板。BirdNet 的强调色是绿（信鸽）。
func paletteFor(t *ui.Theme) palette {
	if t.Dark {
		return palette{
			dark:     true,
			bg:       ui.Hex("#141416"),
			sidebar:  ui.Hex("#1c1c1f"),
			text:     ui.Hex("#f5f5f7"),
			muted:    ui.RGBA(235, 235, 245, 0.56),
			faint:    ui.RGBA(235, 235, 245, 0.3),
			hairline: ui.RGBA(255, 255, 255, 0.07),
			hover:    ui.RGBA(255, 255, 255, 0.06),
			press:    ui.RGBA(255, 255, 255, 0.1),
			accent:   ui.Oklch(0.72, 0.17, 152),
			onAccent: ui.Hex("#0b1a10"),
			danger:   ui.Hex("#ff6b6b"),
		}
	}
	return palette{
		bg:       ui.Hex("#ffffff"),
		sidebar:  ui.Hex("#f4f4f6"),
		text:     ui.Hex("#1d1d1f"),
		muted:    ui.RGBA(60, 60, 67, 0.62),
		faint:    ui.RGBA(60, 60, 67, 0.32),
		hairline: ui.RGBA(0, 0, 0, 0.07),
		hover:    ui.RGBA(0, 0, 0, 0.04),
		press:    ui.RGBA(0, 0, 0, 0.08),
		accent:   ui.Oklch(0.63, 0.17, 152),
		onAccent: ui.Hex("#ffffff"),
		danger:   ui.Hex("#dc2626"),
	}
}

// topBarHeight 是窗口顶部放系统按钮的条的高度（标题栏隐藏时）。
const topBarHeight = 40

// reveal 是内容块出现/消失时的展开收起过渡（连接中、错误提示、防火墙命令等）。
var reveal = ui.ElementTransition{
	Animation: &ui.Snappy,
	Enter:     &ui.Motion{Collapse: true},
	Exit:      &ui.Motion{Collapse: true},
}

// modalBackdrop 让遮罩连同面板整体淡入淡出。backdrop 是 overlay 的直接
// 子节点，享有框架对 overlay 的 Enter/Exit 特例：退场的 ghost 会连同子树
// （面板）一起播放，不必延迟 open=false 也能有平滑退场。
//
// 注意 mygo v0.10 的 Transition 要求「元素本帧新生、且父节点上一帧就在」，
// 而 DialogBase 的 panel 父节点（backdrop）与它同帧新建，挂在 panel 上的
// Enter/Exit 会被跳过——这就是之前弹窗硬切的根因。
var modalBackdrop = ui.ElementTransition{
	Animation: &ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut},
	Enter:     &ui.Motion{Opacity: 0},
	Exit:      &ui.Motion{Opacity: 0, Scale: 0.97},
}

// modalSpring 是弹窗面板入场的弹簧：周期比 ui.Snappy（500ms）短一档、
// Bounce 拉到 ui.Bouncy 的 0.3，行程拉大后过冲才看得见——出「弹入」感
// 而非慢慢飘到位（档位参照 mygo-music 的活跃卡片动画）。
var modalSpring = ui.Animation{Spring: ui.SpringOptions{Duration: 400 * time.Millisecond, Bounce: 0.3}}

// animatedModal 与 ui.Modal 外观一致，但打开时面板缩放上浮淡入、关闭时
// 随遮罩整体淡出，解决「设置 / 二维码 / 添加好友」硬切没有过渡的问题。
func (a *application) animatedModal(c *ui.Context, key string, open *bool, fn func()) {
	t := c.Theme()
	// 固定 key：弹窗按打开顺序切换时，过渡状态才不会串到别的弹窗上。
	ui.DialogBase(c.Key(key), open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.4)).Transition(modalBackdrop)
		w, h := 1020, 700
		if a.win != nil {
			w, h = a.win.ContentSize()
		}
		panel.Padding(t.Space(5)).Gap(t.Space(3)).Radius(t.Space(2.5)).
			Background(t.Background).
			MaxWidth(float32(w)-t.Space(10)).MaxHeight(float32(h)-t.Space(10)).
			Shadow(0, 10, 30, 0, ui.RGBA(0, 0, 0, 0.3))

		// 面板入场用 mygo 官方的 flyout 配方（AnimatePose 一次性姿态）：
		// 首帧摆起始姿态并请求下一帧，次帧归位，弹簧从起始过渡到原位。
		// ui.Local 绑在 panel 上；弹窗关闭后面板节点销毁，下次打开状态
		// 自然重置，入场每次都会重播。
		entered := ui.Local(panel, "modal-entered", func() bool { return false })
		pose := ui.Pose{}
		if !*entered {
			// Fade 语义是 0=不透明、1=消失（与直觉相反）：取 1 让淡入走满
			// 全程（不透明度 0→1），起步姿态才撑得起弹簧的行程。
			pose, *entered = ui.Pose{Y: 14, Scale: 0.92, Fade: 1}, true
			c.Invalidate()
		}
		panel.AnimatePose(pose, modalSpring)

		fn()
	})
}

// enterFromX 给弹窗里的新内容块做横向滑入（tab 切换）。元素换新 key 时
// 状态自然重置，所以每次切换都会重播；同样用一次性姿态而非 Transition。
func enterFromX(c *ui.Context, e ui.Element, x float32) ui.Element {
	entered := ui.Local(e, "enter-from-x", func() bool { return false })
	pose := ui.Pose{}
	if !*entered {
		pose, *entered = ui.Pose{X: x}, true
		c.Invalidate()
	}
	return e.AnimatePose(pose, ui.Snappy)
}

// iconButton 是无边框图标按钮：悬停时浮出一圈软底色，按下微微缩一下
// （官方实践 ui_kit 的做法）。
func iconButton(c *ui.Context, icon *ui.SVG, size float32, color ui.Color, label string) ui.Element {
	b := ui.ButtonBase(c).Size(size+16, size+16).Center().Radius(999).Label(label).TextColor(color)
	bg := ui.Transparent
	if b.Hovered() {
		bg = ui.RGBA(128, 128, 128, 0.14)
	}
	b.Background(b.AnimateColor("bg", bg, ui.Animation{Duration: 120 * time.Millisecond}))
	pose := ui.Pose{}
	if b.Pressed() {
		pose.Scale = 0.88
	}
	b.AnimatePose(pose, ui.Snappy)
	b.Children(func() { ui.Icon(c, icon).Size(size, size) })
	return b
}

// pillButton 是带图标和文字的圆角按钮，主动作用（如「添加好友」「发送」）用。
func pillButton(c *ui.Context, icon *ui.SVG, label string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Height(36).PaddingX(18).Gap(8).Radius(999).AlignItems(ui.Center).TextColor(t.AccentText)
	fill := t.Accent
	if b.Hovered() {
		fill = t.AccentHover
	}
	b.Background(b.AnimateColor("bg", fill, ui.Animation{Duration: 120 * time.Millisecond}))
	pose := ui.Pose{}
	if b.Pressed() {
		pose.Scale = 0.96
	}
	b.AnimatePose(pose, ui.Snappy)
	b.Children(func() {
		if icon != nil {
			ui.Icon(c, icon).Size(14, 14)
		}
		ui.Text(c, label).FontSize(14).FontWeight(600).SingleLine()
	})
	return b
}
