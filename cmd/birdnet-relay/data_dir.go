package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// dataDir 返回中继的数据目录：正在运行的 exe 同级的 BirdNetData/
// （与 Windows 客户端同一硬性布局规则；relay.db 与 identity.json 都在里面）。
// 客户端的 data_dir.go 在 internal/app 包不可复用，这里是中继侧的同规则实现——
// 客户端目录布局完全不动，中继只是沿用同一约定（exe 同级，不用 %APPDATA%）。
func dataDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("获取程序所在目录失败: %w", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	base := filepath.Join(filepath.Dir(exe), "BirdNetData")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", fmt.Errorf("创建数据目录失败: %w", err)
	}
	return base, nil
}
