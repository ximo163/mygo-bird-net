package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const instanceLockName = "instance.lock"

// acquireInstanceLock 保证同一数据目录只有一个实例在写。
//
// SQLite WAL 依赖本地文件锁与 -shm 共享内存，多进程同时打开同一库虽然
// 不会直接损坏，但各自的内存缓存/会话状态会互相打架；放到网盘同步目录
// 更是必坏。这里用 PID 锁文件把「两个 BirdNet 开同一份数据」挡在启动阶段。
//
// 进程崩溃留下的陈旧锁（PID 已不存在）会被自动清理后重新获取。
func acquireInstanceLock(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, instanceLockName)
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		data, e := os.ReadFile(path)
		if e != nil {
			return nil, e
		}
		pid, e := strconv.Atoi(strings.TrimSpace(string(data)))
		if e != nil || !processAlive(pid) {
			_ = os.Remove(path)
			continue
		}
		return nil, fmt.Errorf("已有 BirdNet 实例正在使用此数据目录（PID %d）\n%s", pid, dir)
	}
	return nil, fmt.Errorf("无法获取实例锁: %s", path)
}
