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

// android 是模拟器里的 BirdNet，经 adb 操作。核对收到的文件要读应用专属目录，
// 需要能 adb root 的系统镜像（google_apis）。
type android struct{ dir string }

func adb(args ...string) (string, error) {
	out, err := exec.Command("adb", args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("adb %s 失败：%v：%s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}

// quote 给模拟器里的 shell 加引号。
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

// pick 在系统的文件选择界面里点选文件：看不到就打开侧栏进「Downloads」。
func (a android) pick(p string, folder bool) error {
	if folder {
		return errors.New("安卓端不测发送文件夹")
	}
	name := path.Base(p)
	var last error
	for range 20 {
		time.Sleep(1500 * time.Millisecond)
		ns, err := screen()
		if err != nil {
			last = err
			continue
		}
		var target *screenNode
		for i := range ns {
			n := &ns[i]
			switch {
			case n.Text == name:
				return tap(*n)
			case n.Text == "Downloads" && target == nil:
				target = n
			case n.Desc == "Show roots":
				target = n
			}
		}
		if target == nil {
			last = errors.New("不在文件选择界面")
			continue
		}
		last = tap(*target)
	}
	if out, err := exec.Command("adb", "exec-out", "screencap", "-p").Output(); err == nil {
		_ = os.WriteFile(filepath.Join(a.dir, "pick-failed-"+time.Now().Format("150405")+".png"), out, 0o644)
	}
	return fmt.Errorf("没有在文件选择界面里找到 %s：%v", name, last)
}
