// xfer.go —— 传输任务表：断点续传的持久化状态。
//
// 一次传输（单个文件或整个文件夹）在**开始时就落一条任务**，正常完成时删掉；
// 连接中断 / 进程退出留下任务，重连握手后双方交换任务表（`xfer` 帧），
// 发送方据此自动续传，接收方据 ID 认领原来的落盘路径（不另存、不丢进度）。
//
// 关键点：续传必须沿用**同一个传输 ID**。接收方靠它把这次 begin/offer 认回
// 上次的落盘目录；发送方靠它和接收方报上来的「未完成任务 ID 列表」对账。
package chat

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"birdnet/internal/proto"
)

// Xfer 是一条未完成的传输任务。
type Xfer struct {
	ID    string `json:"id"`    // 传输 ID（文件夹为 FolderID，单个文件为文件 ID）
	Dir   string `json:"dir"`   // "in" 本机在收 / "out" 本机在发
	Kind  string `json:"kind"`  // "file" / "folder"
	Peer  string `json:"peer"`  // 对端指纹
	Name  string `json:"name"`  // 文件夹名 / 文件名（展示用）
	Path  string `json:"path"`  // out: 本地源路径；in: 落盘路径（文件夹为根目录）
	Size  int64  `json:"size"`  // 总字节数
	At    string `json:"at"`    // RFC3339，创建时间（用于过期清理）
	Route string `json:"route"` // "" 普通传输 / "share" 分享驱动的传输（transfers.route，v2 预留列）
	// ShareID 非空表示这条任务属于哪个分享（transfers.share_id，v2 预留列）。
	// 分享驱动的任务据此与本机分享下载状态机对账；普通传输为空。
	ShareID string `json:"shareId,omitempty"`
}

// RouteShare 标记一条任务由分享下载驱动：不参与握手后的自动续传交换
// （announceXfers 不报、handleXfer 不续）——分享下载只在接收方点击
// 「下载 / 继续下载」、显式发出 share-request 后才开始。
const RouteShare = "share"

// xferTTL 是任务表的保留时长：超过这么久还没完成的（对端可能早就不在了）
// 在启动时清掉，避免任务表和半成品无限堆积。
const xferTTL = 7 * 24 * time.Hour

// Xfers 返回全部未完成任务。
func (s *Store) Xfers() []Xfer {
	rows, err := s.db.Query(`SELECT id, dir, kind, peer, name, path, size, at, route, share_id FROM transfers`)
	if err != nil {
		log.Printf("读取传输任务失败: %v", err)
		return nil
	}
	defer rows.Close()
	var out []Xfer
	for rows.Next() {
		var t Xfer
		if err := rows.Scan(&t.ID, &t.Dir, &t.Kind, &t.Peer, &t.Name, &t.Path, &t.Size, &t.At, &t.Route, &t.ShareID); err != nil {
			continue
		}
		out = append(out, t)
	}
	return out
}

// XferByID 按传输 ID 查任务。
func (s *Store) XferByID(id string) (Xfer, bool) {
	if id == "" {
		return Xfer{}, false
	}
	var t Xfer
	err := s.db.QueryRow(`SELECT id, dir, kind, peer, name, path, size, at, route, share_id FROM transfers WHERE id = ?`, id).
		Scan(&t.ID, &t.Dir, &t.Kind, &t.Peer, &t.Name, &t.Path, &t.Size, &t.At, &t.Route, &t.ShareID)
	if err != nil {
		return Xfer{}, false
	}
	return t, true
}

// SaveXfer 新增或更新一条任务（同 ID 覆盖）。单条 UPSERT，不再原子替换整表。
func (s *Store) SaveXfer(t Xfer) {
	if t.ID == "" {
		return
	}
	if t.At == "" {
		t.At = time.Now().Format(time.RFC3339)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO transfers(id, dir, kind, peer, name, path, size, at, route, share_id)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			dir = excluded.dir,
			kind = excluded.kind,
			peer = excluded.peer,
			name = excluded.name,
			path = excluded.path,
			size = excluded.size,
			at = excluded.at,
			route = excluded.route,
			share_id = excluded.share_id`,
		t.ID, t.Dir, t.Kind, t.Peer, t.Name, t.Path, t.Size, t.At, t.Route, t.ShareID)
	if err != nil {
		log.Printf("保存传输任务失败: %v", err)
	}
}

// DropXfer 删除一条任务（完成后调用）。
func (s *Store) DropXfer(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM transfers WHERE id = ?`, id); err != nil {
		log.Printf("删除传输任务失败: %v", err)
	}
}

// XferIDs 返回某个方向、某个对端的未完成任务 ID（握手后发给对方）。
// 分享驱动的任务（route=share）不在此列：自动续传只服务普通传输，分享下载
// 只能由接收方点击「下载 / 继续下载」显式发起——重启后不自动开始用户
// 未启动过的分享下载（阶段 5 的硬性要求）。
func (s *Store) XferIDs(dir, peer string) []string {
	rows, err := s.db.Query(`SELECT id FROM transfers WHERE dir = ? AND peer = ? AND route = '' ORDER BY id`, dir, peer)
	if err != nil {
		log.Printf("读取传输任务 ID 失败: %v", err)
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// ---- Hub：握手后交换任务表并自动续传 ----

// announceXfers 握手完成后把「本机未接收完的任务 ID」告诉对端。
// 对端据此决定：列表里的续传，不在列表里的判为已完成（清掉自己的任务）。
// 空列表也要发——它是对端清理陈旧任务的依据。
func (s *session) announceXfers() {
	ids := s.hub.store.XferIDs("in", s.fp)
	if ids == nil {
		ids = []string{}
	}
	_ = s.write(&proto.Frame{Type: proto.TypeXfer, Action: "state", Xfers: ids})
}

// handleXfer 处理对端报来的任务表：交集续传，剩下的判为对端已完成。
// 在 readLoop 上调用，续传必须另起 goroutine（否则等应答会读不到帧而卡死）。
func (s *session) handleXfer(f *proto.Frame) {
	if f.Action != "state" {
		return
	}
	have := make(map[string]bool, len(f.Xfers))
	for _, id := range f.Xfers {
		have[id] = true
	}
	var todo []Xfer
	for _, t := range s.hub.store.Xfers() {
		if t.Dir != "out" || t.Peer != s.fp {
			continue
		}
		if t.Route == RouteShare {
			// 分享驱动的发送任务由接收方的 share-request 驱动，不走自动续传。
			continue
		}
		if have[t.ID] {
			todo = append(todo, t)
			continue
		}
		// 对端没有这个任务：要么已经收完（folder/end 后它删了记录），
		// 要么根本没开始（begin 被拒/没到）。两种情况都不该重发。
		s.hub.store.DropXfer(t.ID)
	}
	if len(todo) > 0 {
		go s.hub.resumeBatch(s.fp, todo)
	}
}

// resumeBatch 依次续传一批任务（同一对端串行，避免多个任务抢带宽）。
func (h *Hub) resumeBatch(fp string, tasks []Xfer) {
	h.resumeMu.Lock()
	if h.resuming[fp] {
		h.resumeMu.Unlock()
		return
	}
	h.resuming[fp] = true
	h.resumeMu.Unlock()
	defer func() {
		h.resumeMu.Lock()
		delete(h.resuming, fp)
		h.resumeMu.Unlock()
	}()

	for _, t := range tasks {
		if h.sessionOf(fp) == nil {
			return // 中途掉线：任务留着，下次重连再来
		}
		if err := h.resumeTransfer(t); err != nil {
			h.notice(fmt.Sprintf("续传「%s」失败：%v", t.Name, err))
		}
	}
}

// resumeTransfer 续传一条任务：沿用原 ID 重走一遍发送流程。
func (h *Hub) resumeTransfer(t Xfer) error {
	s := h.sessionOf(t.Peer)
	if s == nil {
		return errors.New("对方不在线")
	}
	st, err := os.Stat(t.Path)
	if err != nil {
		h.store.DropXfer(t.ID)
		return errors.New("源文件已不存在")
	}
	h.notice(fmt.Sprintf("继续发送「%s」（上次中断）", t.Name))
	switch {
	case t.Kind == "folder" && st.IsDir():
		return h.sendFolderRun(s, t.Peer, t.Path, t.Name, t.ID, "")
	case t.Kind == "file" && st.Mode().IsRegular():
		return h.sendPathRun(s, t.Peer, t.Path, t.Name, st, t.ID, "")
	}
	h.store.DropXfer(t.ID)
	return errors.New("源文件类型已变化")
}

// dirBytes 统计目录里现有文件的总字节数：续传时用来算「还差多少」，
// 让空间预检按缺口而不是按总量判断（已收部分不重复占空间）。
func dirBytes(root string) int64 {
	var sum int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if st, err := d.Info(); err == nil && st.Mode().IsRegular() {
			sum += st.Size()
		}
		return nil
	})
	return sum
}
