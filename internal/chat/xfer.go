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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"birdnet/internal/proto"
)

// Xfer 是一条未完成的传输任务。
type Xfer struct {
	ID   string `json:"id"`   // 传输 ID（文件夹为 FolderID，单个文件为文件 ID）
	Dir  string `json:"dir"`  // "in" 本机在收 / "out" 本机在发
	Kind string `json:"kind"` // "file" / "folder"
	Peer string `json:"peer"` // 对端指纹
	Name string `json:"name"` // 文件夹名 / 文件名（展示用）
	Path string `json:"path"` // out: 本地源路径；in: 落盘路径（文件夹为根目录）
	Size int64  `json:"size"` // 总字节数
	At   string `json:"at"`   // RFC3339，创建时间（用于过期清理）
}

// xferTTL 是任务表的保留时长：超过这么久还没完成的（对端可能早就不在了）
// 在启动时清掉，避免任务表和半成品无限堆积。
const xferTTL = 7 * 24 * time.Hour

func (s *Store) xferPath() string { return filepath.Join(s.base, "transfers.json") }

// loadXfers 读取 transfers.json，并清掉过期任务。
func (s *Store) loadXfers() {
	data, err := os.ReadFile(s.xferPath())
	if err != nil {
		return
	}
	var all []Xfer
	if json.Unmarshal(data, &all) != nil {
		return
	}
	now := time.Now()
	kept := all[:0]
	for _, t := range all {
		if at, err := time.Parse(time.RFC3339, t.At); err == nil && now.Sub(at) > xferTTL {
			continue
		}
		kept = append(kept, t)
	}
	s.xfers = kept
	if len(kept) != len(all) {
		s.mu.Lock()
		_ = s.writeXfersLocked()
		s.mu.Unlock()
	}
}

// writeXfersLocked 落盘任务表（调用方持有 s.mu）。
func (s *Store) writeXfersLocked() error {
	data, err := json.MarshalIndent(s.xfers, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.xferPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.xferPath())
}

// Xfers 返回全部未完成任务（拷贝）。
func (s *Store) Xfers() []Xfer {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Xfer, len(s.xfers))
	copy(out, s.xfers)
	return out
}

// XferByID 按传输 ID 查任务。
func (s *Store) XferByID(id string) (Xfer, bool) {
	if id == "" {
		return Xfer{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.xfers {
		if t.ID == id {
			return t, true
		}
	}
	return Xfer{}, false
}

// SaveXfer 新增或更新一条任务（同 ID 覆盖）。
func (s *Store) SaveXfer(t Xfer) {
	if t.ID == "" {
		return
	}
	if t.At == "" {
		t.At = time.Now().Format(time.RFC3339)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.xfers {
		if s.xfers[i].ID == t.ID {
			s.xfers[i] = t
			_ = s.writeXfersLocked()
			return
		}
	}
	s.xfers = append(s.xfers, t)
	_ = s.writeXfersLocked()
}

// DropXfer 删除一条任务（完成后调用）。
func (s *Store) DropXfer(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.xfers {
		if s.xfers[i].ID != id {
			continue
		}
		s.xfers = append(s.xfers[:i], s.xfers[i+1:]...)
		_ = s.writeXfersLocked()
		return
	}
}

// XferIDs 返回某个方向、某个对端的未完成任务 ID（握手后发给对方）。
func (s *Store) XferIDs(dir, peer string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, t := range s.xfers {
		if t.Dir == dir && t.Peer == peer {
			out = append(out, t.ID)
		}
	}
	sort.Strings(out)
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
		return h.sendFolderRun(s, t.Peer, t.Path, t.Name, t.ID)
	case t.Kind == "file" && st.Mode().IsRegular():
		return h.sendPathRun(s, t.Peer, t.Path, t.Name, st, t.ID)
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
