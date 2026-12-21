//go:build !windows

package sharemark

// 非 Windows 平台没有资源管理器属性位与 shell 通知：原地链接的标记只做
// 应用内「直链共享中」徽章（journal 的引用计数与恢复语义照常维护，保证
// 跨平台行为一致），这里全部空实现。调用方在非 Windows 上给 Mark 传空
// iconPath，desktop.ini 也不会被碰。
func getFileAttrs(path string) (uint32, error) { return 0, nil }

func setFileAttrs(path string, attrs uint32) error { return nil }

func notifyShell() {}
