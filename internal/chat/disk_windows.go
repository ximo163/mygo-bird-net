//go:build windows

package chat

import "golang.org/x/sys/windows"

// availableBytes 返回 dir 所在磁盘的可用字节数（当前用户实际可用额度）。
func availableBytes(dir string) int64 {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return -1
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err != nil {
		return -1
	}
	return int64(free)
}
