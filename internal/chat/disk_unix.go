//go:build !windows

package chat

import "syscall"

// availableBytes 返回 dir 所在文件系统的可用字节数（Unix / Android）。
func availableBytes(dir string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
