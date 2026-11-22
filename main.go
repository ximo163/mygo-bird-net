// BirdNet —— 局域网点对点聊天与文件传输（原生 UI 版，Windows / Android 双端）。
//
// 界面由 MyGo 的 package ui 直接用 Go 绘制：没有 webview、没有前端构建。
// 连接方式：不扫描网段，凭对方提供的 ip:端口 直连；首次连接需对方同意；
// 传输全程 TLS 加密（ed25519 指纹校验）。
package main

import (
	"context"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"birdnet/internal/chat"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/imagepicker"
	"github.com/egoist/mygo/ui"
	"github.com/makiuchi-d/gozxing"
	qrdecode "github.com/makiuchi-d/gozxing/qrcode"
	"github.com/skip2/go-qrcode"
)

// DefaultPort 是默认监听端口（被占用时自动换随机端口）。
const DefaultPort = 27950

// msgView 是聊天列表里的一条消息，带本地序号作为列表键。
type msgView struct {
	chat.Msg
	id int
}

// application 持有全部应用状态；view 每帧由它构建界面。
type application struct {
	hub *chat.Hub
	win *mygo.Window

	isMobile bool // Android 上为 true：侧栏与聊天互斥显示

	contacts     []chat.ContactInfo
	contactList  ui.ListState
	msgs         []msgView
	msgSeq       int
	chatList     ui.ListState
	current      string // 当前打开聊天的联系人指纹
	inChat       bool   // 移动端：正在显示聊天窗格
	draft        string
	inputSession int // 换聊天时让输入框成为新编辑器

	showAdd    bool
	addScan    bool
	scanMsg    string
	manualAddr string
	manualFP   string
	connecting bool

	qrBitmap     *ui.Bitmap
	qrAddrs      []string // 本机全部局域网 IP（不带端口）
	qrSel        []bool   // 每个地址是否放进二维码
	qrShownKey   string   // 当前二维码对应的勾选集合，变化时重新生成
	qrPortSuffix string   // ":端口"
	showQR       bool

	showSettings bool
	nick         string
	port         string

	showPeer  bool
	peerAlias string

	showReq bool
	req     *chat.PairRequest

	progress *chat.Progress // 当前聊天最近的文件传输进度

	failPort   string // 最近一次连接失败的目标端口（用于给出防火墙放行命令）
	connectErr string // 最近一次连接失败的错误（显示在添加好友弹窗内）

	toast string
}

// firewallCommand 返回在对方/本机放行 TCP 入站端口的一行命令。
// 通过 Start-Process -Verb RunAs 自动弹出 UAC 提权确认，无需先开管理员终端。
func firewallCommand(port string) string {
	return fmt.Sprintf(`powershell -Command "Start-Process netsh -ArgumentList 'advfirewall firewall add rule name=BirdNet dir=in action=allow protocol=TCP localport=%s' -Verb RunAs"`, port)
}

// portOf 从 "ip:端口" 里取出端口部分。
func portOf(addr string) string {
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		return addr[i+1:]
	}
	return ""
}

// update 在主线程上运行 fn 并重绘（win 尚未创建时忽略）。
func (a *application) update(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
	}
}

// refreshContacts 从存储与枢纽重建联系人列表（在线的排前面）。
func (a *application) refreshContacts() {
	list := a.hub.Store().ListContacts()
	out := make([]chat.ContactInfo, 0, len(list))
	for _, ct := range list {
		out = append(out, chat.ContactInfo{Contact: ct, Online: a.hub.IsOnline(ct.FP)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].Name < out[j].Name
	})
	a.contacts = out
}

// contactName 返回联系人的显示名。
func (a *application) contactName(fp string) string {
	for _, c := range a.contacts {
		if c.FP == fp {
			return displayName(c)
		}
	}
	return "好友 " + shortFP(fp)
}

// contactAlias 返回联系人备注（可为空）。
func (a *application) contactAlias(fp string) string {
	for _, c := range a.contacts {
		if c.FP == fp {
			return c.Alias
		}
	}
	return ""
}

// contactDeviceName 返回联系人设备名。
func (a *application) contactDeviceName(fp string) string {
	for _, c := range a.contacts {
		if c.FP == fp {
			return c.Name
		}
	}
	return ""
}

func displayName(c chat.ContactInfo) string {
	if c.Alias != "" { // 备注（本机自定）优先
		return c.Alias
	}
	if c.Name != "" {
		return c.Name
	}
	return "好友 " + shortFP(c.FP)
}

// deviceName 返回对方的设备名（区别于备注）。
func deviceName(c chat.ContactInfo) string {
	return c.Name
}

func shortFP(fp string) string {
	if len(fp) > 8 {
		return fp[:8]
	}
	return fp
}

// openChat 打开某个联系人的聊天。
func (a *application) openChat(fp string) {
	a.current = fp
	a.inChat = true
	a.msgs = nil
	a.msgSeq = 0
	for _, m := range a.hub.Store().History(fp, 200) {
		a.msgSeq++
		a.msgs = append(a.msgs, msgView{Msg: m, id: a.msgSeq})
	}
	a.chatList = ui.ListState{} // 重置滚动位置
	a.chatList.FollowEnd = true // 跟随最新消息
	a.inputSession++            // 输入框开始新的编辑会话
	a.progress = nil
	a.peerAlias = a.contactAlias(fp)
}

// appendMsg 把一条消息加入当前聊天（或刷新联系人列表）。
func (a *application) appendMsg(fp string, m chat.Msg) {
	if fp == a.current {
		a.msgSeq++
		a.msgs = append(a.msgs, msgView{Msg: m, id: a.msgSeq})
	}
	a.refreshContacts()
}

func fmtSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	}
}

// ---- 视图 ----

func (a *application) view(c *ui.Context) {
	if a.hub == nil {
		ui.Column(c).Fill().Center().Gap(12).Children(func() {
			ui.Progress(c, -1).Width(160)
			ui.Text(c, "正在初始化…")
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
			a.chatPane(c)
		} else {
			a.sidebar(c)
		}
	} else {
		ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
			a.sidebar(c)
			ui.Box(c).Grow(1).FillHeight().Children(func() {
				a.chatPane(c)
			})
		})
	}
	a.modals(c)
}

// sidebar 是联系人侧栏（移动端占满全屏）。
func (a *application) sidebar(c *ui.Context) {
	t := c.Theme()
	box := ui.Column(c).FillHeight().Background(t.Background)
	if !a.isMobile {
		box.Width(280)
	}
	box.Children(func() {
		// 顶部：我的身份
		ui.Row(c).Padding(12, 14).Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Avatar(c, a.hub.Name(), nil)
			ui.Column(c).Grow(1).Gap(1).Children(func() {
				ui.Text(c, a.hub.Name()).Bold()
				port := a.hub.Listening()
				if port > 0 {
					ui.Textf(c, "服务中 · 端口 %d", port).FontSize(12).TextColor(t.TextMuted)
				} else {
					ui.Text(c, "服务已停止").FontSize(12).TextColor(t.TextMuted)
				}
			})
			if ui.Button(c.Key("qr"), "▣").Label("我的二维码").Clicked() {
				a.showMyQR()
			}
			if ui.Button(c.Key("settings"), "⚙").Label("设置").Clicked() {
				a.nick = a.hub.Name()
				a.port = strconv.Itoa(a.hub.Listening())
				a.showSettings = true
			}
		})
		// 添加好友
		ui.Row(c).Padding(0, 14, 10).Children(func() {
			if ui.PrimaryButton(c, "＋ 添加好友").Grow(1).Clicked() {
				a.scanMsg = ""
				a.showAdd = true
				a.addScan = a.isMobile // 手机端默认展示扫码
			}
		})
		// 联系人列表
		a.contactList.Key = func(i int) any { return a.contacts[i].FP }
		ui.List(c, &a.contactList, len(a.contacts), func(i int) { a.contactRow(c, i) }).Grow(1).Children(func() {
			if len(a.contacts) == 0 {
				ui.Column(c).Fill().Center().Gap(6).Children(func() {
					ui.Text(c, "还没有好友").TextColor(t.TextMuted)
					ui.Text(c, "点击「添加好友」开始").FontSize(12).TextColor(t.TextMuted)
				})
			}
		})
		// 底部状态
		ui.Row(c).Padding(8, 14).Gap(6).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			ips := chat.LocalIPs()
			port := a.hub.Listening()
			if len(ips) == 0 || port == 0 {
				ui.Text(c, "我的地址 无网络（服务未监听）").FontSize(12).TextColor(t.TextMuted)
				return
			}
			label := ips[0]
			if len(ips) > 1 {
				label = fmt.Sprintf("%s（本机共 %d 个局域网地址，二维码已全部包含）", ips[0], len(ips))
			}
			ui.Textf(c, "我的地址 %s", label).FontSize(12).TextColor(t.TextMuted).Grow(1)
			if ui.Button(c, "复制").Clicked() {
				addr := fmt.Sprintf("%s:%d", ips[0], port)
				c.WriteClipboard(addr)
				a.toast = "已复制 " + addr
			}
		})
	})
}

func (a *application) contactRow(c *ui.Context, i int) {
	ct := a.contacts[i]
	t := c.Theme()
	row := ui.Row(c).FillWidth().Padding(8, 14).Gap(10).AlignItems(ui.Center)
	if a.current == ct.FP {
		row.Background(t.Selection)
	}
	row.Children(func() {
		ui.Avatar(c, displayName(ct), nil)
		col := ui.Column(c).Gap(1).Grow(1)
		if ct.Alias != "" && ct.Name != "" && ct.Alias != ct.Name {
			// 有备注时旁边显示设备名。
			col.Children(func() {
				ui.Text(c, displayName(ct))
				ui.Text(c, "设备名 " + ct.Name).FontSize(11).TextColor(t.TextMuted)
			})
		} else {
			col.Children(func() {
				ui.Text(c, displayName(ct))
			})
		}
		dot := ui.Box(c).Size(9, 9).Radius(4.5).Label("在线状态")
		if ct.Online {
			dot.Background(ui.Hex("#22c55e"))
		} else {
			dot.Background(t.Border)
		}
	})
	if row.RowClicked() {
		a.openChat(ct.FP)
	}
}

// chatPane 是聊天窗格（未选择联系人时显示占位提示）。
func (a *application) chatPane(c *ui.Context) {
	if a.current == "" {
		ui.Column(c).Fill().Center().Gap(8).Children(func() {
			ui.Text(c, "🕊️").FontSize(44)
			ui.Text(c, "选择一个联系人开始聊天")
			ui.Text(c, "或点击「添加好友」通过二维码 / IP 连接对方").FontSize(12).TextColor(c.Theme().TextMuted)
		})
		return
	}
	t := c.Theme()
	online := false
	for _, ct := range a.contacts {
		if ct.FP == a.current {
			online = ct.Online
		}
	}
	ui.Column(c).Fill().Children(func() {
		// 头部
		ui.Row(c).Padding(10, 16).Gap(10).AlignItems(ui.Center).
			Background(t.Background).BorderWidth(0, 0, 1, 0).BorderColor(t.Border).Children(func() {
			if a.isMobile {
				if ui.Button(c.Key("back"), "←").Label("返回").Clicked() {
					a.inChat = false
					a.current = ""
				}
			}
			ui.Column(c).Grow(1).Gap(1).Children(func() {
				ui.Text(c, a.contactName(a.current)).Bold()
				if online {
					ui.Text(c, "在线 · TLS 加密").FontSize(12).TextColor(ui.Hex("#22c55e"))
				} else {
					ui.Text(c, "离线").FontSize(12).TextColor(t.TextMuted)
				}
			})
			if ui.Button(c.Key("peer-menu"), "⋯").Label("联系人选项").Clicked() {
				a.peerAlias = a.contactAlias(a.current)
				a.showPeer = true
			}
		})
		// 消息列表
		a.chatList.Key = func(i int) any { return a.msgs[i].id }
		a.chatList.FollowEnd = true
		ui.List(c, &a.chatList, len(a.msgs), func(i int) { a.msgRow(c, i) }).Grow(1).Justify(ui.End).
			Padding(12, 16).Children(func() {
			if len(a.msgs) == 0 {
				ui.Text(c, "还没有消息，打个招呼吧").TextColor(t.TextMuted).Padding(12)
			}
		})
		// 文件传输进度
		if a.progress != nil {
			p := *a.progress
			var ratio float64
			if p.Total > 0 {
				ratio = float64(p.Sent) / float64(p.Total)
			}
			ui.Row(c).Padding(4, 16).Gap(8).AlignItems(ui.Center).Children(func() {
				dir := "发送"
				if p.Dir == "in" {
					dir = "接收"
				}
				ui.Textf(c, "%s %s %s/%s", dir, p.Name, fmtSize(p.Sent), fmtSize(p.Total)).
					FontSize(12).TextColor(t.TextMuted)
				ui.Progress(c, ratio).Grow(1)
			})
		}
		// 输入区
		ui.Row(c).Padding(8, 12).Gap(8).AlignItems(ui.End).
			Background(t.Background).BorderWidth(1, 0, 0, 0).BorderColor(t.Border).Children(func() {
			if ui.Button(c.Key("file"), "📎").Label("发送文件").Clicked() {
				a.sendFile()
			}
			ui.TextArea(c.Key(fmt.Sprintf("draft-%d", a.inputSession)), &a.draft).Grow(1).Lines(1, 6).
				Placeholder("输入消息，Enter 发送").OnTextKey(a.draftKey)
			if ui.PrimaryButton(c, "发送").Clicked() {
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

// msgRow 构建一条消息气泡。
func (a *application) msgRow(c *ui.Context, i int) {
	m := a.msgs[i].Msg
	t := c.Theme()
	ui.Row(c).Padding(2, 0).Children(func() {
		if m.Dir == "out" {
			ui.Spacer(c)
		}
		bubble := ui.Column(c).MaxWidthPercent(78).MaxWidth(560).Padding(8, 12).Radius(12).Gap(2)
		if m.Dir == "out" {
			bubble.Background(t.Accent)
		} else {
			bubble.Background(t.Surface).Border(1, t.Border)
		}
		ink := t.Text
		if m.Dir == "out" {
			ink = t.AccentText
		}
		muted := t.TextMuted
		bubble.Children(func() {
			switch m.Kind {
			case "file":
				ui.Textf(c, "📦 %s", m.Name).Bold().TextColor(ink)
				ui.Textf(c, "%s · %s", fmtSize(m.Size), timeLabel(m.At)).FontSize(11).TextColor(muted)
				if m.Dir == "in" && m.Path != "" {
					ui.Text(c, "已保存到 "+m.Path).FontSize(11).TextColor(muted)
				}
			default:
				ui.Text(c, m.Text).TextColor(ink)
				ui.Text(c, timeLabel(m.At)).FontSize(10).TextColor(muted)
			}
		})
		if m.Dir == "in" {
			ui.Spacer(c)
		}
	})
}

func timeLabel(at string) string {
	ts, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return ""
	}
	return ts.Format("15:04")
}

// firewallHint 渲染防火墙放行命令提示（主动显示，不必等连接失败）。
func (a *application) firewallHint(c *ui.Context, port, note string) {
	t := c.Theme()
	ui.Column(c).Gap(6).Padding(10, 0).Children(func() {
		ui.Text(c, note).FontSize(12).TextColor(t.TextMuted)
		cmd := firewallCommand(port)
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, cmd).FontSize(11).Grow(1)
			if ui.Button(c, "复制命令").Clicked() {
				c.WriteClipboard(cmd)
				a.toast = "已复制防火墙放行命令"
			}
		})
	})
}

// ---- 弹窗 ----

func (a *application) modals(c *ui.Context) {
	t := c.Theme()

	// 添加好友
	ui.Modal(c, &a.showAdd, func() {
		ui.Text(c, "添加好友").FontSize(17).Bold()
		ui.Row(c).Gap(8).Padding(10, 0).Children(func() {
			for _, name := range []string{"扫码添加", "IP 直连"} {
				scan := name == "扫码添加"
				on := a.addScan == scan
				b := ui.Button(c.Key("tab-" + name), name).Grow(1)
				if on {
					b.Background(t.Accent).TextColor(t.AccentText)
				}
				if b.Clicked() {
					a.addScan = scan
				}
			}
		})
		if a.addScan {
			ui.Column(c).Gap(8).Children(func() {
				ui.Text(c, "对准对方「我的二维码」拍照即可自动连接").TextColor(t.TextMuted)
				if a.scanMsg != "" {
					ui.Text(c, a.scanMsg).TextColor(t.TextMuted)
				}
				if a.connecting {
					ui.Text(c, "连接中…等待对方同意").TextColor(t.TextMuted)
					ui.Progress(c, -1)
					if ui.Button(c, "取消").Clicked() {
						a.cancelConnect()
					}
				}
				if a.connectErr != "" {
					ui.Text(c, a.connectErr).FontSize(12).TextColor(ui.Hex("#ef4444"))
				}
				if ui.PrimaryButton(c, "📷 拍照识别二维码").Disabled(a.connecting).Clicked() {
					a.scanQR()
				}
				// 扫码连接失败后的防火墙提示。
				if a.failPort != "" && !a.connecting {
					a.firewallHint(c, a.failPort, "刚才连接失败了。如果一直超时，多半是对方的 Windows 防火墙拦截了入站。把下面的命令发给对方运行（弹 UAC 确认即可放行端口）：")
				}
			})
		} else {
			ui.Column(c).Gap(8).Children(func() {
				ui.Text(c, "对方地址（ip:端口）").TextColor(t.TextMuted)
				ui.TextInput(c, &a.manualAddr).Placeholder("192.168.1.8:27950").AutoFocus()
				ui.Text(c, "对方指纹（可选，用于校验身份）").TextColor(t.TextMuted)
				ui.TextInput(c, &a.manualFP).Placeholder("64 位十六进制，扫码时自动带上")
				if a.connecting {
					ui.Text(c, "连接中…等待对方同意").TextColor(t.TextMuted)
					ui.Progress(c, -1)
					if ui.Button(c, "取消").Clicked() {
						a.cancelConnect()
					}
				}
				if a.connectErr != "" {
					ui.Text(c, a.connectErr).FontSize(12).TextColor(ui.Hex("#ef4444"))
				}
				if ui.PrimaryButton(c, "连接").Disabled(a.connecting).Clicked() {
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
						a.firewallHint(c, port, "如果对方一直连不上（超时），多半是对方的 Windows 防火墙拦截了入站。可提前把下面的命令发给对方运行（弹 UAC 确认即可放行端口）：")
					}
				}
			})
		}
	})

	// 我的二维码
	ui.Modal(c, &a.showQR, func() {
		ui.Text(c, "我的二维码").FontSize(17).Bold()
		ui.Column(c).Center().Gap(10).Padding(10).Children(func() {
			if a.qrBitmap != nil {
				ui.Image(c, a.qrBitmap).Size(220, 220).Radius(8)
			} else {
				ui.Text(c, "（未选择任何地址）").FontSize(12).TextColor(t.TextMuted)
			}
			if len(a.qrAddrs) > 1 {
				ui.Text(c, "勾选要放进二维码的地址（扫码时自动尝试可达的那个）：").FontSize(12).TextColor(t.TextMuted)
				ui.Row(c).Gap(8).Children(func() {
					if ui.Button(c, "全选").Clicked() {
						a.setAllQRSelected(true)
					}
					if ui.Button(c, "全不选").Clicked() {
						a.setAllQRSelected(false)
					}
				})
			}
			for i, ip := range a.qrAddrs {
				i, ip := i, ip
				addr := ip + a.qrPortSuffix
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Checkbox(c, &a.qrSel[i], addr)
					if ui.Button(c, "复制").Clicked() {
						c.WriteClipboard(addr)
						a.toast = "已复制 " + addr
					}
				})
			}
			// 勾选集合变化后重新生成二维码。
			if key := a.qrSelKey(); key != a.qrShownKey {
				a.regenQR(key)
			}
			// 本机防火墙放行命令：别人连不上你时用。
			if port := a.hub.Listening(); port > 0 {
				ui.Column(c).Gap(6).Padding(6, 0, 0, 0).Children(func() {
					ui.Text(c, "对方连不上你？多半是你这边的 Windows 防火墙拦截了入站。复制以下命令在本机运行（会弹出 UAC 确认，点「是」放行端口）：").FontSize(12).TextColor(t.TextMuted)
					cmd := firewallCommand(strconv.Itoa(port))
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, cmd).FontSize(11).Grow(1)
						if ui.Button(c, "复制命令").Clicked() {
							c.WriteClipboard(cmd)
							a.toast = "已复制防火墙放行命令"
						}
					})
				})
			}
		})
	})

	// 设置
	ui.Modal(c, &a.showSettings, func() {
		ui.Text(c, "设置").FontSize(17).Bold()
		ui.Column(c).Gap(8).Padding(10, 0).Children(func() {
			ui.Text(c, "我的昵称").TextColor(t.TextMuted)
			ui.TextInput(c, &a.nick)
			ui.Text(c, "监听端口").TextColor(t.TextMuted)
			ui.TextInput(c, &a.port)
			if ui.PrimaryButton(c, "保存").Clicked() {
				a.saveSettings()
				a.showSettings = false
			}
			ui.Textf(c, "我的指纹 %s", a.hub.Fingerprint()).FontSize(11).TextColor(t.TextMuted)
			ui.Textf(c, "数据目录 %s", a.hub.Store().BaseDir()).FontSize(11).TextColor(t.TextMuted)
		})
	})

	// 联系人选项
	ui.Modal(c, &a.showPeer, func() {
		ui.Text(c, a.contactName(a.current)).FontSize(17).Bold()
		ui.Column(c).Gap(8).Padding(10, 0).Children(func() {
			if dn := a.contactDeviceName(a.current); dn != "" {
				ui.Textf(c, "设备名称 %s（对方可见）", dn).FontSize(12).TextColor(t.TextMuted)
			}
			ui.Text(c, "备注名（仅本机显示，对方看不到）").TextColor(t.TextMuted)
			ui.TextInput(c, &a.peerAlias).Placeholder("不填则显示设备名")
			if ui.PrimaryButton(c, "保存备注").Clicked() {
				a.renameCurrent(a.peerAlias)
				a.showPeer = false
			}
			ui.Row(c).Gap(8).Justify(ui.End).Padding(6, 0).Children(func() {
				if ui.Button(c, "清空聊天记录").Clicked() {
					a.hub.Store().ClearHistory(a.current)
					a.openChat(a.current)
					a.showPeer = false
				}
				if ui.Button(c, "删除好友").Clicked() {
					a.hub.Store().RemoveContact(a.current)
					a.inChat = false
					a.current = ""
					a.refreshContacts()
					a.showPeer = false
				}
			})
			ui.Textf(c, "指纹 %s", a.current).FontSize(11).TextColor(t.TextMuted)
		})
	})

	// 连接请求（需同意）
	ui.Modal(c, &a.showReq, func() {
		ui.Text(c, "连接请求").FontSize(17).Bold()
		ui.Column(c).Gap(8).Padding(10).Children(func() {
			if a.req != nil {
				ui.Textf(c, "%s（%s）请求与你建立加密会话", a.req.Name, a.req.Addr)
				ui.Textf(c, "指纹 %s", a.req.FP).FontSize(11).TextColor(t.TextMuted)
			}
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if ui.Button(c, "拒绝").Clicked() {
					a.respond(false)
				}
				if ui.PrimaryButton(c, "同意").Clicked() {
					a.respond(true)
				}
			})
		})
	})
}

func (a *application) respond(allow bool) {
	if a.req == nil {
		return
	}
	req := *a.req
	a.req = nil
	a.showReq = false
	go func() {
		if err := a.hub.Respond(req.ID, allow); err != nil {
			a.update(func() { a.toast = err.Error() })
		}
	}()
}

// ---- 动作（goroutine + update）----

func (a *application) connect(addr, fp string) {
	a.connectAddrs([]string{addr}, fp)
}

// connectAddrs 依次尝试多个地址（扫码得到的二维码可能含对方全部网卡 IP），
// 第一个连上的生效。等待对方同意期间弹窗保持打开，可随时取消。
func (a *application) connectAddrs(addrs []string, fp string) {
	a.update(func() {
		a.connecting = true
		a.connectErr = ""
	})
	go func() {
		var (
			ct  chat.Contact
			err error
		)
		for _, addr := range addrs {
			ct, err = a.hub.Connect(addr, fp)
			if err == nil {
				break
			}
		}
		if err != nil {
			a.update(func() {
				a.connecting = false
				a.connectErr = err.Error()
				a.toast = err.Error()
				if p := portOf(addrs[len(addrs)-1]); p != "" {
					a.failPort = p
				}
			})
			return
		}
		a.update(func() {
			a.connecting = false
			a.connectErr = ""
			a.failPort = ""
			a.showAdd = false
			a.refreshContacts()
			a.openChat(ct.FP)
			a.toast = "已连接 " + displayName(chat.ContactInfo{Contact: ct})
		})
	}()
}

// cancelConnect 用户主动取消等待同意的连接。
func (a *application) cancelConnect() {
	if a.hub != nil {
		a.hub.CancelConnect()
	}
	a.connecting = false
	a.connectErr = ""
}

func (a *application) showMyQR() {
	go func() {
		port := a.hub.Listening()
		ips := chat.LocalIPs()
		if port == 0 {
			a.update(func() { a.toast = "服务尚未监听，请先在设置里开启" })
			return
		}
		if len(ips) == 0 {
			a.update(func() { a.toast = "没有可用的局域网 IP" })
			return
		}
		// 二维码里带上全部局域网地址（逗号分隔），扫码端会逐个尝试可达的那个。
		content := fmt.Sprintf("birdnet://%s:%d/%s/%s", strings.Join(ips, ","), port, a.hub.Fingerprint(), a.hub.Name())
		png, err := qrcode.Encode(content, qrcode.Medium, 512)
		if err != nil {
			a.update(func() { a.toast = "生成二维码失败：" + err.Error() })
			return
		}
		bmp, err := ui.DecodeBitmap(png)
		if err != nil {
			a.update(func() { a.toast = "生成二维码失败：" + err.Error() })
			return
		}
		a.update(func() {
			a.qrBitmap = bmp
			a.qrAddrs = ips
			a.qrSel = make([]bool, len(ips))
			for i := range a.qrSel {
				a.qrSel[i] = true
			}
			a.qrShownKey = strings.Join(ips, ",")
			a.qrPortSuffix = fmt.Sprintf(":%d", port)
			a.showQR = true
		})
	}()
}

// qrSelKey 返回当前勾选的地址集合（逗号连接）。
func (a *application) qrSelKey() string {
	return strings.Join(a.selectedQRIPs(), ",")
}

// selectedQRIPs 返回勾选进二维码的 IP 列表。
func (a *application) selectedQRIPs() []string {
	var out []string
	for i, ip := range a.qrAddrs {
		if i < len(a.qrSel) && a.qrSel[i] {
			out = append(out, ip)
		}
	}
	return out
}

func (a *application) setAllQRSelected(v bool) {
	for i := range a.qrSel {
		a.qrSel[i] = v
	}
}

// regenQR 按当前勾选集合重新生成二维码（key 为调用时勾选集合，防重复生成）。
func (a *application) regenQR(key string) {
	a.qrShownKey = key
	port := a.hub.Listening()
	ips := a.selectedQRIPs()
	if len(ips) == 0 || port == 0 {
		a.qrBitmap = nil
		return
	}
	content := fmt.Sprintf("birdnet://%s:%d/%s/%s", strings.Join(ips, ","), port, a.hub.Fingerprint(), a.hub.Name())
	png, err := qrcode.Encode(content, qrcode.Medium, 512)
	if err != nil {
		a.toast = "生成二维码失败：" + err.Error()
		return
	}
	bmp, err := ui.DecodeBitmap(png)
	if err != nil {
		a.toast = "生成二维码失败：" + err.Error()
		return
	}
	a.qrBitmap = bmp
}

func (a *application) scanQR() {
	a.update(func() { a.scanMsg = "正在打开相机…" })
	go func() {
		path, err := imagepicker.Capture(context.Background())
		if err != nil {
			a.update(func() { a.scanMsg = "相机不可用：" + err.Error() })
			return
		}
		if path == "" { // 用户取消
			a.update(func() { a.scanMsg = "" })
			return
		}
		text, err := decodeQRImage(path)
		if err != nil {
			a.update(func() { a.scanMsg = "未能识别二维码，请对准后重试" })
			return
		}
		p := parseQR(text)
		if p == nil {
			a.update(func() { a.scanMsg = "识别到了二维码，但不是 BirdNet 的连接码" })
			return
		}
		// 弹窗保持打开，显示「等待对方同意中」，成功后由 connectAddrs 关闭。
		a.connectAddrs(p.addrs, p.fp)
	}()
}

func (a *application) sendFile() {
	if a.current == "" || a.hub == nil {
		return
	}
	fp := a.current
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.win,
			Title:  "选择要发送的文件",
			Filters: []mygo.FileFilter{
				{Name: "所有文件", Extensions: []string{"*"}},
			},
		})
		if err != nil || len(paths) == 0 {
			return
		}
		if err := a.hub.SendFile(fp, paths[0]); err != nil {
			a.update(func() { a.toast = err.Error() })
		}
	}()
}

func (a *application) saveSettings() {
	if name := strings.TrimSpace(a.nick); name != "" {
		a.hub.SetName(name)
	}
	if p, err := strconv.Atoi(strings.TrimSpace(a.port)); err == nil && p > 0 && p != a.hub.Listening() {
		a.hub.StopListen()
		if _, err := a.hub.Listen(p); err != nil {
			if _, err2 := a.hub.Listen(0); err2 != nil {
				a.toast = "开启服务失败：" + err2.Error()
			} else {
				a.toast = "端口被占用，已改用随机端口"
			}
		}
	}
	a.refreshContacts()
}

func (a *application) renameCurrent(name string) {
	name = strings.TrimSpace(name)
	if a.current == "" {
		return
	}
	for _, ct := range a.hub.Store().ListContacts() {
		if ct.FP == a.current {
			ct.Alias = name // 备注存独立字段，不覆盖设备名
			_ = a.hub.Store().SaveContact(ct)
			break
		}
	}
	a.refreshContacts()
	a.peerAlias = name
}

// ---- 二维码解析 ----

var qrPattern = regexp.MustCompile(`^birdnet://([\d.]+(?:,[\d.]+)*):(\d+)/([0-9a-fA-F]{64})(?:/(.*))?$`)
var fpPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type qrInfo struct {
	addrs []string // "ip:端口" 列表，可能对应多个网卡，按顺序逐个尝试
	fp    string
	name  string
}

func parseQR(text string) *qrInfo {
	m := qrPattern.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return nil
	}
	ips := strings.Split(m[1], ",")
	addrs := make([]string, len(ips))
	for i, ip := range ips {
		addrs[i] = ip + ":" + m[2]
	}
	return &qrInfo{addrs: addrs, fp: strings.ToLower(m[3]), name: m[4]}
}

// decodeQRImage 从图片文件里解出二维码文本。
func decodeQRImage(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return "", err
	}
	bmp, err := gozxing.NewBinaryBitmapFromImage(img)
	if err != nil {
		return "", err
	}
	res, err := qrdecode.NewQRCodeReader().Decode(bmp, nil)
	if err != nil {
		return "", err
	}
	return res.GetText(), nil
}

// ---- 数据目录 ----

// dataDir 决定本地数据（身份、聊天记录、下载）的默认位置：
// Windows 等桌面端放在可执行文件所在目录；Android 放在应用专属外部目录。
func dataDir() string {
	if runtime.GOOS == "android" {
		// PathDocuments 在 Android 上由宿主映射为 getExternalFilesDir（应用专属目录）。
		if d, err := mygo.App.Path(mygo.PathDocuments); err == nil {
			return d
		}
		return os.TempDir()
	}
	exe, err := os.Executable()
	if err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir := filepath.Dir(exe)
		// go run / mygo dev 的可执行文件在临时目录里，此时退回工作目录。
		if !strings.Contains(dir, string(os.PathSeparator)+".mygo") &&
			!strings.Contains(filepath.Base(filepath.Dir(dir)), "go-build") &&
			!strings.Contains(dir, os.TempDir()) {
			return dir
		}
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// ---- 启动 ----

func main() {
	app := mygo.App
	app.SetName("BirdNet")

	a := &application{}
	app.WhenReady(func() {
		hub, err := chat.NewHub(dataDir(), "我的设备")
		if err != nil {
			log.Fatal(err)
		}
		a.hub = hub
		a.isMobile = runtime.GOOS == "android"
		wireHub(a)

		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:     "BirdNet",
			Width:     1000,
			Height:    680,
			MinWidth:  360,
			MinHeight: 520,
			Content:   ui.View(a.view),
		})

		// 默认开始监听：固定端口被占用时退回随机端口。
		if _, err := hub.Listen(DefaultPort); err != nil {
			_, _ = hub.Listen(0)
		}
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

// wireHub 把聊天事件接到窗口更新上。
func wireHub(a *application) {
	hub := a.hub
	hub.OnPairRequest = func(r chat.PairRequest) {
		a.update(func() {
			req := r
			a.req = &req
			a.showReq = true
		})
	}
	hub.OnConnState = func(st chat.ConnState) {
		a.update(func() {
			a.refreshContacts()
			// 已是好友的对方重连上线时：如果当前没在聊天，直接打开与其的聊天窗，
			// 让对方上线即可看到消息，不再重复弹同意框。
			if st.Online && a.current == "" {
				for _, ct := range a.contacts {
					if ct.FP == st.FP {
						a.openChat(ct.FP)
						break
					}
				}
			}
		})
	}
	hub.OnMsg = func(ev chat.MsgEvent) {
		a.update(func() { a.appendMsg(ev.FP, ev.Msg) })
	}
	hub.OnProgress = func(p chat.Progress) {
		a.update(func() {
			if p.FP == a.current {
				pp := p
				a.progress = &pp
				if p.Done {
					a.progress = nil
				}
			}
		})
	}
}
