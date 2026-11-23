package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestMigrateLegacyData 只搬白名单数据，不覆盖目标已有文件，也不把
// exe 等构建产物卷进数据目录。
func TestMigrateLegacyData(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "identity.json"), []byte(`{"deviceName":"旧设备"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "contacts.json"), []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "history"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "history", "a.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "downloads", "f.bin"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "BirdNet.exe"), []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}

	migrateLegacyData(dst, []string{src})

	for _, name := range []string{"identity.json", "contacts.json", "history/a.jsonl", "downloads/f.bin"} {
		if _, err := os.Stat(filepath.Join(dst, name)); err != nil {
			t.Errorf("旧数据 %s 未迁到新目录", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "BirdNet.exe")); err == nil {
		t.Error("构建产物不应被复制进数据目录")
	}
	if _, err := os.Stat(filepath.Join(src, "identity.json")); err != nil {
		t.Error("原目录应保留，便于回退")
	}
}

// TestMigrateLegacyDataSkipsStableTarget 目标目录已有身份/数据库时不再搬迁，
// 避免每次启动把旧目录的文件覆盖回来。
func TestMigrateLegacyDataSkipsStableTarget(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "identity.json"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "identity.json"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	migrateLegacyData(dst, []string{src})
	data, err := os.ReadFile(filepath.Join(dst, "identity.json"))
	if err != nil || string(data) != "new" {
		t.Fatalf("目标已有数据不应被覆盖: %q %v", data, err)
	}
}

// TestLegacyDataSourcesExcludesBase 历史 %APPDATA%\BirdNet 现在是目标目录，
// 不能被当成迁移源（否则会自己搬到自己）。
func TestLegacyDataSourcesExcludesBase(t *testing.T) {
	base := t.TempDir()
	for _, src := range legacyDataSources(base) {
		if samePath(src, base) {
			t.Fatalf("迁移源不应包含目标目录 %s", base)
		}
	}
}

// TestAcquireInstanceLock 同一数据目录只允许一个实例；释放后可再次获取，
// 崩溃残留的陈旧锁（PID 已不存在）会被自动清理。
func TestAcquireInstanceLock(t *testing.T) {
	dir := t.TempDir()
	release, err := acquireInstanceLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireInstanceLock(dir); err == nil {
		t.Error("第二个实例应被拒绝")
	}
	release()
	release2, err := acquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("释放后应能重新获取: %v", err)
	}
	defer release2()
}

func TestAcquireInstanceLockStale(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, instanceLockName), []byte("99999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	release, err := acquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("陈旧锁应被清理: %v", err)
	}
	defer release()
	data, err := os.ReadFile(filepath.Join(dir, instanceLockName))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == "99999999\n" {
		t.Fatal("锁文件里的 PID 未更新")
	}
}

// TestStartupErrorView GUI 应用没有控制台，启动失败原因必须画在窗口里。
func TestStartupErrorView(t *testing.T) {
	a := &application{startupErr: "已有 BirdNet 实例正在使用此数据目录"}
	tt := ui.NewTester(a.view, 800, 600)
	if !tt.HasText("BirdNet 无法启动") || !tt.HasText("已有 BirdNet 实例正在使用此数据目录") {
		t.Errorf("启动错误未显示: %q", tt.Texts())
	}
}
