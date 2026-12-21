package main

import (
	"strconv"
	"strings"
	"time"

	"birdnet/internal/chat"

	"github.com/egoist/mygo/ui"
)

// modals 构建全部弹窗。
func (a *application) modals(c *ui.Context) {
	p := palOf(c)

	// 用户点背景 / Esc 关掉同名询问：按「另存」回话，不让发送方干等超时。
	if !a.showConflict && a.conflictCh != nil {
		a.answerConflict("suffix")
	}
	// 端口弹窗被关掉（背景 / Esc）：按「换随机端口」回话，不让端口协商
	// goroutine 永久阻塞在 channel 上（否则整个应用起不来）。
	if !a.showPort && a.portCh != nil {
		a.answerPort(0)
	}

	// 添加好友
	a.animatedModal(c, "modal-add", &a.showAdd, func() {
		ui.Text(c, "添加好友").FontSize(17).FontWeight(600)
		ui.Row(c).Gap(8).Padding(10, 0).Children(func() {
			for _, name := range []string{"扫码添加", "IP 直连"} {
				scan := name == "扫码添加"
				on := a.addScan == scan
				b := ui.Button(c.Key("tab-"+name), name).Grow(1).Radius(8)
				bg := ui.Transparent
				if on {
					bg = p.press
				} else if b.Hovered() {
					bg = p.hover
				}
				b.Background(b.AnimateColor("bg", bg, tabAnim)).TextColor(t_or(c, on, p))
				if b.Clicked() {
					a.addScan = scan
				}
			}
		})
		// tab 切换带一点横向位移，避免内容硬切。
		enterFromX(c, ui.Box(c.Key("add-tab-"+strconv.FormatBool(a.addScan))), 12).Children(func() {
			if a.addScan {
				a.scanTab(c, p)
			} else {
				a.manualTab(c, p)
			}
		})
	})

	// 我的二维码
	a.animatedModal(c, "modal-qr", &a.showQR, func() {
		ui.Text(c, "我的二维码").FontSize(17).FontWeight(600)
		if a.isMobile {
			ui.Column(c).Gap(10).Padding(8, 0).Children(func() {
				a.qrCard(c, 200)
				a.qrAddressList(c, p)
			})
		} else {
			// 桌面端：二维码卡片居左、地址勾选居右的两栏布局。
			ui.Row(c).Width(470).Gap(16).Padding(8, 0).AlignItems(ui.Start).Children(func() {
				ui.Column(c).Width(196).Center().Gap(8).Children(func() {
					a.qrCard(c, 172)
					ui.Text(c, "对准扫码即可添加").FontSize(11).TextColor(p.faint)
				})
				ui.Column(c).Grow(1).Gap(6).Children(func() {
					a.qrAddressList(c, p)
				})
			})
		}
		// 勾选集合变化后重新生成二维码。
		if key := a.qrSelKey(); key != a.qrShownKey {
			a.regenQR(key)
		}
		// 本机防火墙放行命令：别人连不上你时用。
		if port := a.hub.Listening(); port > 0 {
			a.firewallHint(c, strconv.Itoa(port), p, "对方连不上你？多半是你这边的 Windows 防火墙拦截了入站。复制以下命令在本机运行（会弹出 UAC 确认，点「是」放行端口）：")
		}
	})

	// 设置
	a.animatedModal(c, "modal-settings", &a.showSettings, func() {
		ui.Text(c, "设置").FontSize(17).FontWeight(600)
		ui.Column(c).Gap(8).Padding(10, 0).Children(func() {
			ui.Text(c, "我的昵称（对方看到的就是它）").TextColor(p.muted)
			ui.TextInput(c, &a.nick)
			ui.Text(c, "监听端口").TextColor(p.muted)
			ui.TextInput(c, &a.port)
			ui.Text(c, "收到同名文件 / 文件夹时").TextColor(p.muted)
			ui.Row(c).Gap(8).Children(func() {
				for _, o := range []struct{ label, code string }{
					{"自动加尾缀（默认）", "suffix"},
					{"每次询问", "ask"},
				} {
					code := o.code
					on := a.conflictPolicy == code
					b := ui.Button(c.Key("policy-"+code), o.label).Grow(1).Radius(8)
					bg := ui.Transparent
					switch {
					case on:
						bg = p.press
					case b.Hovered():
						bg = p.hover
					}
					b.Background(b.AnimateColor("bg", bg, tabAnim)).TextColor(t_or(c, on, p))
					if b.Clicked() {
						a.conflictPolicy = code
					}
				}
			})
			ui.Text(c, "自动加尾缀：直接另存，不打扰你；每次询问：可选覆盖复用 / 断点续传 / 新尾缀存放。").
				FontSize(11).TextColor(p.faint)
			if ui.PrimaryButton(c.Key("save"), "保存").Clicked() {
				a.saveSettings()
				a.showSettings = false
			}
			ui.Textf(c, "我的指纹 %s", a.hub.Fingerprint()).FontSize(11).TextColor(p.faint)
			ui.Textf(c, "数据目录 %s", a.hub.Store().BaseDir()).FontSize(11).TextColor(p.faint)
		})
	})

	// 联系人选项
	a.animatedModal(c, "modal-peer", &a.showPeer, func() {
		ui.Text(c, a.contactName(a.current)).FontSize(17).FontWeight(600)
		ui.Column(c).Gap(8).Padding(10, 0).Children(func() {
			if dn := a.contactDeviceName(a.current); dn != "" {
				ui.Textf(c, "设备名称 %s（对方可见）", dn).FontSize(12).TextColor(p.muted)
			}
			ui.Text(c, "备注名（仅本机显示，对方看不到）").TextColor(p.muted)
			ui.TextInput(c, &a.peerAlias).Placeholder("不填则显示设备名")
			if ui.PrimaryButton(c.Key("save-alias"), "保存备注").Clicked() {
				a.renameCurrent(a.peerAlias)
				a.showPeer = false
			}
			ui.Row(c).Gap(8).Justify(ui.End).Padding(6, 0).Children(func() {
				if iconButton(c.Key("clear"), iconTrash, 15, p.danger, "清空聊天记录").Clicked() {
					a.hub.Store().ClearHistory(a.current)
					a.openChat(a.current)
					a.showPeer = false
				}
				if iconButton(c.Key("del"), iconX, 15, p.danger, "删除好友").Clicked() {
					a.hub.Store().RemoveContact(a.current)
					a.inChat = false
					a.current = ""
					a.refreshContacts()
					a.showPeer = false
				}
			})
			ui.Textf(c, "指纹 %s", a.current).FontSize(11).TextColor(p.faint)
		})
	})

	// 连接请求（需同意）
	a.animatedModal(c, "modal-req", &a.showReq, func() {
		ui.Text(c, "连接请求").FontSize(17).FontWeight(600)
		ui.Column(c).Gap(8).Padding(10).Children(func() {
			if a.req != nil {
				ui.Textf(c, "%s（%s）请求与你建立加密会话", a.req.Name, a.req.Addr)
				ui.Textf(c, "指纹 %s", a.req.FP).FontSize(11).TextColor(p.faint)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c.Key("deny"), "拒绝").Clicked() {
					a.respond(false)
				}
				if ui.PrimaryButton(c.Key("allow"), "同意").Clicked() {
					a.respond(true)
				}
			})
		})
	})

	// 端口占用：启动时 / 改端口时占用，等待用户输入一个空闲端口。
	a.animatedModal(c, "modal-port", &a.showPort, func() {
		ui.Text(c, "监听端口被占用").FontSize(17).FontWeight(600)
		ui.Column(c).Gap(8).Padding(10, 0).Children(func() {
			if a.portMsg != "" {
				ui.Text(c, a.portMsg).TextColor(p.danger)
			}
			ui.Text(c, "请输入一个未被占用的端口（1-65535）。其他设备靠它连接你。").
				FontSize(11.5).TextColor(p.muted)
			ui.TextInput(c, &a.portInput).Placeholder("例如 27951").AutoFocus()
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c.Key("port-random"), "换一个随机端口").Clicked() {
					a.answerPort(0)
				}
				if ui.PrimaryButton(c.Key("port-ok"), "使用此端口").Clicked() {
					port, err := strconv.Atoi(strings.TrimSpace(a.portInput))
					if err != nil || port < 1 || port > 65535 {
						// 输入非法：留在弹窗，给出提示（端口协商 goroutine 仍在等 channel）。
						a.portMsg = "请输入 1-65535 之间的端口"
					} else {
						a.answerPort(port)
					}
				}
			})
		})
	})

	// 同名文件/文件夹：接收方在 goroutine 上等这里的选择。
	a.animatedModal(c, "modal-conflict", &a.showConflict, func() {
		ui.Text(c, "收到同名文件").FontSize(17).FontWeight(600)
		if a.conflictReq != nil {
			r := a.conflictReq
			kind := "文件"
			if r.Folder {
				kind = "文件夹"
			}
			ui.Column(c).Gap(6).Padding(4, 0).Children(func() {
				ui.Textf(c, "「%s」与本机已有的%s同名（%s）", r.Name, kind, fmtSize(r.Size))
				ui.Text(c, r.Path).FontSize(11).TextColor(p.faint).SingleLine().Shrink(1).MinWidth(0)
			})
		}
		ui.Text(c, "覆盖：同目录已有完全相同的文件则直接复用；断点续传：只补齐缺少的部分；新尾缀：另存一份。").
			FontSize(11.5).TextColor(p.muted)
		ui.Column(c).Gap(8).Padding(6, 0).Children(func() {
			if pillButton(c.Key("conflict-overwrite"), iconCopy, "覆盖 / 复用").Clicked() {
				a.answerConflict("overwrite")
			}
			if pillButton(c.Key("conflict-resume"), iconLink, "断点续传").Clicked() {
				a.answerConflict("resume")
			}
			if pillButton(c.Key("conflict-suffix"), iconFolderOpen, "新尾缀存放").Clicked() {
				a.answerConflict("suffix")
			}
		})
	})

	// 新建群聊
	a.animatedModal(c, "modal-create-group", &a.showCreateGroup, func() {
		ui.Text(c, "新建群聊").FontSize(17).FontWeight(600)
		ui.Column(c).Gap(8).Padding(10, 0).Children(func() {
			ui.Text(c, "群名称").TextColor(p.muted)
			ui.TextInput(c, &a.groupTitle).Placeholder("例如：周末爬山").AutoFocus()
			if len(a.contacts) == 0 {
				ui.Text(c, "还没有好友：先添加好友并直连配对一次，才能邀请入群").
					FontSize(12).TextColor(p.muted)
			} else {
				ui.Text(c, "选择成员（至少一名；群密钥经已验证的加密材料点对点分发）").
					FontSize(12).TextColor(p.muted)
				ui.Scroll(c.Key("group-members-pick")).Width(340).Height(180).Children(func() {
					ui.Column(c).Grow(1).Gap(2).Children(func() {
						for _, ct := range a.contacts {
							ct := ct
							sel := a.groupSel[ct.FP]
							ui.Row(c.Key("pick-" + ct.FP)).FillWidth().AlignItems(ui.Center).Children(func() {
								cb := ui.Checkbox(c, &sel, displayName(ct))
								if !a.invitable[ct.FP] {
									cb.Disabled(true)
								}
								if a.groupSel[ct.FP] != sel {
									a.groupSel[ct.FP] = sel
								}
								ui.Spacer(c)
								if !a.invitable[ct.FP] {
									ui.Text(c, "需先直连配对").FontSize(11).TextColor(p.faint).SingleLine()
								}
							})
						}
					})
				})
				ui.Text(c, "「需先直连配对」：还没有对方的已验证加密材料，群密钥发不过去；先与其互连一次再邀请。").
					FontSize(11).TextColor(p.faint)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0).Children(func() {
				if ui.PrimaryButton(c.Key("create"), "创建群聊").Clicked() {
					a.createGroup()
				}
			})
		})
	})

	// 群管理：成员列表 + 创建者管理（邀请/移除/改名）+ 退出。
	a.animatedModal(c, "modal-group-manage", &a.showGroupManage, func() {
		g, ok := a.currentGroup()
		if !ok {
			ui.Text(c, "群不存在").FontSize(15).TextColor(p.muted)
			return
		}
		meFP := a.hub.Fingerprint()
		isCreator := g.Creator == meFP
		canManage := isCreator && !g.Ownerless
		ui.Text(c, g.Title).FontSize(17).FontWeight(600).SingleLine().Shrink(1).MinWidth(0)
		ui.Column(c).Gap(8).Padding(10, 0).Children(func() {
			if g.Ownerless {
				ui.Row(c.Key("ownerless-note")).Transition(reveal).Children(func() {
					ui.Text(c, "创建者已退出：邀请、移除与改名已暂停，普通聊天继续；本群不会自动推选新管理员。").
						FontSize(12).TextColor(p.muted)
				})
			}
			// 成员列表（含已退出标注），人数多时可滚动。
			memberN := 0
			for _, m := range a.groupMembers {
				if m.State == "member" {
					memberN++
				}
			}
			ui.Textf(c, "成员（%d 名在册）", memberN).TextColor(p.muted)
			ui.Scroll(c.Key("group-members")).Width(340).Height(150).Children(func() {
				ui.Column(c).Grow(1).Gap(2).Children(func() {
					for _, m := range a.groupMembers {
						m := m
						ui.Row(c.Key("gm-" + m.FP)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
								ui.Text(c, a.senderName(g.ID, m.FP)).FontSize(13).SingleLine().Shrink(1).MinWidth(0)
								var tags []string
								if m.FP == meFP {
									tags = append(tags, "我")
								}
								if m.Role == "creator" {
									tags = append(tags, "创建者")
								}
								switch m.State {
								case "left":
									tags = append(tags, "已退出")
								case "removed":
									tags = append(tags, "已被移除")
								}
								if len(tags) > 0 {
									ui.Text(c, strings.Join(tags, " · ")).FontSize(11).TextColor(p.faint).SingleLine()
								}
							})
							if canManage && m.State == "member" && m.FP != meFP {
								if iconButton(c.Key("kick"), iconX, 13, p.danger, "移除 "+a.senderName(g.ID, m.FP)).Clicked() {
									a.removeFromGroup(m.FP)
								}
							}
						})
					}
				})
			})
			// 创建者管理区：邀请 / 改名。ownerless 或普通成员不显示。
			if canManage {
				ui.Text(c, "邀请新成员（入群后只收新消息）").TextColor(p.muted).Padding(4, 0, 0, 0)
				inGroup := make(map[string]bool, len(a.groupMembers))
				for _, m := range a.groupMembers {
					if m.State == "member" {
						inGroup[m.FP] = true
					}
				}
				var candidates []chat.ContactInfo // 可邀请的联系人（在通讯录、不在群里、有可验证材料）
				for _, ct := range a.contacts {
					if a.invitable[ct.FP] && !inGroup[ct.FP] {
						candidates = append(candidates, ct)
					}
				}
				if len(candidates) == 0 {
					ui.Text(c, "暂无可邀请的好友（需在通讯录、不在群里、且已直连配对过）").
						FontSize(11.5).TextColor(p.faint)
				} else {
					ui.Scroll(c.Key("group-invite")).Width(340).Height(110).Children(func() {
						ui.Column(c).Grow(1).Gap(2).Children(func() {
							for _, ct := range candidates {
								ct := ct
								ui.Row(c.Key("inv-" + ct.FP)).FillWidth().AlignItems(ui.Center).Children(func() {
									ui.Text(c, displayName(ct)).FontSize(13).Grow(1).Shrink(1).MinWidth(0).SingleLine()
									if ui.Button(c.Key("invite"), "邀请").Clicked() {
										a.inviteToGroup(ct.FP)
									}
								})
							}
						})
					})
				}
				ui.Text(c, "群名称").TextColor(p.muted).Padding(4, 0, 0, 0)
				ui.Row(c).Gap(8).Children(func() {
					ui.TextInput(c, &a.renameTitle).Placeholder("新群名称").Grow(1)
					if ui.Button(c.Key("rename"), "改名").Clicked() {
						a.renameGroup()
					}
				})
			} else if !isCreator {
				ui.Text(c, "只有创建者可以管理成员与群名").FontSize(11.5).TextColor(p.faint)
			}
			// 退出群聊：创建者退出不解散群，只转入 ownerless。
			ui.Column(c).Gap(4).Padding(6, 0, 0, 0).Children(func() {
				if ui.Button(c.Key("leave"), "退出群聊").TextColor(p.danger).Clicked() {
					a.leaveCurrentGroup()
				}
				if isCreator && !g.Ownerless {
					ui.Text(c, "你是创建者：退出不会解散群，管理功能将暂停（群转为无创建者状态）。").
						FontSize(11).TextColor(p.faint)
				}
			})
			ui.Textf(c, "群 ID %s", g.ID).FontSize(11).TextColor(p.faint)
		})
	})
}

// scanTab 是添加好友弹窗的扫码页。
func (a *application) scanTab(c *ui.Context, p palette) {
	ui.Column(c).Gap(8).Children(func() {
		ui.Text(c, "对准对方「我的二维码」拍照即可自动连接").TextColor(p.muted)
		if a.scanMsg != "" {
			ui.Text(c, a.scanMsg).TextColor(p.muted)
		}
		if a.connecting {
			ui.Column(c.Key("connecting")).Transition(reveal).Gap(8).Children(func() {
				ui.Text(c, "连接中…等待对方同意").TextColor(p.muted)
				ui.Progress(c, -1)
				if ui.Button(c.Key("cancel-scan"), "取消").Clicked() {
					a.cancelConnect()
				}
			})
		}
		if a.connectErr != "" {
			ui.Row(c.Key("scan-err")).Transition(reveal).Children(func() {
				ui.Text(c, a.connectErr).FontSize(12).TextColor(p.danger)
			})
		}
		if pillButton(c.Key("shoot"), iconScan, "拍照识别二维码").Clicked() && !a.connecting {
			a.scanQR()
		}
		// 扫码连接失败后的防火墙提示。
		if a.failPort != "" && !a.connecting {
			a.firewallHint(c, a.failPort, p, "刚才连接失败了。如果一直超时，多半是对方的 Windows 防火墙拦截了入站。把下面的命令发给对方运行（弹 UAC 确认即可放行端口）：")
		}
	})
}

// manualTab 是添加好友弹窗的 IP 直连页。
func (a *application) manualTab(c *ui.Context, p palette) {
	ui.Column(c).Gap(8).Children(func() {
		ui.Text(c, "对方地址（ip:端口）").TextColor(p.muted)
		ui.TextInput(c, &a.manualAddr).Placeholder("192.168.1.8:27950").AutoFocus()
		ui.Text(c, "对方指纹（可选，用于校验身份）").TextColor(p.muted)
		ui.TextInput(c, &a.manualFP).Placeholder("64 位十六进制，扫码时自动带上")
		if a.connecting {
			ui.Column(c.Key("connecting-manual")).Transition(reveal).Gap(8).Children(func() {
				ui.Text(c, "连接中…等待对方同意").TextColor(p.muted)
				ui.Progress(c, -1)
				if ui.Button(c.Key("cancel-manual"), "取消").Clicked() {
					a.cancelConnect()
				}
			})
		}
		if a.connectErr != "" {
			ui.Row(c.Key("manual-err")).Transition(reveal).Children(func() {
				ui.Text(c, a.connectErr).FontSize(12).TextColor(p.danger)
			})
		}
		if pillButton(c.Key("connect"), iconLink, "连接").Clicked() && !a.connecting {
			addr := strings.TrimSpace(a.manualAddr)
			fp := strings.ToLower(strings.TrimSpace(a.manualFP))
			if addr == "" {
				a.toast = "请输入对方的 ip:端口"
			} else if fp != "" && !fpPattern.MatchString(fp) {
				a.toast = "指纹格式不对（应为 64 位十六进制）"
			} else {
				// 弹窗保持打开，显示「等待对方同意中」，成功或失败后再更新状态。
				a.connect(addr, fp)
			}
		}
		// 主动显示防火墙放行命令：输入 ip:端口 后立即可复制发给对方，
		// 不用等连接失败再排查。
		if !a.connecting {
			port := portOf(strings.TrimSpace(a.manualAddr))
			if port == "" {
				port = a.failPort
			}
			if port != "" {
				a.firewallHint(c, port, p, "如果对方一直连不上（超时），多半是对方的 Windows 防火墙拦截了入站。可提前把下面的命令发给对方运行（弹 UAC 确认即可放行端口）：")
			}
		}
	})
}

// firewallHint 渲染防火墙放行命令提示（主动显示，不必等连接失败）。
func (a *application) firewallHint(c *ui.Context, port string, p palette, note string) {
	ui.Column(c.Key("fw-"+port)).Transition(reveal).Gap(6).Padding(10, 0).Children(func() {
		ui.Text(c, note).FontSize(12).TextColor(p.muted)
		cmd := firewallCommand(port)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, cmd).FontSize(11).Grow(1)
			if iconButton(c.Key("copy-cmd"), iconCopy, 13, p.muted, "复制命令").Clicked() {
				c.WriteClipboard(cmd)
				a.toast = "已复制防火墙放行命令"
			}
		})
	})
}

// tabAnim 是弹窗里 tab 按钮底色的渐变。
var tabAnim = ui.Animation{Duration: 120 * time.Millisecond}

// t_or 返回 tab 的文字颜色：选中的用强调色，其余用普通文字色。
func t_or(c *ui.Context, on bool, p palette) ui.Color {
	if on {
		return p.accent
	}
	return p.text
}

// qrCard 渲染白底二维码卡片（扫码识别需要白色安静区）。
func (a *application) qrCard(c *ui.Context, side float32) {
	card := ui.Box(c).Size(side+24, side+24).Radius(12).Background(ui.Hex("#ffffff")).Center()
	if a.qrBitmap != nil {
		card.Children(func() {
			ui.Image(c, a.qrBitmap).Size(side, side)
		})
	} else {
		card.Children(func() {
			ui.Text(c, "未选择任何地址").FontSize(11).TextColor(ui.Hex("#9ca3af"))
		})
	}
}

// qrAddressList 渲染可勾选的本机地址列表（放进二维码的地址）。
func (a *application) qrAddressList(c *ui.Context, p palette) {
	if len(a.qrAddrs) > 1 {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Textf(c, "勾选要放进二维码的地址（%d 个，扫码自动尝试可达的）", len(a.qrAddrs)).
				FontSize(11.5).TextColor(p.muted).Grow(1).Shrink(1).MinWidth(0).SingleLine()
			if ui.Button(c.Key("sel-all"), "全选").Clicked() {
				a.setAllQRSelected(true)
			}
			if ui.Button(c.Key("sel-none"), "全不选").Clicked() {
				a.setAllQRSelected(false)
			}
		})
	}
	for i, ip := range a.qrAddrs {
		i, ip := i, ip
		addr := ip + a.qrPortSuffix
		ui.Row(c).MinWidth(230).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Checkbox(c, &a.qrSel[i], addr)
			ui.Spacer(c)
			if iconButton(c.Key("copy"), iconCopy, 13, p.muted, "复制 "+addr).Clicked() {
				c.WriteClipboard(addr)
				a.toast = "已复制 " + addr
			}
		})
	}
}
