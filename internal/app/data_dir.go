package app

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
//   - macOS：~/Library/Application Support/BirdNet。不能放在程序旁边：那是
//     BirdNet.app 包内部，更新应用会整个替换掉，从 dmg 里打开时还是只读的
//   - Android：应用私有目录（mygo.App.Path(PathDocuments)）
//
// 下载文件的位置见 downloadsDir。
// Windows 构建会清空输出目录，因此从 build/windows-amd64/ 使用 exe 前，
// 应先把 exe 复制到准备长期使用的目录。
func dataDir() string {
	if runtime.GOOS == "android" {
		// 实测是应用私有目录 files/Documents，其它应用与文件管理器都进不去。
		if d, err := mygo.App.Path(mygo.PathDocuments); err == nil {
			return d
		}
		return os.TempDir()
	}
	if runtime.GOOS == "darwin" {
		d, err := mygo.App.Path(mygo.PathUserData) // 会创建目录
		if err != nil {
			log.Fatalf("获取数据目录失败: %v", err)
		}
		return d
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

// downloadsDir 返回收到的文件的存放目录；空串表示用默认的 dataDir()/downloads。
//
//   - Windows：exe 同级 downloads/（用户硬性要求）
//   - macOS：~/Downloads/BirdNet，用户在访达里找得到
func downloadsDir() string {
	switch runtime.GOOS {
	case "windows":
		if exe, err := os.Executable(); err == nil {
			if real, err := filepath.EvalSymlinks(exe); err == nil {
				exe = real
			}
			return filepath.Join(filepath.Dir(exe), "downloads")
		}
	case "darwin":
		if d, err := mygo.App.Path(mygo.PathDownloads); err == nil {
			d = filepath.Join(d, "BirdNet")
			// 系统可能不让应用访问「下载」（用户点了不允许）：退回默认位置，
			// 不能因此打不开应用。
			if os.MkdirAll(d, 0o755) == nil {
				return d
			}
		}
	}
	return ""
}
