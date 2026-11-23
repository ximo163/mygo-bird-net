package chat

import "errors"

// 同名文件/文件夹的处理策略。
const (
	ConflictSuffix = "suffix" // 自动加尾缀另存（默认，不打扰用户）
	ConflictAsk    = "ask"    // 每次同名都弹窗让用户选
)

// Settings 是本机的用户偏好，保存在 birdnet.db 的 settings 表（单行）。
type Settings struct {
	ConflictPolicy string `json:"conflictPolicy"`       // suffix / ask
	ListenPort     int    `json:"listenPort,omitempty"` // 固定监听端口；0=尚未确定（首次用默认端口，占用则协商）
}

// DefaultSettings 返回默认设置。
func DefaultSettings() Settings { return Settings{ConflictPolicy: ConflictSuffix} }

// Normalize 修正无效值。
func (s Settings) Normalize() Settings {
	if s.ConflictPolicy != ConflictSuffix && s.ConflictPolicy != ConflictAsk {
		s.ConflictPolicy = ConflictSuffix
	}
	if s.ListenPort < 0 || s.ListenPort > 65535 {
		s.ListenPort = 0
	}
	return s
}

// Settings 读取本机设置（存在 settings 表的单行里）；读不到用默认值。
func (s *Store) Settings() Settings {
	var v Settings
	if err := s.db.QueryRow(`SELECT conflict_policy, listen_port FROM settings WHERE id = 1`).
		Scan(&v.ConflictPolicy, &v.ListenPort); err != nil {
		return DefaultSettings()
	}
	return v.Normalize()
}

// SaveSettings 写入本机设置（事务由单条 UPDATE 完成，不需要重写整个文件）。
func (s *Store) SaveSettings(v Settings) error {
	v = v.Normalize()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE settings SET conflict_policy = ?, listen_port = ? WHERE id = 1`,
		v.ConflictPolicy, v.ListenPort)
	return err
}

// ConflictRequest 是接收方遇到同名文件/文件夹时发给 UI 的询问。
type ConflictRequest struct {
	Name   string // 文件/文件夹名
	Size   int64  // 文件大小（文件夹为总字节数）
	Path   string // 已存在的本地路径
	Folder bool   // true 表示整个文件夹同名
}

// ConflictDecision 是用户在弹窗里做出的选择。
type ConflictDecision struct {
	Action string // overwrite / resume / suffix
}

// ValidDecision 校验 UI 回传的选择，非法值按「另存」兜底。
func (d ConflictDecision) Valid() ConflictDecision {
	switch d.Action {
	case "overwrite", "resume", "suffix":
		return d
	}
	return ConflictDecision{Action: "suffix"}
}

// ErrUserDismissed 表示用户在同名弹窗里关闭了窗口（按「另存」处理）。
var ErrUserDismissed = errors.New("用户未选择")
