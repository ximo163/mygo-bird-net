package app

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestDataDirUsesExecutableDirectory Windows 结构化数据必须放在 exe 同级
// BirdNetData/，不能改回 os.UserConfigDir() / %APPDATA%，也不能跟随工作目录。
func TestDataDirUsesExecutableDirectory(t *testing.T) {
	if runtime.GOOS == "android" {
		t.Skip("Android 使用应用专属目录")
	}
	if runtime.GOOS == "darwin" {
		t.Skip("macOS 使用每用户目录：程序旁边是 .app 包内部，更新时会被替换")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	want := filepath.Join(filepath.Dir(exe), "BirdNetData")
	if got := dataDir(); got != want {
		t.Fatalf("dataDir() = %q, 应为 exe 同级 BirdNetData 目录 %q", got, want)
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
