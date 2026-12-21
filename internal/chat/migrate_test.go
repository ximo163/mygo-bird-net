package chat

// schema v1 → v2 迁移测试：用真实旧库（v1 引导基线手工建出，不带
// schema_version 标记）走完整迁移 runner，验证备份生成、列补齐、旧数据
// 回填/去重、relay_peers 合并、失败回滚。

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const ownerFPForTest = "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0"

// v1Baseline 是迁移前的 v1 引导基线（阶段 3 之前的形状，没有中继三表）。
const v1Baseline = `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE contacts (fp TEXT PRIMARY KEY, alias TEXT NOT NULL DEFAULT '', name TEXT NOT NULL DEFAULT '', addr TEXT NOT NULL DEFAULT '', added_at TEXT NOT NULL DEFAULT '');
CREATE TABLE conversations (id TEXT PRIMARY KEY, kind TEXT NOT NULL DEFAULT 'direct', title TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL DEFAULT '');
CREATE TABLE messages (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  conv_id TEXT NOT NULL, msg_id TEXT NOT NULL DEFAULT '', dir TEXT NOT NULL, kind TEXT NOT NULL,
  text TEXT NOT NULL DEFAULT '', name TEXT NOT NULL DEFAULT '', path TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL DEFAULT 0, at TEXT NOT NULL, read INTEGER NOT NULL DEFAULT 0,
  pending INTEGER NOT NULL DEFAULT 0, failed INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE conv_state (conv_id TEXT PRIMARY KEY, unread INTEGER NOT NULL DEFAULT 0, last_read_seq INTEGER NOT NULL DEFAULT 0, pinned INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL DEFAULT '');
CREATE TABLE settings (id INTEGER PRIMARY KEY CHECK (id = 1), conflict_policy TEXT NOT NULL DEFAULT 'suffix', listen_port INTEGER NOT NULL DEFAULT 0);
CREATE TABLE transfers (id TEXT PRIMARY KEY, dir TEXT NOT NULL, kind TEXT NOT NULL, peer TEXT NOT NULL, name TEXT NOT NULL, path TEXT NOT NULL, size INTEGER NOT NULL DEFAULT 0, at TEXT NOT NULL);
CREATE TABLE conversation_members (conv_id TEXT NOT NULL, fp TEXT NOT NULL, role TEXT NOT NULL DEFAULT 'member', last_read_seq INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (conv_id, fp));
CREATE TABLE read_receipts (conv_id TEXT NOT NULL, msg_id TEXT NOT NULL, fp TEXT NOT NULL, at TEXT NOT NULL, PRIMARY KEY (conv_id, msg_id, fp));
CREATE TABLE files (file_id TEXT PRIMARY KEY, sha256 TEXT NOT NULL DEFAULT '', size INTEGER NOT NULL DEFAULT 0, rel_path TEXT NOT NULL DEFAULT '', ref_count INTEGER NOT NULL DEFAULT 0);
CREATE TABLE transfer_pieces (transfer_id TEXT NOT NULL, peer_fp TEXT NOT NULL DEFAULT '', idx INTEGER NOT NULL, state INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (transfer_id, peer_fp, idx));
`

// v1Stage3Relay 是阶段 3 补的中继三表（含当时的临时表 relay_peers）。
const v1Stage3Relay = `
CREATE TABLE relay_config (id INTEGER PRIMARY KEY CHECK (id = 1), url TEXT NOT NULL DEFAULT '', pin TEXT NOT NULL DEFAULT '', handle TEXT NOT NULL DEFAULT '', secret TEXT NOT NULL DEFAULT '', capability TEXT NOT NULL DEFAULT '');
CREATE TABLE relay_peers (fp TEXT PRIMARY KEY, pubkey BLOB, device_id TEXT NOT NULL DEFAULT '', bundle BLOB, relay_url TEXT NOT NULL DEFAULT '', relay_pin TEXT NOT NULL DEFAULT '', relay_handle TEXT NOT NULL DEFAULT '', relay_cap TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '');
CREATE TABLE relay_outbox (seq INTEGER PRIMARY KEY AUTOINCREMENT, peer TEXT NOT NULL, msg_id TEXT NOT NULL, envelope BLOB NOT NULL, created_at TEXT NOT NULL, next_retry INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, UNIQUE(peer, msg_id));
`

// buildV1DB 在目录里手工建一个 v1 形状的真实旧库（无 schema_version 标记）。
func buildV1DB(t *testing.T, dir string, extraDDL string, seed func(db *sql.DB)) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, dbFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range strings.Split(v1Baseline+extraDDL, ";") {
		ddl = strings.TrimSpace(ddl)
		if ddl == "" {
			continue
		}
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("建旧库失败: %v\nSQL: %s", err, ddl)
		}
	}
	if seed != nil {
		seed(db)
	}
}

func hasTable(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func hasColumn(t *testing.T, db *sql.DB, table, col string) bool {
	t.Helper()
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if name == col {
			return true
		}
	}
	return false
}

func backupFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "backups", "birdnet-v1-*.db"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// TestMigrateV1ToV2 是主验收：带用户数据的真实 v1 库迁到 v2。
// 备份生成且内容完整；发送者按方向回填；重复消息去重后唯一索引立得住；
// 新表齐备；schema_version 落定。
func TestMigrateV1ToV2(t *testing.T) {
	dir := t.TempDir()
	buildV1DB(t, dir, "", func(db *sql.DB) {
		peer := "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111"
		mustExec(t, db, `INSERT INTO contacts(fp, name, added_at) VALUES(?, '旧友', ?)`, peer, time.Now().Format(time.RFC3339))
		mustExec(t, db, `INSERT INTO conversations(id, kind, created_at) VALUES(?, 'direct', ?)`, peer, time.Now().Format(time.RFC3339))
		// 一收一发，其中收到的消息有重复投递（同 ID 两条）
		mustExec(t, db, `INSERT INTO messages(conv_id, msg_id, dir, kind, text, at) VALUES(?, 'm1', 'in', 'text', '历史收信', ?)`, peer, time.Now().Format(time.RFC3339))
		mustExec(t, db, `INSERT INTO messages(conv_id, msg_id, dir, kind, text, at) VALUES(?, 'm1', 'in', 'text', '历史收信', ?)`, peer, time.Now().Format(time.RFC3339))
		mustExec(t, db, `INSERT INTO messages(conv_id, msg_id, dir, kind, text, at) VALUES(?, 'm2', 'out', 'text', '历史发信', ?)`, peer, time.Now().Format(time.RFC3339))
	})

	s, err := NewStore(dir, ownerFPForTest)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	defer s.Close()

	// 备份存在且内容完整（VACUUM INTO 的是迁移前快照）
	backups := backupFiles(t, dir)
	if len(backups) != 1 {
		t.Fatalf("应生成 1 个迁移备份，实际 %d 个", len(backups))
	}
	bdb, err := sql.Open("sqlite", backups[0])
	if err != nil {
		t.Fatal(err)
	}
	defer bdb.Close()
	var n int
	if err := bdb.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("备份应含迁移前 3 条消息，实际 %d（err %v）", n, err)
	}
	bdb.Close()

	// schema 落定 v2
	if v, err := s.schemaVersionNow(); err != nil || v != schemaVersion {
		t.Fatalf("schema_version = %d, %v；应为 %d", v, err, schemaVersion)
	}

	// 发送者回填：收的=对端，发的=本机；重复投递去重后只剩一条
	var senderIn, senderOut string
	var inCount, outCount int
	rows, err := s.db.Query(`SELECT sender_fp, COUNT(*) FROM messages WHERE dir='in' GROUP BY sender_fp`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		if err := rows.Scan(&senderIn, &inCount); err != nil {
			t.Fatal(err)
		}
	}
	rows.Close()
	rows, err = s.db.Query(`SELECT sender_fp, COUNT(*) FROM messages WHERE dir='out' GROUP BY sender_fp`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		if err := rows.Scan(&senderOut, &outCount); err != nil {
			t.Fatal(err)
		}
	}
	rows.Close()
	if inCount != 1 || outCount != 1 {
		t.Fatalf("重复消息未去重：in=%d 条（应 1），out=%d 条（应 1）", inCount, outCount)
	}
	if senderIn == ownerFPForTest || senderIn == "" {
		t.Fatalf("收信发送者应为对端指纹，实际 %q", senderIn)
	}
	if senderOut != ownerFPForTest {
		t.Fatalf("发信发送者应为本机指纹，实际 %q", senderOut)
	}

	// 唯一索引立得住：手工插一条同 ID 消息应失败
	_, err = s.db.Exec(`INSERT INTO messages(conv_id, msg_id, dir, kind, text, at, sender_fp)
		VALUES(?, 'm1', 'in', 'text', '重复投递', ?, ?)`,
		senderIn, time.Now().Format(time.RFC3339), senderIn)
	if err == nil {
		t.Fatal("唯一索引 (conv_id, sender_fp, msg_id) 应拒绝重复投递")
	}

	// 新表齐备
	for _, table := range []string{"group_keys", "crypto_replay", "envelope_dedup", "share_keys", "share_marks"} {
		if !hasTable(t, s.db, table) {
			t.Fatalf("迁移后缺少表 %s", table)
		}
	}
	if !hasColumn(t, s.db, "conversations", "ownerless") || !hasColumn(t, s.db, "messages", "group_epoch") {
		t.Fatal("迁移后缺少 v2 列")
	}
}

// TestMigrateRelayPeersMerge 阶段 3 形状的库：relay_peers 里的材料并入
// contacts 正式列；不在通讯录的孤儿指纹也不丢（补成行）；表删除。
func TestMigrateRelayPeersMerge(t *testing.T) {
	dir := t.TempDir()
	known := "bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222"
	orphan := "cccc3333cccc3333cccc3333cccc3333cccc3333cccc3333cccc3333cccc3333"
	buildV1DB(t, dir, v1Stage3Relay, func(db *sql.DB) {
		mustExec(t, db, `INSERT INTO contacts(fp, name, added_at) VALUES(?, '旧友', ?)`, known, time.Now().Format(time.RFC3339))
		mustExec(t, db, `INSERT INTO relay_peers(fp, device_id, relay_url, relay_handle, updated_at) VALUES(?, 'dev-known', 'r.example:9000', 'hk', ?)`,
			known, time.Now().Format(time.RFC3339))
		mustExec(t, db, `INSERT INTO relay_peers(fp, device_id, relay_url, relay_handle, updated_at) VALUES(?, 'dev-orphan', 'r.example:9000', 'ho', ?)`,
			orphan, time.Now().Format(time.RFC3339))
	})

	s, err := NewStore(dir, ownerFPForTest)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	defer s.Close()

	if hasTable(t, s.db, "relay_peers") {
		t.Fatal("relay_peers 临时表应在迁移后删除")
	}
	// 已知联系人：中继材料并进正式列
	var url, handle string
	if err := s.db.QueryRow(`SELECT relay_url, relay_handle FROM contacts WHERE fp = ?`, known).Scan(&url, &handle); err != nil {
		t.Fatalf("已知联系人的中继材料丢失: %v", err)
	}
	if url != "r.example:9000" || handle != "hk" {
		t.Fatalf("已知联系人材料合并错误: url=%q handle=%q", url, handle)
	}
	// 孤儿指纹：补成行、材料保留（不被 DROP 静默吞掉）
	var devID, ohandle string
	if err := s.db.QueryRow(`SELECT device_id, relay_handle FROM contacts WHERE fp = ?`, orphan).Scan(&devID, &ohandle); err != nil {
		t.Fatalf("relay_peers 孤儿指纹在合并后丢失: %v", err)
	}
	if devID != "dev-orphan" || ohandle != "ho" {
		t.Fatalf("孤儿材料合并错误: device=%q handle=%q", devID, ohandle)
	}
}

// TestMigrateFailureRollback 迁移中途失败：整个迁移事务回滚——先前已加上的
// 列不能留下半个迁移的库，数据完好，schema_version 不落。
func TestMigrateFailureRollback(t *testing.T) {
	dir := t.TempDir()
	buildV1DB(t, dir, "", func(db *sql.DB) {
		// 人为造一个损坏的 v1 库：messages 已有 sender_fp 列，迁移的第一个
		// ADD COLUMN 必然失败——回滚断言用的就是这个确定性失败点。
		mustExec(t, db, `ALTER TABLE messages ADD COLUMN sender_fp TEXT NOT NULL DEFAULT ''`)
		peer := "dddd4444dddd4444dddd4444dddd4444dddd4444dddd4444dddd4444dddd4444"
		mustExec(t, db, `INSERT INTO contacts(fp, name, added_at) VALUES(?, '旧友', ?)`, peer, time.Now().Format(time.RFC3339))
		mustExec(t, db, `INSERT INTO messages(conv_id, msg_id, dir, kind, text, at) VALUES(?, 'm1', 'in', 'text', '别弄丢我', ?)`, peer, time.Now().Format(time.RFC3339))
	})

	s, err := NewStore(dir, ownerFPForTest)
	if err == nil {
		s.Close()
		t.Fatal("损坏的库应迁移失败")
	}
	if !strings.Contains(err.Error(), "已回滚") {
		t.Fatalf("错误应说明已回滚: %v", err)
	}

	// 直接开库验证：迁移产物（v2 列/新表）都不在，数据完好
	db, err := sql.Open("sqlite", filepath.Join(dir, dbFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if hasColumn(t, db, "contacts", "bundle") {
		t.Fatal("迁移失败后不应留下半个迁移的库（contacts.bundle 已加上）")
	}
	if hasTable(t, db, "group_keys") {
		t.Fatal("迁移失败后不应留下半个迁移的库（group_keys 已建）")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("迁移回滚后数据应完好（1 条），实际 %d（err %v）", n, err)
	}
	var sv string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&sv); err == nil {
		t.Fatalf("失败的迁移不应落 schema_version 标记（%q）", sv)
	}
}

// TestMigrateFreshInstallNoBackup 全新安装：引导基线已是 v1 形状但没有用户
// 数据，直接迁移且不生成备份（没有可失去的东西）；schema 落定 v2。
func TestMigrateFreshInstallNoBackup(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir, ownerFPForTest)
	if err != nil {
		t.Fatalf("新装初始化失败: %v", err)
	}
	defer s.Close()
	if v, err := s.schemaVersionNow(); err != nil || v != schemaVersion {
		t.Fatalf("schema_version = %d, %v；应为 %d", v, err, schemaVersion)
	}
	if backups := backupFiles(t, dir); len(backups) != 0 {
		t.Fatalf("新装不应生成迁移备份，实际 %d 个", len(backups))
	}
}

// TestMigrateConfiguredRelayCountsAsUserData 配置了中继但没有消息的库：
// relay_config 本身即是用户数据，迁移前必须备份（否则配置随失败迁移丢）。
func TestMigrateConfiguredRelayCountsAsUserData(t *testing.T) {
	dir := t.TempDir()
	buildV1DB(t, dir, v1Stage3Relay, func(db *sql.DB) {
		mustExec(t, db, `INSERT INTO relay_config(id, url, pin, handle, secret, capability) VALUES(1, 'r.example:9000', 'pin', 'h', 's', 'c')`)
	})
	s, err := NewStore(dir, ownerFPForTest)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	defer s.Close()
	if backups := backupFiles(t, dir); len(backups) != 1 {
		t.Fatalf("配置过中继的库迁移前应备份，实际 %d 个", len(backups))
	}
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%v\nSQL: %s", err, fmt.Sprintf("%.80s", query))
	}
}
