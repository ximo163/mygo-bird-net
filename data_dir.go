package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egoist/mygo"
)

// legacyItems 是旧数据目录里需要搬迁的白名单。只搬数据，不搬 exe / 安装器
// 等构建产物（旧数据跟 exe 走，整个目录复制会把无关大文件也卷进来）。
var legacyItems = []string{
	"identity.json",
	"contacts.json",
	"settings.json",
	"unread.json",
	"transfers.json",
	"history",
	"downloads",
}

// dataDir 返回稳定的数据目录：
//
//   - Windows：%APPDATA%\BirdNet（os.UserConfigDir）
//   - Android：应用专属目录（mygo.App.Path(PathDocuments)）
//
// 不再跟 exe 走：build/ 重建会清空输出目录，且网盘同步目录里的
// SQLite WAL 文件可能被同步到一半而损坏。首次启动会把旧位置的数据
// 搬过来（只复制白名单，原目录保留）。
func dataDir() string {
	if runtime.GOOS == "android" {
		// PathDocuments 在 Android 上由宿主映射为 getExternalFilesDir（应用专属目录）。
		if d, err := mygo.App.Path(mygo.PathDocuments); err == nil {
			return d
		}
		return os.TempDir()
	}
	base, err := os.UserConfigDir()
	if err != nil {
		if wd, e := os.Getwd(); e == nil {
			base = wd
		} else {
			base = "."
		}
	} else {
		base = filepath.Join(base, "BirdNet")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		log.Printf("创建数据目录失败: %v", err)
	}
	migrateLegacyData(base, legacyDataSources(base))
	return base
}

// legacyDataSources 按优先级列出可能存放旧数据的目录。
// 排除 base 自身：历史版本用过 %APPDATA%\BirdNet，它现在正是目标目录。
func legacyDataSources(base string) []string {
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir := filepath.Dir(exe)
		if !strings.Contains(dir, os.TempDir()) &&
			!strings.Contains(filepath.Base(filepath.Dir(dir)), "go-build") &&
			!strings.Contains(filepath.Base(dir), ".staging-") {
			candidates = append(candidates, dir)
		}
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, wd)
	}
	if appdata := os.Getenv("APPDATA"); appdata != "" {
		candidates = append(candidates, filepath.Join(appdata, "BirdNet"))
	}
	var out []string
	for _, c := range candidates {
		if c == "" || samePath(c, base) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// migrateLegacyData 把旧位置的数据搬到 dst。只做一次：目标目录已有
// birdnet.db 或 identity.json 就认为已经稳定，不再重复搬迁。
func migrateLegacyData(dst string, sources []string) {
	if hasStableData(dst) {
		return
	}
	for _, src := range sources {
		if !hasLegacyData(src) {
			continue
		}
		copied := 0
		for _, name := range legacyItems {
			from := filepath.Join(src, name)
			if _, err := os.Stat(from); err != nil {
				continue
			}
			if err := copyPathSkipExisting(from, filepath.Join(dst, name)); err != nil {
				log.Printf("迁移旧数据 %s 失败: %v", name, err)
				continue
			}
			copied++
		}
		if copied > 0 {
			log.Printf("已把旧数据从 %s 迁到 %s（原目录保留）", src, dst)
		}
		return // 只从第一个有效源搬，避免把多个目录的数据混在一起
	}
}

func hasStableData(dir string) bool {
	for _, name := range []string{"birdnet.db", "identity.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

func hasLegacyData(dir string) bool {
	for _, name := range legacyItems {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

// copyPathSkipExisting 递归复制 src 到 dst；目标已存在的文件不覆盖。
// 不跟随符号链接。
func copyPathSkipExisting(src, dst string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if st.IsDir() {
		if err := os.MkdirAll(dst, st.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyPathSkipExisting(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// samePath 比较两个目录是否相同（Windows 路径大小写不敏感）。
func samePath(a, b string) bool {
	aa, err := filepath.Abs(a)
	if err != nil {
		aa = filepath.Clean(a)
	}
	bb, err := filepath.Abs(b)
	if err != nil {
		bb = filepath.Clean(b)
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}
