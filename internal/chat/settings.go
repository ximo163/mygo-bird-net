package chat

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// 同名文件/文件夹的处理策略。
const (
	ConflictSuffix = "suffix" // 自动加尾缀另存（默认，不打扰用户）
	ConflictAsk    = "ask"    // 每次同名都弹窗让用户选
)

// Settings 是本机的用户偏好，保存在数据目录的 settings.json。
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

func (s *Store) settingsPath() string { return filepath.Join(s.base, "settings.json") }

// Settings 读取本机设置；文件不存在或坏了都用默认值。
func (s *Store) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.settingsPath())
	if err != nil {
		return DefaultSettings()
	}
	var v Settings
	if err := json.Unmarshal(data, &v); err != nil {
		return DefaultSettings()
	}
	return v.Normalize()
}

// SaveSettings 写入本机设置。
func (s *Store) SaveSettings(v Settings) error {
	v = v.Normalize()
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.settingsPath(), data, 0o600)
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
