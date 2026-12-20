package relay

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// 配额默认值（均可配置，见 Options）。计划推荐值：TTL 7 天、每邮箱
// 64 MiB / 10,000 条、外层信封 4 MiB（MaxEnvelopeBytes）。
const (
	DefaultTTL         = 7 * 24 * time.Hour
	DefaultMaxBytes    = 64 << 20
	DefaultMaxMessages = 10000
)

// 错误哨兵：调用方据此给客户端准确的失败原因。
var (
	ErrInboxExists    = errors.New("邮箱已存在且凭证不符")
	ErrNoInbox        = errors.New("邮箱不存在")
	ErrAuthFailed     = errors.New("邮箱认证失败")
	ErrCapability     = errors.New("投递能力无效")
	ErrQuotaBytes     = errors.New("邮箱字节配额已满")
	ErrQuotaMessages  = errors.New("邮箱条数配额已满")
	ErrDuplicateMsg   = errors.New("消息 ID 重复")
	ErrNotCancellable = errors.New("消息不存在或已投递，无法撤回")
)

// nowFunc 可在测试里替换为假时钟（TTL 过期测试用）。
var nowFunc = time.Now

// store 是中继的 SQLite 密文队列。表结构有意只存：邮箱/能力哈希、密文 BLOB、
// 摘要、大小、过期时间与投递状态——没有任何明文业务内容的列。
// secure_delete=ON 让删除时覆写被删页，但不宣称能 forensic 擦除 WAL/free-page。
type store struct {
	mu  sync.Mutex // 串行写事务（SQLite 单写者）
	db  *sql.DB
	ttl time.Duration
}

func openStore(dir string, ttl time.Duration) (*store, error) {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	// 用普通文件路径而不是 file: URI（Windows 路径转义坑，与客户端一致）。
	db, err := sql.Open("sqlite", filepath.Join(dir, "relay.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("打开中继数据库失败: %w", err)
	}
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA busy_timeout=5000",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA secure_delete=ON",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("设置 %s 失败: %w", pragma, err)
		}
	}
	s := &store{db: db, ttl: ttl}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS inboxes (
			handle TEXT PRIMARY KEY,
			secret_hash TEXT NOT NULL,
			cap_hash TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS messages (
			handle TEXT NOT NULL,
			msg_id TEXT NOT NULL,
			envelope BLOB NOT NULL,
			digest TEXT NOT NULL,
			size INTEGER NOT NULL,
			expires_at INTEGER NOT NULL,
			delivered INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			PRIMARY KEY (handle, msg_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_relay_messages_expiry ON messages(expires_at)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("初始化中继表失败: %w", err)
		}
	}
	return s, nil
}

// Close 关闭数据库（WAL checkpoint 在最后一个连接关闭时完成）。
func (s *store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.db.Close()
}

// purge 清掉过期的消息。每次写入/拉取前调用，保证配额统计不含已死消息。
// expires_at 存 Unix 毫秒：秒级粒度会把亚秒 TTL 直接截断成「立刻过期」。
func (s *store) purge() {
	if _, err := s.db.Exec(`DELETE FROM messages WHERE expires_at <= ?`, nowFunc().UnixMilli()); err != nil {
		log.Printf("清理过期消息失败: %v", err)
	}
}

// registerInbox 注册邮箱（幂等：同 handle 且 secret/capability 哈希完全一致时
// 视为成功——客户端重试注册不报错；哈希不符说明 handle 撞了别人的，拒绝）。
func (s *store) registerInbox(handle, secretHash, capHash string) error {
	if len(handle) != 32 || len(secretHash) != 64 || len(capHash) != 64 {
		return errors.New("邮箱注册字段长度错误")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var sh, ch string
	err := s.db.QueryRow(`SELECT secret_hash, cap_hash FROM inboxes WHERE handle = ?`, handle).Scan(&sh, &ch)
	if err == nil {
		if sh == secretHash && ch == capHash {
			return nil
		}
		return ErrInboxExists
	}
	_, err = s.db.Exec(`INSERT INTO inboxes(handle, secret_hash, cap_hash, created_at) VALUES(?, ?, ?, ?)`,
		handle, secretHash, capHash, nowFunc().Format(time.RFC3339))
	return err
}

// verifyAuth 校验邮箱持有者的挑战应答（HMAC 的 key 即存储的哈希）。
func (s *store) verifyAuth(handle string, nonce []byte, response string) error {
	var sh string
	if err := s.db.QueryRow(`SELECT secret_hash FROM inboxes WHERE handle = ?`, handle).Scan(&sh); err != nil {
		return ErrNoInbox
	}
	if !VerifyAuthResponse(sh, handle, nonce, response) {
		return ErrAuthFailed
	}
	return nil
}

// capValid 校验投递能力令牌（比对存储的哈希）。
func (s *store) capValid(handle, capability string) bool {
	var ch string
	if err := s.db.QueryRow(`SELECT cap_hash FROM inboxes WHERE handle = ?`, handle).Scan(&ch); err != nil {
		return false
	}
	return ch == HashToken(capability)
}

// submit 把一只信封放进邮箱队列。幂等：同 (handle, msgID) 重复提交返回
// ErrDuplicateMsg——调用方把它当成功处理即可（投递语义是 at-least-once，
// 重复提交不产生第二条）。
func (s *store) submit(handle, msgID string, envelope []byte, digest string, maxBytes, maxMessages int) error {
	if msgID == "" || len(msgID) > 128 {
		return errors.New("消息 ID 缺失或过长")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purge()
	var dup int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE handle = ? AND msg_id = ?`, handle, msgID).Scan(&dup); err != nil {
		return err
	}
	if dup > 0 {
		return ErrDuplicateMsg
	}
	var cnt, bytes int
	if err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size), 0) FROM messages WHERE handle = ?`, handle).
		Scan(&cnt, &bytes); err != nil {
		return err
	}
	if cnt >= maxMessages {
		return ErrQuotaMessages
	}
	if bytes+len(envelope) > maxBytes {
		return ErrQuotaBytes
	}
	now := nowFunc()
	_, err := s.db.Exec(`INSERT INTO messages(handle, msg_id, envelope, digest, size, expires_at, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)`,
		handle, msgID, envelope, digest, len(envelope), now.Add(s.ttl).UnixMilli(), now.Unix())
	return err
}

// poll 取出邮箱里全部未确认的消息（升序，最多 limit 条），并把取过的标为
// 「已投递」——投递标记只影响 cancel（已投递的不能再撤回），不影响重复
// poll：ack 之前的消息永远会被再次取出，这是 at-least-once 语义的核心。
func (s *store) poll(handle string, limit int) ([]Message, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purge()
	rows, err := s.db.Query(`SELECT msg_id, envelope, digest FROM messages
		WHERE handle = ? ORDER BY created_at, msg_id LIMIT ?`, handle, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	var ids []any
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Envelope, &m.Digest); err != nil {
			continue
		}
		out = append(out, m)
		ids = append(ids, m.ID)
	}
	if len(ids) > 0 {
		q := `UPDATE messages SET delivered = 1 WHERE handle = ? AND msg_id IN (`
		args := []any{handle}
		for i, id := range ids {
			if i > 0 {
				q += ","
			}
			q += "?"
			args = append(args, id)
		}
		q += ")"
		if _, err := s.db.Exec(q, args...); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ack 删除已确认的消息。幂等：不存在的 ID 静默跳过（重复 ack 无效果）。
func (s *store) ack(handle string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM messages WHERE handle = ? AND msg_id = ?`, handle, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// cancel 撤回一条还没投递过的消息。已投递（哪怕还没 ack）或不存在都算失败：
// 撤回不是撤回权，只是「还没递出去」时的反悔窗口。
func (s *store) cancel(handle, msgID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM messages WHERE handle = ? AND msg_id = ? AND delivered = 0`, handle, msgID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotCancellable
	}
	return nil
}

// rotateCapability 轮换投递能力：旧 capability 立即失效（哈希替换）。
func (s *store) rotateCapability(handle, newCapHash string) error {
	if len(newCapHash) != 64 {
		return errors.New("capability 哈希长度错误")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE inboxes SET cap_hash = ? WHERE handle = ?`, newCapHash, handle)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNoInbox
	}
	return nil
}

// deleteInbox 删除邮箱及其全部排队消息。
func (s *store) deleteInbox(handle string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM messages WHERE handle = ?`,
		`DELETE FROM inboxes WHERE handle = ?`,
	} {
		if _, err := tx.Exec(q, handle); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// queued 返回邮箱当前排队条数（测试与运维观察用）。
func (s *store) queued(handle string) int {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE handle = ?`, handle).Scan(&n); err != nil {
		return 0
	}
	return n
}
