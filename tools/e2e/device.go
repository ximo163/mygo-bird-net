package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// sidebarWidth 与 internal/app 的侧栏宽度一致：桌面端靠它区分侧栏里的
// 联系人名和聊天头部的同名文字。
const sidebarWidth = 264

// host 是设备上界面以外的操作：启停应用、操作系统的文件选择框、读写文件。
type host interface {
	start() error
	stop() error // 直接杀进程，不给应用收尾的机会
	pick(path string, folder bool) error
	makeFile(name string, size int64) (path string, err error)
	makeFolder(name string) (path string, err error)
	hash(path string) (string, error)
}

// device 是一端的 BirdNet。
type device struct {
	name   string // 昵称，也是日志和截图的前缀
	port   int    // 监听端口；三端互不相同，且在每台机器的 127.0.0.1 上都指向对应设备
	mobile bool
	ui     *automation
	host   host
	fp     string
	out    string // 截图与元素树的输出目录
}

func (d *device) tree() ([]node, error) {
	var t struct{ Nodes []node }
	err := d.ui.call("tree", nil, &t)
	return t.Nodes, err
}

// shot 保存一张截图和当时的元素树。失败只记日志，不影响测试结论。
func (d *device) shot(label string) {
	base := filepath.Join(d.out, fmt.Sprintf("%s-%s-%s", time.Now().Format("150405"), d.name, label))
	var c struct{ PNG []byte }
	if err := d.ui.call("capture", nil, &c); err != nil {
		log.Printf("%s 截图失败：%v", d.name, err)
	} else {
		_ = os.WriteFile(base+".png", c.PNG, 0o644)
	}
	if nodes, err := d.tree(); err == nil {
		var b strings.Builder
		for _, n := range nodes {
			fmt.Fprintln(&b, n)
		}
		_ = os.WriteFile(base+".txt", []byte(b.String()), 0o644)
	}
}

// wait 轮询界面直到 ok 成立；超时则留下截图并报错。
func (d *device) wait(what string, timeout time.Duration, ok func([]node) bool) error {
	deadline := time.Now().Add(timeout)
	var last error
	for {
		nodes, err := d.tree()
		if err == nil && ok(nodes) {
			return nil
		}
		last = err
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(400 * time.Millisecond)
	}
	d.shot("timeout")
	if last != nil {
		return fmt.Errorf("%s 等待「%s」超时（%v）：%w", d.name, what, timeout, last)
	}
	return fmt.Errorf("%s 等待「%s」超时（%v）", d.name, what, timeout)
}

func (d *device) waitText(s string, timeout time.Duration) error {
	return d.wait(s, timeout, func(ns []node) bool { return find(ns, hasText(s)) != nil })
}

type match func(node) bool

func hasText(s string) match { return func(n node) bool { return n.has(s) } }
func hasKey(k string) match  { return func(n node) bool { return n.key() == k } }
func hasPlaceholder(prefix string) match {
	return func(n node) bool { return n.Placeholder != "" && strings.HasPrefix(n.Placeholder, prefix) }
}

func find(ns []node, m match) *node {
	for i := range ns {
		if m(ns[i]) {
			return &ns[i]
		}
	}
	return nil
}

func all(ns []node, m match) []node {
	var out []node
	for _, n := range ns {
		if m(n) {
			out = append(out, n)
		}
	}
	return out
}

// act 找到元素并执行动作。元素可能还没出现，或刚好在换帧时失效，所以都重试。
func (d *device) act(what, action, text string, m match) error {
	return d.actOn(what, action, text, func(ns []node) *node {
		return find(ns, func(n node) bool { return m(n) && n.can(action) })
	})
}

func (d *device) actOn(what, action, text string, pick func([]node) *node) error {
	deadline := time.Now().Add(20 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		ns, err := d.tree()
		if err == nil {
			n := pick(ns)
			if n == nil {
				err = errors.New("界面上没有这个元素")
			} else {
				err = d.ui.call("act", map[string]any{"id": n.ID, "action": action, "text": text}, nil)
				if err == nil {
					d.idle()
					return nil
				}
				if re, ok := err.(*rpcError); !ok || re.Code != "no_element" {
					return fmt.Errorf("%s 对「%s」执行 %s 失败：%w", d.name, what, action, err)
				}
			}
		}
		last = err
		time.Sleep(300 * time.Millisecond)
	}
	d.shot("act-failed")
	return fmt.Errorf("%s 无法对「%s」执行 %s：%w", d.name, what, action, last)
}

func (d *device) press(key string) error { return d.act(key, "press", "", hasKey(key)) }

func (d *device) fill(what, text string, m match) error {
	return d.act(what, "setValue", text, m)
}

// idle 等界面画完。有些画面一直在动（等待中的进度条），超时不算错。
func (d *device) idle() { _ = d.ui.call("idle", map[string]any{"timeout": 1500}, nil) }

// click 在元素中心点一下；手机端按手指处理。
func (d *device) click(n node) error {
	x, y := n.Bounds.X+n.Bounds.Width/2, n.Bounds.Y+n.Bounds.Height/2
	ev := map[string]any{"type": "click", "x": x, "y": y}
	if d.mobile {
		ev["touch"] = true
	}
	err := d.ui.call("input", map[string]any{"events": []any{ev}}, nil)
	d.idle()
	return err
}

// escape 按 Esc 关掉最上面的弹窗。
func (d *device) escape() error {
	err := d.ui.call("input", map[string]any{"events": []any{map[string]any{"type": "key", "key": "Escape"}}}, nil)
	d.idle()
	return err
}

// launch 启动应用并等界面可用。
func (d *device) launch() error {
	if err := d.host.start(); err != nil {
		return fmt.Errorf("%s 启动失败：%w", d.name, err)
	}
	d.ui.mu.Lock()
	d.ui.drop()
	d.ui.mu.Unlock()
	return d.wait("侧栏出现", 90*time.Second, func(ns []node) bool {
		return find(ns, hasKey("add")) != nil || find(ns, hasKey("draft")) != nil
	})
}

// setup 在设置里改昵称和端口，并记下指纹与数据目录。
func (d *device) setup() (dataDir string, err error) {
	if err := d.press("settings"); err != nil {
		return "", err
	}
	// 昵称和端口两个输入框没有标签，按上下位置区分。
	field := func(i int) func([]node) *node {
		return func(ns []node) *node {
			fs := all(ns, func(n node) bool {
				return n.Role == "textField" && n.Placeholder == "" && n.can("setValue")
			})
			sort.Slice(fs, func(a, b int) bool { return fs[a].Bounds.Y < fs[b].Bounds.Y })
			if i >= len(fs) {
				return nil
			}
			return &fs[i]
		}
	}
	if err := d.actOn("昵称", "setValue", d.name, field(0)); err != nil {
		return "", err
	}
	if err := d.actOn("监听端口", "setValue", fmt.Sprint(d.port), field(1)); err != nil {
		return "", err
	}
	ns, err := d.tree()
	if err != nil {
		return "", err
	}
	for _, n := range ns {
		if s, ok := strings.CutPrefix(n.Label, "我的指纹 "); ok {
			d.fp = s
		}
		if s, ok := strings.CutPrefix(n.Label, "数据目录 "); ok {
			dataDir = s
		}
	}
	d.shot("settings")
	if len(d.fp) != 64 {
		return "", fmt.Errorf("%s 设置里没有读到指纹（%q）", d.name, d.fp)
	}
	if err := d.press("save"); err != nil {
		return "", err
	}
	if err := d.waitText(fmt.Sprintf("服务中 · 端口 %d", d.port), 20*time.Second); err != nil {
		return "", err
	}
	return dataDir, d.waitText(d.name, 10*time.Second)
}

// showList 回到联系人列表（桌面端一直在）。
func (d *device) showList() error {
	if !d.mobile {
		return nil
	}
	ns, err := d.tree()
	if err != nil {
		return err
	}
	if find(ns, hasKey("back")) != nil {
		if err := d.press("back"); err != nil {
			return err
		}
	}
	return d.wait("联系人列表", 10*time.Second, func(ns []node) bool { return find(ns, hasKey("add")) != nil })
}

// open 打开标题为 title 的会话（联系人或群）。
func (d *device) open(title string) error {
	if err := d.showList(); err != nil {
		return err
	}
	inList := func(n node) bool {
		return n.is(title) && n.Bounds.Width > 0 && (d.mobile || n.Bounds.X < sidebarWidth)
	}
	opened := func(ns []node) bool {
		if find(ns, hasKey("draft")) == nil {
			return false
		}
		return find(ns, func(n node) bool {
			return n.is(title) && n.Bounds.Y < 120 && (d.mobile || n.Bounds.X >= sidebarWidth)
		}) != nil
	}
	if err := d.wait("列表里的 "+title, 30*time.Second, func(ns []node) bool { return find(ns, inList) != nil }); err != nil {
		return err
	}
	for range 3 {
		ns, err := d.tree()
		if err != nil {
			return err
		}
		if opened(ns) {
			return nil
		}
		if n := find(ns, inList); n != nil {
			if err := d.click(*n); err != nil {
				return err
			}
		}
		time.Sleep(time.Second)
	}
	return d.wait("打开会话 "+title, 5*time.Second, opened)
}

// openOnline 打开与 peer 的会话并等它在线。
func (d *device) openOnline(peer *device, timeout time.Duration) error {
	if err := d.open(peer.name); err != nil {
		return err
	}
	return d.waitText("在线 · TLS 加密", timeout)
}

// send 在当前会话里发一条文本。
func (d *device) send(text string) error {
	if err := d.fill("输入框", text, hasKey("draft")); err != nil {
		return err
	}
	if err := d.press("send"); err != nil {
		return err
	}
	// 发出后输入框会清空，此时还能看到这段文字就是气泡。
	return d.wait("自己的气泡 "+text, 20*time.Second, func(ns []node) bool { return bubble(ns, text) })
}

// bubble 报告聊天区里有没有这条消息（不算输入框里的草稿）。
func bubble(ns []node, text string) bool {
	return find(ns, func(n node) bool { return n.key() != "draft" && n.has(text) }) != nil
}

func (d *device) waitBubble(text string, timeout time.Duration) error {
	return d.wait("消息 "+text, timeout, func(ns []node) bool { return bubble(ns, text) })
}
