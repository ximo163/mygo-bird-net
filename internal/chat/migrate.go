// migrate.go —— 数据库 schema 迁移 runner（阶段 4）。
//
// dbSchema（store.go）是引导基线：新装机器先建出 v1 结构，再由这里升到当前
// 版本；已有机器按 meta.schema_version 找到起点逐级迁移。每一步迁移都在一个
// 事务里进行，失败整体回滚并把错误冒泡成启动错误（界面层已渲染 startupErr）。
// schema_version 与 legacy_migrated 是两个独立的标记：后者只表示「旧版 JSON
// 数据已导入」（legacy.go），前者归本 runner 独家维护。
//
// 对「之前版本的程序写过的」数据库（meta.schema_version 已存在），迁移前先
// VACUUM INTO 在数据目录 backups/ 下生成完整备份；全新安装（本进程刚建好
// 引导基线、还没有 schema_version 标记）没有可失去的旧状态，不生成备份。
// 备份文件落在 BirdNetData/backups/ 里，绝不写系统 Temp（AGENTS.md 规则四）。
package chat

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// schemaVersion 是当前代码理解的数据库结构版本。
const schemaVersion = 3

// migration 是一步结构迁移：把库从 from 版本升到 to 版本。
type migration struct {
	from int
	to   int
	run  func(tx *sql.Tx, ownerFP string) error
}

// migrations 按目标版本索引（migrations[n] 把库从 n-1 升到 n）。
var migrations = map[int]migration{
	2: {from: 1, to: 2, run: migrateV1ToV2},
	3: {from: 2, to: 3, run: migrateV2ToV3},
}

// migrateSchema 把数据库升到 schemaVersion。ownerFP 是本机指纹：v1 旧库里
// 发出的消息没有发送者记录，回填 messages.sender_fp 时 dir=out 的发送者
// 就是本机自己。失败返回错误（NewStore → NewHub → 启动错误页）。
func (s *Store) migrateSchema(ownerFP string) error {
	cur, err := s.schemaVersionNow()
	if err != nil {
		return err
	}
	if cur > schemaVersion {
		return fmt.Errorf("数据库结构版本 %d 比本程序支持的版本 %d 新：请升级 BirdNet 后再启动", cur, schemaVersion)
	}
	// 没有 schema_version 标记的库有两类：本进程刚建好的引导基线，或者迁移
	// runner 出现之前（阶段 3 及更早）的旧程序认真写过的库。标记是 v2 起才
	// 写的，旧库里永远没有——所以「标记存在」只覆盖升级场景，旧库得靠有
	// 没有用户数据来识别：有数据的库动结构前必须备份。
	existing := cur > 0
	if cur == 0 {
		cur = 1
		existing = s.userDataPresent()
	}
	for cur < schemaVersion {
		m, ok := migrations[cur+1]
		if !ok || m.from != cur {
			return fmt.Errorf("缺少 %d → %d 的迁移步骤", cur, cur+1)
		}
		if existing {
			if err := s.backupBeforeMigrate(cur); err != nil {
				return err
			}
		}
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if err := m.run(tx, ownerFP); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("迁移 schema v%d → v%d 失败（已回滚）: %w", m.from, m.to, err)
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('schema_version', ?)`,
			fmt.Sprintf("%d", m.to)); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("提交 schema v%d → v%d 失败（已回滚）: %w", m.from, m.to, err)
		}
		cur = m.to
	}
	return nil
}

// schemaVersionNow 读 meta.schema_version；标记缺失返回 0（调用方按 v1 处理）。
func (s *Store) schemaVersionNow() (int, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&v)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("读取 schema 版本失败: %w", err)
	}
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err != nil {
		return 0, fmt.Errorf("schema 版本标记损坏（%q）: %w", v, err)
	}
	return n, nil
}

// userDataPresent 判断库里有没有用户数据：用过的库一定有联系人、消息、
// 会话、传输记录或待投递队列之一，或配过中继、动过设置，或带着阶段 3 的
// relay_peers 表。全新的引导基线全部为空——没有可失去的东西，不备份。
//
// 注意不能看 meta.legacy_migrated：importLegacy 在全新安装（一个旧 JSON
// 都没有）时也写这个标记，靠它判断会把新装机器误判成「有用户数据」、
// 每次迁移都给空库做备份。旧 JSON 导入进来的数据本身（联系人/消息/传输
// 记录行）已经覆盖了那条路径。
func (s *Store) userDataPresent() bool {
	for _, q := range []string{
		`SELECT 1 FROM contacts LIMIT 1`,
		`SELECT 1 FROM messages LIMIT 1`,
		`SELECT 1 FROM conversations LIMIT 1`,
		`SELECT 1 FROM transfers LIMIT 1`,
		`SELECT 1 FROM relay_outbox LIMIT 1`,
		`SELECT 1 FROM relay_config WHERE url <> '' LIMIT 1`,
		`SELECT 1 FROM settings WHERE listen_port <> 0 OR conflict_policy <> 'suffix' LIMIT 1`,
	} {
		var one int
		if err := s.db.QueryRow(q).Scan(&one); err == nil {
			return true
		}
	}
	var one int
	if err := s.db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'relay_peers'`).Scan(&one); err == nil {
		return true
	}
	return false
}

// backupBeforeMigrate 用 VACUUM INTO 生成迁移前的完整备份。备份是紧凑的
// 单文件（WAL 内容一并打包），放在数据目录 backups/ 下、以迁移前版本与
// 时间戳命名；VACUUM INTO 要求目标不存在，纳秒时间戳保证多次重试不冲突。
func (s *Store) backupBeforeMigrate(fromVersion int) error {
	dir := filepath.Join(s.base, "backups")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建备份目录失败: %w", err)
	}
	name := fmt.Sprintf("birdnet-v%d-%s.db", fromVersion, time.Now().Format("20060102-150405.000000000"))
	path := filepath.Join(dir, name)
	if _, err := s.db.Exec(fmt.Sprintf("VACUUM INTO '%s'", strings.ReplaceAll(path, "'", "''"))); err != nil {
		return fmt.Errorf("迁移前备份失败（未做任何改动）: %w", err)
	}
	return nil
}

// tableExists 在事务里看一张表还在不在（迁移要兼容各个历史小版本的结构）。
func tableExists(tx *sql.Tx, name string) bool {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// migrateV1ToV2 是 v1 → v2：群聊与分享需要的列、表、索引一次到位。
//
// 走到这一步的 v1 库有两代形状：阶段 3 之前的库没有中继三表（CREATE IF NOT
// EXISTS 补齐）；阶段 3 的库有 relay_peers（中继材料当时是「临时结构」，按
// 计划并入 contacts 正式列后删表）。messages 的旧数据没有发送者记录，按
// 方向回填（收到的消息发送者就是对端指纹，发出的消息发送者是本机），再
// 去重后建 (conv_id, sender_fp, msg_id) 唯一索引——此后同一条消息无论被
// 中继重复投递多少次，数据库层面只落一次。
func migrateV1ToV2(tx *sql.Tx, ownerFP string) error {
	// 列变更：SQLite 的 ADD COLUMN 默认值必须是常量，全部满足。
	alters := []struct{ table, ddl string }{
		{"messages", `ALTER TABLE messages ADD COLUMN sender_fp TEXT NOT NULL DEFAULT ''`},
		{"messages", `ALTER TABLE messages ADD COLUMN sender_device_id TEXT NOT NULL DEFAULT ''`},
		{"messages", `ALTER TABLE messages ADD COLUMN group_epoch INTEGER NOT NULL DEFAULT 0`},
		{"messages", `ALTER TABLE messages ADD COLUMN share_id TEXT NOT NULL DEFAULT ''`},
		{"messages", `ALTER TABLE messages ADD COLUMN xfer_id TEXT NOT NULL DEFAULT ''`},
		{"messages", `ALTER TABLE messages ADD COLUMN env_digest TEXT NOT NULL DEFAULT ''`},
		{"contacts", `ALTER TABLE contacts ADD COLUMN device_id TEXT NOT NULL DEFAULT ''`},
		{"contacts", `ALTER TABLE contacts ADD COLUMN pubkey BLOB`},
		{"contacts", `ALTER TABLE contacts ADD COLUMN bundle BLOB`},
		{"contacts", `ALTER TABLE contacts ADD COLUMN bundle_verified INTEGER NOT NULL DEFAULT 0`},
		{"contacts", `ALTER TABLE contacts ADD COLUMN relay_url TEXT NOT NULL DEFAULT ''`},
		{"contacts", `ALTER TABLE contacts ADD COLUMN relay_pin TEXT NOT NULL DEFAULT ''`},
		{"contacts", `ALTER TABLE contacts ADD COLUMN relay_handle TEXT NOT NULL DEFAULT ''`},
		{"contacts", `ALTER TABLE contacts ADD COLUMN relay_cap TEXT NOT NULL DEFAULT ''`},
		{"conversations", `ALTER TABLE conversations ADD COLUMN creator TEXT NOT NULL DEFAULT ''`},
		{"conversations", `ALTER TABLE conversations ADD COLUMN ownerless INTEGER NOT NULL DEFAULT 0`},
		{"conversations", `ALTER TABLE conversations ADD COLUMN relay_handle TEXT NOT NULL DEFAULT ''`},
		{"conversations", `ALTER TABLE conversations ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`},
		{"conversations", `ALTER TABLE conversations ADD COLUMN epoch INTEGER NOT NULL DEFAULT 0`},
		{"conversation_members", `ALTER TABLE conversation_members ADD COLUMN device_id TEXT NOT NULL DEFAULT ''`},
		{"conversation_members", `ALTER TABLE conversation_members ADD COLUMN name TEXT NOT NULL DEFAULT ''`},
		{"conversation_members", `ALTER TABLE conversation_members ADD COLUMN relay_url TEXT NOT NULL DEFAULT ''`},
		{"conversation_members", `ALTER TABLE conversation_members ADD COLUMN relay_pin TEXT NOT NULL DEFAULT ''`},
		{"conversation_members", `ALTER TABLE conversation_members ADD COLUMN relay_handle TEXT NOT NULL DEFAULT ''`},
		{"conversation_members", `ALTER TABLE conversation_members ADD COLUMN relay_cap TEXT NOT NULL DEFAULT ''`},
		{"conversation_members", `ALTER TABLE conversation_members ADD COLUMN state TEXT NOT NULL DEFAULT 'member'`},
		{"conversation_members", `ALTER TABLE conversation_members ADD COLUMN joined_rev INTEGER NOT NULL DEFAULT 0`},
		{"transfers", `ALTER TABLE transfers ADD COLUMN conv_id TEXT NOT NULL DEFAULT ''`},
		{"transfers", `ALTER TABLE transfers ADD COLUMN recipient TEXT NOT NULL DEFAULT ''`},
		{"transfers", `ALTER TABLE transfers ADD COLUMN share_id TEXT NOT NULL DEFAULT ''`},
		{"transfers", `ALTER TABLE transfers ADD COLUMN route TEXT NOT NULL DEFAULT ''`},
		{"transfers", `ALTER TABLE transfers ADD COLUMN resume_state INTEGER NOT NULL DEFAULT 0`},
	}
	for _, a := range alters {
		if _, err := tx.Exec(a.ddl); err != nil {
			// ALTER TABLE x ADD COLUMN y：[0]ALTER [1]TABLE [2]x [3]ADD [4]COLUMN [5]y
			return fmt.Errorf("加列 %s 失败: %w", a.table+"."+strings.Fields(a.ddl)[5], err)
		}
	}
	// 新表：群密钥（按 epoch 留存旧世代）、分享密钥（阶段 5）、收发序号
	// （crypto_replay：本机发送计数器 + 每个发送者的已见最大序号）、信封
	// 去重（中继 at-least-once 重投的原文摘要）、原地链接标记（阶段 5）。
	// 中继两张表也在此声明：阶段 3 之前的 v1 库没有它们。
	tables := []string{
		`CREATE TABLE IF NOT EXISTS group_keys (
		  group_id TEXT NOT NULL,
		  epoch INTEGER NOT NULL,
		  key BLOB NOT NULL,
		  created_at TEXT NOT NULL,
		  PRIMARY KEY (group_id, epoch)
		)`,
		`CREATE TABLE IF NOT EXISTS share_keys (
		  share_id TEXT NOT NULL PRIMARY KEY,
		  key BLOB NOT NULL,
		  created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS crypto_replay (
		  conv_id TEXT NOT NULL,
		  sender_fp TEXT NOT NULL,
		  max_seq INTEGER NOT NULL DEFAULT 0,
		  PRIMARY KEY (conv_id, sender_fp)
		)`,
		`CREATE TABLE IF NOT EXISTS envelope_dedup (
		  digest TEXT PRIMARY KEY,
		  seen_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS share_marks (
		  path TEXT NOT NULL PRIMARY KEY,
		  original BLOB,
		  attrs INTEGER NOT NULL DEFAULT 0,
		  refs INTEGER NOT NULL DEFAULT 0,
		  created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS relay_config (
		  id INTEGER PRIMARY KEY CHECK (id = 1),
		  url TEXT NOT NULL DEFAULT '',
		  pin TEXT NOT NULL DEFAULT '',
		  handle TEXT NOT NULL DEFAULT '',
		  secret TEXT NOT NULL DEFAULT '',
		  capability TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS relay_outbox (
		  seq INTEGER PRIMARY KEY AUTOINCREMENT,
		  peer TEXT NOT NULL,
		  msg_id TEXT NOT NULL,
		  envelope BLOB NOT NULL,
		  created_at TEXT NOT NULL,
		  next_retry INTEGER NOT NULL DEFAULT 0,
		  attempts INTEGER NOT NULL DEFAULT 0,
		  UNIQUE(peer, msg_id)
		)`,
	}
	for _, ddl := range tables {
		if _, err := tx.Exec(ddl); err != nil {
			return fmt.Errorf("建表失败: %w\nSQL: %s", err, ddl)
		}
	}
	// 阶段 3 的临时表 relay_peers 并入 contacts 正式列后删除。
	if tableExists(tx, "relay_peers") {
		// relay_peers 里可能有没有联系人行的指纹（对方曾直连但没成为好友），
		// 先把它们补成行——否则 DROP 后这批材料静默消失。material 随下一行
		// UPDATE 并进正式列；added_at 取材料最后的更新时间。
		if _, err := tx.Exec(`INSERT OR IGNORE INTO contacts(fp, added_at)
			SELECT fp, COALESCE(updated_at, '') FROM relay_peers`); err != nil {
			return fmt.Errorf("补齐 relay_peers 孤儿联系人失败: %w", err)
		}
		if _, err := tx.Exec(`UPDATE contacts SET
			device_id = COALESCE((SELECT device_id FROM relay_peers WHERE relay_peers.fp = contacts.fp), device_id),
			pubkey = COALESCE((SELECT pubkey FROM relay_peers WHERE relay_peers.fp = contacts.fp), pubkey),
			bundle = COALESCE((SELECT bundle FROM relay_peers WHERE relay_peers.fp = contacts.fp), bundle),
			relay_url = COALESCE((SELECT relay_url FROM relay_peers WHERE relay_peers.fp = contacts.fp), relay_url),
			relay_pin = COALESCE((SELECT relay_pin FROM relay_peers WHERE relay_peers.fp = contacts.fp), relay_pin),
			relay_handle = COALESCE((SELECT relay_handle FROM relay_peers WHERE relay_peers.fp = contacts.fp), relay_handle),
			relay_cap = COALESCE((SELECT relay_cap FROM relay_peers WHERE relay_peers.fp = contacts.fp), relay_cap)`); err != nil {
			return fmt.Errorf("合并中继临时表 relay_peers 失败: %w", err)
		}
		if _, err := tx.Exec(`DROP TABLE relay_peers`); err != nil {
			return fmt.Errorf("删除临时表 relay_peers 失败: %w", err)
		}
	}
	// 旧数据回填发送者：单聊里收到的消息发送者就是对端（conv_id 即对端
	// 指纹），发出的消息发送者是本机。
	if _, err := tx.Exec(`UPDATE messages SET sender_fp = conv_id WHERE dir = 'in' AND sender_fp = ''`); err != nil {
		return fmt.Errorf("回填收到消息的发送者失败: %w", err)
	}
	if _, err := tx.Exec(`UPDATE messages SET sender_fp = ? WHERE dir = 'out' AND sender_fp = ''`, ownerFP); err != nil {
		return fmt.Errorf("回填发出消息的发送者失败: %w", err)
	}
	// 去重后才能建唯一索引：同一发送者的重复投递只保留最早一条。
	// 旧库可能有没有消息 ID 的历史行（msg_id=''），它们不参与唯一索引
	// （部分索引），新写入的消息一律有 ID。
	if _, err := tx.Exec(`DELETE FROM messages WHERE msg_id <> '' AND seq NOT IN (
		SELECT MIN(seq) FROM messages WHERE msg_id <> '' GROUP BY conv_id, sender_fp, msg_id)`); err != nil {
		return fmt.Errorf("清理重复消息失败: %w", err)
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_conv_sender_msg
		ON messages(conv_id, sender_fp, msg_id) WHERE msg_id <> ''`); err != nil {
		return fmt.Errorf("建消息唯一索引失败: %w", err)
	}
	return nil
}

// migrateV2ToV3 是 v2 → v3：按需分享（阶段 5）的持久表。v2 预留的
// share_keys / share_marks 与 messages.share_id / transfers.share_id、route
// 等列继续沿用；本步只补上承载分享本身与接收端下载状态的两张表：
//
//   - shares：发送者视角的分享 manifest（本地源路径只存这里，不上线）；
//   - share_downloads：接收者视角的分享卡状态机（"" 未下载 / active 用户已
//     启动 / done 已完成），驱动「下载 / 继续下载 / 已下载」的展示，
//     并保证重启后只续传用户启动过的下载。
func migrateV2ToV3(tx *sql.Tx, ownerFP string) error {
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS shares (
		  id TEXT NOT NULL PRIMARY KEY,
		  peer TEXT NOT NULL,
		  kind TEXT NOT NULL,
		  name TEXT NOT NULL,
		  path TEXT NOT NULL,
		  mode TEXT NOT NULL,
		  size INTEGER NOT NULL DEFAULT 0,
		  created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_shares_peer ON shares(peer)`,
		`CREATE TABLE IF NOT EXISTS share_downloads (
		  share_id TEXT NOT NULL,
		  peer TEXT NOT NULL,
		  state TEXT NOT NULL DEFAULT '',
		  path TEXT NOT NULL DEFAULT '',
		  updated_at TEXT NOT NULL,
		  PRIMARY KEY (share_id, peer)
		)`,
	} {
		if _, err := tx.Exec(ddl); err != nil {
			return fmt.Errorf("建表失败: %w\nSQL: %s", err, ddl)
		}
	}
	return nil
}

// pruneExpiredCrypto 清理过期的密码学辅助表：信封去重摘要与旧世代群密钥
// 都按中继 TTL（7 天）保留——离线成员最迟在 TTL 内取走延迟消息与密钥。
// 启动时跑一遍，失败只记日志（下次启动重试）。
func (s *Store) pruneExpiredCrypto() {
	cutoff := time.Now().Add(-xferTTL).Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM envelope_dedup WHERE seen_at < ?`, cutoff); err != nil {
		log.Printf("清理信封去重表失败: %v", err)
	}
	// 旧世代群密钥：当前 epoch 永远保留；更老的超过 TTL 才删。
	if _, err := s.db.Exec(`DELETE FROM group_keys WHERE created_at < ? AND (group_id, epoch) NOT IN (
		SELECT group_id, MAX(epoch) FROM group_keys GROUP BY group_id)`, cutoff); err != nil {
		log.Printf("清理旧世代群密钥失败: %v", err)
	}
}
