package chat

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Contact 是通讯录里的一个联系人。
type Contact struct {
	FP      string `json:"fp"`              // 指纹，唯一
	Name    string `json:"name"`            // 设备名（对方改了会自动更新）
	Alias   string `json:"alias,omitempty"` // 备注（本机自定，不发给对方）
	Addr    string `json:"addr"`            // 最近一次的 ip:port
	AddedAt string `json:"addedAt"`         // RFC3339
}

// ContactInfo 是带在线状态的联系人。
type ContactInfo struct {
	Contact
	Online bool
}

// Msg 是聊天记录里的一条消息。
type Msg struct {
	ID      string `json:"id,omitempty"`      // 消息 ID（双方一致，已读回执按它对账）
	Dir     string `json:"dir"`               // "in" 收到 / "out" 发出
	Kind    string `json:"kind"`              // "text" / "file" / "folder"
	Text    string `json:"text,omitempty"`    // kind=text 时的内容
	Name    string `json:"name,omitempty"`    // kind=file 时的文件名
	Path    string `json:"path,omitempty"`    // kind=file 收到后保存的位置
	Size    int64  `json:"size,omitempty"`    // 文件大小
	At      string `json:"at"`                // RFC3339
	Read    bool   `json:"read,omitempty"`    // 发出的消息：对方已读（单对钩→双对钩）
	Pending bool   `json:"pending,omitempty"` // 仅 UI：传输中的占位气泡（不落盘，完成后按 ID 原位替换）
	Failed  bool   `json:"failed,omitempty"`  // 仅 UI：这次传输失败了（不落盘）

	// 群消息的发送者归属（schema v2 起落库；单聊里 in=对端、out=本机）。
	SenderFP       string `json:"senderFp,omitempty"`
	SenderDeviceID string `json:"senderDev,omitempty"`
	GroupEpoch     int    `json:"groupEpoch,omitempty"`

	// 按需分享（阶段 5）：kind=share 的分享卡消息、以及分享驱动的
	// file/folder 消息关联的分享 ID（messages.share_id，schema v2 预留列）。
	ShareID string `json:"shareId,omitempty"`
}

// Store 管理本地留存：联系人、聊天记录、传输任务与收到的文件。
//
// 结构化数据全部落在 base 下的单个 SQLite 文件 birdnet.db（WAL 模式）。
// Windows 的 base 是 exe 同级 BirdNetData/，文件本体仍单独放在 downloadsDir
// （exe 同级 downloads/），库里只存路径与大小。
//
// 并发模型：SQLite 是单写者，s.mu 只用来把写事务串行化；读操作不加锁，
// 靠 WAL 快照与写事务并发执行。事务里只放几条 SQL，绝不做文件/网络 IO。
type Store struct {
	mu           sync.Mutex // 串行化写事务（读不受影响）
	base         string
	downloadsDir string
	ownerFP      string // 本机指纹：消息回填与落库时「发出消息」的发送者
	db           *sql.DB
	closed       bool
}

const dbFileName = "birdnet.db"

// dbSchema 是 v1 引导基线：新装机器先建出这一套，再由 migrate.go 的迁移
// runner 升到当前版本（schemaVersion）。历史小版本的形状差异（如阶段 3 的
// 临时表 relay_peers）由迁移步骤自己兼容，这里不再创建。conversation_members
// / read_receipts / files / transfer_pieces 在 v1 就是预留结构，v2 起启用。
const dbSchema = `
CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS contacts (
  fp TEXT PRIMARY KEY,
  alias TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  addr TEXT NOT NULL DEFAULT '',
  added_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS conversations (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL DEFAULT 'direct',
  title TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS messages (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  conv_id TEXT NOT NULL,
  msg_id TEXT NOT NULL DEFAULT '',
  dir TEXT NOT NULL,
  kind TEXT NOT NULL,
  text TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  path TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL DEFAULT 0,
  at TEXT NOT NULL,
  read INTEGER NOT NULL DEFAULT 0,
  pending INTEGER NOT NULL DEFAULT 0,
  failed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_messages_conv_seq ON messages(conv_id, seq DESC);
CREATE INDEX IF NOT EXISTS idx_messages_conv_msg ON messages(conv_id, msg_id);
CREATE TABLE IF NOT EXISTS conv_state (
  conv_id TEXT PRIMARY KEY,
  unread INTEGER NOT NULL DEFAULT 0,
  last_read_seq INTEGER NOT NULL DEFAULT 0,
  pinned INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS settings (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  conflict_policy TEXT NOT NULL DEFAULT 'suffix',
  listen_port INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS transfers (
  id TEXT PRIMARY KEY,
  dir TEXT NOT NULL,
  kind TEXT NOT NULL,
  peer TEXT NOT NULL,
  name TEXT NOT NULL,
  path TEXT NOT NULL,
  size INTEGER NOT NULL DEFAULT 0,
  at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_transfers_dir_peer ON transfers(dir, peer);
CREATE TABLE IF NOT EXISTS conversation_members (
  conv_id TEXT NOT NULL,
  fp TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'member',
  last_read_seq INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (conv_id, fp)
);
CREATE TABLE IF NOT EXISTS read_receipts (
  conv_id TEXT NOT NULL,
  msg_id TEXT NOT NULL,
  fp TEXT NOT NULL,
  at TEXT NOT NULL,
  PRIMARY KEY (conv_id, msg_id, fp)
);
CREATE TABLE IF NOT EXISTS files (
  file_id TEXT PRIMARY KEY,
  sha256 TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL DEFAULT 0,
  rel_path TEXT NOT NULL DEFAULT '',
  ref_count INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS transfer_pieces (
  transfer_id TEXT NOT NULL,
  peer_fp TEXT NOT NULL DEFAULT '',
  idx INTEGER NOT NULL,
  state INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (transfer_id, peer_fp, idx)
);
CREATE TABLE IF NOT EXISTS relay_config (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  url TEXT NOT NULL DEFAULT '',
  pin TEXT NOT NULL DEFAULT '',
  handle TEXT NOT NULL DEFAULT '',
  secret TEXT NOT NULL DEFAULT '',
  capability TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS relay_outbox (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  peer TEXT NOT NULL,
  msg_id TEXT NOT NULL,
  envelope BLOB NOT NULL,
  created_at TEXT NOT NULL,
  next_retry INTEGER NOT NULL DEFAULT 0,
  attempts INTEGER NOT NULL DEFAULT 0,
  UNIQUE(peer, msg_id)
);
`

// NewStore 打开 base 下的数据库并把它升到当前 schema 版本；调用方显式传
// downloads 时用它做下载目录（Windows 客户端传 exe 同级 downloads/，布局
// 契约见 main 包 data_dir.go 与 AGENTS.md 规则四），不传则默认 base/downloads。
// 空串等同不传：run() 在非 Windows 平台不派生 exe 同级目录时也带着参数调用
// （NewHub(dir, "")），空串必须和不传参同形，绝不能变成「下载目录是空路径」
// 让应用在 Linux/macOS/Android 一起不来。
// ownerFP 是本机指纹：v1 旧库迁移时回填发出消息的发送者、此后写入消息时
// 「发出」方向的发送者归属都用它。首次运行会把 base 里的旧 JSON 数据一次
// 性导入（见 legacy.go），导入成功后归档到 base/legacy-backup/；对旧库做
// 结构迁移前会在 base/backups/ 下生成完整备份（见 migrate.go）。任一步失败
// 都返回错误——调用方把它当启动错误冒泡，绝不带病运行。
func NewStore(base string, ownerFP string, windowsDownloads ...string) (*Store, error) {
	downloadsDir := filepath.Join(base, "downloads")
	if len(windowsDownloads) > 0 && windowsDownloads[0] != "" {
		downloadsDir = windowsDownloads[0]
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(downloadsDir, 0o755); err != nil {
		return nil, err
	}
	// 用普通文件路径而不是 file: URI：Windows 路径里的盘符、空格与中文
	// 在 URI 里容易踩转义坑。PRAGMA 在初始化时显式设置（见下）。
	db, err := sql.Open("sqlite", filepath.Join(base, dbFileName))
	if err != nil {
		return nil, err
	}
	// 读并发、写串行：写事务由 s.mu 排队，SQLite 自身保证单写者。
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	// WAL 是库级持久设置；busy_timeout/foreign_keys/synchronous 是连接级，
	// 对初始化连接生效即可（写已由 s.mu 串行，不依赖 busy_timeout 兜底）。
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA busy_timeout=5000",
		"PRAGMA foreign_keys=ON",
		"PRAGMA synchronous=NORMAL",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("设置 %s 失败: %w", pragma, err)
		}
	}
	s := &Store{base: base, downloadsDir: downloadsDir, ownerFP: ownerFP, db: db}
	if err := s.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.importLegacy(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.migrateSchema(ownerFP); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.pruneExpiredXfers(); err != nil {
		log.Printf("清理过期传输任务失败: %v", err)
	}
	s.pruneExpiredCrypto()
	return s, nil
}

// initSchema 建表。逐条执行，避免依赖驱动对多语句 Exec 的支持。
func (s *Store) initSchema() error {
	for _, stmt := range strings.Split(dbSchema, ";") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("初始化表失败: %w\nSQL: %s", err, stmt)
		}
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO settings(id) VALUES(1)`); err != nil {
		return err
	}
	return nil
}

// Close 关闭数据库连接（WAL 会在最后一个连接关闭时 checkpoint）。
// 可重复调用；Hub.Close 会调用它，测试用 t.Cleanup 释放临时目录里的句柄。
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.db.Close()
}

// DownloadsDir 返回收到的文件保存目录（不存在则创建）。
func (s *Store) DownloadsDir() string {
	_ = os.MkdirAll(s.downloadsDir, 0o755)
	return s.downloadsDir
}

// BaseDir 返回数据根目录。
func (s *Store) BaseDir() string { return s.base }

// ---- 联系人 ----

// ListContacts 返回按昵称排序的全部联系人。
func (s *Store) ListContacts() []Contact {
	rows, err := s.db.Query(`SELECT fp, alias, name, addr, added_at FROM contacts ORDER BY name`)
	if err != nil {
		log.Printf("读取联系人失败: %v", err)
		return nil
	}
	defer rows.Close()
	var out []Contact
	for rows.Next() {
		var c Contact
		if err := rows.Scan(&c.FP, &c.Alias, &c.Name, &c.Addr, &c.AddedAt); err != nil {
			continue
		}
		out = append(out, c)
	}
	return out
}

// SaveContact 新增或更新联系人。
func (s *Store) SaveContact(c Contact) error {
	if c.FP == "" {
		return errors.New("联系人缺少指纹")
	}
	if c.AddedAt == "" {
		c.AddedAt = time.Now().Format(time.RFC3339)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.Name == "" {
		var old string
		if err := s.db.QueryRow(`SELECT name FROM contacts WHERE fp = ?`, c.FP).Scan(&old); err == nil {
			c.Name = old
		}
	}
	if c.Name == "" {
		short := c.FP
		if len(short) > 6 {
			short = short[:6]
		}
		c.Name = "好友 " + short
	}
	_, err := s.db.Exec(`INSERT INTO contacts(fp, alias, name, addr, added_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(fp) DO UPDATE SET
			alias = excluded.alias,
			name = excluded.name,
			addr = excluded.addr,
			added_at = excluded.added_at`,
		c.FP, c.Alias, c.Name, c.Addr, c.AddedAt)
	return err
}

// RemoveContact 删除联系人及其聊天记录与未读计数。
func (s *Store) RemoveContact(fp string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`DELETE FROM contacts WHERE fp = ?`,
		`DELETE FROM messages WHERE conv_id = ?`,
		`DELETE FROM conv_state WHERE conv_id = ?`,
		`DELETE FROM conversations WHERE id = ?`,
	} {
		if _, err := tx.Exec(stmt, fp); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---- 聊天记录 ----

// AppendMsg 追加一条聊天记录。事务里只写两条 SQL，不做任何 IO。
// 单聊的发送者归属自动落库：收到的消息发送者是对端（conv_id 即对端指纹），
// 发出的消息发送者是本机；群消息走 AppendGroupMsg（发送者在密文里自报）。
func (s *Store) AppendMsg(fp string, m Msg) {
	if m.At == "" {
		m.At = time.Now().Format(time.RFC3339)
	}
	if m.SenderFP == "" {
		switch m.Dir {
		case "in":
			m.SenderFP = fp
		case "out":
			m.SenderFP = s.ownerFP
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		log.Printf("追加消息失败: %v", err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT OR IGNORE INTO conversations(id, kind, created_at) VALUES(?, 'direct', ?)`, fp, m.At); err != nil {
		log.Printf("追加消息失败: %v", err)
		return
	}
	if _, err := tx.Exec(`INSERT INTO messages
		(conv_id, msg_id, dir, kind, text, name, path, size, at, read, pending, failed, sender_fp, share_id)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		fp, m.ID, m.Dir, m.Kind, m.Text, m.Name, m.Path, m.Size, m.At,
		boolInt(m.Read), boolInt(m.Pending), boolInt(m.Failed), m.SenderFP, m.ShareID); err != nil {
		log.Printf("追加消息失败: %v", err)
		return
	}
	if err := tx.Commit(); err != nil {
		log.Printf("追加消息失败: %v", err)
	}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// MarkMsgsRead 把指定 ID 的消息标记为已读。旧实现要重写整个 jsonl，
// 现在是一条带索引的 UPDATE，返回实际新标记的条数。
func (s *Store) MarkMsgsRead(fp string, ids []string) int {
	seen := make(map[string]bool, len(ids))
	want := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			want = append(want, id)
		}
	}
	if len(want) == 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q := `UPDATE messages SET read = 1
		WHERE conv_id = ? AND read = 0 AND msg_id IN (` + placeholders(len(want)) + `)`
	args := make([]any, 0, len(want)+1)
	args = append(args, fp)
	for _, id := range want {
		args = append(args, id)
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		log.Printf("标记已读失败: %v", err)
		return 0
	}
	n, _ := res.RowsAffected()
	return int(n)
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// History 返回某会话的最近 limit 条记录（时间正序）。单聊与群聊共用：
// conv_id 是对端指纹或群 ID。走 (conv_id, seq DESC) 索引，limit<=0 时返回全部。
func (s *Store) History(fp string, limit int) []Msg {
	q := `SELECT msg_id, dir, kind, text, name, path, size, at, read, pending, failed, sender_fp, sender_device_id, group_epoch, share_id
		FROM messages WHERE conv_id = ? ORDER BY seq DESC`
	args := []any{fp}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		log.Printf("读取聊天记录失败: %v", err)
		return nil
	}
	defer rows.Close()
	var msgs []Msg
	for rows.Next() {
		var m Msg
		var read, pending, failed int
		if err := rows.Scan(&m.ID, &m.Dir, &m.Kind, &m.Text, &m.Name, &m.Path, &m.Size,
			&m.At, &read, &pending, &failed, &m.SenderFP, &m.SenderDeviceID, &m.GroupEpoch, &m.ShareID); err != nil {
			continue
		}
		m.Read, m.Pending, m.Failed = read != 0, pending != 0, failed != 0
		msgs = append(msgs, m)
	}
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs
}

// ClearHistory 清空某联系人的聊天记录。
func (s *Store) ClearHistory(fp string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM messages WHERE conv_id = ?`, fp); err != nil {
		log.Printf("清空聊天记录失败: %v", err)
	}
}

// ---- 未读计数 ----

func (s *Store) Unread(fp string) int {
	var n int
	if err := s.db.QueryRow(`SELECT unread FROM conv_state WHERE conv_id = ?`, fp).Scan(&n); err != nil {
		return 0
	}
	return n
}

func (s *Store) BumpUnread(fp string) {
	if fp == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO conv_state(conv_id, unread, updated_at) VALUES(?, 1, ?)
		ON CONFLICT(conv_id) DO UPDATE SET
			unread = unread + 1,
			updated_at = excluded.updated_at`, fp, time.Now().Format(time.RFC3339))
	if err != nil {
		log.Printf("累加未读失败: %v", err)
	}
}

func (s *Store) ClearUnread(fp string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`UPDATE conv_state SET unread = 0 WHERE conv_id = ?`, fp); err != nil {
		log.Printf("清零未读失败: %v", err)
	}
}

// ---- 下载路径 ----

// UniqueFolderPath 在下载目录里为文件夹找一个落盘路径。
// 若同名文件夹已存在，则在名字后追加 ".年月日时分秒" 后缀；
// 极端情况下同一秒重复，再加序号。
// 点名开头（.cargo、.git）是合法的隐藏目录名，原样保留——先前把它们
// 回退成「文件夹」，导致同名重发时原名丢失（第一次正常、第二次变「文件夹」）。
func (s *Store) UniqueFolderPath(name string) string {
	clean := safeFileName(name, "文件夹")
	dir := s.DownloadsDir()
	p := filepath.Join(dir, clean)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return p
	}
	stamp := time.Now().Format("20060102150405")
	p = filepath.Join(dir, clean+"."+stamp)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return p
	}
	for i := 2; ; i++ {
		p = filepath.Join(dir, fmt.Sprintf("%s.%s.%d", clean, stamp, i))
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
	}
}

// UniquePath 在 dir 里为 name 找一个不重名的路径，如 "a (1).txt"。
// 点开头的隐藏文件（.gitignore）同样保留原名，尾缀追加在整名之后
// （`.gitignore (1)`）——它的 `Ext` 是整个名字，主名会是空的，单独处理。
func (s *Store) UniquePath(name string) string {
	clean := safeFileName(name, "未命名文件")
	dir := s.DownloadsDir()
	p := filepath.Join(dir, clean)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return p
	}
	ext := filepath.Ext(clean)
	stem := strings.TrimSuffix(clean, ext)
	if stem == "" {
		stem, ext = clean, ""
	}
	for i := 1; ; i++ {
		p = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
	}
}
