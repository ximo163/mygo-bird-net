package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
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
	Dir  string `json:"dir"`            // "in" 收到 / "out" 发出
	Kind string `json:"kind"`           // "text" / "file"
	Text string `json:"text,omitempty"` // kind=text 时的内容
	Name string `json:"name,omitempty"` // kind=file 时的文件名
	Path string `json:"path,omitempty"` // kind=file 收到后保存的位置
	Size int64  `json:"size,omitempty"` // 文件大小
	At   string `json:"at"`             // RFC3339
}

// Store 管理本地留存：联系人、聊天记录（每个联系人一个 JSONL 文件）、
// 收到的文件目录。
type Store struct {
	mu       sync.Mutex
	base     string // 数据目录
	contacts []Contact
}

// NewStore 打开 base 下的数据目录。
func NewStore(base string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(base, "history"), 0o755); err != nil {
		return nil, err
	}
	s := &Store{base: base}
	s.loadContacts()
	return s, nil
}

// DownloadsDir 返回收到的文件保存目录（不存在则创建）。
func (s *Store) DownloadsDir() string {
	dir := filepath.Join(s.base, "downloads")
	_ = os.MkdirAll(dir, 0o755)
	return dir
}

// BaseDir 返回数据根目录。
func (s *Store) BaseDir() string { return s.base }

// loadContacts 读取 contacts.json。
func (s *Store) loadContacts() {
	data, err := os.ReadFile(s.contactPath())
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, &s.contacts)
}

func (s *Store) contactPath() string { return filepath.Join(s.base, "contacts.json") }

// ListContacts 返回按昵称排序的全部联系人。
func (s *Store) ListContacts() []Contact {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Contact, len(s.contacts))
	copy(out, s.contacts)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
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
	for i := range s.contacts {
		if s.contacts[i].FP == c.FP {
			if c.Name == "" {
				c.Name = s.contacts[i].Name
			}
			s.contacts[i] = c
			return s.writeContactsLocked()
		}
	}
	if c.Name == "" {
		c.Name = "好友 " + c.FP[:6]
	}
	s.contacts = append(s.contacts, c)
	return s.writeContactsLocked()
}

// RemoveContact 删除联系人及其聊天记录。
func (s *Store) RemoveContact(fp string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.contacts[:0]
	for _, c := range s.contacts {
		if c.FP != fp {
			kept = append(kept, c)
		}
	}
	s.contacts = kept
	if err := s.writeContactsLocked(); err != nil {
		return err
	}
	_ = os.Remove(s.historyPath(fp))
	return nil
}

func (s *Store) writeContactsLocked() error {
	data, err := json.MarshalIndent(s.contacts, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.contactPath(), data, 0o600)
}

func (s *Store) historyPath(fp string) string {
	// 指纹是十六进制，可安全用作文件名。
	return filepath.Join(s.base, "history", fp+".jsonl")
}

// AppendMsg 追加一条聊天记录。
func (s *Store) AppendMsg(fp string, m Msg) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.At == "" {
		m.At = time.Now().Format(time.RFC3339)
	}
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	f, err := os.OpenFile(s.historyPath(fp), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(data, '\n'))
}

// History 返回某联系人的最近 limit 条记录（时间正序）。
func (s *Store) History(fp string, limit int) []Msg {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.historyPath(fp))
	if err != nil {
		return nil
	}
	var msgs []Msg
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var m Msg
		if json.Unmarshal([]byte(line), &m) == nil {
			msgs = append(msgs, m)
		}
	}
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	return msgs
}

// ClearHistory 清空某联系人的聊天记录。
func (s *Store) ClearHistory(fp string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = os.Remove(s.historyPath(fp))
}

// UniqueFolderPath 在下载目录里为文件夹找一个落盘路径。
// 若同名文件夹已存在，则在名字后追加 ".年月日时分秒" 后缀；
// 极端情况下同一秒重复，再加序号。
func (s *Store) UniqueFolderPath(name string) string {
	clean := filepath.Base(name)
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, ".") {
		clean = "文件夹"
	}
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
func (s *Store) UniquePath(name string) string {
	clean := filepath.Base(name)
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, ".") {
		clean = "未命名文件"
	}
	dir := s.DownloadsDir()
	p := filepath.Join(dir, clean)
	if _, err := os.Stat(p); os.IsNotExist(err) {
		return p
	}
	ext := filepath.Ext(clean)
	stem := strings.TrimSuffix(clean, ext)
	for i := 1; ; i++ {
		p = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
	}
}
