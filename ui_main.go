package main

import (
	"fmt"
	"strconv"
	"time"

	"github.com/egoist/mygo/ui"
)

// sidebarWidth 是桌面端侧栏的宽度。
const sidebarWidth = 264

// view 是根视图：每帧从应用状态构建。
func (a *application) view(c *ui.Context) {
	p := palOf(c)

	// 启动阶段失败（实例锁冲突 / 数据库打不开）：GUI 应用没有控制台，
	// 把原因画在窗口里，否则用户只看到一个无声退出的程序。
	if a.startupErr != "" {
		c.Root().Background(p.bg)
		ui.Column(c).Fill().Center().Gap(12).Children(func() {
			ui.Text(c, "BirdNet 无法启动").FontSize(15).TextColor(p.text)
			ui.Text(c, a.startupErr).FontSize(12).TextColor(p.muted)
		})
		return
	}

	if a.hub == nil {
		c.Root().Background(p.bg)
		ui.Column(c).Fill().Center().Gap(12).Children(func() {
			ui.Progress(c, -1).Width(160)
			ui.Text(c, "正在初始化…").TextColor(p.muted)
		})
		return
	}
	if a.toast != "" {
		msg := a.toast
		a.toast = ""
		c.Toast(msg)
	}

	if a.isMobile {
		if a.inChat {
			ui.Box(c.Key("pane-chat")).Fill().Background(p.bg).
				Transition(mobileNav(true)).Children(func() {
				a.chatPane(c, p)
			})
		} else {
			ui.Box(c.Key("pane-list")).Fill().Background(p.sidebar).
				Transition(mobileNav(false)).Children(func() {
				a.sidebar(c, p)
			})
		}
	} else {
		ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
			a.sidebar(c, p)
			ui.Box(c).Grow(1).FillHeight().Background(p.bg).Children(func() {
				// 切换联系人时旧窗格上滑模糊淡出、新窗格淡入（官方 swap 模式）。
				ui.Column(c.Key("chat-" + a.current)).Fill().
					Transition(chatSwap).Children(func() {
					a.chatPane(c, p)
				})
			})
		})
	}
	a.modals(c)
}

// mobileNav 是移动端侧栏与聊天窗格的左右滑动转场。
func mobileNav(forward bool) ui.ElementTransition {
	x := float32(36)
	if !forward {
		x = -36
	}
	return ui.ElementTransition{
		Animation: &ui.Snappy,
		Enter:     &ui.Motion{X: x},
		Exit:      &ui.Motion{X: -x},
	}
}

// chatSwap 是桌面端切换聊天窗格时的模糊交叉过渡。
var chatSwap = ui.ElementTransition{
	Animation: &ui.Snappy,
	Enter:     &ui.Motion{Y: 4, Blur: 4},
	Exit:      &ui.Motion{Y: -4, Blur: 4},
}

// topInset 是桌面端留给窗口按钮条顶部空隙（标题栏隐藏时按钮浮在内容上）。
func (a *application) topInset() float32 {
	if a.isMobile {
		return 0
	}
	return topBarHeight
}

// sidebar 是联系人侧栏（移动端占满全屏）。空白处可拖动窗口。
func (a *application) sidebar(c *ui.Context, p palette) {
	box := ui.Column(c).Fill().Background(p.sidebar)
	if !a.isMobile {
		box.Width(sidebarWidth)
	}
	box.Children(func() {
		// 顶部：我的身份。桌面端顶部条可拖动窗口、给系统按钮让位。
		// 不固定高度：顶部留出系统按钮条的内边距，行高由内容自适应。
		ui.Row(c).Padding(a.topInset()+4, 14, 8, 14).Gap(10).
			AlignItems(ui.Center).DragWindow().Children(func() {
			ui.Avatar(c, a.hub.Name(), nil)
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
				ui.Text(c, a.hub.Name()).FontSize(14).FontWeight(600).SingleLine().Shrink(1).MinWidth(0)
				port := a.hub.Listening()
				if port > 0 {
					ui.Textf(c, "服务中 · 端口 %d", port).FontSize(11.5).TextColor(p.muted).SingleLine().Shrink(1).MinWidth(0)
				} else {
					ui.Text(c, "服务已停止").FontSize(11.5).TextColor(p.muted).SingleLine().Shrink(1).MinWidth(0)
				}
			})
			if iconButton(c.Key("qr"), iconQR, 16, p.muted, "我的二维码").Clicked() {
				a.showMyQR()
			}
			if iconButton(c.Key("settings"), iconSettings, 16, p.muted, "设置").Clicked() {
				a.nick = a.hub.Name()
				a.port = strconv.Itoa(a.hub.Listening())
				a.refreshRelayStatus() // 设置页显示中继状态，只读缓存不逐帧查库
				a.showSettings = true
			}
		})
		// 添加好友 / 新建群聊
		ui.Row(c).Padding(0, 14, 10, 14).Gap(8).Children(func() {
			if pillButton(c.Key("add"), iconUserPlus, "添加好友").Clicked() {
				a.scanMsg = ""
				a.showAdd = true
				a.addScan = a.isMobile // 手机端默认展示扫码
			}
			if iconButton(c.Key("new-group"), iconUsers, 17, p.muted, "新建群聊").Clicked() {
				a.groupTitle = ""
				a.groupSel = map[string]bool{}
				a.showCreateGroup = true
			}
		})
		// 联系人列表 + 群列表合用一个滚动区（群排在联系人上方）。
		a.contactList.Key = func(i int) any {
			if i < len(a.groups) {
				return a.groups[i].ID
			}
			return a.contacts[i-len(a.groups)].FP
		}
		nRows := len(a.groups) + len(a.contacts)
		ui.List(c, &a.contactList, nRows, func(i int) {
			if i < len(a.groups) {
				a.groupRow(c, i, p)
			} else {
				a.contactRow(c, i-len(a.groups), p)
			}
		}).Grow(1).Children(func() {
			if nRows == 0 {
				ui.Column(c).Fill().Center().Gap(8).Children(func() {
					ui.Icon(c, iconBird).Size(44, 44).TextColor(p.faint)
					ui.Text(c, "还没有好友").TextColor(p.muted).FontSize(13.5)
					ui.Text(c, "点击「添加好友」开始").FontSize(12).TextColor(p.faint)
				})
			}
		})
		// 底部状态
		ui.Row(c).Padding(8, 14).Gap(8).AlignItems(ui.Center).
			BorderWidth(0, 1, 0, 0).BorderColor(p.hairline).Children(func() {
			ips := a.localIPs()
			port := a.hub.Listening()
			if len(ips) == 0 || port == 0 {
				ui.Text(c, "无网络").FontSize(11.5).TextColor(p.faint).Grow(1)
				return
			}
			label := ips[0]
			if len(ips) > 1 {
				label = fmt.Sprintf("%s 等 %d 个地址", ips[0], len(ips))
			}
			ui.Textf(c, "%s", label).FontSize(11.5).TextColor(p.muted).Grow(1).Shrink(1).MinWidth(0).SingleLine()
			if iconButton(c.Key("copy-addr"), iconCopy, 13, p.muted, "复制地址").Clicked() {
				addr := fmt.Sprintf("%s:%d", ips[0], port)
				c.WriteClipboard(addr)
				a.toast = "已复制 " + addr
			}
		})
	})
}

// contactRow 构建侧栏里的一个联系人行（悬停渐入，选中用 press 底色）。
// 有未读消息时右侧显示强调色计数徽章，设备名加粗。
func (a *application) contactRow(c *ui.Context, i int, p palette) {
	ct := a.contacts[i]
	selected := a.current == ct.FP
	unread := a.hub.Store().Unread(ct.FP)
	row := ui.Row(c.Key("contact")).FillWidth().Height(46).Padding(0, 12).Gap(10).
		AlignItems(ui.Center).Radius(8).
		Transition(ui.ElementTransition{
			Animation: &ui.Snappy,
			Enter:     &ui.Motion{Y: 6},
			Exit:      &ui.Motion{Collapse: true},
		})
	bg := ui.Transparent
	switch {
	case selected:
		bg = p.press
	case row.Hovered():
		bg = p.hover
	}
	row.Background(row.AnimateColor("bg", bg, ui.Animation{Duration: 120 * time.Millisecond}))
	row.Children(func() {
		ui.Avatar(c, displayName(ct), nil)
		ui.Column(c).Gap(1).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			name := ui.Text(c, displayName(ct)).FontSize(13.5).SingleLine().Shrink(1).MinWidth(0)
			if unread > 0 {
				name.FontWeight(700)
			} else {
				name.FontWeight(500)
			}
			if ct.Alias != "" && ct.Name != "" && ct.Alias != ct.Name {
				ui.Text(c, "设备名 "+ct.Name).FontSize(11).TextColor(p.faint).SingleLine().Shrink(1).MinWidth(0)
			} else {
				// 无备注时底部一行显示在线状态文字。
				if ct.Online {
					ui.Text(c, "在线").FontSize(11).TextColor(p.accent)
				} else {
					ui.Text(c, "离线").FontSize(11).TextColor(p.faint)
				}
			}
		})
		// 未读徽章：强调色圆点里放数量，出现/消失有缩放过渡。
		if unread > 0 {
			badge := ui.Box(c.Key("unread")).MinWidth(18).Height(18).PaddingX(5).Radius(999).
				Center().Background(p.accent).Label("未读消息")
			badge.Children(func() {
				label := strconv.Itoa(unread)
				if unread > 99 {
					label = "99+"
				}
				ui.Text(c, label).FontSize(10.5).FontWeight(700).TextColor(p.onAccent)
			})
			pose := ui.Pose{}
			if badge.Hovered() {
				pose.Scale = 1.08
			}
			badge.AnimatePose(pose, ui.Snappy)
		}
		dot := ui.Box(c).Size(9, 9).Radius(4.5).Label("在线状态")
		if ct.Online {
			dot.Background(dot.AnimateColor("on", p.accent, ui.Animation{Duration: 200 * time.Millisecond}))
		} else {
			dot.Background(dot.AnimateColor("on", p.faint, ui.Animation{Duration: 200 * time.Millisecond}))
		}
	})
	if row.RowClicked() {
		a.openChat(ct.FP)
	}
}

// groupRow 构建侧栏里的一个群行：群头像、群名、成员数（ownerless 时标注）、
// 未读徽章。群主色调用图标底色区分于联系人。
func (a *application) groupRow(c *ui.Context, i int, p palette) {
	g := a.groups[i]
	selected := a.current == g.ID
	unread := a.hub.Store().Unread(g.ID)
	row := ui.Row(c.Key("group")).FillWidth().Height(46).Padding(0, 12).Gap(10).
		AlignItems(ui.Center).Radius(8).
		Transition(ui.ElementTransition{
			Animation: &ui.Snappy,
			Enter:     &ui.Motion{Y: 6},
			Exit:      &ui.Motion{Collapse: true},
		})
	bg := ui.Transparent
	switch {
	case selected:
		bg = p.press
	case row.Hovered():
		bg = p.hover
	}
	row.Background(row.AnimateColor("bg", bg, ui.Animation{Duration: 120 * time.Millisecond}))
	row.Children(func() {
		ui.Box(c).Size(36, 36).Radius(18).Center().Background(p.accent.Alpha(0.16)).Children(func() {
			ui.Icon(c, iconUsers).Size(19, 19).TextColor(p.accent)
		})
		ui.Column(c).Gap(1).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			name := ui.Text(c, g.Title).FontSize(13.5).SingleLine().Shrink(1).MinWidth(0)
			if unread > 0 {
				name.FontWeight(700)
			} else {
				name.FontWeight(500)
			}
			sub := fmt.Sprintf("%d 名成员", g.Members)
			if g.Ownerless {
				sub = fmt.Sprintf("%d 名成员 · 创建者已退出", g.Members)
			}
			ui.Text(c, sub).FontSize(11).TextColor(p.faint).SingleLine().Shrink(1).MinWidth(0)
		})
		if unread > 0 {
			badge := ui.Box(c.Key("unread")).MinWidth(18).Height(18).PaddingX(5).Radius(999).
				Center().Background(p.accent).Label("未读消息")
			badge.Children(func() {
				label := strconv.Itoa(unread)
				if unread > 99 {
					label = "99+"
				}
				ui.Text(c, label).FontSize(10.5).FontWeight(700).TextColor(p.onAccent)
			})
			pose := ui.Pose{}
			if badge.Hovered() {
				pose.Scale = 1.08
			}
			badge.AnimatePose(pose, ui.Snappy)
		}
	})
	if row.RowClicked() {
		a.openChat(g.ID)
	}
}
