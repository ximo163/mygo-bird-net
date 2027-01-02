package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path"
	"strings"
	"time"
)

// 三端的端口。每台机器的 127.0.0.1 上，这些端口都指向对应的设备（隧道与
// adb 转发负责），所以应用记下的对方地址在重连时依然有效。
const (
	winPort   = 27951
	macPort   = 27952
	droidPort = 27953
)

// script 依次执行各步骤并记录结果。一步失败不影响后面互相独立的步骤。
type script struct {
	rows   []string
	failed int
	devs   []*device
}

func (s *script) step(name string, fn func() error) bool {
	log.Printf("▶ %s", name)
	begin := time.Now()
	err := fn()
	took := time.Since(begin).Round(time.Second)
	if err != nil {
		s.failed++
		log.Printf("✗ %s（%v）：%v", name, took, err)
		s.rows = append(s.rows, fmt.Sprintf("| ❌ | %s | %v | %s |", name, took,
			strings.NewReplacer("|", "\\|", "\n", " ").Replace(err.Error())))
		for _, d := range s.devs {
			d.shot("failed")
		}
		return false
	}
	log.Printf("✓ %s（%v）", name, took)
	s.rows = append(s.rows, fmt.Sprintf("| ✅ | %s | %v | |", name, took))
	return true
}

func (s *script) report(file string) error {
	text := "## 三端互通\n\n| | 步骤 | 用时 | 说明 |\n|---|---|---|---|\n" + strings.Join(s.rows, "\n") + "\n"
	return os.WriteFile(file, []byte(text), 0o644)
}

func runDrive(args []string) error {
	fl := flag.NewFlagSet("drive", flag.ExitOnError)
	out := fl.String("out", "e2e-out", "截图、元素树与报告的输出目录")
	relay := fl.String("relay", "", "中继 URL（bnrelay://…）")
	_ = fl.Parse(args)
	token := os.Getenv("E2E_TOKEN")
	if token == "" || *relay == "" {
		return errors.New("drive 需要 -relay 和环境变量 E2E_TOKEN")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	local := func(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }
	winHost := remote{"http://" + local(29951), token}
	macHost := remote{"http://" + local(29952), token}
	win := &device{name: "win-e2e", port: winPort, ui: &automation{addr: local(28951)}, host: winHost, out: *out}
	mac := &device{name: "mac-e2e", port: macPort, ui: &automation{addr: local(28952)}, host: macHost, out: *out}
	droid := &device{name: "droid-e2e", port: droidPort, mobile: true, ui: &automation{addr: local(28953)}, host: android{*out}, out: *out}
	s := &script{devs: []*device{win, mac, droid}}
	defer func() {
		_ = s.report(*out + "/report.md")
		for _, h := range []remote{winHost, macHost} {
			if err := h.quit(s.failed > 0); err != nil {
				log.Printf("结束 agent 失败：%v", err)
			}
		}
	}()

	if !s.step("连上 Windows 与 macOS 两台机器", func() error {
		for _, h := range []remote{winHost, macHost} {
			if err := waitAgent(h, 15*time.Minute); err != nil {
				return err
			}
		}
		return nil
	}) {
		return errors.New("有机器没连上，无法继续")
	}

	ready := true
	for _, d := range s.devs {
		ready = s.step(d.name+" 启动，改昵称与监听端口", func() error {
			if err := d.launch(); err != nil {
				return err
			}
			d.shot("start")
			dir, err := d.setup()
			if err == nil && d == mac && strings.Contains(dir, ".app/") {
				s.step("mac-e2e 数据不存放在 .app 包里", func() error {
					return fmt.Errorf("数据目录是 %s，更新应用会丢掉全部数据", dir)
				})
			}
			return err
		}) && ready
	}
	if !ready {
		return errors.New("有设备没能启动，无法继续")
	}

	s.step("droid-e2e 能显示本机局域网地址", func() error {
		if err := droid.showList(); err != nil {
			return err
		}
		return droid.wait("底部的本机地址", 15*time.Second, func(ns []node) bool {
			return find(ns, hasKey("copy-addr")) != nil
		})
	})

	paired := true
	for _, p := range [][2]*device{{win, mac}, {win, droid}, {droid, mac}} {
		from, to := p[0], p[1]
		paired = s.step(from.name+" 添加 "+to.name+" 为好友", func() error { return pair(from, to) }) && paired
	}
	if !paired {
		return errors.New("没能互相加上好友，无法继续")
	}

	pairs := [][2]*device{{win, mac}, {mac, win}, {win, droid}, {droid, win}, {mac, droid}, {droid, mac}}
	for _, p := range pairs {
		from, to := p[0], p[1]
		s.step("消息 "+from.name+" → "+to.name+"（含已读回执）", func() error { return message(from, to) })
	}
	for i, p := range pairs {
		from, to := p[0], p[1]
		// 两种分享方式各测一半；大小错开，包含跨多个分块的大文件。
		mode, label := "share-copy", "复制分享"
		if i%2 == 1 {
			mode, label = "share-link", "原地链接"
		}
		size := int64(i+1) * 3 << 20
		s.step(fmt.Sprintf("文件 %s → %s（%s，%d MB）", from.name, to.name, label, size>>20), func() error {
			name := fmt.Sprintf("测试文件-%d.bin", i+1)
			p, err := from.host.makeFile(name, size)
			if err != nil {
				return err
			}
			return share(from, to, p, name, mode, false, fixtureHash(name, size))
		})
	}
	s.step("droid-e2e 把收到的文件另存到公共目录", func() error {
		if err := droid.openOnline(win, 30*time.Second); err != nil {
			return err
		}
		if err := droid.act("另存为", "press", "", func(n node) bool { return strings.HasPrefix(n.key(), "save-copy-") }); err != nil {
			return err
		}
		name := "测试文件-3.bin"
		saved, err := saveDialog(name)
		if err != nil {
			return err
		}
		got, err := droid.host.hash(saved)
		if err != nil {
			return err
		}
		if want := fixtureHash(name, 9<<20); got != want {
			return fmt.Errorf("另存的内容不一致：%s 的哈希是 %s，应为 %s", saved, got, want)
		}
		return droid.waitText("另存为", 10*time.Second) // 回到了应用
	})
	for i, p := range [][2]*device{{win, mac}, {mac, win}, {win, droid}} {
		from, to := p[0], p[1]
		s.step("文件夹 "+from.name+" → "+to.name, func() error {
			name := fmt.Sprintf("测试文件夹-%d", i+1)
			p, err := from.host.makeFolder(name)
			if err != nil {
				return err
			}
			return share(from, to, p, name, "share-copy", true, folderHash())
		})
	}

	s.step("droid-e2e 用屏幕键盘打字，手指点发送", func() error { return typeOnPhone(droid, win) })

	s.step("群聊：win-e2e 建群，三端各发一条", func() error { return group(win, mac, droid) })

	for _, d := range s.devs {
		s.step(d.name+" 被强制结束后重开：好友、记录还在，自动重连", func() error { return restart(d, s.devs) })
	}

	s.step("中继：droid-e2e 离线时收消息，上线后补收", func() error {
		for _, d := range s.devs {
			if err := setRelay(d, *relay); err != nil {
				return err
			}
		}
		time.Sleep(5 * time.Second) // 三端互相通告收件地址
		if err := win.openOnline(droid, 30*time.Second); err != nil {
			return err
		}
		if err := droid.host.stop(); err != nil {
			return err
		}
		if err := win.wait("droid-e2e 离线", 90*time.Second, func(ns []node) bool {
			return find(ns, hasText("在线 · TLS 加密")) == nil
		}); err != nil {
			return err
		}
		text := "离线消息：上线后才看得到"
		if err := win.send(text); err != nil {
			return err
		}
		if err := droid.launch(); err != nil {
			return err
		}
		if err := droid.open(win.name); err != nil {
			return err
		}
		return droid.waitBubble(text, 90*time.Second)
	})

	for _, d := range s.devs {
		d.shot("end")
	}
	if s.failed > 0 {
		return fmt.Errorf("%d 个步骤失败", s.failed)
	}
	return nil
}

func waitAgent(h remote, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		_, err := h.post("/health", agentRequest{})
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s 没有应答：%w", h.url, err)
		}
		time.Sleep(3 * time.Second)
	}
}

// pair 让 from 用「IP 直连」加 to 为好友，to 点同意。
func pair(from, to *device) error {
	if err := from.showList(); err != nil {
		return err
	}
	if err := from.press("add"); err != nil {
		return err
	}
	if err := from.press("tab-IP 直连"); err != nil {
		return err
	}
	if err := from.fill("对方地址", fmt.Sprintf("127.0.0.1:%d", to.port), hasPlaceholder("192.168.1.8")); err != nil {
		return err
	}
	if err := from.fill("对方指纹", to.fp, hasPlaceholder("64 位")); err != nil {
		return err
	}
	if err := from.press("connect"); err != nil {
		return err
	}
	if err := to.waitText(from.fp, 40*time.Second); err != nil {
		return err
	}
	to.shot("request")
	if err := to.press("allow"); err != nil {
		return err
	}
	if err := from.openOnline(to, 30*time.Second); err != nil {
		return err
	}
	return to.openOnline(from, 30*time.Second)
}

// message 发一条消息，核对对方收到，并等发送方显示「对方已读」。
func message(from, to *device) error {
	if err := to.openOnline(from, 30*time.Second); err != nil {
		return err
	}
	if err := from.openOnline(to, 30*time.Second); err != nil {
		return err
	}
	text := fmt.Sprintf("你好 %s，我是 %s 🐦", to.name, from.name)
	if err := from.send(text); err != nil {
		return err
	}
	if err := to.waitBubble(text, 30*time.Second); err != nil {
		return err
	}
	return from.wait("对方已读", 30*time.Second, func(ns []node) bool {
		return find(ns, hasText("对方已读")) != nil && find(ns, hasText("已发送")) == nil
	})
}

// share 发送文件或文件夹：发送方在系统文件框里选中、选分享方式，接收方点下载，
// 最后核对落盘内容的哈希。
func share(from, to *device, p, name, mode string, folder bool, want string) error {
	if err := to.openOnline(from, 30*time.Second); err != nil {
		return err
	}
	if err := from.openOnline(to, 30*time.Second); err != nil {
		return err
	}
	button := "file"
	if folder {
		button = "folder"
	}
	if err := from.press(button); err != nil {
		return err
	}
	if err := from.host.pick(p, folder); err != nil {
		return err
	}
	if err := from.waitText(name, 30*time.Second); err != nil {
		return err
	}
	if err := from.press(mode); err != nil {
		return err
	}
	if err := to.waitText(name, 60*time.Second); err != nil {
		return err
	}
	// 之前的分享都已下载完，界面上只会有这一个「下载」按钮。
	if err := to.act("下载", "press", "", func(n node) bool { return strings.HasPrefix(n.key(), "share-dl-") }); err != nil {
		return err
	}
	var saved string
	if err := to.wait(name+" 下载完成", 5*time.Minute, func(ns []node) bool {
		// 分享卡变成「已下载」才算完。
		if find(ns, func(n node) bool {
			return n.Role == "listItem" && strings.Contains(n.Label, name+" 分享") && n.has("已下载")
		}) == nil {
			return false
		}
		if to.mobile { // 手机界面不写路径
			saved = to.data + "/downloads/" + name
		}
		for _, n := range ns {
			if s, ok := strings.CutPrefix(n.Label, "已保存到 "); ok && path.Base(strings.ReplaceAll(s, `\`, "/")) == name {
				saved = s
			}
		}
		return saved != ""
	}); err != nil {
		return err
	}
	to.shot("received")
	ns, err := to.tree()
	if err != nil {
		return err
	}
	if n := len(all(ns, func(n node) bool { return n.Role == "listItem" && n.has(name+" ") })); n != 1 {
		return fmt.Errorf("收到一项内容应只有一个气泡，实际 %d 个", n)
	}
	got, err := to.host.hash(saved)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("收到的内容不一致：%s 的哈希是 %s，应为 %s", saved, got, want)
	}
	return nil
}

// typeOnPhone 在安卓的屏幕键盘上逐个键点出 hello，不敲空格直接点发送：此时整个词
// 还在输入法手里，最容易丢。
func typeOnPhone(phone, peer *device) error {
	if err := peer.openOnline(phone, 30*time.Second); err != nil {
		return err
	}
	if err := phone.openOnline(peer, 30*time.Second); err != nil {
		return err
	}
	field := func() (*node, error) {
		ns, err := phone.tree()
		if err != nil {
			return nil, err
		}
		if n := find(ns, hasKey("draft")); n != nil {
			return n, nil
		}
		return nil, errors.New("没有输入框")
	}
	n, err := field()
	if err != nil {
		return err
	}
	if err := tapDIP(n.Bounds.X+40, n.Bounds.Y+15); err != nil {
		return err
	}
	time.Sleep(3 * time.Second) // 键盘弹出
	for _, r := range "hello" {
		if err := tapDIP(keyAt(r)); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
	}
	screencap(phone.out + "/keyboard.png")
	ns, err := phone.tree()
	if err != nil {
		return err
	}
	send := find(ns, hasKey("send"))
	if send == nil {
		return errors.New("没有发送按钮")
	}
	if err := tapDIP(send.Bounds.X+send.Bounds.Width/2, send.Bounds.Y+send.Bounds.Height/2); err != nil {
		return err
	}
	return peer.wait("完整的 hello", 15*time.Second, func(ns []node) bool {
		return find(ns, func(n node) bool { return n.Role == "text" && strings.EqualFold(n.Label, "hello") }) != nil
	})
}

func group(owner *device, members ...*device) error {
	const title = "三端群"
	if err := owner.showList(); err != nil {
		return err
	}
	if err := owner.press("new-group"); err != nil {
		return err
	}
	if err := owner.fill("群名称", title, hasPlaceholder("例如：周末爬山")); err != nil {
		return err
	}
	for _, m := range members {
		if err := owner.act("勾选 "+m.name, "press", "", func(n node) bool { return n.Role == "checkBox" && n.is(m.name) }); err != nil {
			return err
		}
	}
	if err := owner.press("create"); err != nil {
		return err
	}
	everyone := append([]*device{owner}, members...)
	for _, d := range everyone {
		if err := d.open(title); err != nil {
			return err
		}
	}
	for _, from := range everyone {
		text := "群消息，来自 " + from.name
		if err := from.send(text); err != nil {
			return err
		}
		for _, to := range everyone {
			if err := to.waitBubble(text, 30*time.Second); err != nil {
				return err
			}
		}
		if err := from.waitText("已读 2/2", 30*time.Second); err != nil {
			return err
		}
	}
	return nil
}

// restart 强制结束 d 再打开：历史还在，与另外两端恢复在线并能收发。
func restart(d *device, devs []*device) error {
	if err := d.host.stop(); err != nil {
		return err
	}
	if err := d.launch(); err != nil {
		return err
	}
	for _, peer := range devs {
		if peer == d {
			continue
		}
		if err := d.openOnline(peer, 90*time.Second); err != nil {
			return err
		}
		if err := d.waitText("测试文件", 10*time.Second); err != nil {
			return fmt.Errorf("重开后聊天记录不见了：%w", err)
		}
		if err := peer.openOnline(d, 90*time.Second); err != nil {
			return err
		}
		text := d.name + " 重开后发给 " + peer.name
		if err := d.send(text); err != nil {
			return err
		}
		if err := peer.waitBubble(text, 30*time.Second); err != nil {
			return err
		}
	}
	return nil
}

func setRelay(d *device, url string) error {
	if err := d.showList(); err != nil {
		return err
	}
	if err := d.press("settings"); err != nil {
		return err
	}
	if err := d.press("relay-manage"); err != nil {
		return err
	}
	if err := d.fill("中继 URL", url, hasPlaceholder("bnrelay://")); err != nil {
		return err
	}
	if err := d.press("relay-save"); err != nil {
		return err
	}
	if err := d.wait("中继配置成功", 30*time.Second, func(ns []node) bool {
		// 成功后弹窗要么关掉，要么显示「已配置：…」。
		return find(ns, hasText("已配置：")) != nil || find(ns, hasKey("relay-save")) == nil
	}); err != nil {
		return err
	}
	for range 3 {
		ns, err := d.tree()
		if err != nil {
			return err
		}
		if find(ns, hasKey("relay-save")) == nil && find(ns, hasKey("relay-manage")) == nil {
			return nil
		}
		if err := d.escape(); err != nil {
			return err
		}
		time.Sleep(time.Second)
	}
	return errors.New(d.name + " 的设置弹窗关不掉")
}
