package main

import (
	"log"
	"os"
	"path/filepath"
	"runtime"

	"github.com/egoist/mygo"
)

// dataDir 返回身份、数据库与锁文件的数据目录。
//
//   - Windows：exe 所在目录下的 BirdNetData/（用户硬性要求）
//   - Android：应用专属目录（mygo.App.Path(PathDocuments)）
//
// 下载文件不使用 dataDir()，仍由 Store.DownloadsDir 放到 exe 同级 downloads/。
// Windows 构建会清空输出目录，因此从 build/windows-amd64/ 使用 exe 前，
// 应先把 exe 复制到准备长期使用的目录。
func dataDir() string {
	if runtime.GOOS == "android" {
		// PathDocuments 在 Android 上由宿主映射为 getExternalFilesDir（应用专属目录）。
		if d, err := mygo.App.Path(mygo.PathDocuments); err == nil {
			return d
		}
		return os.TempDir()
	}
	exe, err := os.Executable()
	if err != nil {
		log.Fatalf("获取程序所在目录失败: %v", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	base := filepath.Join(filepath.Dir(exe), "BirdNetData")
	if err := os.MkdirAll(base, 0o755); err != nil {
		log.Fatalf("创建数据目录失败: %v", err)
	}
	return base
}
