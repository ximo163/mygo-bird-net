package main

import (
	"fmt"
	"strings"
	"time"

	"birdnet/internal/chat"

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
		// 消息区（也是文件拖放的投放目标：悬停高亮，松开发送）。
		body := ui.Column(c).Grow(1)
		over := body.FileDragOver()
		if over {
			body.BorderWidth(1, 0, 1, 0).BorderColor(p.accent)
		}
		if files := body.DroppedFiles(); len(files) > 0 {
			a.sendDropped(files)
		}
		body.Children(func() {
			// 消息列表
			a.chatList.Key = func(i int) any { return a.msgs[i].id }
			a.chatList.FollowEnd = true
			ui.List(c, &a.chatList, len(a.msgs), func(i int) { a.msgRow(c, i, p) }).Grow(1).Justify(ui.End).
				Padding(14, 16).Children(func() {
				if len(a.msgs) == 0 {
					ui.Text(c, "还没有消息，打个招呼吧；也可以把文件拖进来发送").TextColor(p.faint).FontSize(12.5).Padding(12)
				}
			})
			// 文件接收进度：发出的传输已经在气泡上显示进度，这里只留给接收。
			if a.progress != nil && a.progress.Dir == "in" {
				pr := *a.progress
				var ratio float64
				if pr.Total > 0 {
					ratio = float64(pr.Sent) / float64(pr.Total)
				}
				ui.Row(c.Key("progress")).Transition(reveal).Padding(4, 16).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Textf(c, "接收 %s %s/%s", pr.Name, fmtSize(pr.Sent), fmtSize(pr.Total)).
						FontSize(11.5).TextColor(p.muted).SingleLine()
					ui.Progress(c, ratio).Grow(1)
				})
			}
			// 拖放悬停提示：文件悬停在窗口上时出现，松开即发送。
			if over {
				hint := ui.Row(c.Key("drop-hint")).Transition(reveal).Margin(8, 16, 12, 16).Padding(10, 14).Gap(8).
					Radius(12).Background(p.hover).Center().Children(func() {
					ui.Icon(c, iconFolderOpen).Size(16, 16).TextColor(p.accent)
					ui.Textf(c, "松开发送到「%s」（文件夹按原目录结构发送）", a.contactName(a.current)).
						FontSize(12.5).TextColor(p.accent)
				})
				_ = hint
			}
		})
		// 输入区
		ui.Row(c).Padding(10, 12).Gap(8).AlignItems(ui.End).
			BorderWidth(1, 0, 0, 0).BorderColor(p.hairline).Children(func() {
			if iconButton(c.Key("folder"), iconFolder, 17, p.muted, "发送文件夹").Clicked() {
				a.sendFolder()
			}
			if iconButton(c.Key("file"), iconClip, 17, p.muted, "发送文件").Clicked() {
				a.sendFile()
			}
			// 稳定的 key：编辑器元素不随发送重建，清空靠 *draft 指针同步，
			// 因此发送后焦点留在输入框里。
			ui.TextArea(c.Key("draft"), &a.draft).Grow(1).Lines(1, 6).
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

// sendDraft 发送输入框里的文本。清空靠 *draft 指针同步，编辑器元素保持
// 稳定，所以发送后输入框不失去焦点。
func (a *application) sendDraft() {
	text := strings.TrimSpace(a.draft)
	if text == "" || a.current == "" || a.hub == nil {
		return
	}
	fp := a.current
	a.draft = ""
	go func() {
		if _, err := a.hub.SendText(fp, text); err != nil {
			a.update(func() {
				a.toast = err.Error()
				if a.draft == "" {
					a.draft = text
				}
			})
		}
	}()
}

// msgRow 构建一条消息气泡：发出=强调色，收到=悬停底色，靠边一角收窄。
// 每天的第一条消息上方放一个圆角日期胶囊（tooltip 风格）。
// 传输中的发出气泡（文件/文件夹）本身当进度条：背景按已传比例用强调色
// 从左往右填充（LinearGradient 双色硬停靠点），完成后原位替换成正式气泡。
func (a *application) msgRow(c *ui.Context, i int, p palette) {
	m := a.msgs[i].Msg
	// 与更早一条不在同一天（或这是第一条）时显示日期分隔。
	showDate := i == 0 || dayKey(a.msgs[i-1].At) != dayKey(m.At)
	// 传输进度：占位气泡 ID 与当前传输一致时才有比例，否则是排队等待。
	var ratio float32
	sending := false
	if m.Pending && a.progress != nil && a.progress.ID == m.ID && a.progress.Total > 0 {
		ratio = float32(float64(a.progress.Sent) / float64(a.progress.Total))
		if ratio < 0 {
			ratio = 0
		} else if ratio > 1 {
			ratio = 1
		}
		sending = true
	}
	ui.Column(c).Children(func() {
		if showDate {
			ui.Row(c).Center().Padding(6, 0, 8, 0).Children(func() {
				ui.Text(c, dateLabel(m.At)).FontSize(11).TextColor(p.muted).
					Background(p.hover).Radius(999).Padding(4, 12).SingleLine()
			})
		}
		row := ui.Row(c).Padding(2, 0).Children(func() {
			if m.Dir == "out" {
				ui.Spacer(c)
			}
			bubble := ui.Column(c).MaxWidthPercent(78).MaxWidth(560).Padding(8, 12).Gap(2)
			switch {
			case m.Failed:
				// 传输失败：淡红底、正常前景色（仅 UI，不落盘）。
				bubble.Background(p.danger.Alpha(0.18)).TextColor(p.text)
				if m.Dir == "out" {
					bubble.Radius(16, 16, 4, 16)
				} else {
					bubble.Radius(16, 16, 16, 4)
				}
			case m.Pending:
				// 气泡本身是进度条：底色是半透明强调色，已传部分被
				// 实色强调色从左往右填满。文字用页面前景色，保证在
				// 空底与填充两段上都可读。
				base, fill := p.accent.Alpha(0.32), p.accent
				bubble.LinearGradient(ui.LinearGradient{
					Angle: 90,
					Stops: []ui.GradientStop{{Color: fill, At: ratio}, {Color: base, At: ratio}},
				}).TextColor(p.text).Radius(16, 16, 4, 16)
			case m.Dir == "out":
				bubble.Background(p.accent).Radius(16, 16, 4, 16).TextColor(p.onAccent)
			default:
				bubble.Background(p.hover).Radius(16, 16, 16, 4)
			}
			// 气泡内的文字可选可复制（拖选 / 双击选中，Ctrl+C 复制）。
			bubble.Selectable()
			// 右键气泡复制整条消息内容。Selectable 自带的编辑菜单会被
			// 这里的菜单替换，所以补上 EditItems 保留「复制选中文字」等命令。
			bubble.ContextMenu(func(menu *ui.Menu) {
				if menu.Item("复制消息").Chosen() {
					c.WriteClipboard(msgCopyText(m))
					a.toast = "已复制到剪贴板"
				}
				menu.EditItems()
			})
			// 发出气泡用 onAccent（气泡前景色）派生辅助色：它按明暗模式
			// 自动取深/浅色，在强调色底上始终可读；faint 是为页面底色设计
			// 的半透明色，叠在绿气泡上会几乎看不见。占位/失败气泡的底色
			// 不是强调色实色，改用页面前景色派生。
			muted := p.muted
			if m.Dir == "out" && !m.Pending && !m.Failed {
				muted = p.onAccent.Alpha(0.72)
			} else if m.Pending || m.Failed {
				muted = p.text.Alpha(0.7)
			}
			bubble.Children(func() {
				switch m.Kind {
				case "file", "folder":
					label := "文件"
					if m.Kind == "folder" {
						label = "文件夹"
					}
					ui.Text(c, m.Name).FontWeight(600)
					switch {
					case m.Failed:
						ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
							ui.Text(c, "发送失败").FontSize(11).TextColor(p.danger)
						})
					case m.Pending:
						status := "等待发送"
						if sending {
							status = fmt.Sprintf("发送中 %d%%", int(ratio*100))
						}
						ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
							ui.Textf(c, "%s · %s · %s", label, fmtSize(m.Size), status).FontSize(11).TextColor(muted)
						})
					default:
						// 发出的消息在时间旁带回执对钩：单钩=已发送，双钩=对方已读。
						ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
							ui.Textf(c, "%s · %s · %s", label, fmtSize(m.Size), timeLabel(m.At)).FontSize(11).TextColor(muted)
							if m.Dir == "out" {
								readStateIcon(c, m.Read, p.onAccent)
							}
						})
					}
					if m.Dir == "in" && m.Path != "" {
						ui.Text(c, "已保存到 "+m.Path).FontSize(11).TextColor(muted)
					}
					// 「打开所在文件夹」收进气泡内部当文字按钮：不再挤在
					// 气泡外导致对不齐，且写明用途，一眼能懂。
					if m.Path != "" && !m.Pending && !m.Failed && !a.isMobile {
						if bubbleTextButton(c.Key(fmt.Sprintf("reveal-%d", a.msgs[i].id)), iconFolderOpen, "打开所在文件夹", muted) {
							a.revealPath(m.Path)
						}
					}
				default:
					ui.Text(c, m.Text)
					ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
						ui.Text(c, timeLabel(m.At)).FontSize(10).TextColor(muted)
						if m.Dir == "out" && !m.Pending && !m.Failed {
							readStateIcon(c, m.Read, p.onAccent)
						}
					})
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
	})
}

// bubbleTextButton 是气泡内的文字链接按钮（如「打开所在文件夹」）：
// 图标 + 文字说明用途，悬停浮出软底色。
func bubbleTextButton(c *ui.Context, icon *ui.SVG, label string, color ui.Color) bool {
	b := ui.ButtonBase(c).Padding(3, 6).Margin(-1, -6, -1, -6).Gap(5).AlignItems(ui.Center).
		Radius(6).Label(label).TextColor(color)
	bg := ui.Transparent
	if b.Hovered() {
		bg = ui.RGBA(128, 128, 128, 0.2)
	}
	b.Background(b.AnimateColor("bg", bg, ui.Animation{Duration: 120 * time.Millisecond}))
	b.Children(func() {
		ui.Icon(c, icon).Size(13, 13)
		ui.Text(c, label).FontSize(11).SingleLine()
	})
	return b.Clicked()
}

func timeLabel(at string) string {
	ts, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return ""
	}
	return ts.Format("15:04:05")
}

// msgCopyText 是右键气泡「复制消息」写入剪贴板的内容：文本消息取原文，
// 文件/文件夹取保存路径（拿不到路径则退回名称）。
func msgCopyText(m chat.Msg) string {
	if m.Kind == "file" || m.Kind == "folder" {
		if m.Path != "" {
			return m.Path
		}
		return m.Name
	}
	return m.Text
}

// readStateIcon 是发出消息的已读回执对钩：单钩=已发送，双钩=对方已读。
// 颜色取气泡前景色（onAccent）派生，保证在强调色气泡上明暗模式都可读；
// 已读用更高的不透明度，让「对方看到了」一眼可辨。
func readStateIcon(c *ui.Context, read bool, on ui.Color) {
	if read {
		ui.Icon(c, iconChecks).Size(12, 12).TextColor(on.Alpha(0.92)).Label("对方已读")
	} else {
		ui.Icon(c, iconCheck).Size(11, 11).TextColor(on.Alpha(0.68)).Label("已发送")
	}
}

// dayKey 返回消息所属日期（本地时区），用于按天分组。
func dayKey(at string) string {
	ts, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return ""
	}
	return ts.Format("2006-01-02")
}

// dateLabel 是消息列表里按天分隔的日期文字。
func dateLabel(at string) string {
	ts, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return ""
	}
	return ts.Format("2006年1月2日")
}
