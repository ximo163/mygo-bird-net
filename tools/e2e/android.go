package main

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const androidPackage = "dev.birdnet.chat"

// android 是安卓里的 BirdNet，经 adb 操作。核对收到的文件要读应用专属目录，
// 所以需要能 adb root 的系统。
type android struct{ dir string }

func adb(args ...string) (string, error) {
	out, err := exec.Command("adb", args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("adb %s 失败：%v：%s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

// quote 给安卓里的 shell 加引号。
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (a android) start() error {
	out, err := adb("shell", "am", "start", "-W", "-n", androidPackage+"/dev.mygo.MyGoActivity")
	if err == nil && strings.Contains(out, "Error") {
		err = errors.New(out)
	}
	return err
}

func (a android) stop() error {
	_, err := adb("shell", "am", "force-stop", androidPackage)
	return err
}

func (a android) makeFile(name string, size int64) (string, error) {
	local := filepath.Join(a.dir, name)
	if err := writeFixture(local, size); err != nil {
		return "", err
	}
	remote := "/sdcard/Download/" + name
	_, err := adb("push", local, remote)
	return remote, err
}

func (a android) makeFolder(string) (string, error) {
	return "", errors.New("安卓端不测发送文件夹")
}

func (a android) hash(p string) (string, error) {
	out, err := adb("shell", "if [ -d "+quote(p)+" ]; then cd "+quote(p)+" && find . -type f -exec sha256sum {} +; else sha256sum "+quote(p)+"; fi")
	if err != nil {
		return "", err
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		sum, name, ok := strings.Cut(strings.TrimRight(l, "\r"), "  ")
		if !ok || len(sum) != 64 {
			return "", fmt.Errorf("sha256sum 输出不对：%q", out)
		}
		rel, inDir := strings.CutPrefix(name, "./")
		if !inDir {
			return sum, nil
		}
		lines = append(lines, sum+"  "+rel)
	}
	return hashLines(lines), nil
}

type screenNode struct {
	Text  string       `xml:"text,attr"`
	Desc  string       `xml:"content-desc,attr"`
	Bound string       `xml:"bounds,attr"`
	Nodes []screenNode `xml:"node"`
}

func screen() ([]screenNode, error) {
	if _, err := adb("shell", "uiautomator", "dump", "/sdcard/e2e-screen.xml"); err != nil {
		return nil, err
	}
	out, err := adb("shell", "cat", "/sdcard/e2e-screen.xml")
	if err != nil {
		return nil, err
	}
	var root struct {
		Nodes []screenNode `xml:"node"`
	}
	if err := xml.Unmarshal([]byte(out), &root); err != nil {
		return nil, err
	}
	var flat []screenNode
	var walk func([]screenNode)
	walk = func(ns []screenNode) {
		for _, n := range ns {
			flat = append(flat, n)
			walk(n.Nodes)
		}
	}
	walk(root.Nodes)
	return flat, nil
}

var boundsPattern = regexp.MustCompile(`\[(\d+),(\d+)\]\[(\d+),(\d+)\]`)

func tap(n screenNode) error {
	m := boundsPattern.FindStringSubmatch(n.Bound)
	if m == nil {
		return fmt.Errorf("元素没有位置：%+v", n)
	}
	var v [4]int
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	_, err := adb("shell", "input", "tap", strconv.Itoa((v[0]+v[2])/2), strconv.Itoa((v[1]+v[3])/2))
	return err
}

// pick 在系统的文件选择界面里点选文件：打开侧栏，进设备存储的 Download 目录。
// 不走侧栏里的「Downloads」，它只列系统登记过的下载。
func (a android) pick(p string, folder bool) error {
	if folder {
		return errors.New("安卓端不测发送文件夹")
	}
	name := path.Base(p)
	device, err := adb("shell", "getprop", "ro.product.model")
	if err != nil {
		return err
	}
	device = strings.TrimSpace(device)
	last := errors.New("不在文件选择界面")
	for range 20 {
		time.Sleep(1500 * time.Millisecond)
		ns, err := screen()
		if err != nil {
			last = err
			continue
		}
		at := func(ok func(screenNode) bool) *screenNode {
			for i := range ns {
				if ok(ns[i]) {
					return &ns[i]
				}
			}
			return nil
		}
		text := func(s string) func(screenNode) bool { return func(n screenNode) bool { return n.Text == s } }
		if n := at(text(name)); n != nil {
			return tap(*n)
		}
		next := at(func(n screenNode) bool { return n.Desc == "Show roots" })
		if at(text("Open from")) != nil {
			next = at(text(device))
		} else if n := at(text("Download")); n != nil {
			next = n
		}
		if next != nil {
			last = tap(*next)
		}
	}
	screencap(filepath.Join(a.dir, "pick-failed-"+time.Now().Format("150405")+".png"))
	// 退出选择界面，别连累后面的步骤。
	for range 4 {
		_, _ = adb("shell", "input", "keyevent", "BACK")
		time.Sleep(500 * time.Millisecond)
	}
	_ = a.start()
	return fmt.Errorf("没有在文件选择界面里找到 %s：%v", name, last)
}

// saveDialog 在系统的保存框里点保存，返回文件存到了公共存储的哪里。
func saveDialog(name string) (string, error) {
	last := errors.New("没有出现保存框")
	for range 20 {
		time.Sleep(1500 * time.Millisecond)
		out, err := adb("shell", "find /sdcard/ -name "+quote(name)+" -size +0 -not -path '*/Android/*'")
		if p := strings.TrimSpace(out); err == nil && p != "" {
			time.Sleep(2 * time.Second) // 等复制写完
			return strings.TrimSpace(strings.Split(p, "\n")[0]), nil
		}
		ns, err := screen()
		if err != nil {
			last = err
			continue
		}
		for _, n := range ns {
			if strings.EqualFold(n.Text, "save") {
				last = tap(n)
				break
			}
		}
	}
	return "", fmt.Errorf("另存 %s 没有成功：%v", name, last)
}

func screencap(file string) {
	if out, err := exec.Command("adb", "exec-out", "screencap", "-p").Output(); err == nil {
		_ = os.WriteFile(file, out, 0o644)
	}
}

// 屏幕宽 1080 像素、密度 420，换算成界面坐标是 411.4 × 823。
const density = 420.0 / 160

// tapDIP 用系统的触摸注入点屏幕，与手指走同一条路，也能点到键盘。
func tapDIP(x, y float64) error {
	_, err := adb("shell", "input", "tap", strconv.Itoa(int(x*density)), strconv.Itoa(int(y*density)))
	return err
}

// keyAt 是安卓自带键盘上字母键的中心：四行键贴着导航栏，第二行缩进半个键。
func keyAt(r rune) (x, y float64) {
	const key, rowHeight, bottom = 411.4 / 10, 55.0, 775.0
	for row, letters := range []string{"qwertyuiop", "asdfghjkl"} {
		if i := strings.IndexRune(letters, r); i >= 0 {
			return key * (float64(i) + 0.5 + 0.5*float64(row)), bottom - rowHeight*(3.5-float64(row))
		}
	}
	panic("键盘上没有这个键：" + string(r))
}
