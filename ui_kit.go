package main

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

// modalTransition 是弹窗的缩放淡入过渡（参照 mygo-music 的 DialogBase +
// ElementTransition 配方）；modalTabSwap 用于弹窗里切换 tab 的内容。
var modalTransition = ui.ElementTransition{
	Animation: &ui.Snappy,
	Enter:     &ui.Motion{Scale: 0.94, Y: 8},
	Exit:      &ui.Motion{Scale: 0.97, Y: 4},
}

var modalTabSwap = ui.ElementTransition{
	Animation: &ui.Snappy,
	Enter:     &ui.Motion{X: 12},
	Exit:      &ui.Motion{X: -12},
}

// animatedModal 与 ui.Modal 外观一致，但面板带入场/退场动画，解决
// 「设置 / 二维码 / 添加好友」点开时硬切没有过渡的问题。
func (a *application) animatedModal(c *ui.Context, key string, open *bool, fn func()) {
	t := c.Theme()
	// 固定 key：弹窗按打开顺序切换时，过渡状态才不会串到别的弹窗上。
	ui.DialogBase(c.Key(key), open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.4))
		w, h := 1020, 700
		if a.win != nil {
			w, h = a.win.ContentSize()
		}
		panel.Padding(t.Space(5)).Gap(t.Space(3)).Radius(t.Space(2.5)).
			Background(t.Background).
			MaxWidth(float32(w)-t.Space(10)).MaxHeight(float32(h)-t.Space(10)).
			Shadow(0, 10, 30, 0, ui.RGBA(0, 0, 0, 0.3)).
			Transition(modalTransition)
		fn()
	})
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
