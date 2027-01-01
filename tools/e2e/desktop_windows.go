package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// desktop 是本机的 BirdNet（Windows）。
type desktop struct {
	app, automation, dir string
	cmd                  *exec.Cmd
}

func (d *desktop) start() error {
	if d.cmd != nil {
		return errors.New("应用已在运行")
	}
	out, err := os.OpenFile(filepath.Join(d.dir, "app.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	cmd := exec.Command(d.app)
	cmd.Env = append(os.Environ(), "MYGO_AUTOMATION=tcp:"+d.automation)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return err
	}
	d.cmd = cmd
	return nil
}

func (d *desktop) stop() error {
	if d.cmd == nil {
		return nil
	}
	err := d.cmd.Process.Kill()
	_ = d.cmd.Wait()
	d.cmd = nil
	return err
}

var (
	user32          = windows.NewLazySystemDLL("user32.dll")
	procSendTimeout = user32.NewProc("SendMessageTimeoutW")
	procPost        = user32.NewProc("PostMessageW")
	procText        = user32.NewProc("GetWindowTextW")
	procCtrlID      = user32.NewProc("GetDlgCtrlID")
	procEnumChild   = user32.NewProc("EnumChildWindows")
)

const (
	wmSetText = 0x000C
	bmClick   = 0x00F5
)

func className(h windows.HWND) string {
	buf := make([]uint16, 256)
	n, _ := windows.GetClassName(h, &buf[0], int32(len(buf)))
	return syscall.UTF16ToString(buf[:n])
}

func windowTitle(h windows.HWND) string {
	buf := make([]uint16, 512)
	n, _, _ := procText.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return syscall.UTF16ToString(buf[:n])
}

// 系统回调数量有限且不释放，所以各建一个、用包级变量收集结果。
var (
	enumerated []windows.HWND
	enumProc   = syscall.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
		enumerated = append(enumerated, h)
		return 1
	})
)

func topWindows() []windows.HWND {
	enumerated = nil
	_ = windows.EnumWindows(enumProc, nil)
	return enumerated
}

func children(h windows.HWND) []windows.HWND {
	enumerated = nil
	_, _, _ = procEnumChild.Call(uintptr(h), enumProc, 0)
	return enumerated
}

// pick 在系统的「打开」对话框里填入路径并确定。
func (d *desktop) pick(path string, folder bool) error {
	title := "选择要分享的文件"
	if folder {
		title = "选择要分享的文件夹"
	}
	findDialog := func() windows.HWND {
		for _, h := range topWindows() {
			if className(h) == "#32770" && windows.IsWindowVisible(h) && windowTitle(h) == title {
				return h
			}
		}
		return 0
	}
	deadline := time.Now().Add(30 * time.Second)
	var dialog windows.HWND
	for dialog = findDialog(); dialog == 0; dialog = findDialog() {
		if time.Now().After(deadline) {
			return fmt.Errorf("没有出现标题为「%s」的对话框", title)
		}
		time.Sleep(300 * time.Millisecond)
	}
	text, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	for time.Now().Before(deadline) {
		time.Sleep(time.Second) // 等对话框里的控件就绪
		var edit, ok windows.HWND
		for _, c := range children(dialog) {
			id, _, _ := procCtrlID.Call(uintptr(c))
			switch {
			case className(c) == "Edit" && (id == 1148 || id == 1152): // 文件名 / 文件夹名
				edit = c
			case className(c) == "Button" && id == 1: // 打开 / 选择文件夹
				ok = c
			}
		}
		if edit == 0 || ok == 0 {
			continue
		}
		var res uintptr
		_, _, _ = procSendTimeout.Call(uintptr(edit), wmSetText, 0, uintptr(unsafe.Pointer(text)), 2, 5000, uintptr(unsafe.Pointer(&res)))
		time.Sleep(500 * time.Millisecond)
		_, _, _ = procPost.Call(uintptr(ok), bmClick, 0, 0)
		for range 10 {
			time.Sleep(300 * time.Millisecond)
			if findDialog() == 0 {
				return nil
			}
		}
	}
	return errors.New("填入路径后对话框没有关闭")
}
