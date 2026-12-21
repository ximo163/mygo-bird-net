package chat

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// ownerFPTest 是测试里的「本机指纹」：v2 迁移回填发出消息的发送者用它。
const ownerFPTest = "e3f32d1ed21819545f323b7fd8463f52bb3fb3fb61d6b41cf8e3c2acaa45203b"

func writeLegacyJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestStoreLegacyImport 旧版 JSON / JSONL 数据一次性导入，导入后归档，
// 且重开数据库不会重复导入。
func TestStoreLegacyImport(t *testing.T) {
	dir := t.TempDir()
	const fp = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	now := time.Now().Format(time.RFC3339)
	writeLegacyJSON(t, filepath.Join(dir, "contacts.json"), []Contact{
		{FP: fp, Name: "老友", Alias: "备注", Addr: "192.168.1.5:27950", AddedAt: now},
	})
	writeLegacyJSON(t, filepath.Join(dir, "settings.json"), Settings{ConflictPolicy: ConflictAsk, ListenPort: 28000})
	writeLegacyJSON(t, filepath.Join(dir, "unread.json"), map[string]int{fp: 3})
	writeLegacyJSON(t, filepath.Join(dir, "transfers.json"), []Xfer{
		{ID: "task-1", Dir: "in", Kind: "file", Peer: fp, Name: "a.bin", Path: "a.bin", Size: 10, At: now},
		{ID: "task-old", Dir: "in", Kind: "file", Peer: fp, Name: "old.bin", Path: "old.bin", Size: 10,
			At: time.Now().Add(-8 * 24 * time.Hour).Format(time.RFC3339)},
	})
	if err := os.MkdirAll(filepath.Join(dir, "history"), 0o755); err != nil {
		t.Fatal(err)
	}
	msgs := []Msg{
		{ID: "m1", Dir: "in", Kind: "text", Text: "第一句", At: now},
		{ID: "m2", Dir: "out", Kind: "text", Text: "第二句", At: now, Read: true},
		{ID: "m3", Dir: "in", Kind: "file", Name: "f.txt", Path: "downloads/f.txt", Size: 12, At: now},
	}
	var lines []byte
	for _, m := range msgs {
		d, _ := json.Marshal(m)
		lines = append(lines, d...)
		lines = append(lines, '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "history", fp+".jsonl"), lines, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "downloads", "f.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := NewStore(dir, ownerFPTest)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.ListContacts(); len(got) != 1 || got[0].Name != "老友" || got[0].Alias != "备注" {
		t.Fatalf("联系人未导入: %+v", got)
	}
	if st := s.Settings(); st.ConflictPolicy != ConflictAsk || st.ListenPort != 28000 {
		t.Fatalf("设置未导入: %+v", st)
	}
	if n := s.Unread(fp); n != 3 {
		t.Fatalf("未读计数未导入: %d", n)
	}
	if xs := s.Xfers(); len(xs) != 1 || xs[0].ID != "task-1" {
		t.Fatalf("传输任务导入有误（过期任务应被丢弃）: %+v", xs)
	}
	got := s.History(fp, 0)
	if len(got) != 3 || got[0].ID != "m1" || got[2].ID != "m3" {
		t.Fatalf("聊天记录顺序/内容不对: %+v", got)
	}
	if !got[1].Read || got[2].Path != "downloads/f.txt" {
		t.Fatalf("消息字段丢失: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(dir, dbFileName)); err != nil {
		t.Fatal("数据库文件未创建")
	}
	for _, name := range []string{"contacts.json", "settings.json", "unread.json", "transfers.json"} {
		if _, err := os.Stat(filepath.Join(dir, "legacy-backup", name)); err != nil {
			t.Errorf("旧文件 %s 未归档", name)
		}
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("旧文件 %s 仍留在根目录", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "downloads", "f.txt")); err != nil {
		t.Error("已收到的文件不应被搬迁/删除")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := NewStore(dir, ownerFPTest)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got := s2.History(fp, 0); len(got) != 3 {
		t.Fatalf("重开后不应重复导入，实际 %d 条", len(got))
	}
	if n := s2.Unread(fp); n != 3 {
		t.Fatalf("重开后未读计数丢失: %d", n)
	}
}

// TestStoreHistoryPaging 分页走索引返回最后 N 条且保持正序；
// 已读回执变成一条 UPDATE，只影响目标消息。
func TestStoreHistoryPaging(t *testing.T) {
	s, err := NewStore(t.TempDir(), ownerFPTest)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const fp = "fp-paging"
	for i := 0; i < 500; i++ {
		s.AppendMsg(fp, Msg{ID: fmt.Sprintf("id-%d", i), Dir: "in", Kind: "text",
			Text: fmt.Sprint(i), At: time.Now().Format(time.RFC3339)})
	}
	got := s.History(fp, 50)
	if len(got) != 50 || got[0].Text != "450" || got[49].Text != "499" {
		t.Fatalf("分页结果不对: len=%d first=%q last=%q", len(got), got[0].Text, got[49].Text)
	}
	if n := s.MarkMsgsRead(fp, []string{"id-495", "id-496", "id-495"}); n != 2 {
		t.Fatalf("应只新标记 2 条，实际 %d", n)
	}
	all := s.History(fp, 0)
	if len(all) != 500 || !all[495].Read || !all[496].Read || all[494].Read {
		t.Fatal("已读标记范围不对")
	}
	if n := s.MarkMsgsRead(fp, []string{"id-495"}); n != 0 {
		t.Fatalf("重复回执不应再标记，实际 %d", n)
	}
}

// TestStoreConcurrentReadWrite 多 goroutine 并发写消息、并发读历史：
// 写由 Store.mu 串行、读走 WAL 快照，不应丢消息或报 database is locked。
func TestStoreConcurrentReadWrite(t *testing.T) {
	s, err := NewStore(t.TempDir(), ownerFPTest)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const fp = "fp-concurrent"
	const writers, perWriter = 8, 50
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				s.AppendMsg(fp, Msg{ID: fmt.Sprintf("%d-%d", w, i), Dir: "out", Kind: "text",
					Text: "x", At: time.Now().Format(time.RFC3339)})
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_ = s.History(fp, 20)
				_ = s.Unread(fp)
				_ = s.Xfers()
				_ = s.ListContacts()
			}
		}()
	}
	wg.Wait()
	if n := len(s.History(fp, 0)); n != writers*perWriter {
		t.Fatalf("并发写丢了消息：期望 %d，实际 %d", writers*perWriter, n)
	}
}

// TestStoreWALMode 确认库确实运行在 WAL 模式（读不阻塞写）。
func TestStoreWALMode(t *testing.T) {
	s, err := NewStore(t.TempDir(), ownerFPTest)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mode string
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("期望 WAL 模式，实际 %q", mode)
	}
	var migrated string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'legacy_migrated'`).Scan(&migrated); err != nil {
		t.Fatalf("全新安装也应写入迁移标记: %v", err)
	}
}

// TestStoreWindowsDownloadsDir Windows 下载目录可独立于结构化数据目录，
// 用于实现 exe 同级 downloads/、身份与数据库放在 BirdNetData/。
// NewStore 对显式传入的下载目录不再按 GOOS 分叉（唯一传参方 run() 本就
// 只在 Windows 派生 exe 同级 downloads/），布局形状因此在 Linux 上也能钉住。
func TestStoreWindowsDownloadsDir(t *testing.T) {
	base, downloads := t.TempDir(), t.TempDir()
	s, err := NewStore(base, ownerFPTest, downloads)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := s.DownloadsDir(); got != downloads {
		t.Fatalf("下载目录 = %q, 应为 %q", got, downloads)
	}
	if _, err := os.Stat(filepath.Join(base, "downloads")); !os.IsNotExist(err) {
		t.Fatalf("指定 Windows 下载目录后不应再创建 base/downloads: %v", err)
	}
}

// TestNewHubEmptyDownloadsArg 生产调用形状守卫：main 的 run() 在所有平台都
// 带参调用 NewHub（Windows 传 exe 同级 downloads/，非 Windows 传空串——
// 阶段 6 验收曾因此回归：空串被当成「显式指定了空路径」，MkdirAll("") 失败
// 让应用在 Linux/macOS/Android 一启动就报初始化失败）。空串必须与不传参
// 完全同形：不报错、下载目录回落 base/downloads。测试同时钉住 NewStore
// 的同一形状（NewHub 只是透传）。
func TestNewHubEmptyDownloadsArg(t *testing.T) {
	base := t.TempDir()
	h, err := NewHub(base, "")
	if err != nil {
		t.Fatalf("NewHub(base, \"\") 必须与不传参同形，实际报错: %v", err)
	}
	defer h.Close()
	want := filepath.Join(base, "downloads")
	if got := h.Store().DownloadsDir(); got != want {
		t.Fatalf("空串参数后下载目录 = %q, 应回落默认 %q", got, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("默认下载目录未创建: %v", err)
	}
	s, err := NewStore(t.TempDir(), ownerFPTest, "")
	if err != nil {
		t.Fatalf("NewStore(base, fp, \"\") 必须与不传参同形，实际报错: %v", err)
	}
	defer s.Close()
	if got, want := s.DownloadsDir(), filepath.Join(s.BaseDir(), "downloads"); got != want {
		t.Fatalf("下载目录 = %q, 应为 %q", got, want)
	}
}

// TestStoreXferCRUD 传输任务表的增删改查在 SQLite 上等价旧 JSON 行为。
func TestStoreXferCRUD(t *testing.T) {
	s, err := NewStore(t.TempDir(), ownerFPTest)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task := Xfer{ID: "t1", Dir: "in", Kind: "folder", Peer: "fp1", Name: "资料", Path: "p", Size: 100}
	s.SaveXfer(task)
	if got, ok := s.XferByID("t1"); !ok || got.Path != "p" {
		t.Fatalf("写入/查询任务失败: %+v %v", got, ok)
	}
	s.SaveXfer(Xfer{ID: "t1", Dir: "in", Kind: "folder", Peer: "fp1", Name: "资料2", Path: "p2", Size: 200})
	if got, _ := s.XferByID("t1"); got.Name != "资料2" || got.Size != 200 {
		t.Fatalf("同 ID 未覆盖: %+v", got)
	}
	s.SaveXfer(Xfer{ID: "t2", Dir: "out", Kind: "file", Peer: "fp2", Name: "b", Path: "b", Size: 1})
	if ids := s.XferIDs("in", "fp1"); len(ids) != 1 || ids[0] != "t1" {
		t.Fatalf("按方向/对端筛选失败: %v", ids)
	}
	s.DropXfer("t1")
	if _, ok := s.XferByID("t1"); ok {
		t.Fatal("任务未被删除")
	}
	if len(s.Xfers()) != 1 {
		t.Fatalf("剩余任务数不对: %+v", s.Xfers())
	}
}
