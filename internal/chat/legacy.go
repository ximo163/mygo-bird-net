package chat

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// legacyJSONItems 是旧版存储的数据文件清单（不含 identity.json：它仍由
// internal/identity 直接读写，不进数据库）。
var legacyJSONItems = []string{"contacts.json", "settings.json", "unread.json", "transfers.json"}

// importLegacy 把同目录下旧版 JSON / JSONL 数据一次性导入数据库。
// 整个过程在一个事务里：成功才写 meta 标记并归档旧文件，失败回滚，
// 下次启动重试。已经迁移过（meta.legacy_migrated=1）则直接返回。
func (s *Store) importLegacy() error {
	var done string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'legacy_migrated'`).Scan(&done)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("读取迁移标记失败: %w", err)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := importContacts(tx, s.base); err != nil {
		return err
	}
	if err := importSettings(tx, s.base); err != nil {
		return err
	}
	if err := importUnread(tx, s.base); err != nil {
		return err
	}
	if err := importTransfers(tx, s.base); err != nil {
		return err
	}
	if err := importHistory(tx, s.base); err != nil {
		return err
	}
	// 只写 legacy_migrated；schema_version 归 migrate.go 的迁移 runner 维护
	// （两个标记职责不同：前者表示旧 JSON 已导入，后者表示库结构版本）。
	if _, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('legacy_migrated', '1')`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.archiveLegacy()
	log.Printf("旧版 JSON 数据已导入 %s", dbFileName)
	return nil
}

// readLegacy 读取旧版 JSON 文件。文件不存在或损坏都不阻断启动
// （与旧版「文件坏了当空表处理」的行为一致）。
func readLegacy(path string, dst any) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal(data, dst); err != nil {
		log.Printf("旧数据文件 %s 解析失败，跳过: %v", path, err)
		return false, nil
	}
	return true, nil
}

func importContacts(tx *sql.Tx, base string) error {
	var cs []Contact
	ok, err := readLegacy(filepath.Join(base, "contacts.json"), &cs)
	if err != nil || !ok {
		return err
	}
	stmt, err := tx.Prepare(`INSERT OR IGNORE INTO contacts(fp, alias, name, addr, added_at) VALUES(?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, c := range cs {
		if c.FP == "" {
			continue
		}
		if _, err := stmt.Exec(c.FP, c.Alias, c.Name, c.Addr, c.AddedAt); err != nil {
			return err
		}
	}
	return nil
}

func importSettings(tx *sql.Tx, base string) error {
	var v Settings
	ok, err := readLegacy(filepath.Join(base, "settings.json"), &v)
	if err != nil || !ok {
		return err
	}
	v = v.Normalize()
	_, err = tx.Exec(`UPDATE settings SET conflict_policy = ?, listen_port = ? WHERE id = 1`,
		v.ConflictPolicy, v.ListenPort)
	return err
}

func importUnread(tx *sql.Tx, base string) error {
	var m map[string]int
	ok, err := readLegacy(filepath.Join(base, "unread.json"), &m)
	if err != nil || !ok {
		return err
	}
	now := time.Now().Format(time.RFC3339)
	for fp, n := range m {
		if fp == "" || n <= 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO conv_state(conv_id, unread, updated_at) VALUES(?, ?, ?)
			ON CONFLICT(conv_id) DO UPDATE SET unread = excluded.unread`, fp, n, now); err != nil {
			return err
		}
	}
	return nil
}

func importTransfers(tx *sql.Tx, base string) error {
	var all []Xfer
	ok, err := readLegacy(filepath.Join(base, "transfers.json"), &all)
	if err != nil || !ok {
		return err
	}
	now := time.Now()
	for _, t := range all {
		if t.ID == "" {
			continue
		}
		// 与旧版 loadXfers 一致：解析得出且超过 7 天的任务丢弃。
		if at, err := time.Parse(time.RFC3339, t.At); err == nil && now.Sub(at) > xferTTL {
			continue
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO transfers(id, dir, kind, peer, name, path, size, at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
			t.ID, t.Dir, t.Kind, t.Peer, t.Name, t.Path, t.Size, t.At); err != nil {
			return err
		}
	}
	return nil
}

func importHistory(tx *sql.Tx, base string) error {
	dir := filepath.Join(base, "history")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil // 没有旧记录（全新安装）
	}
	now := time.Now().Format(time.RFC3339)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		fp := strings.TrimSuffix(e.Name(), ".jsonl")
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			log.Printf("读取旧聊天记录 %s 失败，跳过: %v", e.Name(), err)
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO conversations(id, kind, created_at) VALUES(?, 'direct', ?)`, fp, now); err != nil {
			return err
		}
		// 按行序插入：seq 递增，等价于旧版 jsonl 的行顺序。
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var m Msg
			if json.Unmarshal([]byte(line), &m) != nil {
				continue
			}
			if m.At == "" {
				m.At = now
			}
			if _, err := tx.Exec(`INSERT INTO messages
				(conv_id, msg_id, dir, kind, text, name, path, size, at, read, pending, failed)
				VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				fp, m.ID, m.Dir, m.Kind, m.Text, m.Name, m.Path, m.Size, m.At,
				boolInt(m.Read), boolInt(m.Pending), boolInt(m.Failed)); err != nil {
				return err
			}
		}
	}
	return nil
}

// archiveLegacy 把导入成功的旧文件移到 legacy-backup/ 保留（不删除），
// 便于回退。归档失败只记日志：meta 标记已写入，不会重复导入。
func (s *Store) archiveLegacy() {
	backup := filepath.Join(s.base, "legacy-backup")
	if err := os.MkdirAll(backup, 0o755); err != nil {
		log.Printf("创建旧数据备份目录失败: %v", err)
		return
	}
	items := append(append([]string{}, legacyJSONItems...), "history")
	for _, name := range items {
		src := filepath.Join(s.base, name)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := os.Rename(src, filepath.Join(backup, name)); err != nil {
			log.Printf("归档旧数据 %s 失败（不影响使用）: %v", name, err)
		}
	}
}

// pruneExpiredXfers 启动时清掉超过 7 天的未完成任务（旧版在 loadXfers 里做）。
func (s *Store) pruneExpiredXfers() error {
	rows, err := s.db.Query(`SELECT id, at FROM transfers`)
	if err != nil {
		return err
	}
	var expired []string
	for rows.Next() {
		var id, at string
		if err := rows.Scan(&id, &at); err != nil {
			continue
		}
		if t, err := time.Parse(time.RFC3339, at); err == nil && time.Since(t) > xferTTL {
			expired = append(expired, id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(expired) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range expired {
		if _, err := s.db.Exec(`DELETE FROM transfers WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}
