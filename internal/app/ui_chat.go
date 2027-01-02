package app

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
		// 空态整列可拖动窗口（mygo-music 先例：整列 DragWindow，拖动穿透
		// 非交互的图标与文字——空态没有任何按钮/滚动区会吃掉拖动），否则
		// 应用启动默认的空态里右侧顶部无处拖动。移动端照旧跳过（拖窗是
		// 桌面行为，与打开聊天后的头部同一判断）。
		empty := ui.Column(c).Fill().Center().Gap(10)
		if !a.isMobile {
			empty.DragWindow()
		}
		empty.Children(func() {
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
	isGroup := a.isGroupChat()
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
				if isGroup {
					title := "群聊"
					if g, ok := a.currentGroup(); ok {
						title = g.Title
					}
					ui.Text(c, title).FontSize(15).FontWeight(600).SingleLine().Shrink(1).MinWidth(0)
					sub := fmt.Sprintf("%d 名成员 · 群密钥加密", a.groupMembersN+1)
					if g, ok := a.currentGroup(); ok && g.Ownerless {
						sub = fmt.Sprintf("%d 名成员 · 创建者已退出（管理暂停）", a.groupMembersN+1)
					}
					ui.Text(c, sub).FontSize(11.5).TextColor(p.faint).SingleLine().Shrink(1).MinWidth(0)
				} else {
					ui.Text(c, a.contactName(a.current)).FontSize(15).FontWeight(600).SingleLine().Shrink(1).MinWidth(0)
					if online {
						ui.Text(c, "在线 · TLS 加密").FontSize(11.5).TextColor(p.accent).SingleLine().Shrink(1).MinWidth(0)
					} else {
						ui.Text(c, "离线").FontSize(11.5).TextColor(p.faint).SingleLine().Shrink(1).MinWidth(0)
					}
				}
			})
			if isGroup {
				if iconButton(c.Key("group-menu"), iconMore, 17, p.muted, "群管理").Clicked() {
					if g, ok := a.currentGroup(); ok {
						a.renameTitle = g.Title // 预填当前群名，改名从现状改起
					} else {
						a.renameTitle = ""
					}
					// 打开时刷新一次成员缓存（一次性动作查询，视图帧内不查库）。
					a.refreshGroupRead()
					a.showGroupManage = true
				}
			} else if iconButton(c.Key("peer-menu"), iconMore, 17, p.muted, "联系人选项").Clicked() {
				a.peerAlias = a.contactAlias(a.current)
				a.showPeer = true
			}
		})
		// 消息区（也是文件拖放的投放目标：悬停高亮，松开发送；群聊只收发文本，
		// 拖进群的文件不发送）。
		body := ui.Column(c).Grow(1)
		over := body.FileDragOver() && !isGroup
		if over {
			body.BorderWidth(1, 0, 1, 0).BorderColor(p.accent)
		}
		if files := body.DroppedFiles(); len(files) > 0 && !isGroup {
			a.sendDropped(files)
		}
		body.Children(func() {
			// 消息列表
			a.chatList.Key = func(i int) any { return a.msgs[i].id }
			a.chatList.FollowEnd = true
			ui.List(c, &a.chatList, len(a.msgs), func(i int) { a.msgRow(c, i, p) }).Grow(1).Justify(ui.End).
				Padding(14, 16).Children(func() {
				if len(a.msgs) == 0 {
					ui.Text(c, "还没有消息，打个招呼吧；也可以把文件拖进来分享").TextColor(p.faint).FontSize(12.5).Padding(12)
				}
			})
			// 拖放悬停提示：文件悬停在窗口上时出现，松开即发送。
			if over {
				hint := ui.Row(c.Key("drop-hint")).Transition(reveal).Margin(8, 16, 12, 16).Padding(10, 14).Gap(8).
					Radius(12).Background(p.hover).Center().Children(func() {
					ui.Icon(c, iconFolderOpen).Size(16, 16).TextColor(p.accent)
					ui.Textf(c, "松开分享到「%s」（文件夹按原目录结构分享，每次显式选分享方式）", a.contactName(a.current)).
						FontSize(12.5).TextColor(p.accent)
				})
				_ = hint
			}
		})
		// 输入区
		ui.Row(c).Padding(10, 12).Gap(8).AlignItems(ui.End).
			BorderWidth(1, 0, 0, 0).BorderColor(p.hairline).Children(func() {
			if !isGroup {
				// 安卓不显示：mygo v0.10.0 的宿主读不了选中的文件夹。
				if !a.isMobile && iconButton(c.Key("folder"), iconFolder, 17, p.muted, "分享文件夹").Clicked() {
					a.sendFolder()
				}
				if iconButton(c.Key("file"), iconClip, 17, p.muted, "分享文件").Clicked() {
					a.sendFile()
				}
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
// 稳定，所以发送后输入框不失去焦点。群会话走群密文信封（逐成员投递）。
func (a *application) sendDraft() {
	text := strings.TrimSpace(a.draft)
	if text == "" || a.current == "" || a.hub == nil {
		return
	}
	fp := a.current
	a.draft = ""
	go func() {
		var err error
		if chat.IsGroupID(fp) {
			_, err = a.hub.SendGroupText(fp, text)
		} else {
			_, err = a.hub.SendText(fp, text)
		}
		if err != nil {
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
	transferID := m.ID
	// 正在下载的分享卡自己当进度条；下载完后「复制消息」取保存路径。
	if r := a.msgs[i].recv; r.Pending {
		m.Pending, transferID = true, r.ID
	} else if r.Path != "" {
		m.Path = r.Path
	}
	// 与更早一条不在同一天（或这是第一条）时显示日期分隔。
	showDate := i == 0 || dayKey(a.msgs[i-1].At) != dayKey(m.At)
	// 传输进度：占位气泡 ID 与当前传输一致时才有比例，否则是排队等待。
	var ratio float32
	sending := false
	if m.Pending && a.progress != nil && a.progress.ID == transferID && a.progress.Total > 0 {
		ratio = float32(float64(a.progress.Sent) / float64(a.progress.Total))
		if ratio < 0 {
			ratio = 0
		} else if ratio > 1 {
			ratio = 1
		}
		sending = true
	}
	status := "等待发送"
	switch {
	case m.Dir == "in" && sending:
		status = fmt.Sprintf("接收中 %d%%", int(ratio*100))
	case m.Dir == "in":
		status = "准备接收"
	case sending:
		status = fmt.Sprintf("发送中 %d%%", int(ratio*100))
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
				}).TextColor(p.text)
				if m.Dir == "out" {
					bubble.Radius(16, 16, 4, 16)
				} else {
					bubble.Radius(16, 16, 16, 4)
				}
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
				case "share":
					a.shareCardRow(c, i, m, status, muted, p)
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
					// 传完才算「已保存」：途中磁盘上只有半成品。
					if m.Dir == "in" && m.Path != "" && !m.Pending && !m.Failed {
						if a.isMobile {
							a.receivedOnPhone(c, i, m, muted)
						} else {
							ui.Text(c, "已保存到 "+m.Path).FontSize(11).TextColor(muted)
						}
					}
					// 「打开所在文件夹」收进气泡内部当文字按钮：不再挤在
					// 气泡外导致对不齐，且写明用途，一眼能懂。「复制路径」
					// 并排放它旁边：完整路径直接进剪贴板（发给对方、粘到
					// 命令行、写文档引用），不用先开资源管理器抄地址栏。
					if m.Path != "" && !m.Pending && !m.Failed && !a.isMobile {
						ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
							if bubbleTextButton(c.Key(fmt.Sprintf("reveal-%d", a.msgs[i].id)), iconFolderOpen, "打开所在文件夹", muted) {
								a.revealPath(m.Path)
							}
							if bubbleTextButton(c.Key(fmt.Sprintf("copy-path-%d", a.msgs[i].id)), iconCopy, "复制路径", muted) {
								a.copyPath(c, m.Path)
							}
						})
					}
				default:
					// 群里收到的消息标注发送者（单聊气泡方向已够区分）。
					if a.isGroupChat() && m.Dir == "in" {
						ui.Text(c, a.senderName(a.current, m.SenderFP)).FontSize(11).FontWeight(600).
							TextColor(p.accent.Alpha(0.85)).SingleLine()
					}
					ui.Text(c, m.Text)
					ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
						ui.Text(c, timeLabel(m.At)).FontSize(10).TextColor(muted)
						switch {
						case a.isGroupChat() && m.Dir == "out" && !m.Pending && !m.Failed:
							// 群发出的消息：已读 x/n（x=读过的人数，n=除我外的在册成员数）。
							x := a.groupReadCounts[m.ID]
							ui.Textf(c, "已读 %d/%d", x, a.groupMembersN).FontSize(10).TextColor(muted)
						case m.Dir == "out" && !m.Pending && !m.Failed:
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

// shareCardRow 渲染按需分享的分享卡：标题是分享名，余下按方向分流——
// 发出卡看本地 manifest（在 = 生效中，不在 = 已取消），收到卡看下载状态机。
func (a *application) shareCardRow(c *ui.Context, i int, m chat.Msg, status string, muted ui.Color, p palette) {
	ui.Text(c, m.Name).FontWeight(600)
	if m.Dir == "out" {
		a.shareCardOut(c, i, m, muted, p)
		return
	}
	a.shareCardIn(c, i, m, status, muted, p)
}

// shareCardOut 渲染发出的分享卡。分享生效与否完全由 manifest 是否在缓存里
// 决定：CancelShare 删除 manifest，所以缓存缺失即「已取消」，不留假按钮。
// 生效中的原地链接永远带「直链共享中」徽章——它是应用内的可靠标识（资源
// 管理器的图标标记只是 cosmetic，可能标记失败）。
func (a *application) shareCardOut(c *ui.Context, i int, m chat.Msg, muted ui.Color, p palette) {
	sh, active := a.outShares[m.ShareID]
	if !active {
		ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
			ui.Textf(c, "分享 · %s · %s", fmtSize(m.Size), timeLabel(m.At)).FontSize(11).TextColor(muted)
			readStateIcon(c, m.Read, p.onAccent)
		})
		ui.Text(c, "已取消").FontSize(11).TextColor(muted)
		return
	}
	modeLabel := "复制分享"
	if sh.Mode == chat.ShareModeLink {
		modeLabel = "原地链接"
		// 「直链共享中」徽章：应用内始终存在的可靠标识。
		ui.Row(c).Gap(4).AlignItems(ui.Center).Background(p.onAccent.Alpha(0.16)).Radius(999).Padding(3, 9).Children(func() {
			ui.Icon(c, iconLink).Size(11, 11).TextColor(p.onAccent)
			ui.Text(c, "直链共享中").FontSize(10.5).FontWeight(600).TextColor(p.onAccent).SingleLine()
		})
	}
	ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
		ui.Textf(c, "%s · %s · %s", modeLabel, fmtSize(m.Size), timeLabel(m.At)).FontSize(11).TextColor(muted)
		readStateIcon(c, m.Read, p.onAccent)
	})
	ui.Text(c, "对方点「下载」后才开始传输").FontSize(11).TextColor(muted)
	ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
		if bubbleTextButton(c.Key(fmt.Sprintf("share-cancel-%d", a.msgs[i].id)), iconX, "取消分享", muted) {
			a.cancelShare(m.ShareID)
		}
	})
}

// shareCardIn 渲染收到的分享卡：下载状态机驱动按钮——未下载显示「下载」；
// active（用户启动过但重启/中断后未完成）显示「继续下载」，绝不自动开始；
// done 显示「已下载」与落盘位置；canceled 显示「已取消」，不再提供入口。
// 传输中（m.Pending）只显示进度 status，整个气泡当进度条。
func (a *application) shareCardIn(c *ui.Context, i int, m chat.Msg, status string, muted ui.Color, p palette) {
	dl, tracked := a.inShares[m.ShareID]
	state := ""
	if tracked {
		state = dl.State
	}
	ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
		ui.Textf(c, "分享 · %s · %s", fmtSize(m.Size), timeLabel(m.At)).FontSize(11).TextColor(muted)
	})
	if m.Pending {
		ui.Text(c, status).FontSize(11).TextColor(muted)
		return
	}
	switch state {
	case chat.ShareStateDone:
		if a.isMobile && dl.Path != "" {
			a.receivedOnPhone(c, i, chat.Msg{Kind: a.msgs[i].recv.Kind, Path: dl.Path}, muted)
			return
		}
		ui.Text(c, "已下载").FontSize(11).TextColor(muted)
		if dl.Path != "" {
			ui.Text(c, "已保存到 "+dl.Path).FontSize(11).TextColor(muted)
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				if bubbleTextButton(c.Key(fmt.Sprintf("share-reveal-%d", a.msgs[i].id)), iconFolderOpen, "打开所在文件夹", muted) {
					a.revealPath(dl.Path)
				}
				if bubbleTextButton(c.Key(fmt.Sprintf("share-copypath-%d", a.msgs[i].id)), iconCopy, "复制路径", muted) {
					a.copyPath(c, dl.Path)
				}
			})
		}
	case chat.ShareStateCanceled:
		ui.Text(c, "已取消：发送方取消了这个分享").FontSize(11).TextColor(muted)
	case chat.ShareStateActive:
		ui.Text(c, "下载未完整——点「继续下载」续传，不点绝不自动开始").FontSize(11).TextColor(muted)
		if pillButton(c.Key(fmt.Sprintf("share-resume-%d", a.msgs[i].id)), iconDownload, "继续下载").Clicked() {
			a.requestShare(a.current, m.ShareID)
		}
	default:
		ui.Text(c, "对方分享了这项内容，点「下载」后才开始传输").FontSize(11).TextColor(muted)
		if pillButton(c.Key(fmt.Sprintf("share-dl-%d", a.msgs[i].id)), iconDownload, "下载").Clicked() {
			a.requestShare(a.current, m.ShareID)
		}
	}
}

// receivedOnPhone 是手机上收完的文件（或分享卡）气泡的下半部分：文件在应用私有目录里，
// 写路径没有用，给出取出它的按钮。文件夹没法整个交给别的应用。
func (a *application) receivedOnPhone(c *ui.Context, i int, m chat.Msg, muted ui.Color) {
	if m.Kind == "folder" {
		ui.Text(c, "已下载（文件夹暂不支持在手机上打开）").FontSize(11).TextColor(muted)
		return
	}
	ui.Text(c, "已下载，点「另存为」取出").FontSize(11).TextColor(muted)
	ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
		if bubbleTextButton(c.Key(fmt.Sprintf("save-copy-%d", a.msgs[i].id)), iconDownload, "另存为", muted) {
			a.saveCopy(m.Path)
		}
		if bubbleTextButton(c.Key(fmt.Sprintf("send-to-app-%d", a.msgs[i].id)), iconSend, "发给其他应用", muted) {
			a.sendToApp(m.Path)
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
// 文件/文件夹取保存路径（拿不到路径则退回名称），分享卡取分享名。
func msgCopyText(m chat.Msg) string {
	if m.Kind == "file" || m.Kind == "folder" || m.Kind == "share" {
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
