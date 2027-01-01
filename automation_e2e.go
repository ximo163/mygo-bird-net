//go:build e2e

package main

import (
	"os"
	"runtime"

	// 让 tools/e2e 从进程外驱动真实界面。只有带 e2e 标签的测试包含它，
	// 发布构建既没有这个标签，也会用 mygo_noinspector 把插件排除。
	_ "github.com/egoist/mygo/plugins/automation"
)

func init() {
	// 安卓的非调试包不接受启动参数里的环境变量，只能在这里指定套接字名
	// （抽象命名空间，由 adb forward 转发出来）。插件在 WhenReady 才读它。
	if runtime.GOOS == "android" {
		_ = os.Setenv("MYGO_AUTOMATION", "@birdnet-e2e")
	}
}
