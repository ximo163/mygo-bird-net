// share.go —— 按需分享（阶段 5）：分享卡 → 接收方主动下载。
//
// 与「推送即传」的区别：发送方生成分享卡（TypeShare card）并持久化 manifest
// （shares 表）后**只广播一张卡**——接收方点「下载 / 继续下载」之前，线上没有
// 任何文件与分块。接收方点击后发出下载请求（share/request），发送方校验
// 「这个分享确实发给这个请求者」后，用**按接收者派生的传输 ID**（shareID 与
// 接收者指纹的哈希）走既有的 file/folder 传输机制续力搬运；帧上带 ShareID，
// 接收方据此把任务记成 route=share——不参与握手后的自动续传交换，重启后只
// 显示「继续下载」，绝不自动开始用户没启动过的传输。
//
// 发送方的两种模式（每次分享必须显式选择，见界面 share 弹窗）：
//   - copy（复制分享）：先把源快照到 downloads/BirdNetShares/<shareID>/，
//     之后的下载都从快照出，原文件随便动；代价是额外占用一份磁盘。
//   - link（原地链接）：不复制，直接以原路径为源；每次都要提醒——发送方
//     必须在线，且源被移动/修改/删除后分享失效（下载请求会被拒绝）。
//     文件夹在 Windows 上由 internal/sharemark 打上资源管理器图标标记。
//
// 发送者的绝对路径永远不出现在任何帧里：线上只有名称、大小与 ID。
package chat

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"birdnet/internal/proto"
	"birdnet/internal/sharemark"
)

// ---- 常量 ----

// 分享的两种来源模式（shares.mode）。
const (
	ShareModeCopy = "copy"
	ShareModeLink = "link"
)

// 分享下载的状态机（share_downloads.state）：
// "" 未下载（卡片显示 下载）→ active 用户已启动（下载中 / 重启后显示
// 继续下载）→ done 已完成（已下载）；canceled 表示分享被发送方取消。
const (
	ShareStateActive   = "active"
	ShareStateDone     = "done"
	ShareStateCanceled = "canceled"
)

// TypeShare 帧的 Action 取值。
const (
	shareActionCard    = "card"    // 发送方广播分享卡
	shareActionRequest = "request" // 接收方请求下载
	shareActionReject  = "reject"  // 发送方拒绝请求（分享不在/源失效）
	shareActionCancel  = "cancel"  // 发送方取消分享
)

// shareRootName 是复制分享快照的根目录名（在下载目录下）。
const shareRootName = "BirdNetShares"

// ShareMarkError 是原地链接文件夹的标记失败：界面用 errors.As 识别它，
// 弹「仍要继续吗」征得用户明确同意后以 allowMarkFail=true 重试同一调用；
// 除此之外的标记失败不该被静默放过。
type ShareMarkError struct{ Err error }

func (e *ShareMarkError) Error() string { return "标记分享文件夹失败：" + e.Err.Error() }
func (e *ShareMarkError) Unwrap() error { return e.Err }

// ---- 持久化：shares（发送者 manifest）----

// Share 是一条分享的本地 manifest。Path 只存发送者本地（copy 指向快照，
// link 指向原路径），绝不上线。
type Share struct {
	ID        string `json:"id"`
	Peer      string `json:"peer"` // 接收方指纹
	Kind      string `json:"kind"` // "file" / "folder"
	Name      string `json:"name"`
	Path      string `json:"path"` // 本地源路径（快照或原路径）
	Mode      string `json:"mode"` // copy / link
	Size      int64  `json:"size"`
	CreatedAt string `json:"createdAt"` // RFC3339
}

// SaveShare 新增或更新一条分享 manifest（同 ID 覆盖）。
func (s *Store) SaveShare(sh Share) {
	if sh.ID == "" {
		return
	}
	if sh.CreatedAt == "" {
		sh.CreatedAt = time.Now().Format(time.RFC3339)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`INSERT INTO shares(id, peer, kind, name, path, mode, size, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			peer = excluded.peer,
			kind = excluded.kind,
			name = excluded.name,
			path = excluded.path,
			mode = excluded.mode,
			size = excluded.size,
			created_at = excluded.created_at`,
		sh.ID, sh.Peer, sh.Kind, sh.Name, sh.Path, sh.Mode, sh.Size, sh.CreatedAt); err != nil {
		log.Printf("保存分享失败: %v", err)
	}
}

// ShareByID 查一条分享。
func (s *Store) ShareByID(id string) (Share, bool) {
	var sh Share
	err := s.db.QueryRow(`SELECT id, peer, kind, name, path, mode, size, created_at FROM shares WHERE id = ?`, id).
		Scan(&sh.ID, &sh.Peer, &sh.Kind, &sh.Name, &sh.Path, &sh.Mode, &sh.Size, &sh.CreatedAt)
	if err != nil {
		return Share{}, false
	}
	return sh, true
}

// SharesByPeer 返回发给某个联系人的全部分享（按创建时间正序），界面据此
// 渲染自己发出的分享卡（原地链接的「直链共享中」徽章与取消入口）。
func (s *Store) SharesByPeer(fp string) []Share {
	rows, err := s.db.Query(`SELECT id, peer, kind, name, path, mode, size, created_at
		FROM shares WHERE peer = ? ORDER BY created_at`, fp)
	if err != nil {
		log.Printf("读取分享失败: %v", err)
		return nil
	}
	defer rows.Close()
	var out []Share
	for rows.Next() {
		var sh Share
		if err := rows.Scan(&sh.ID, &sh.Peer, &sh.Kind, &sh.Name, &sh.Path, &sh.Mode, &sh.Size, &sh.CreatedAt); err != nil {
			continue
		}
		out = append(out, sh)
	}
	return out
}

// DeleteShare 删除一条分享 manifest（取消分享时调用）。
func (s *Store) DeleteShare(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM shares WHERE id = ?`, id); err != nil {
		log.Printf("删除分享失败: %v", err)
	}
}

// ---- 持久化：share_downloads（接收方状态机）----

// ShareDownload 是接收方对一个分享的下载状态。
type ShareDownload struct {
	ShareID   string
	Peer      string // 发送方指纹
	State     string // '' / active / done / canceled
	Path      string // done 时的落盘位置
	UpdatedAt string
}

// SetShareDownload upsert 一条下载状态（时间戳自动刷新）。
func (s *Store) SetShareDownload(shareID, peer, state, path string) {
	if shareID == "" || peer == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`INSERT INTO share_downloads(share_id, peer, state, path, updated_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(share_id, peer) DO UPDATE SET
			state = excluded.state,
			path = excluded.path,
			updated_at = excluded.updated_at`,
		shareID, peer, state, path, time.Now().Format(time.RFC3339)); err != nil {
		log.Printf("保存分享下载状态失败: %v", err)
	}
}

// SetShareDone 标记一个分享下载完成并记录落盘位置。
func (s *Store) SetShareDone(shareID, peer, path string) {
	s.SetShareDownload(shareID, peer, ShareStateDone, path)
}

// ShareDownloadState 查一条下载状态。
func (s *Store) ShareDownloadState(shareID, peer string) (ShareDownload, bool) {
	var dl ShareDownload
	err := s.db.QueryRow(`SELECT share_id, peer, state, path, updated_at FROM share_downloads
		WHERE share_id = ? AND peer = ?`, shareID, peer).
		Scan(&dl.ShareID, &dl.Peer, &dl.State, &dl.Path, &dl.UpdatedAt)
	if err != nil {
		return ShareDownload{}, false
	}
	return dl, true
}

// ShareDownloadsByPeer 返回与某个联系人的全部下载状态（key: 分享 ID），
// 界面打开会话时一次取回，逐帧渲染时不再查库。
func (s *Store) ShareDownloadsByPeer(peer string) map[string]ShareDownload {
	rows, err := s.db.Query(`SELECT share_id, peer, state, path, updated_at FROM share_downloads WHERE peer = ?`, peer)
	if err != nil {
		log.Printf("读取分享下载状态失败: %v", err)
		return nil
	}
	defer rows.Close()
	out := map[string]ShareDownload{}
	for rows.Next() {
		var dl ShareDownload
		if err := rows.Scan(&dl.ShareID, &dl.Peer, &dl.State, &dl.Path, &dl.UpdatedAt); err != nil {
			continue
		}
		out[dl.ShareID] = dl
	}
	return out
}

// ---- 持久化：share_marks（原地链接标记的 journal，sharemark.Journal 实现）----

// Store 实现内部标记账本：original 记 desktop.ini 的原始内容（NULL 表示
// 动手前没有这个文件）、attrs 原始属性、refs 引用计数（同一目录被多个
// 分享共享时，全部取消后才真正恢复）。
var _ sharemark.Journal = (*Store)(nil)

// LoadMark 读一条标记账。
func (s *Store) LoadMark(path string) ([]byte, uint32, int, bool) {
	var original []byte
	var attrs, refs int
	err := s.db.QueryRow(`SELECT original, attrs, refs FROM share_marks WHERE path = ?`, path).
		Scan(&original, &attrs, &refs)
	if err != nil {
		return nil, 0, 0, false
	}
	return original, uint32(attrs), refs, true
}

// SaveMark 写一条标记账。
func (s *Store) SaveMark(path string, original []byte, attrs uint32, refs int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO share_marks(path, original, attrs, refs, created_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			original = excluded.original,
			attrs = excluded.attrs,
			refs = excluded.refs`,
		path, original, int(attrs), refs, time.Now().Format(time.RFC3339))
	return err
}

// DropMark 删一条标记账（恢复完成后调用）。
func (s *Store) DropMark(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM share_marks WHERE path = ?`, path)
	return err
}

// ---- 传输 ID 派生 ----

// shareXferID 由分享 ID 与接收者指纹派生传输 ID：同一个分享发给不同的人，
// 各自拿到互不相同且跨重启稳定的 ID——发送方与接收方都能独立算出同一个
// 值（接收方用本机指纹，发送方用会话对方指纹），续传沿用原 ID。
func shareXferID(shareID, recipient string) string {
	sum := sha256.Sum256([]byte("birdnet-share/" + shareID + "/" + recipient))
	return hex.EncodeToString(sum[:12])
}

// ---- Hub：创建 / 下载 / 取消 ----

// CreateShare 生成分享：按模式准备源（copy 先快照、link 给文件夹打标记），
// 持久化 manifest 并广播分享卡。对方必须在线（分享卡走直连密文会话，中继
// 不代传分享帧）；卡发出之前接收方没有任何文件与分块。
//
// 文件夹原地链接的标记失败不静默：allowMarkFail=false 时返回错误由界面
// 征求用户「仍要继续吗」；用户明确选择继续后以 true 重试同一调用。
func (h *Hub) CreateShare(fp, path, mode string, allowMarkFail bool) (Share, error) {
	if mode != ShareModeCopy && mode != ShareModeLink {
		return Share{}, errors.New("分享模式无效")
	}
	s := h.sessionOf(fp)
	if s == nil {
		return Share{}, errors.New("对方不在线，分享卡发不出去（原地链接的下载还需要你保持在线）")
	}
	trimmed := strings.TrimRight(path, `/\`)
	if trimmed == "" {
		return Share{}, errors.New("路径无效")
	}
	st, err := os.Stat(trimmed)
	if err != nil {
		return Share{}, err
	}
	kind, name := "file", safeFileName(filepathBase(trimmed), "未命名")
	if st.IsDir() {
		kind, name = "folder", safeFileName(filepathBase(trimmed), "文件夹")
	}
	id := newID()
	src, size := trimmed, st.Size()
	if kind == "folder" {
		size = dirBytes(trimmed)
	}
	if mode == ShareModeCopy {
		// 复制分享：先做空间预检（复用传输的同一套判定），再快照。
		if !spaceEnough(h.store.DownloadsDir(), size) {
			return Share{}, fmt.Errorf("磁盘空间不足：复制分享需要 %s（在下载目录做一份快照）", humanSize(size))
		}
		if src, size, err = h.copySnapshot(id, trimmed, st.IsDir()); err != nil {
			return Share{}, err
		}
	} else if kind == "folder" {
		if err := sharemark.Mark(trimmed, h.store, shareIconPath()); err != nil {
			if !allowMarkFail {
				return Share{}, &ShareMarkError{Err: err}
			}
			// 标记是 cosmetic：用户明确选择继续，分享照常建立，但必须让
			// 用户知道资源管理器里不会显示分享图标。
			h.notice(fmt.Sprintf("已按你的选择继续分享「%s」，但标记文件夹失败（资源管理器里不会显示分享图标）：%v", name, err))
		}
	}
	sh := Share{ID: id, Peer: fp, Kind: kind, Name: name, Path: src, Mode: mode, Size: size, CreatedAt: time.Now().Format(time.RFC3339)}
	h.store.SaveShare(sh)
	if err := s.write(&proto.Frame{
		Type: proto.TypeShare, ID: id, Action: shareActionCard,
		ShareKind: kind, Name: name, FileSize: size,
	}); err != nil {
		h.rollbackShare(sh)
		return Share{}, fmt.Errorf("分享卡发送失败：%w", err)
	}
	m := Msg{ID: id, Dir: "out", Kind: "share", Name: name, Size: size, ShareID: id, At: time.Now().Format(time.RFC3339)}
	h.store.AppendMsg(fp, m)
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: fp, Msg: m})
	}
	return sh, nil
}

// rollbackShare 分享卡没发出去（连接刚好断了）：清掉 manifest、快照或
// 标记，不留半成品。
func (h *Hub) rollbackShare(sh Share) {
	h.store.DeleteShare(sh.ID)
	if sh.Mode == ShareModeCopy {
		_ = os.RemoveAll(h.shareSnapshotRoot(sh.ID))
	} else if sh.Kind == "folder" {
		if err := sharemark.Unmark(sh.Path, h.store); err != nil {
			h.notice(fmt.Sprintf("回滚「%s」的链接标记失败：%v", sh.Name, err))
		}
	}
}

// shareSnapshotRoot 返回某个分享的快照目录（downloads/BirdNetShares/<shareID>）。
func (h *Hub) shareSnapshotRoot(shareID string) string {
	return filepath.Join(h.store.DownloadsDir(), shareRootName, shareID)
}

// CancelShare 取消一条分享：删除 manifest 与复制快照；原地链接的文件夹
// 同时取消标记（引用计数归零后恢复原始 desktop.ini 或删除 BirdNet 创建的
// 那份），并通知接收方把卡片置为 已取消。已完成的下载不受影响。
func (h *Hub) CancelShare(shareID string) error {
	sh, ok := h.store.ShareByID(shareID)
	if !ok {
		return errors.New("分享不存在或已取消")
	}
	if sh.Mode == ShareModeCopy {
		_ = os.RemoveAll(h.shareSnapshotRoot(sh.ID))
	} else if sh.Kind == "folder" {
		if err := sharemark.Unmark(sh.Path, h.store); err != nil {
			// 标记是 cosmetic：取消分享照常完成，但恢复失败必须让用户知道
			// （文件夹上可能还留着 BirdNet 的 desktop.ini，可手动删除）。
			h.notice(fmt.Sprintf("取消「%s」的链接标记失败（文件夹上的标记可能需要手动清理）：%v", sh.Name, err))
		}
	}
	h.store.DeleteShare(shareID)
	if s := h.sessionOf(sh.Peer); s != nil {
		_ = s.write(&proto.Frame{Type: proto.TypeShare, ID: shareID, Action: shareActionCancel})
	}
	return nil
}

// RequestShare 接收方显式发起（或重启后继续）一次分享下载：置 active 并向
// 发送方发出请求。真正的传输由发送方随后推来的 file/folder 帧驱动；完成由
// 接收端验收后置 done。同一次下载已在进行中时拒绝重复请求。
func (h *Hub) RequestShare(fp, shareID string) error {
	if dl, ok := h.store.ShareDownloadState(shareID, fp); ok {
		switch dl.State {
		case ShareStateDone:
			return errors.New("已经下载完成")
		case ShareStateCanceled:
			return errors.New("分享已被发送方取消")
		}
	}
	s := h.sessionOf(fp)
	if s == nil {
		return errors.New("对方不在线，稍后再试（原地链接需要发送方保持在线）")
	}
	xid := shareXferID(shareID, h.id.Fingerprint)
	if s.transferInFlight(xid) {
		return errors.New("正在下载中")
	}
	h.store.SetShareDownload(shareID, fp, ShareStateActive, "")
	return s.write(&proto.Frame{Type: proto.TypeShare, ID: shareID, Action: shareActionRequest})
}

// transferInFlight 判断某个传输 ID 是否正在本会话里收（文件夹看任务表，
// 单文件看分块表）——重复点击「下载 / 继续下载」的防抖。
func (s *session) transferInFlight(xid string) bool {
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	return s.recvDirs[xid] != nil || s.recvFiles[xid] != nil
}

// shareIconPath 返回资源管理器图标指向的本程序路径：desktop.ini 的
// IconResource 只在 Windows 上有意义，其它平台返回空（仅应用内徽章标记）。
func shareIconPath() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return exe
}

// copySnapshot 把源复制为分享快照：downloads/BirdNetShares/<shareID>/<名字>。
// 文件夹保留空目录与隐藏名、跳过符号链接等特殊文件——与 sendFolderRun 的
// 传输口径一致（传输本来就不会把它们带出去）。返回快照路径与总字节数；
// 失败时清掉半截快照。
func (h *Hub) copySnapshot(shareID, src string, isDir bool) (string, int64, error) {
	name := safeFileName(filepathBase(strings.TrimRight(src, `/\`)), "未命名")
	root := h.shareSnapshotRoot(shareID)
	dest := filepath.Join(root, name)
	if !isDir {
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", 0, err
		}
		size, err := copyFileTo(src, dest)
		if err != nil {
			_ = os.RemoveAll(root)
			return "", 0, err
		}
		return dest, size, nil
	}
	if err := copyTree(src, dest); err != nil {
		_ = os.RemoveAll(root)
		return "", 0, fmt.Errorf("复制分享快照失败: %w", err)
	}
	return dest, dirBytes(dest), nil
}

// copyTree 递归复制目录（含空目录，跳过符号链接等特殊文件）。
func copyTree(src, dest string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil // 符号链接等跳过，不把系统里别处的内容卷进快照
		}
		_, err = copyFileTo(p, target)
		return err
	})
}

// copyFileTo 复制单个文件（父目录按需创建），返回复制的字节数。
func copyFileTo(src, dst string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ---- 帧处理（handleFrame 里 case proto.TypeShare 分发到这里）----

// handleShare 处理按需分享帧。都在密文会话内到达，发送者身份已被认证；
// 每种 Action 再按各自语义校验（卡无需状态、请求要核 manifest、取消与
// 拒绝只影响本机的下载状态）。
func (s *session) handleShare(f *proto.Frame) {
	switch f.Action {
	case shareActionCard:
		s.hub.recvShareCard(s, f)
	case shareActionRequest:
		s.hub.serveShareRequest(s, f)
	case shareActionReject:
		s.hub.recvShareReject(s, f)
	case shareActionCancel:
		s.hub.recvShareCancel(s, f)
	}
}

// shareRequested 校验「本机确实主动请求过这个分享且尚未完成」——分享驱动
// 的 begin/offer 只有在用户点过 下载/继续下载 之后才被受理，杜绝对端凭空
// 推送伪装成分享下载的文件。
func (s *session) shareRequested(shareID string) bool {
	if shareID == "" {
		return false
	}
	dl, ok := s.hub.store.ShareDownloadState(shareID, s.fp)
	return ok && dl.State == ShareStateActive
}

// expectShareXfer 校验分享驱动帧的传输 ID 与本机派生值一致（shareID + 本机
// 指纹），防止对端把别人的分享传输挂到本机任务表里。
func (s *session) expectShareXfer(shareID, xferID string) bool {
	return shareID != "" && xferID == shareXferID(shareID, s.hub.id.Fingerprint)
}

// recvShareCard 收到分享卡：只落一条消息，磁盘上没有任何文件与分块。
// 消息 ID 用分享 ID——重复投递（对方重连重发等）按唯一索引只落一次。
func (h *Hub) recvShareCard(s *session, f *proto.Frame) {
	if f.ID == "" || (f.ShareKind != "file" && f.ShareKind != "folder") {
		return
	}
	m := Msg{
		ID: f.ID, Dir: "in", Kind: "share",
		Name: safeFileName(f.Name, "未命名分享"), Size: max(0, f.FileSize), ShareID: f.ID,
		At: time.Now().Format(time.RFC3339),
	}
	h.store.AppendMsg(s.fp, m)
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: s.fp, Msg: m})
	}
}

// serveShareRequest 发送方处理下载请求：核 manifest（存在且确属请求者）、
// 核源还在（原地链接的源被移动/删除即失效），然后按接收者派生的传输 ID
// 沿用既有 file/folder 发送机制。重活全部在 goroutine 里跑，不堵 readLoop。
func (h *Hub) serveShareRequest(s *session, f *proto.Frame) {
	if f.ID == "" {
		return
	}
	reject := func(reason string) {
		if reason == "" {
			reason = "对方拒绝了这个下载请求"
		}
		_ = s.write(&proto.Frame{Type: proto.TypeShare, ID: f.ID, Action: shareActionReject, Reason: reason})
	}
	share, ok := h.store.ShareByID(f.ID)
	if !ok || share.Peer != s.fp {
		reject("没有这个分享（可能已被取消）")
		return
	}
	st, err := os.Stat(share.Path)
	if err != nil {
		// copy 的快照不该丢（除非用户手动删了）；link 的源被移动/删除即失效。
		reason := "分享的源已不存在，分享已失效"
		if share.Mode == ShareModeLink {
			reason = "原地链接的源已被移动或删除，分享已失效"
		}
		h.notice(fmt.Sprintf("「%s」的下载请求被拒绝：%s", share.Name, reason))
		reject(reason)
		return
	}
	xid := shareXferID(share.ID, s.fp)
	h.shareMu.Lock()
	if h.shareServing[xid] {
		h.shareMu.Unlock()
		return // 已在为这次下载服务（接收方会看到没有任何动静后重试）
	}
	h.shareServing[xid] = true
	h.shareMu.Unlock()
	go func() {
		defer func() {
			h.shareMu.Lock()
			delete(h.shareServing, xid)
			h.shareMu.Unlock()
		}()
		var err error
		switch {
		case share.Kind == "folder" && st.IsDir():
			err = h.sendFolderRun(s, s.fp, share.Path, share.Name, xid, share.ID)
		case share.Kind == "file" && st.Mode().IsRegular():
			err = h.sendPathRun(s, s.fp, share.Path, share.Name, st, xid, share.ID)
		default:
			reject("分享的源类型已变化，分享已失效")
			return
		}
		if err != nil {
			h.notice(fmt.Sprintf("分享「%s」下载中断：%v（对方可稍后重新下载）", share.Name, err))
		}
	}()
}

// recvShareReject 下载请求被发送方拒绝：未完成的下载退回 未下载 状态（卡片
// 重新显示 下载），提示原因；已完成的下载不受影响。
func (h *Hub) recvShareReject(s *session, f *proto.Frame) {
	if f.ID == "" {
		return
	}
	dl, ok := h.store.ShareDownloadState(f.ID, s.fp)
	if !ok || dl.State != ShareStateActive {
		return
	}
	h.store.SetShareDownload(f.ID, s.fp, "", "")
	h.notifyShareCard(s, f.ID)
	reason := f.Reason
	if reason == "" {
		reason = "对方拒绝了这个下载请求"
	}
	h.notice(fmt.Sprintf("分享下载被拒绝：%s", reason))
}

// recvShareCancel 发送方取消了分享：未完成的下载标记为 已取消（卡片显示
// 已取消，不再提供下载入口）；已下载完成的不受影响。接收方从未点过下载
// 时没有状态行——取消照样要记账，否则卡片会永远挂着可点的「下载」。
func (h *Hub) recvShareCancel(s *session, f *proto.Frame) {
	if f.ID == "" {
		return
	}
	if dl, ok := h.store.ShareDownloadState(f.ID, s.fp); ok && dl.State == ShareStateDone {
		return
	}
	h.store.SetShareDownload(f.ID, s.fp, ShareStateCanceled, "")
	h.notifyShareCard(s, f.ID)
	h.notice("对方取消了一个分享，未完成的下载不再可用")
}

// notifyShareCard 用分享卡消息原样补发一次 OnMsg：界面的 appendMsg 按 ID
// 原位替换，正好借它刷新卡片状态（拒绝/取消时没有新消息可发）。
func (h *Hub) notifyShareCard(s *session, shareID string) {
	for _, m := range h.store.History(s.fp, 0) {
		if m.ID == shareID && m.Kind == "share" {
			if h.OnMsg != nil {
				h.OnMsg(MsgEvent{FP: s.fp, Msg: m})
			}
			return
		}
	}
}
