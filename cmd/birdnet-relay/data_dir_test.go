package main

import (
	"os"
	"path/filepath"
	"testing"

	"birdnet/internal/relay"
)

// TestDataDirUsesExecutableDirectory 中继与客户端同一条硬性布局规则
// （AGENTS.md 规则四）：数据目录是 exe 同级 BirdNetData/，relay.db 与
// identity.json 都落在里面，绝不用 %APPDATA% 或任何用户配置目录。
func TestDataDirUsesExecutableDirectory(t *testing.T) {
	dir, err := dataDir()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	want := filepath.Join(filepath.Dir(exe), "BirdNetData")
	if dir != want {
		t.Fatalf("dataDir() = %q, 应为 exe 同级 BirdNetData 目录 %q", dir, want)
	}

	// 中继库与身份确实落在数据目录里（服务端布局的落盘一端）。
	srv, err := relay.NewServer(dir, relay.Options{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	defer srv.Close()
	for _, p := range []string{
		filepath.Join(dir, "relay.db"),
		filepath.Join(dir, "identity.json"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("中继数据缺少 %s: %v", p, err)
		}
	}
}
