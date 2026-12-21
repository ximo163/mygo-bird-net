// group.go —— 去中心化群聊（阶段 4）：群生命周期、epoch 群密钥与群消息收发。
//
// 群 ID 用独立命名空间 g:<24字节hex>，不复用联系人指纹。群由创建者管理：
// 创建者可邀请/移除/改名，普通成员只能退出；创建者退出不解散群，标记
// ownerless（邀请/移除/改名暂停，普通聊天继续，不自动选举）。
//
// 密钥：每群一把当前 epoch 群密钥（AES-256-GCM），成员变更（邀请/移除/退出）
// 时创建者轮换出新世代并全量重发状态；旧世代密钥保留到中继 TTL（7 天）后
// 才清理（见 migrate.go pruneExpiredCrypto），离线成员迟到的消息仍可解开。
// 群密钥的分发只走点对点密封信道：在线直连走会话信封，离线走 ECIES 信封
// 投中继邮箱——群密钥绝不进群信封（新成员手里没有旧世代密钥，解不开）。
//
// 群消息（文本/已读）走群密文信封（cryptoenvelope mode=group）：发送者冻结
// 当前成员快照，逐成员提交；在线直连透传（session 信封里装群信封 JSON），
// 离线投中继邮箱。收方先验签、验 AEAD、验成员/世代、去重，短事务落库后才算
// 受理。每个收件人的投递状态（delivered/queued/stored/failed）如实记录，
// 不谎报全员送达。
//
// 世代序号（revision）只由创建者推进：成员对「他人退出」的本地标注不改
// revision——否则多写者并发时序号错位，创建者后续状态帧会被误判为旧状态
// 丢弃。创建者状态帧带严格递增 revision，乱序/重复的（离线+直连双路）
// 不应用。
package chat

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"birdnet/internal/cryptoenvelope"
	"birdnet/internal/proto"
)

// groupPrefix 是群 ID 的命名空间前缀，与联系人指纹（64 位十六进制）绝不冲突。
const groupPrefix = "g:"

// IsGroupID 判断一个会话 ID 是不是群。
func IsGroupID(id string) bool { return strings.HasPrefix(id, groupPrefix) }

// newGroupID 生成一个新群 ID：g: + 24 字节随机数的十六进制。
func newGroupID() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return groupPrefix + hex.EncodeToString(b)
}

// ---- 群的存储结构 ----

// GroupMeta 是一个群的自身属性（conversations 表 kind='group' 的行）。
type GroupMeta struct {
	ID        string
	Title     string
	Creator   string // 创建者指纹，群生命周期内不变
	Ownerless bool   // 创建者已退出：管理暂停
	Revision  int64  // 成员/状态变更序号（只有创建者推进）
	Epoch     uint32 // 当前群密钥世代
}

// GroupInfo 是侧栏列表里的一行群（成员数是 state='member' 的计数）。
type GroupInfo struct {
	ID        string
	Title     string
	Creator   string
	Ownerless bool
	Members   int
}

// groupEpochKey 是留存的一代群密钥（接收时逐代试解密用）。
type groupEpochKey struct {
	Epoch uint32
	Key   []byte
}

// CreateGroup 在一个事务里落一个新群：会话行、成员快照、epoch 1 群密钥。
// 调用方（Hub.CreateGroup）已保证成员都是可邀请的联系人。
func (s *Store) CreateGroup(meta GroupMeta, members []proto.GroupMember, key []byte) error {
	if !IsGroupID(meta.ID) || meta.Title == "" || meta.Creator == "" || len(key) != 32 {
		return errors.New("群信息不完整")
	}
	if meta.Epoch == 0 {
		meta.Epoch = 1
	}
	now := time.Now().Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO conversations(id, kind, title, created_at, creator, ownerless, revision, epoch)
		VALUES(?, 'group', ?, ?, ?, ?, ?, ?)`,
		meta.ID, meta.Title, now, meta.Creator, boolInt(meta.Ownerless), meta.Revision, int64(meta.Epoch)); err != nil {
		return err
	}
	if err := upsertGroupMembers(tx, meta.ID, members); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO group_keys(group_id, epoch, key, created_at) VALUES(?, ?, ?, ?)`,
		meta.ID, int64(meta.Epoch), key, now); err != nil {
		return err
	}
	return tx.Commit()
}

// SaveGroupState 应用一份群状态（收到 group-state 帧或本机变更时）：更新会话
// 行、整体替换成员快照、可选写入新一代群密钥。短事务，失败返回错误——群
// 状态落库失败不能静默（否则本机视图与密钥状态从此漂移）。
func (s *Store) SaveGroupState(meta GroupMeta, members []proto.GroupMember, key []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// UPSERT：受邀者第一次应用状态时会话行还不存在（纯 UPDATE 会静默 0 行），
	// 之后的变更则更新同一行。created_at 只在首次插入时落定。
	if _, err := tx.Exec(`INSERT INTO conversations(id, kind, title, created_at, creator, ownerless, revision, epoch)
		VALUES(?, 'group', ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET title = excluded.title, ownerless = excluded.ownerless,
			revision = excluded.revision, epoch = excluded.epoch`,
		meta.ID, meta.Title, time.Now().Format(time.RFC3339), meta.Creator, boolInt(meta.Ownerless), meta.Revision, int64(meta.Epoch)); err != nil {
		return err
	}
	if err := upsertGroupMembers(tx, meta.ID, members); err != nil {
		return err
	}
	if len(key) == 32 {
		if _, err := tx.Exec(`INSERT INTO group_keys(group_id, epoch, key, created_at) VALUES(?, ?, ?, ?)
			ON CONFLICT(group_id, epoch) DO NOTHING`, meta.ID, int64(meta.Epoch), key, time.Now().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// upsertGroupMembers 整体替换一个群的成员快照（事务内）。
func upsertGroupMembers(tx *sql.Tx, groupID string, members []proto.GroupMember) error {
	if _, err := tx.Exec(`DELETE FROM conversation_members WHERE conv_id = ?`, groupID); err != nil {
		return err
	}
	for _, m := range members {
		if m.FP == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO conversation_members(conv_id, fp, role, name, device_id, state)
			VALUES(?, ?, ?, ?, ?, ?)`,
			groupID, m.FP, m.Role, m.Name, m.DeviceID, m.State); err != nil {
			return err
		}
	}
	return nil
}

// GroupMeta 读一个群的属性；不存在时 ok=false。
func (s *Store) GroupMeta(groupID string) (GroupMeta, bool) {
	var m GroupMeta
	var ownerless int
	var epoch int64
	err := s.db.QueryRow(`SELECT id, title, creator, ownerless, revision, epoch
		FROM conversations WHERE id = ? AND kind = 'group'`, groupID).
		Scan(&m.ID, &m.Title, &m.Creator, &ownerless, &m.Revision, &epoch)
	if err != nil {
		return GroupMeta{}, false
	}
	m.Ownerless = ownerless != 0
	m.Epoch = uint32(epoch)
	return m, true
}

// ListGroups 返回全部群（按名称排序，侧栏用）。
func (s *Store) ListGroups() []GroupInfo {
	rows, err := s.db.Query(`SELECT c.id, c.title, c.creator, c.ownerless,
		(SELECT COUNT(*) FROM conversation_members m WHERE m.conv_id = c.id AND m.state = 'member')
		FROM conversations c WHERE c.kind = 'group' ORDER BY c.title`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []GroupInfo
	for rows.Next() {
		var g GroupInfo
		var ownerless int
		if err := rows.Scan(&g.ID, &g.Title, &g.Creator, &ownerless, &g.Members); err == nil {
			g.Ownerless = ownerless != 0
			out = append(out, g)
		}
	}
	return out
}

// GroupMembers 返回一个群的成员快照（state='member' 在前，按名字排序）。
func (s *Store) GroupMembers(groupID string) []proto.GroupMember {
	rows, err := s.db.Query(`SELECT fp, COALESCE(name, ''), COALESCE(device_id, ''), COALESCE(role, ''), COALESCE(state, '')
		FROM conversation_members WHERE conv_id = ?
		ORDER BY CASE state WHEN 'member' THEN 0 ELSE 1 END, name`, groupID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []proto.GroupMember
	for rows.Next() {
		var m proto.GroupMember
		if err := rows.Scan(&m.FP, &m.Name, &m.DeviceID, &m.Role, &m.State); err == nil {
			out = append(out, m)
		}
	}
	return out
}

// GroupMember 返回一个成员在群里的记录；不在群里时 ok=false。
func (s *Store) GroupMember(groupID, fp string) (proto.GroupMember, bool) {
	var m proto.GroupMember
	err := s.db.QueryRow(`SELECT fp, COALESCE(name, ''), COALESCE(device_id, ''), COALESCE(role, ''), COALESCE(state, '')
		FROM conversation_members WHERE conv_id = ? AND fp = ?`, groupID, fp).
		Scan(&m.FP, &m.Name, &m.DeviceID, &m.Role, &m.State)
	if err != nil {
		return proto.GroupMember{}, false
	}
	return m, true
}

// IsGroupMember 判断 fp 是否还是群的在册成员（state='member'——已退出/被移除
// 都不算；群消息的收发与受理都以此为门）。
func (s *Store) IsGroupMember(groupID, fp string) bool {
	m, ok := s.GroupMember(groupID, fp)
	return ok && m.State == "member"
}

// CurrentGroupKey 返回群的当前世代密钥。
func (s *Store) CurrentGroupKey(groupID string) ([]byte, uint32, error) {
	var key []byte
	var epoch int64
	err := s.db.QueryRow(`SELECT key, epoch FROM group_keys WHERE group_id = ? ORDER BY epoch DESC LIMIT 1`, groupID).
		Scan(&key, &epoch)
	if err != nil {
		return nil, 0, errors.New("群密钥不存在")
	}
	return key, uint32(epoch), nil
}

// GroupEpochKeys 返回群的全部留存世代密钥（新世代在前），接收时逐代试解密。
func (s *Store) GroupEpochKeys(groupID string) []groupEpochKey {
	rows, err := s.db.Query(`SELECT epoch, key FROM group_keys WHERE group_id = ? ORDER BY epoch DESC`, groupID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []groupEpochKey
	for rows.Next() {
		var k groupEpochKey
		var epoch int64
		if err := rows.Scan(&epoch, &k.Key); err == nil {
			k.Epoch = uint32(epoch)
			out = append(out, k)
		}
	}
	return out
}

// RotateGroupKey 轮换群密钥：世代 +1、随机新钥、更新会话行的当前世代。
// 调用方（创建者）随后把带新钥的状态帧发给在册成员。
func (s *Store) RotateGroupKey(groupID string) (uint32, []byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return 0, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	var epoch int64
	if err := tx.QueryRow(`SELECT epoch FROM conversations WHERE id = ? AND kind = 'group'`, groupID).Scan(&epoch); err != nil {
		return 0, nil, errors.New("群不存在")
	}
	epoch++
	if _, err := tx.Exec(`UPDATE conversations SET epoch = ? WHERE id = ?`, epoch, groupID); err != nil {
		return 0, nil, err
	}
	if _, err := tx.Exec(`INSERT INTO group_keys(group_id, epoch, key, created_at) VALUES(?, ?, ?, ?)`,
		groupID, epoch, key, time.Now().Format(time.RFC3339)); err != nil {
		return 0, nil, err
	}
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return uint32(epoch), key, nil
}

// NextGroupSeq 分配发送者的下一个持久群序号（crypto_replay 表），同锁内原子
// 自增——序号进群信封外层，接收方按它推进去重窗口。群密文信封不要求严格
// 连续（中继与直连双路可能乱序到），重复投递靠信封摘要与消息 ID 唯一索引
// 去重，序号只保证同发送者单调递增、可排序。
func (s *Store) NextGroupSeq(groupID, senderFP string) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var maxSeq int64
	err := s.db.QueryRow(`SELECT max_seq FROM crypto_replay WHERE conv_id = ? AND sender_fp = ?`, groupID, senderFP).Scan(&maxSeq)
	if err != nil && err != sql.ErrNoRows {
		return 0, err
	}
	maxSeq++
	if _, err := s.db.Exec(`INSERT INTO crypto_replay(conv_id, sender_fp, max_seq) VALUES(?, ?, ?)
		ON CONFLICT(conv_id, sender_fp) DO UPDATE SET max_seq = excluded.max_seq`,
		groupID, senderFP, maxSeq); err != nil {
		return 0, err
	}
	return uint64(maxSeq), nil
}

// AppendGroupMsg 落一条群消息记录（发送方本机留档）。与单聊 AppendMsg 不同：
// 群消息的发送者归属来自密文里自报的字段（调用方填好 SenderFP 等），且写库
// 失败必须返回错误——「已发出去但本机没记住」是记账谎言。同 ID 重复落库按
// 幂等成功处理（重试路径不会再产生第二条）。
func (s *Store) AppendGroupMsg(groupID string, m Msg) error {
	if !IsGroupID(groupID) {
		return errors.New("不是群会话")
	}
	if m.At == "" {
		m.At = time.Now().Format(time.RFC3339)
	}
	if m.SenderFP == "" {
		m.SenderFP = s.ownerFP
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO messages
		(conv_id, msg_id, dir, kind, text, name, path, size, at, read, pending, failed, sender_fp, sender_device_id, group_epoch)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, 0, ?, ?, ?)`,
		groupID, m.ID, m.Dir, m.Kind, m.Text, m.Name, m.Path, m.Size, m.At,
		m.SenderFP, m.SenderDeviceID, m.GroupEpoch); err != nil {
		return err
	}
	return nil
}

// commitGroupInbound 是群消息的受理提交：短事务里「信封摘要去重 → 消息唯一
// 索引去重 → 推进去重窗口」，任何一步重复都按幂等丢弃（duplicate=true），
// 全新消息落库成功后才算受理（直接路径无需回执，中继路径落库后才 ack）。
func (s *Store) commitGroupInbound(groupID string, m Msg, digest string, seq uint64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT OR IGNORE INTO envelope_dedup(digest, seen_at) VALUES(?, ?)`,
		digest, time.Now().Format(time.RFC3339))
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return true, nil // 同一信封原文重复投递
	}
	res, err = tx.Exec(`INSERT OR IGNORE INTO messages
		(conv_id, msg_id, dir, kind, text, name, path, size, at, read, pending, failed, sender_fp, sender_device_id, group_epoch)
		VALUES(?, ?, 'in', ?, ?, ?, '', 0, ?, 0, 0, 0, ?, ?, ?)`,
		groupID, m.ID, m.Kind, m.Text, m.Name, m.At, m.SenderFP, m.SenderDeviceID, m.GroupEpoch)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return true, nil // 同 ID 消息此前已受理（跨路径重复）
	}
	if _, err := tx.Exec(`INSERT INTO crypto_replay(conv_id, sender_fp, max_seq) VALUES(?, ?, ?)
		ON CONFLICT(conv_id, sender_fp) DO UPDATE SET max_seq = MAX(max_seq, excluded.max_seq)`,
		groupID, m.SenderFP, int64(seq)); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// SaveGroupRead 落一批群已读回执：reader 读了 ids 这些消息。幂等
// （read_receipts 主键去重），失败返回错误（已读对账丢一段就再也对不齐）。
func (s *Store) SaveGroupRead(groupID, readerFP string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	now := time.Now().Format(time.RFC3339)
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
		if _, err := tx.Exec(`INSERT OR IGNORE INTO read_receipts(conv_id, msg_id, fp, at) VALUES(?, ?, ?, ?)`,
			groupID, id, readerFP, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GroupReadCounts 返回一批群消息各自被几名成员读过（发送方气泡「已读 x/n」）。
func (s *Store) GroupReadCounts(groupID string, msgIDs []string) map[string]int {
	out := make(map[string]int, len(msgIDs))
	if len(msgIDs) == 0 {
		return out
	}
	args := make([]any, 0, len(msgIDs)+1)
	args = append(args, groupID)
	for _, id := range msgIDs {
		args = append(args, id)
	}
	rows, err := s.db.Query(`SELECT msg_id, COUNT(DISTINCT fp) FROM read_receipts
		WHERE conv_id = ? AND msg_id IN (`+placeholders(len(msgIDs))+`) GROUP BY msg_id`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err == nil {
			out[id] = n
		}
	}
	return out
}

// CanInvite 判断一个联系人能否被邀请入群：必须是联系人，且缓存过已验签的
// prekey bundle（bundle_verified=1，来自至少一次直连握手）——群密钥要经
// ECIES 发给它，没有材料就发不出去。
func (s *Store) CanInvite(fp string) bool {
	var verified int
	err := s.db.QueryRow(`SELECT bundle_verified FROM contacts WHERE fp = ?`, fp).Scan(&verified)
	return err == nil && verified != 0
}

// ---- Hub：群生命周期 ----

// groupDeliveryState 记录一条群消息对一个收件人的投递状态：
// delivered=直连写成功；queued=已入本机中继发件队列；stored=中继已收下；
// failed=既不在线又无中继路由（或投递被放弃）。
type groupDelivery struct {
	mu     sync.Mutex
	states map[string]map[string]string // 群消息 ID → 成员指纹 → 状态
}

const maxGroupDeliveryEntries = 256

func (g *groupDelivery) set(msgID, fp, state string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.states == nil {
		g.states = map[string]map[string]string{}
	}
	if _, ok := g.states[msgID]; !ok {
		if len(g.states) >= maxGroupDeliveryEntries {
			// 有界：只留最近的消息，够界面与测试对账。
			for k := range g.states {
				delete(g.states, k)
				break
			}
		}
		g.states[msgID] = map[string]string{}
	}
	g.states[msgID][fp] = state
}

func (g *groupDelivery) snapshot(msgID string) map[string]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]string, len(g.states[msgID]))
	for fp, st := range g.states[msgID] {
		out[fp] = st
	}
	return out
}

// groupStashEntry 是一封暂存的「暂时解不开」的群信封：状态帧还在路上时，
// 新世代的密文可能先到。有界（32 封）限时（10 分钟），下一次群状态落地后
// 重试，过期丢弃——真正解不开的（乱投/损坏/不是给我的）不无限囤积。
type groupStashEntry struct {
	envJSON []byte
	env     cryptoenvelope.Envelope
	at      time.Time
}

const (
	groupStashTTL = 10 * time.Minute
	groupStashMax = 32
)

// groupEvent 通知界面群列表/成员变了（goroutine 上触发，界面自行切主线程）。
func (h *Hub) groupEvent(groupID string) {
	if h.OnGroupEvent != nil {
		h.OnGroupEvent(groupID)
	}
}

// Groups 返回群列表（侧栏）。
func (h *Hub) Groups() []GroupInfo { return h.store.ListGroups() }

// GroupMembers 返回群成员快照。
func (h *Hub) GroupMembers(groupID string) []proto.GroupMember { return h.store.GroupMembers(groupID) }

// GroupMeta 返回群属性。
func (h *Hub) GroupMeta(groupID string) (GroupMeta, bool) { return h.store.GroupMeta(groupID) }

// GroupDelivery 返回一条群消息的逐收件人投递状态（测试与界面如实展示用）。
func (h *Hub) GroupDelivery(msgID string) map[string]string { return h.groupDelivery.snapshot(msgID) }

// GroupReadCounts 返回一批群消息的已读人数（界面「已读 x/n」）。
func (h *Hub) GroupReadCounts(groupID string, msgIDs []string) map[string]int {
	return h.store.GroupReadCounts(groupID, msgIDs)
}

// CanInvite 判断联系人是否可被邀请入群（已直连握手过、缓存了已验签 bundle）。
func (h *Hub) CanInvite(fp string) bool { return h.store.CanInvite(fp) }

// buildGroupStateFrame 用当前库内状态构造一份群状态帧（含 epoch 密钥）。
// 收方应用后与本机视图一致；密钥只经点对点密封信道传输，绝不进群信封。
func (h *Hub) buildGroupStateFrame(groupID string, key []byte) (*proto.Frame, error) {
	meta, ok := h.store.GroupMeta(groupID)
	if !ok {
		return nil, errors.New("群不存在")
	}
	return &proto.Frame{
		Type:           proto.TypeGroupState,
		GroupID:        groupID,
		GroupTitle:     meta.Title,
		GroupEpoch:     meta.Epoch,
		GroupRevision:  meta.Revision,
		GroupCreator:   meta.Creator,
		GroupOwnerless: meta.Ownerless,
		GroupMembers:   h.store.GroupMembers(groupID),
		GroupKey:       key,
	}, nil
}

// CreateGroup 建群：本地落库（自己为创建者）后把状态帧发给全部被邀请成员。
// 成员必须都是可邀请的联系人（CanInvite），否则建群前就报错——密钥发不出去
// 的成员不进快照，不谎报「群建好了」。
func (h *Hub) CreateGroup(title string, memberFPs []string) (GroupInfo, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return GroupInfo{}, errors.New("群名称不能为空")
	}
	if len([]rune(title)) > 64 {
		return GroupInfo{}, errors.New("群名称过长（最多 64 字）")
	}
	if len(memberFPs) == 0 {
		return GroupInfo{}, errors.New("至少邀请一名成员")
	}
	members := []proto.GroupMember{{
		FP: h.id.Fingerprint, Name: h.Name(), DeviceID: h.id.DeviceID,
		Role: "creator", State: "member",
	}}
	for _, fp := range memberFPs {
		if fp == h.id.Fingerprint {
			continue
		}
		if !h.store.CanInvite(fp) {
			return GroupInfo{}, fmt.Errorf("无法邀请 %s：需要先与其直连配对一次（交换加密材料）", h.peerDisplayName(fp))
		}
		members = append(members, proto.GroupMember{FP: fp, Role: "member", State: "member"})
	}
	groupID := newGroupID()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return GroupInfo{}, err
	}
	meta := GroupMeta{ID: groupID, Title: title, Creator: h.id.Fingerprint, Revision: 1, Epoch: 1}
	if err := h.store.CreateGroup(meta, members, key); err != nil {
		return GroupInfo{}, err
	}
	frame, err := h.buildGroupStateFrame(groupID, key)
	if err != nil {
		return GroupInfo{}, err
	}
	h.distributeGroupState(groupID, frame)
	h.groupEvent(groupID)
	return GroupInfo{ID: groupID, Title: title, Creator: h.id.Fingerprint, Members: len(members)}, nil
}

// contactByFP 从通讯录找一个联系人。
func (h *Hub) contactByFP(fp string) (Contact, bool) {
	for _, c := range h.store.ListContacts() {
		if c.FP == fp {
			return c, true
		}
	}
	return Contact{}, false
}

// InviteGroupMember 创建者邀请一名联系人入群：成员快照加入、轮换群密钥、
// 全量重发状态（新成员与老成员都拿新世代密钥）。ownerless 群管理已暂停。
// 新成员只能收到入群后的消息（发送按冻结快照逐人提交，不补历史）。
func (h *Hub) InviteGroupMember(groupID, fp string) error {
	return h.mutateGroupAsCreator(groupID, true, "",
		func(members []proto.GroupMember) error {
			if fp == h.id.Fingerprint {
				return errors.New("不能邀请自己")
			}
			if m, ok := h.store.GroupMember(groupID, fp); ok && m.State == "member" {
				return errors.New("对方已在群里")
			}
			if !h.store.CanInvite(fp) {
				return fmt.Errorf("无法邀请 %s：需要先与其直连配对一次（交换加密材料）", h.peerDisplayName(fp))
			}
			return nil
		},
		func(members []proto.GroupMember) []proto.GroupMember {
			out := members[:0:0]
			for _, m := range members {
				if m.FP != fp {
					out = append(out, m)
				}
			}
			return append(out, proto.GroupMember{FP: fp, Role: "member", State: "member"})
		})
}

// RemoveGroupMember 创建者移除一名成员：从快照删除、轮换群密钥、给留下的
// 成员重发状态。被移除者不会被通知（它保留旧世代密钥与已收内容，此后发来
// 的消息因不再是在册成员而被拒收——见 openGroupEnvelope 的成员验签）。
func (h *Hub) RemoveGroupMember(groupID, fp string) error {
	return h.mutateGroupAsCreator(groupID, true, "",
		func(members []proto.GroupMember) error {
			if fp == h.id.Fingerprint {
				return errors.New("不能移除自己（退出群请用退出群聊）")
			}
			if !h.store.IsGroupMember(groupID, fp) {
				return errors.New("对方不在群里")
			}
			return nil
		},
		func(members []proto.GroupMember) []proto.GroupMember {
			out := members[:0:0]
			for _, m := range members {
				if m.FP != fp {
					out = append(out, m)
				}
			}
			return out
		})
}

// RenameGroup 创建者改群名：revision+1、重发状态。不轮换密钥——改名不改变
// 谁能读到群内容。
func (h *Hub) RenameGroup(groupID, title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return errors.New("群名称不能为空")
	}
	return h.mutateGroupAsCreator(groupID, false, title,
		nil,
		func(members []proto.GroupMember) []proto.GroupMember { return members })
}

// mutateGroupAsCreator 是创建者群管理操作的公共骨架：pre 在落库前校验
// （可空），mut 由旧快照生成新快照，rotate 决定本轮是否轮换群密钥世代
// （成员变更轮换，改名不换），newTitle 非空时改名。管理操作都走「落库 →
// 全量重发状态」。
func (h *Hub) mutateGroupAsCreator(groupID string, rotate bool, newTitle string,
	pre func([]proto.GroupMember) error, mut func([]proto.GroupMember) []proto.GroupMember) error {
	meta, ok := h.store.GroupMeta(groupID)
	if !ok {
		return errors.New("群不存在")
	}
	if meta.Creator != h.id.Fingerprint {
		return errors.New("只有创建者可以管理群成员")
	}
	if meta.Ownerless {
		return errors.New("创建者已退出，群管理已暂停")
	}
	members := h.store.GroupMembers(groupID)
	if pre != nil {
		if err := pre(members); err != nil {
			return err
		}
	}
	newMembers := mut(members)
	nextMeta := meta
	if newTitle != "" {
		nextMeta.Title = newTitle
	}
	nextMeta.Revision = meta.Revision + 1
	var key []byte
	if rotate {
		epoch, k, err := h.store.RotateGroupKey(groupID)
		if err != nil {
			return err
		}
		nextMeta.Epoch = epoch
		key = k
	}
	if err := h.store.SaveGroupState(nextMeta, newMembers, key); err != nil {
		return err
	}
	frame, err := h.buildGroupStateFrame(groupID, key)
	if err != nil {
		return err
	}
	h.distributeGroupState(groupID, frame)
	h.groupEvent(groupID)
	return nil
}

// LeaveGroup 退出群聊：普通成员退出后不能再发/收该群消息；创建者退出不解散
// 群——标记 ownerless（邀请/移除/改名暂停，普通聊天继续），也不自动移交给
// 别人。退出公告发给其余在册成员；各成员本地更新快照。
func (h *Hub) LeaveGroup(groupID string) error {
	meta, ok := h.store.GroupMeta(groupID)
	if !ok {
		return errors.New("群不存在")
	}
	me, ok := h.store.GroupMember(groupID, h.id.Fingerprint)
	if !ok {
		return errors.New("你不在群里")
	}
	if me.State != "member" {
		return errors.New("你已退出该群")
	}
	nextMeta := meta
	nextMeta.Revision = meta.Revision + 1
	if meta.Creator == h.id.Fingerprint {
		nextMeta.Ownerless = true
	}
	members := h.store.GroupMembers(groupID)
	for i := range members {
		if members[i].FP == h.id.Fingerprint {
			members[i].State = "left"
		}
	}
	if err := h.store.SaveGroupState(nextMeta, members, nil); err != nil {
		return err
	}
	frame, err := h.buildGroupStateFrame(groupID, nil)
	if err != nil {
		return err
	}
	h.distributeGroupState(groupID, frame)
	h.groupEvent(groupID)
	return nil
}

// distributeGroupState 把群状态帧发给全部在册成员（除自己）：在线直连
// （会话信封），离线经 ECIES 密封投中继邮箱（入发件队列重试）。发不出去的
// 成员如实计入投递状态；密钥在两条信道里都是点对点密封的。
func (h *Hub) distributeGroupState(groupID string, frame *proto.Frame) {
	stateID := newID()
	frame.ID = stateID
	plain, err := json.Marshal(frame)
	if err != nil {
		return
	}
	for _, m := range h.store.GroupMembers(groupID) {
		if m.FP == h.id.Fingerprint || m.State != "member" {
			continue
		}
		if s := h.sessionOf(m.FP); s != nil {
			if s.write(frame) == nil {
				h.groupDelivery.set(stateID, m.FP, "delivered")
				continue
			}
		}
		env, err := h.sealOfflineTo(m.FP, plain)
		if err != nil {
			h.groupDelivery.set(stateID, m.FP, "failed")
			h.notice(fmt.Sprintf("群状态未能发给 %s（离线且无中继收件地址）", h.peerDisplayName(m.FP)))
			continue
		}
		if err := h.store.EnqueueRelayOutbox(m.FP, stateID, env); err != nil {
			h.groupDelivery.set(stateID, m.FP, "failed")
			continue
		}
		h.groupDelivery.set(stateID, m.FP, "queued")
		go h.flushOutboxFor(m.FP)
	}
}

// peerDisplayName 返回一个指纹的展示名（通讯录备注优先）。
func (h *Hub) peerDisplayName(fp string) string {
	if c, ok := h.contactByFP(fp); ok {
		return displayNameFor(c)
	}
	if len(fp) > 8 {
		return "好友 " + fp[:8]
	}
	if fp == "" {
		return "未知成员"
	}
	return fp
}

// ---- Hub：群消息发送 ----

// SendGroupText 发一条群文本：冻结当前成员快照，群信封密封后逐成员提交——
// 在线直连透传（delivered），离线投中继邮箱（queued→stored），两条路都没有
// 就 failed，逐人如实记录，不谎报全员送达。本机留档先落库（失败即报错，
// 绝不「发出去了但没记上」），再分发。
func (h *Hub) SendGroupText(groupID, text string) (Msg, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Msg{}, errors.New("消息不能为空")
	}
	if _, ok := h.store.GroupMeta(groupID); !ok {
		return Msg{}, errors.New("群不存在")
	}
	if !h.store.IsGroupMember(groupID, h.id.Fingerprint) {
		return Msg{}, errors.New("你已退出或被移出该群，无法发送")
	}
	key, epoch, err := h.store.CurrentGroupKey(groupID)
	if err != nil {
		return Msg{}, err
	}
	seq, err := h.store.NextGroupSeq(groupID, h.id.Fingerprint)
	if err != nil {
		return Msg{}, err
	}
	payload := proto.GroupPayload{
		Type: "text", ID: newID(),
		SenderFP:   h.id.Fingerprint,
		SenderPub:  ed25519.PublicKey(h.id.PublicKey()),
		SenderDev:  h.id.DeviceID,
		SenderName: h.Name(),
		Text:       text,
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return Msg{}, err
	}
	env, err := cryptoenvelope.SealGroup(key, groupID, epoch, seq, plain, h.id.Sign)
	if err != nil {
		return Msg{}, err
	}
	envJSON, err := json.Marshal(env)
	if err != nil {
		return Msg{}, err
	}
	m := Msg{
		ID: payload.ID, Dir: "out", Kind: "text", Text: text,
		At:       time.Now().Format(time.RFC3339),
		SenderFP: h.id.Fingerprint, SenderDeviceID: h.id.DeviceID, GroupEpoch: int(epoch),
	}
	if err := h.store.AppendGroupMsg(groupID, m); err != nil {
		return Msg{}, fmt.Errorf("群消息落库失败（未发出）: %w", err)
	}
	// 冻结快照：此刻在册的成员才会收到；此后新进群的成员只看后续消息。
	failed := 0
	for _, member := range h.store.GroupMembers(groupID) {
		if member.FP == h.id.Fingerprint || member.State != "member" {
			continue
		}
		if h.deliverGroupEnvelope(member.FP, payload.ID, envJSON) == "failed" {
			failed++
		}
	}
	if failed > 0 {
		h.notice(fmt.Sprintf("群消息已发给其余成员，但 %d 名离线成员无中继收件地址（未送达）", failed))
	}
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: groupID, Msg: m})
	}
	return m, nil
}

// deliverGroupEnvelope 把一份群信封交给一名成员：优先直连透传，失败或离线
// 则入中继发件队列。返回逐人投递状态。对方没有中继路由时不入队（入队也会
// 在投递时被静默丢弃）——直接记 failed，不谎报 queued。
func (h *Hub) deliverGroupEnvelope(fp, msgID string, envJSON []byte) string {
	if s := h.sessionOf(fp); s != nil {
		if s.write(&proto.Frame{Type: proto.TypeGroupEnvelope, Envelope: envJSON}) == nil {
			h.groupDelivery.set(msgID, fp, "delivered")
			return "delivered"
		}
	}
	if _, ok := h.store.RelayPeer(fp); ok {
		if err := h.store.EnqueueRelayOutbox(fp, msgID, envJSON); err == nil {
			h.groupDelivery.set(msgID, fp, "queued")
			go h.flushOutboxFor(fp)
			return "queued"
		}
	}
	h.groupDelivery.set(msgID, fp, "failed")
	return "failed"
}

// onRelayStored 中继收下一条发件队列项时回调（queued → stored）。
func (h *Hub) onRelayStored(peer, msgID string) {
	h.groupDelivery.set(msgID, peer, "stored")
}

// onRelayGaveUp 一条发件队列项被放弃（对端中继材料没了）时回调（→ failed）。
func (h *Hub) onRelayGaveUp(peer, msgID string) {
	h.groupDelivery.set(msgID, peer, "failed")
}

// SendGroupRead 群已读回执：把 ids（我读过的、别人发的消息 ID）经群信封发给
// 其余在册成员。收方按发送者记账，发送者据此显示「已读 x/n」。幂等——重复
// 回执按 read_receipts 主键去重。群信封保障只有群成员可读，投中继也只见密文。
func (h *Hub) SendGroupRead(groupID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if !h.store.IsGroupMember(groupID, h.id.Fingerprint) {
		return nil // 已退出：没有可回执的对象
	}
	key, epoch, err := h.store.CurrentGroupKey(groupID)
	if err != nil {
		return err
	}
	seq, err := h.store.NextGroupSeq(groupID, h.id.Fingerprint)
	if err != nil {
		return err
	}
	payload := proto.GroupPayload{
		Type: "read", Read: ids,
		SenderFP:  h.id.Fingerprint,
		SenderPub: ed25519.PublicKey(h.id.PublicKey()),
		SenderDev: h.id.DeviceID,
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	env, err := cryptoenvelope.SealGroup(key, groupID, epoch, seq, plain, h.id.Sign)
	if err != nil {
		return err
	}
	envJSON, err := json.Marshal(env)
	if err != nil {
		return err
	}
	ackID := "read-" + envelopeDigest(envJSON) // 回执没有消息 ID，用信封摘要派生对账键
	for _, member := range h.store.GroupMembers(groupID) {
		if member.FP == h.id.Fingerprint || member.State != "member" {
			continue
		}
		h.deliverGroupEnvelope(member.FP, ackID, envJSON)
	}
	return nil
}

// ---- Hub：群消息接收 ----

// recvGroupEnvelope 受理一份群密文信封（直连透传与中继邮箱两条路汇到这里）：
// 验签 → 验 AEAD（逐代试密钥）→ 验成员 → 去重 → 短事务落库。任何一步失败
// 都只丢弃这一条，不影响会话；「暂时解不开」（新世代密文先于状态帧到达）
// 时暂存重试，等状态帧落地后再试。
func (h *Hub) recvGroupEnvelope(envJSON []byte, env *cryptoenvelope.Envelope) {
	if env.Mode != cryptoenvelope.ModeGroup || !IsGroupID(env.SID) {
		return // 不是群信封：丢弃
	}
	groupID := env.SID
	if _, ok := h.store.GroupMeta(groupID); !ok {
		return // 未知群（没被邀请过）：丢弃
	}
	if !h.store.IsGroupMember(groupID, h.id.Fingerprint) {
		return // 已退出/被移出：不再受理该群消息
	}
	payload, usedEpoch, err := h.openGroupEnvelope(groupID, env)
	if err != nil {
		h.stashGroupEnvelope(envJSON, env)
		return
	}
	h.applyGroupPayload(groupID, payload, usedEpoch, env.Seq, envelopeDigest(envJSON))
}

// openGroupEnvelope 逐代试群密钥解开信封并验发送者签名。签名验证要求明文里
// 自报的公钥 SHA-256 == 自报指纹（自证），且发送者必须还在册——被移除成员
// 用旧世代密钥发的消息在这一步被拒。
func (h *Hub) openGroupEnvelope(groupID string, env *cryptoenvelope.Envelope) (*proto.GroupPayload, uint32, error) {
	keys := h.store.GroupEpochKeys(groupID)
	if len(keys) == 0 {
		return nil, 0, errors.New("没有群密钥")
	}
	for _, k := range keys {
		verify := func(plain, sig []byte) bool {
			var p proto.GroupPayload
			if json.Unmarshal(plain, &p) != nil {
				return false
			}
			if len(p.SenderPub) != ed25519.PublicKeySize {
				return false
			}
			sum := sha256.Sum256(p.SenderPub)
			if hex.EncodeToString(sum[:]) != p.SenderFP {
				return false // 公钥与自报指纹不符
			}
			if !h.store.IsGroupMember(groupID, p.SenderFP) {
				return false // 发送者已退出/被移出
			}
			return ed25519.Verify(ed25519.PublicKey(p.SenderPub),
				cryptoenvelope.GroupSigningBytes(groupID, k.Epoch, env.Seq, plain), sig)
		}
		plain, err := cryptoenvelope.OpenGroup(k.Key, groupID, k.Epoch, env, verify)
		if err == nil {
			payload := &proto.GroupPayload{}
			if json.Unmarshal(plain, payload) != nil {
				return nil, 0, errors.New("群负载解析失败")
			}
			return payload, k.Epoch, nil
		}
	}
	return nil, 0, errors.New("各世代群密钥都解不开这封密文")
}

// applyGroupPayload 受理一条群负载：text=消息（短事务去重落库 + 推进去重窗口，
// 成功才算受理，中继路径此时才 ack）；read=已读回执（记 read_receipts）。
func (h *Hub) applyGroupPayload(groupID string, payload *proto.GroupPayload, epoch uint32, seq uint64, digest string) {
	switch payload.Type {
	case "text":
		if payload.ID == "" || strings.TrimSpace(payload.Text) == "" {
			return
		}
		m := Msg{
			ID: payload.ID, Dir: "in", Kind: "text", Text: payload.Text,
			At:       time.Now().Format(time.RFC3339),
			SenderFP: payload.SenderFP, SenderDeviceID: payload.SenderDev, GroupEpoch: int(epoch),
		}
		dup, err := h.store.commitGroupInbound(groupID, m, digest, seq)
		if err != nil {
			h.notice("群消息落库失败：" + err.Error())
			return
		}
		if dup {
			return // 重复投递：幂等丢弃
		}
		if h.OnMsg != nil {
			h.OnMsg(MsgEvent{FP: groupID, Msg: m})
		}
	case "read":
		if err := h.store.SaveGroupRead(groupID, payload.SenderFP, payload.Read); err != nil {
			h.notice("群已读回执落库失败：" + err.Error())
			return
		}
		if h.OnRead != nil && len(payload.Read) > 0 {
			h.OnRead(groupID, payload.Read)
		}
	}
}

// envelopeDigest 是信封原文摘要（中继 at-least-once 重复投递的去重键）。
func envelopeDigest(envJSON []byte) string {
	sum := sha256.Sum256(envJSON)
	return hex.EncodeToString(sum[:])
}

// stashGroupEnvelope 暂存一封暂时解不开的群信封（等状态帧落地后重试）。
func (h *Hub) stashGroupEnvelope(envJSON []byte, env *cryptoenvelope.Envelope) {
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	digest := envelopeDigest(envJSON)
	if h.groupStash == nil {
		h.groupStash = map[string]*groupStashEntry{}
	}
	if e, ok := h.groupStash[digest]; ok {
		e.at = time.Now() // 已在暂存：只刷新时间等下一轮重试
		return
	}
	for len(h.groupStash) >= groupStashMax {
		for k := range h.groupStash {
			delete(h.groupStash, k) // 满了就逐出一封，保持有界
			break
		}
	}
	h.groupStash[digest] = &groupStashEntry{envJSON: envJSON, env: *env, at: time.Now()}
}

// retryStashedGroups 在群状态落地（可能带新世代密钥）后重试暂存的群信封。
// 重试仍解不开的继续暂存（等更晚的状态帧），超过时限后丢弃。
func (h *Hub) retryStashedGroups() {
	h.relayMu.Lock()
	if len(h.groupStash) == 0 {
		h.relayMu.Unlock()
		return
	}
	pending := make([]*groupStashEntry, 0, len(h.groupStash))
	for k, v := range h.groupStash {
		delete(h.groupStash, k) // 先取走：成功的不再放回，失败的由 stash 放回
		if time.Since(v.at) < groupStashTTL {
			pending = append(pending, v)
		}
	}
	h.relayMu.Unlock()
	for _, e := range pending {
		h.recvGroupEnvelope(e.envJSON, &e.env)
	}
}

// recvGroupState 受理一份群状态帧（直连会话信封或 ECIES 离线信封里来）。
// 信任边界：信道已认证发送者（会话证书指纹 / ECIES 验签）。受理规则：
//   - 未知群：必须是「创建者拉我入群」，且我在成员快照里是在册成员；
//   - 已知群：创建者发的全量状态可信（成员/密钥/改名/ownerless），带严格
//     递增 revision——乱序/重复的旧状态不应用，防止成员表与密钥回滚；
//     普通成员只可信它「自报退出」：本地快照里把它标记 left，其余照本地
//     原样（不用它的快照，防止伪造退出帧抹掉别人）。
func (h *Hub) recvGroupState(senderFP string, f *proto.Frame) {
	if f.Type != proto.TypeGroupState || !IsGroupID(f.GroupID) || len(f.GroupMembers) == 0 {
		return
	}
	meta, known := h.store.GroupMeta(f.GroupID)
	if !known {
		if senderFP != f.GroupCreator {
			return // 未知群的合法介绍人只有创建者
		}
		meIn := false
		for _, m := range f.GroupMembers {
			if m.FP == h.id.Fingerprint && m.State == "member" {
				meIn = true
			}
		}
		if !meIn {
			return // 没拉我进群却发给我：丢弃
		}
		if len(f.GroupKey) != 32 || f.GroupEpoch == 0 {
			return // 入群状态必须带初始密钥
		}
		newMeta := GroupMeta{
			ID: f.GroupID, Title: f.GroupTitle, Creator: f.GroupCreator,
			Ownerless: f.GroupOwnerless, Revision: f.GroupRevision, Epoch: f.GroupEpoch,
		}
		if err := h.store.SaveGroupState(newMeta, f.GroupMembers, f.GroupKey); err != nil {
			h.notice("入群状态落库失败：" + err.Error())
			return
		}
		h.notice(fmt.Sprintf("你被 %s 邀请加入群「%s」", h.peerDisplayName(senderFP), f.GroupTitle))
		h.groupEvent(f.GroupID)
		h.retryStashedGroups()
		return
	}
	if senderFP == meta.Creator && !meta.Ownerless {
		// 创建者的全量状态（ownerless 后创建者身份不再有管理语义）。
		if f.GroupRevision <= meta.Revision {
			return // 重试/乱序的旧状态：不应用，防止成员表与密钥回滚
		}
		newMeta := GroupMeta{
			ID: f.GroupID, Title: meta.Title, Creator: meta.Creator,
			Ownerless: f.GroupOwnerless, Revision: f.GroupRevision, Epoch: meta.Epoch,
		}
		if f.GroupTitle != "" {
			newMeta.Title = f.GroupTitle
		}
		var key []byte
		if len(f.GroupKey) == 32 && f.GroupEpoch > 0 {
			newMeta.Epoch = f.GroupEpoch
			key = f.GroupKey
		}
		if err := h.store.SaveGroupState(newMeta, f.GroupMembers, key); err != nil {
			h.notice("群状态落库失败：" + err.Error())
			return
		}
		if f.GroupOwnerless && !meta.Ownerless {
			h.notice(fmt.Sprintf("群「%s」的创建者已退出：群仍在，邀请/移除/改名暂停", meta.Title))
		}
		h.groupEvent(f.GroupID)
		h.retryStashedGroups()
		return
	}
	// 普通成员（含 ownerless 群的所有发送者）：只受理「它自报退出」。
	if m, ok := h.store.GroupMember(f.GroupID, senderFP); !ok || m.State != "member" {
		return
	}
	if !memberSelfLeaving(f, senderFP) {
		return
	}
	members := h.store.GroupMembers(f.GroupID)
	for i := range members {
		if members[i].FP == senderFP {
			members[i].State = "left"
		}
	}
	// 退出公告不改 revision（revision 只由创建者推进；否则多写者并发错位，
	// 创建者后续状态帧会被误判成旧状态）。
	if err := h.store.SaveGroupState(meta, members, nil); err != nil {
		h.notice("群成员退出公告落库失败：" + err.Error())
		return
	}
	h.notice(fmt.Sprintf("成员 %s 退出了群「%s」", h.peerDisplayName(senderFP), meta.Title))
	h.groupEvent(f.GroupID)
	// 创建者收到成员退出：轮换群密钥并给留下的成员重发状态（成员变更轮换
	// 世代；退出者保留旧世代密钥，此后收不到新消息）。
	if meta.Creator == h.id.Fingerprint && !meta.Ownerless {
		h.rotateAfterLeave(f.GroupID)
	}
}

// memberSelfLeaving 判断一份状态帧是不是「发送者自报退出」：成员表里发送者
// 标为 left，且不带密钥（密钥分发是创建者的管理语义，成员携带密钥的帧
// 形状上就不可能是纯退出公告）。标题与 ownerless 不参与判断——ownerless
// 群里每份帧都如实带着 ownerless=true，退出公告也一样；而成员帧里除了
// 「发送者 left」以外什么都不会应用，其它字段带了也影响不了本地。
func memberSelfLeaving(f *proto.Frame, senderFP string) bool {
	if len(f.GroupKey) != 0 {
		return false
	}
	for _, m := range f.GroupMembers {
		if m.FP == senderFP {
			return m.State == "left"
		}
	}
	return false
}

// rotateAfterLeave 创建者处理完成员退出后的世代轮换与状态重发。
func (h *Hub) rotateAfterLeave(groupID string) {
	meta, ok := h.store.GroupMeta(groupID)
	if !ok || meta.Ownerless || meta.Creator != h.id.Fingerprint {
		return
	}
	epoch, key, err := h.store.RotateGroupKey(groupID)
	if err != nil {
		return
	}
	nextMeta := meta
	nextMeta.Epoch = epoch
	nextMeta.Revision = meta.Revision + 1
	if err := h.store.SaveGroupState(nextMeta, h.store.GroupMembers(groupID), key); err != nil {
		return
	}
	frame, err := h.buildGroupStateFrame(groupID, key)
	if err != nil {
		return
	}
	h.distributeGroupState(groupID, frame)
	h.groupEvent(groupID)
}

// sealOfflineTo 把一段明文（群状态帧 JSON）用 ECIES 密封给一个联系人（目标：
// 其缓存的已验签 bundle）。中继只见密文。
func (h *Hub) sealOfflineTo(fp string, plain []byte) ([]byte, error) {
	peer, ok := h.store.RelayPeer(fp)
	if !ok {
		return nil, errors.New("没有对方的中继收件地址或加密材料")
	}
	var bundle cryptoenvelope.Bundle
	if err := json.Unmarshal(peer.Bundle, &bundle); err != nil {
		return nil, errors.New("对方密钥 bundle 无法解析")
	}
	env, err := cryptoenvelope.SealECIES(bundle, h.id.Fingerprint, h.id.DeviceID, fp, peer.DeviceID, plain, h.id.Sign)
	if err != nil {
		return nil, err
	}
	return json.Marshal(env)
}
