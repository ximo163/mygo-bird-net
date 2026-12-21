//go:build windows

package sharemark

import (
	"os"

	"golang.org/x/sys/windows"
)

// getFileAttrs 读 Windows 文件属性位（FILE_ATTRIBUTE_*）。文件不存在时
// 返回 0——与 readIni 的「动手前没有这个文件」语义对齐。
func getFileAttrs(path string) (uint32, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	return attrs, nil
}

// setFileAttrs 设置 Windows 文件属性位（调用方负责读-改-写保留其它位）。
func setFileAttrs(path string, attrs uint32) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.SetFileAttributes(p, attrs)
}

// SHChangeNotify 未在 x/sys/windows v0.50.0 导出（已核对），按名字从
// shell32 取。通知资源管理器刷新图标关联，否则要等下一次重建图标缓存
// 才看得见 desktop.ini 的图标变化。
var procSHChangeNotify = windows.NewLazySystemDLL("shell32.dll").NewProc("SHChangeNotify")

const (
	shcneAssocChanged = 0x08000000 // SHCNE_ASSOCCHANGED：图标/文件关联变更
	shcnfFlush        = 0x1000     // SHCNF_FLUSH：通知投递完成才返回
)

// notifyShell 通知资源管理器刷新（标记/取消标记后调用）。
func notifyShell() {
	_, _, _ = procSHChangeNotify.Call(
		uintptr(shcneAssocChanged),
		uintptr(shcnfFlush),
		0,
		0,
	)
}
