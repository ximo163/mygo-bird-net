package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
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

func (a *application) showMyQR() {
	go func() {
		port := a.hub.Listening()
		ips := a.localIPs()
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

// sendFile 弹出文件选择框（可多选），选中的文件进入分享流程：
// 每次分享都必须在弹窗里显式选择复制/原地链接。
func (a *application) sendFile() {
	if a.current == "" || a.hub == nil {
		return
	}
	fp := a.current
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   a.win,
			Title:    "选择要分享的文件",
			Multiple: true,
			Filters: []mygo.FileFilter{
				{Name: "所有文件", Extensions: []string{"*"}},
			},
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.openSharePicker(fp, paths)
	}()
}

// sendFolder 弹出文件夹选择框，按原目录结构分享整个文件夹。
func (a *application) sendFolder() {
	if a.current == "" || a.hub == nil {
		return
	}
	fp := a.current
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:    a.win,
			Title:     "选择要分享的文件夹",
			Directory: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.openSharePicker(fp, paths)
	}()
}

// sendDropped 处理拖进窗口的文件/文件夹（也做同帧防重：
// 拖放事件在一帧内可能被多次读到）。
func (a *application) sendDropped(paths []string) {
	key := strings.Join(paths, "\n")
	now := time.Now()
	if key == a.lastDropKey && now.Sub(a.lastDropAt) < time.Second {
		return
	}
	a.lastDropKey, a.lastDropAt = key, now
	if a.current == "" || a.hub == nil {
		a.update(func() { a.toast = "先选择一个联系人，再拖文件进来" })
		return
	}
	fp := a.current
	go func() { a.openSharePicker(fp, paths) }()
}

// sharePickItem 是分享弹窗里的一项待分享文件/文件夹。
type sharePickItem struct {
	path  string
	name  string
	isDir bool
}

// openSharePicker 对待分享的路径做一次 stat（后台，不阻塞帧循环），然后打开
// 分享方式弹窗：复制/原地链接每次必选，没有默认与记忆。读不到的路径直接
// 略过（真正分享时 os.Stat 还会再拦一次）。
func (a *application) openSharePicker(fp string, paths []string) {
	var items []sharePickItem
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		items = append(items, sharePickItem{path: p, name: filepath.Base(strings.TrimRight(p, `/\`)), isDir: st.IsDir()})
	}
	if len(items) == 0 {
		a.update(func() { a.toast = "选中的文件都读不到，没有可分享的内容" })
		return
	}
	a.update(func() {
		a.shareFP = fp
		a.shareItems = items
		a.showShare = true
	})
}

// startShare 用户在分享弹窗里选定模式后启动本批分享。点击时固定下批次与
// 会话对象并清空弹窗状态——分享在 goroutine 里逐项进行，之后打开的会话、
// 再发起的新批次都不受影响。
func (a *application) startShare(fp string, items []sharePickItem, mode string) {
	a.showShare = false
	a.shareItems = nil
	a.shareFP = ""
	if len(items) == 0 || fp == "" {
		return
	}
	go a.runShareBatch(fp, items, mode)
}

// runShareBatch 逐项创建分享。原地链接文件夹标记失败不静默：逐个弹「仍要
// 继续吗」征得明确同意，用户取消就跳过这一项（绝不默认继续）。失败原因
// 在全部结束后汇总提示，中途不打断批次。
func (a *application) runShareBatch(fp string, items []sharePickItem, mode string) {
	var errs []string
	for _, item := range items {
		sh, err := a.hub.CreateShare(fp, item.path, mode, false)
		if err != nil {
			var markErr *chat.ShareMarkError
			if errors.As(err, &markErr) {
				if a.askShareMarkContinue(item.name, markErr.Err) {
					sh, err = a.hub.CreateShare(fp, item.path, mode, true)
				} else {
					continue // 用户选择不继续：跳过这一项，不算失败
				}
			}
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s：%v", item.name, err))
			continue
		}
		_ = sh
	}
	a.update(func() {
		a.refreshShareCaches()
		switch {
		case len(errs) == 0:
		case len(errs) == 1:
			a.toast = "分享失败——" + errs[0]
		default:
			a.toast = fmt.Sprintf("%d 项分享失败，例如：%s", len(errs), errs[0])
		}
	})
}

// askShareMarkContinue 阻塞询问「标记失败仍要继续吗」（与同名冲突同一模式：
// markAskMu 串行化询问，goroutine 在 channel 上等选择）。返回 true=用户明确
// 选择继续；取消、关掉弹窗、超时都按不继续处理（最安全的默认）。
func (a *application) askShareMarkContinue(name string, markErr error) bool {
	a.markAskMu.Lock()
	defer a.markAskMu.Unlock()
	ch := make(chan bool, 1)
	a.update(func() {
		a.markAskName = name
		a.markAskErr = markErr.Error()
		a.markAskCh = ch
		a.showMarkAsk = true
	})
	select {
	case cont := <-ch:
		return cont
	case <-time.After(4 * time.Minute):
		// 用户没理（或把弹窗关了）：按不继续处理，跳过这一项。
		a.update(func() { a.answerMarkAsk(false) })
		return false
	}
}

// requestShare 接收方点「下载 / 继续下载」：把请求交给枢纽，错误原样提示。
func (a *application) requestShare(fp, shareID string) {
	if a.hub == nil {
		return
	}
	go func() {
		if err := a.hub.RequestShare(fp, shareID); err != nil {
			a.update(func() { a.toast = err.Error() })
			return
		}
		a.update(func() { a.refreshShareCaches() })
	}()
}

// cancelShare 发送方点「取消分享」：删除快照/恢复标记并通知对方；已完成的
// 下载不受影响。
func (a *application) cancelShare(shareID string) {
	if a.hub == nil {
		return
	}
	go func() {
		if err := a.hub.CancelShare(shareID); err != nil {
			a.update(func() { a.toast = err.Error() })
			return
		}
		a.update(func() { a.refreshShareCaches() })
	}()
}

// revealPath 在系统的资源管理器中定位文件（收到的文件或发出文件的原路径）。
// 文件已不存在时退回打开它原来所在的目录，再不行就提示。
func (a *application) revealPath(path string) {
	if path == "" {
		return
	}
	go func() {
		switch runtime.GOOS {
		case "windows":
			if _, err := os.Stat(path); err == nil {
				_ = exec.Command("explorer", "/select,", path).Start()
				return
			}
			dir := filepath.Dir(path)
			if st, err := os.Stat(dir); err == nil && st.IsDir() {
				_ = exec.Command("explorer", dir).Start()
				return
			}
			a.update(func() { a.toast = "文件已不存在：" + path })
		case "darwin":
			if _, err := os.Stat(path); err == nil {
				_ = exec.Command("open", "-R", path).Run()
				return
			}
			dir := filepath.Dir(path)
			if st, err := os.Stat(dir); err == nil && st.IsDir() {
				_ = exec.Command("open", dir).Run()
				return
			}
			a.update(func() { a.toast = "文件已不存在：" + path })
		default:
			// Android 没有资源管理器可定位，目录按钮本身不显示，兜底提示。
			a.update(func() { a.toast = "此设备不支持打开文件夹" })
		}
	}()
}

// copyPath 把文件的完整路径写进系统剪贴板并提示「已复制」：把位置发给
// 对方、粘到命令行、写文档引用，不必先开资源管理器抄地址栏。
// 剪贴板走 ui.Context 的写通道——与侧栏「复制地址」、右键气泡「复制消息」
// 同一条；不用模块级 mygo.Clipboard（它要求 App 已运行的平台后端，
// headless 测试接不上线，点击复制也用不到它的跨 goroutine 能力）。
func (a *application) copyPath(c *ui.Context, path string) {
	if path == "" {
		return
	}
	c.WriteClipboard(path)
	a.toast = "已复制"
}

// saveCopy 弹出系统的保存框，把收到的文件复制到用户选的位置。安卓上文件存在
// 应用私有目录里，这是用户取出它的途径。
func (a *application) saveCopy(path string) {
	go func() {
		if _, err := os.Stat(path); err != nil {
			a.update(func() { a.toast = "文件已不存在" })
			return
		}
		saved, err := mygo.Dialog.SaveCopy(path, filepath.Base(path))
		switch {
		case err != nil:
			a.update(func() { a.toast = "保存失败：" + err.Error() })
		case saved != "": // 空串是用户取消
			a.update(func() { a.toast = "已保存" })
		}
	}()
}

// sendToApp 弹出系统的分享框，把收到的文件交给别的应用（安卓）。
func (a *application) sendToApp(path string) {
	go func() {
		if _, err := os.Stat(path); err != nil {
			a.update(func() { a.toast = "文件已不存在" })
			return
		}
		if err := mygo.Shell.OpenPath(path); err != nil {
			a.update(func() { a.toast = "无法发给其他应用：" + err.Error() })
		}
	}()
}

func (a *application) saveSettings() {
	if name := strings.TrimSpace(a.nick); name != "" {
		a.hub.SetName(name)
	}
	// 保留已持久化的监听端口，避免覆盖掉端口协商写入的值。
	s := a.hub.Settings()
	s.ConflictPolicy = a.conflictPolicy
	if err := a.hub.SaveSettings(s); err != nil {
		a.toast = "保存同名处理设置失败：" + err.Error()
	}
	if port, err := strconv.Atoi(strings.TrimSpace(a.port)); err == nil && port > 0 && port != a.hub.Listening() {
		// changePort 内部可能弹框等待用户输入，放到 goroutine 执行，避免阻塞主线程。
		go a.changePort(port)
	}
	a.refreshContacts()
}

// renameCurrent 保存当前联系人的备注。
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

// ---- 群聊动作 ----

// createGroup 建群：勾选的成员 + 群名交给枢纽（成员资格/密钥分发失败都
// 报错回来），成功后直接打开新群。
func (a *application) createGroup() {
	title := strings.TrimSpace(a.groupTitle)
	var members []string
	for _, ct := range a.contacts {
		if a.groupSel[ct.FP] {
			members = append(members, ct.FP)
		}
	}
	go func() {
		g, err := a.hub.CreateGroup(title, members)
		a.update(func() {
			if err != nil {
				a.toast = err.Error()
				return
			}
			a.showCreateGroup = false
			a.refreshGroups()
			a.openChat(g.ID)
		})
	}()
}

// inviteToGroup 把一名联系人邀请进当前群（仅创建者、且对方直连配对过）。
func (a *application) inviteToGroup(fp string) {
	gid := a.current
	go func() {
		err := a.hub.InviteGroupMember(gid, fp)
		a.update(func() {
			if err != nil {
				a.toast = err.Error()
				return
			}
			a.refreshGroups()
			a.refreshGroupRead()
		})
	}()
}

// removeFromGroup 把一名成员移出当前群（仅创建者）。
func (a *application) removeFromGroup(fp string) {
	gid := a.current
	go func() {
		err := a.hub.RemoveGroupMember(gid, fp)
		a.update(func() {
			if err != nil {
				a.toast = err.Error()
				return
			}
			a.refreshGroups()
			a.refreshGroupRead()
		})
	}()
}

// renameGroup 创建者改群名。
func (a *application) renameGroup() {
	title := strings.TrimSpace(a.renameTitle)
	if title == "" {
		a.toast = "群名称不能为空"
		return
	}
	gid := a.current
	go func() {
		err := a.hub.RenameGroup(gid, title)
		a.update(func() {
			if err != nil {
				a.toast = err.Error()
				return
			}
			a.renameTitle = ""
			a.refreshGroups()
		})
	}()
}

// leaveCurrentGroup 退出当前群：普通成员退出后不能再收发；创建者退出不解散
// 群（标 ownerless，管理暂停）。
func (a *application) leaveCurrentGroup() {
	gid := a.current
	go func() {
		err := a.hub.LeaveGroup(gid)
		a.update(func() {
			if err != nil {
				a.toast = err.Error()
				return
			}
			a.showGroupManage = false
			a.refreshGroups()
			a.toast = "已退出群聊"
		})
	}()
}

// ---- 中继配置 ----

// openRelayModal 打开密文中继配置弹窗：刷新一次配置缓存（一次性动作查询），
// 清掉上次遗留的输入与行内错误。从设置页进入，设置弹窗先关掉，不叠两个弹窗。
func (a *application) openRelayModal() {
	a.refreshRelayStatus()
	a.relayInput = ""
	a.relayErr = ""
	a.showSettings = false
	a.showRelay = true
}

// configureRelay 提交中继 URL：解析、连通验证、邮箱注册都在 hub 里做
// （网络动作可达数秒，跑在 goroutine 上，relayBusy 挡住重复提交）。
// pin 与已存配置不同时 hub 直接拒绝——换 pin 必须先显式清除，不可静默变。
func (a *application) configureRelay() {
	if a.hub == nil || a.relayBusy {
		return
	}
	raw := strings.TrimSpace(a.relayInput)
	if raw == "" {
		a.relayErr = "请粘贴中继 URL（bnrelay://主机:端口/<pin>，中继启动时打印，由运维分发）"
		return
	}
	a.relayBusy = true
	a.relayErr = ""
	go func() {
		err := a.hub.ConfigureRelay(raw)
		a.update(func() {
			a.relayBusy = false
			if err != nil {
				a.relayErr = err.Error()
				return
			}
			a.showRelay = false
			a.refreshRelayStatus()
			a.toast = "中继已配置：对方离线时消息会密封投进你的邮箱暂存"
		})
	}()
}

// clearRelay 显式清除本机中继配置（换中继/换 pin 的前置动作；pin 不可静默变）。
// 清除后邮箱里的存量密文由中继 TTL 自然过期，不做远程删除（本机可能正离线）。
func (a *application) clearRelay() {
	if a.hub == nil || a.relayBusy {
		return
	}
	a.relayBusy = true
	a.relayErr = ""
	go func() {
		err := a.hub.ClearRelay()
		a.update(func() {
			a.relayBusy = false
			if err != nil {
				a.relayErr = err.Error()
				return
			}
			a.refreshRelayStatus()
			a.toast = "已清除中继配置"
		})
	}()
}
