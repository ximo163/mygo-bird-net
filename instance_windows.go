//go:build windows

package main

import "golang.org/x/sys/windows"

// statusStillActive 是 GetExitCodeProcess 表示「进程仍在运行」的返回值。
const statusStillActive = 259

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == statusStillActive
}
