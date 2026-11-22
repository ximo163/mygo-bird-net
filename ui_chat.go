package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// chatPane 是聊天窗格（未选择联系人时显示占位提示）。
func (a *application) chatPane(c *ui.Context, p palette) {
	if a.current == "" {
		ui.Column(c).Fill().Center().Gap(10).Children(func() {
			ui.Icon(c, iconBird).Size(56, 56).TextColor(p.faint)
			ui.Text(c, "选择一个联系人开始聊天").FontSize(14).TextColor(p.muted)
			ui.Text(c, "或点击「添加好友」通过二维码 / IP 连接对方").FontSize(12).TextColor(p.faint)
		})
		return
	}
	online := false
	for _, ct := range a.contacts {
		if ct.FP == a.current {
			online = ct.Online
		}
	}
	ui.Column(c).Fill().Children(func() {
		// 头部：桌面端顶部条给系统按钮让位并可拖动窗口。不固定高度，内边距自适应。
		head := ui.Row(c).Padding(a.topInset()+4, 16, 8, 16).Gap(10).
			AlignItems(ui.Center)
		if !a.isMobile {
			head.DragWindow()
		}
		head.BorderWidth(0, 0, 1, 0).BorderColor(p.hairline).Children(func() {
			if a.isMobile {
				if iconButton(c.Key("back"), iconBack, 17, p.muted, "返回").Clicked() {
					a.inChat = false
					a.current = ""
				}
			}
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
				ui.Text(c, a.contactName(a.current)).FontSize(15).FontWeight(600).SingleLine().Shrink(1).MinWidth(0)
				if online {
					ui.Text(c, "在线 · TLS 加密").FontSize(11.5).TextColor(p.accent).SingleLine().Shrink(1).MinWidth(0)
				} else {
					ui.Text(c, "离线").FontSize(11.5).TextColor(p.faint).SingleLine().Shrink(1).MinWidth(0)
				}
			})
			if iconButton(c.Key("peer-menu"), iconMore, 17, p.muted, "联系人选项").Clicked() {
				a.peerAlias = a.contactAlias(a.current)
				a.showPeer = true
			}
		})
		// 消息列表
		a.chatList.Key = func(i int) any { return a.msgs[i].id }
		a.chatList.FollowEnd = true
		ui.List(c, &a.chatList, len(a.msgs), func(i int) { a.msgRow(c, i, p) }).Grow(1).Justify(ui.End).
			Padding(14, 16).Children(func() {
			if len(a.msgs) == 0 {
				ui.Text(c, "还没有消息，打个招呼吧").TextColor(p.faint).FontSize(12.5).Padding(12)
			}
		})
		// 文件传输进度
		if a.progress != nil {
			pr := *a.progress
			var ratio float64
			if pr.Total > 0 {
				ratio = float64(pr.Sent) / float64(pr.Total)
			}
			ui.Row(c.Key("progress")).Transition(reveal).Padding(4, 16).Gap(8).AlignItems(ui.Center).Children(func() {
				dir := "发送"
				if pr.Dir == "in" {
					dir = "接收"
				}
				ui.Textf(c, "%s %s %s/%s", dir, pr.Name, fmtSize(pr.Sent), fmtSize(pr.Total)).
					FontSize(11.5).TextColor(p.muted).SingleLine()
				ui.Progress(c, ratio).Grow(1)
			})
		}
		// 输入区
		ui.Row(c).Padding(10, 12).Gap(8).AlignItems(ui.End).
			BorderWidth(1, 0, 0, 0).BorderColor(p.hairline).Children(func() {
			if iconButton(c.Key("file"), iconClip, 17, p.muted, "发送文件").Clicked() {
				a.sendFile()
			}
			ui.TextArea(c.Key(fmt.Sprintf("draft-%d", a.inputSession)), &a.draft).Grow(1).Lines(1, 6).
				Placeholder("输入消息，Enter 发送").OnTextKey(a.draftKey)
			if pillButton(c.Key("send"), iconSend, "发送").Clicked() {
				a.sendDraft()
			}
		})
	})
}

// draftKey 处理聊天输入框的按键：Enter 发送，Shift+Enter 换行。
func (a *application) draftKey(k ui.TextKey) bool {
	if k.Key == ui.KeyEnter && k.Mods == 0 {
		a.sendDraft()
		k.SetText("")
		return true
	}
	return false
}

// sendDraft 发送输入框里的文本。
func (a *application) sendDraft() {
	text := strings.TrimSpace(a.draft)
	if text == "" || a.current == "" || a.hub == nil {
		return
	}
	fp := a.current
	a.draft = ""
	a.inputSession++ // 清空并开新会话
	go func() {
		if _, err := a.hub.SendText(fp, text); err != nil {
			a.update(func() {
				a.toast = err.Error()
				if a.draft == "" {
					a.draft = text
					a.inputSession++
				}
			})
		}
	}()
}

// msgRow 构建一条消息气泡：发出=强调色，收到=悬停底色，靠边一角收窄。
func (a *application) msgRow(c *ui.Context, i int, p palette) {
	m := a.msgs[i].Msg
	row := ui.Row(c).Padding(2, 0).Children(func() {
		if m.Dir == "out" {
			ui.Spacer(c)
		}
		bubble := ui.Column(c).MaxWidthPercent(78).MaxWidth(560).Padding(8, 12).Gap(2)
		if m.Dir == "out" {
			bubble.Background(p.accent).Radius(16, 16, 4, 16).TextColor(p.onAccent)
		} else {
			bubble.Background(p.hover).Radius(16, 16, 16, 4)
		}
		muted := p.faint
		if m.Dir == "in" {
			muted = p.muted
		}
		bubble.Children(func() {
			switch m.Kind {
			case "file":
				ui.Text(c, m.Name).FontWeight(600)
				ui.Textf(c, "%s · %s", fmtSize(m.Size), timeLabel(m.At)).FontSize(11).TextColor(muted)
				if m.Dir == "in" && m.Path != "" {
					ui.Text(c, "已保存到 "+m.Path).FontSize(11).TextColor(muted)
				}
			default:
				ui.Text(c, m.Text)
				ui.Text(c, timeLabel(m.At)).FontSize(10).TextColor(muted)
			}
		})
		if m.Dir == "in" {
			ui.Spacer(c)
		}
	})
	// 刚收到/发出的消息上浮淡入一次（官方入场动画模式：
	// 首次构建放起始姿态并请求下一帧，下一帧回到原位播放过渡）。
	if a.msgs[i].fresh {
		entered := ui.Local(row, "entered", func() bool { return false })
		pose := ui.Pose{}
		if !*entered {
			pose, *entered = ui.Pose{Y: 8, Fade: 0.5}, true
			c.Invalidate()
		}
		row.AnimatePose(pose, ui.Snappy)
	}
}

func timeLabel(at string) string {
	ts, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return ""
	}
	return ts.Format("15:04")
}
