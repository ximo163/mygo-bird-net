package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"time"
)

// desktop 是本机的 BirdNet（macOS）。
type desktop struct{ app, automation, dir string }

// start 经 open 启动，与用户双击 .app 走同一条路。
func (d *desktop) start() error {
	log := filepath.Join(d.dir, "app.log")
	return run("open", "-n", "--env", "MYGO_AUTOMATION=tcp:"+d.automation, "--stdout", log, "--stderr", log, d.app)
}

func (d *desktop) stop() error {
	if exec.Command("pgrep", "-x", "BirdNet").Run() != nil {
		return nil // 没在运行
	}
	if err := run("pkill", "-9", "-x", "BirdNet"); err != nil {
		return err
	}
	time.Sleep(time.Second)
	return nil
}

// pickScript 在系统的打开面板里用「前往文件夹」定位。路径走剪贴板粘贴，
// 因为模拟按键打不出中文。
const pickScript = `
on run argv
	set the clipboard to (item 1 of argv)
	tell application "System Events"
		tell process "BirdNet"
			set frontmost to true
			repeat 60 times
				if (count of sheets of window 1) > 0 then exit repeat
				delay 0.5
			end repeat
			if (count of sheets of window 1) is 0 then error "没有出现文件选择面板"
			delay 1
			keystroke "g" using {command down, shift down}
			delay 1.5
			keystroke "a" using {command down}
			keystroke "v" using {command down}
			delay 1.5
			key code 36
			delay 2
			key code 36
			repeat 20 times
				if (count of sheets of window 1) is 0 then return
				delay 0.5
			end repeat
			error "定位文件后面板没有关闭"
		end tell
	end tell
end run
`

func (d *desktop) pick(path string, folder bool) error {
	err := run("osascript", "-e", pickScript, path)
	if err != nil {
		_ = run("screencapture", "-x", filepath.Join(d.dir, "pick-failed-"+time.Now().Format("150405")+".png"))
	}
	return err
}

func run(name string, args ...string) error {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s 失败：%v：%s", name, err, out)
	}
	return nil
}
