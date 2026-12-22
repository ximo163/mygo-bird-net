package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"birdnet/internal/chat"
)

// TestClientLayoutExeAdjacent 阶段 6 验收项「客户端布局作为测试」：按 Run()
// 的 Windows 接线（数据进 exe 同级 BirdNetData/、下载进 exe 同级 downloads/）
// 在一个模拟 exe 目录里完整启动真实栈（实例锁 + 身份 + Store），断言磁盘
// 布局逐项符合 AGENTS.md 规则四，且 exe 目录下不出现布局之外的任何条目。
// Run() 只在 Windows 上派生 exe 同级 downloads（app.go），NewStore 对显式
// 传入的下载目录不再按 GOOS 分叉，Windows 形状因此在 Linux 测试里也能钉住。
func TestClientLayoutExeAdjacent(t *testing.T) {
	exeDir := t.TempDir() // 模拟 exe 所在目录
	base := filepath.Join(exeDir, "BirdNetData")
	downloads := filepath.Join(exeDir, "downloads")

	release, err := acquireInstanceLock(base)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	hub, err := chat.NewHub(base, downloads)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	// 真实写入：落一条联系人，逼出 WAL 伴随文件（birdnet.db* 契约的一部分）。
	if err := hub.Store().SaveContact(chat.Contact{
		FP: "fp-layout-test", Name: "布局测试", Addr: "127.0.0.1:1",
		AddedAt: time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	// 身份与单实例锁都在 BirdNetData/ 里。
	for _, p := range []string{
		filepath.Join(base, "identity.json"),
		filepath.Join(base, instanceLockName),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("布局缺少 %s: %v", p, err)
		}
	}
	// 数据库是 BirdNetData/ 下的单个 birdnet.db（WAL 模式允许 -wal/-shm 伴随）。
	dbFiles, err := filepath.Glob(filepath.Join(base, "birdnet.db*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dbFiles) == 0 {
		t.Error("BirdNetData/ 下应有 birdnet.db")
	}
	// 下载目录是 exe 同级 downloads/，Store 落盘指向同一处。
	if got := hub.Store().DownloadsDir(); got != downloads {
		t.Errorf("DownloadsDir() = %q, 应为 exe 同级 %q", got, downloads)
	}
	if _, err := os.Stat(downloads); err != nil {
		t.Errorf("exe 同级 downloads/ 未创建: %v", err)
	}

	// exe 目录下只允许 BirdNetData/ 与 downloads/ 两个条目——布局之外零落盘
	// （数据绝不散到 exe 周围，更不进用户配置目录）。
	entries, err := os.ReadDir(exeDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "BirdNetData" && e.Name() != "downloads" {
			t.Errorf("exe 目录下出现布局之外的条目 %q", e.Name())
		}
	}
}

// TestClientLayoutDefaultDownloads 不显式传下载目录（桌面 Linux/macOS 的
// Run() 接线）时，下载默认放在数据目录里 base/downloads——两种平台形态
// 都被钉住，谁改谁红。
func TestClientLayoutDefaultDownloads(t *testing.T) {
	base := t.TempDir()
	hub, err := chat.NewHub(base)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	want := filepath.Join(base, "downloads")
	if got := hub.Store().DownloadsDir(); got != want {
		t.Errorf("DownloadsDir() = %q, 默认应为 %q", got, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Errorf("默认下载目录未创建: %v", err)
	}
}

// TestNoAppDataWiring 规则四的机械化守卫：生产代码里不允许出现读用户配置
// 目录的调用——os.UserConfigDir 在 Windows 即 %APPDATA%，os.Getenv("APPDATA")
// 是它的直读变体。测试文件不受限（只扫生产 .go 源）。「%APPDATA% 目录里
// 零数据」的运行时断言只能在真实 Windows 上核实（收尾 unverified 有登记）。
func TestNoAppDataWiring(t *testing.T) {
	if testing.Short() {
		t.Skip("short 模式跳过源扫描")
	}
	forbidden := []string{`os.UserConfigDir(`, `Getenv("APPDATA")`}
	// 测试进程的工作目录就是本包（internal/app），仓库根在两层之上；
	// testdata 与隐藏目录不扫。
	root := "../.."
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") || name == "testdata" || name == "build" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, pat := range forbidden {
			if strings.Contains(string(data), pat) {
				t.Errorf("%s 用了 %s：Windows 数据必须围绕 exe 同级 BirdNetData/（AGENTS.md 规则四，禁止 %%APPDATA%%）", path, pat)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
