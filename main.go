// BirdNet —— 局域网点对点聊天与文件传输（Windows / Android 双端）。
//
// 连接方式：不扫描网段，凭对方提供的 ip:端口 直连；
// 首次连接需对方在界面上同意；传输全程 TLS 加密（ed25519 指纹校验）。
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"birdnet/internal/chat"

	"github.com/egoist/mygo"
	"github.com/skip2/go-qrcode"
)

// appState 持有聊天核心，在应用就绪时初始化。
type appState struct {
	mu  sync.Mutex
	hub *chat.Hub
}

func (a *appState) get() (*chat.Hub, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hub == nil {
		return nil, errors.New("应用尚未初始化完成，请稍候")
	}
	return a.hub, nil
}

// Sys 提供本机信息与监听控制。
type Sys struct{ a *appState }

// SysInfo 是本机的概要信息。
type SysInfo struct {
	Name        string   `json:"name"`
	Platform    string   `json:"platform"` // windows / android / ...
	Fingerprint string   `json:"fingerprint"`
	Port        int      `json:"port"`    // 正在监听的端口，未监听为 0
	IPs         []string `json:"ips"`     // 局域网 IP
	BaseDir     string   `json:"baseDir"` // 数据所在目录
}

// Info 返回本机信息。
func (s Sys) Info() (SysInfo, error) {
	hub, err := s.a.get()
	if err != nil {
		return SysInfo{}, err
	}
	info := SysInfo{
		Name:        hub.Name(),
		Platform:    runtime.GOOS,
		Fingerprint: hub.Fingerprint(),
		Port:        hub.Listening(),
		IPs:         chat.LocalIPs(),
		BaseDir:     hub.Store().BaseDir(),
	}
	return info, nil
}

// SetDisplayName 修改本机昵称。
func (s Sys) SetDisplayName(name string) error {
	hub, err := s.a.get()
	if err != nil {
		return err
	}
	hub.SetName(strings.TrimSpace(name))
	return nil
}

// StartListen 开始监听（port 为 0 时自动选择固定默认端口或随机端口），返回实际端口。
func (s Sys) StartListen(port int) (int, error) {
	hub, err := s.a.get()
	if err != nil {
		return 0, err
	}
	if port == 0 {
		port = DefaultPort
	}
	p, err := hub.Listen(port)
	if err != nil && port != 0 {
		// 固定端口被占用时退回随机端口。
		p, err = hub.Listen(0)
	}
	return p, err
}

// StopListen 停止监听。
func (s Sys) StopListen() error {
	hub, err := s.a.get()
	if err != nil {
		return err
	}
	hub.StopListen()
	return nil
}

// MyQR 返回我的连接二维码（PNG 的 data URL）。
// 内容为 birdnet://<ip>:<端口>/<指纹>/<昵称>。
func (s Sys) MyQR() (string, error) {
	hub, err := s.a.get()
	if err != nil {
		return "", err
	}
	port := hub.Listening()
	if port == 0 {
		return "", errors.New("尚未监听端口，请先开启服务")
	}
	ips := chat.LocalIPs()
	if len(ips) == 0 {
		return "", errors.New("没有可用的局域网 IP")
	}
	content := fmt.Sprintf("birdnet://%s:%d/%s/%s", ips[0], port, hub.Fingerprint(), hub.Name())
	png, err := qrcode.Encode(content, qrcode.Medium, 512)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

// OpenDownloads 在系统中打开收到的文件所在目录（仅桌面端）。
func (s Sys) OpenDownloads() error {
	hub, err := s.a.get()
	if err != nil {
		return err
	}
	dir := hub.Store().DownloadsDir()
	if runtime.GOOS == "android" {
		return errors.New("移动端请在下载目录中查看：" + dir)
	}
	return mygo.Shell.OpenPath(dir)
}

// Conn 管理连接：主动连接、答复来路请求、断开。
type Conn struct{ a *appState }

// Connect 连接 ip:端口。expectFP 是扫码或联系人记录中的对方指纹，用于校验。
func (c Conn) Connect(addr, expectFP string) (chat.Contact, error) {
	hub, err := c.a.get()
	if err != nil {
		return chat.Contact{}, err
	}
	return hub.Connect(strings.TrimSpace(addr), strings.TrimSpace(expectFP))
}

// Respond 答复来路连接请求。
func (c Conn) Respond(id string, allow bool) error {
	hub, err := c.a.get()
	if err != nil {
		return err
	}
	return hub.Respond(id, allow)
}

// Disconnect 断开与某联系人的会话。
func (c Conn) Disconnect(fp string) error {
	hub, err := c.a.get()
	if err != nil {
		return err
	}
	hub.Disconnect(fp)
	return nil
}

// Contacts 通讯录与聊天记录。
type Contacts struct{ a *appState }

// List 返回所有联系人（附在线状态）。
func (c Contacts) List() ([]ContactInfo, error) {
	hub, err := c.a.get()
	if err != nil {
		return nil, err
	}
	list := hub.Store().ListContacts()
	out := make([]ContactInfo, len(list))
	for i, ct := range list {
		out[i] = ContactInfo{Contact: ct, Online: hub.IsOnline(ct.FP)}
	}
	return out, nil
}

// ContactInfo 是带在线状态的联系人。
type ContactInfo struct {
	chat.Contact
	Online bool `json:"online"`
}

// Remove 删除联系人（连同其聊天记录）。
func (c Contacts) Remove(fp string) error {
	hub, err := c.a.get()
	if err != nil {
		return err
	}
	return hub.Store().RemoveContact(fp)
}

// Rename 修改联系人备注名。
func (c Contacts) Rename(fp, name string) error {
	hub, err := c.a.get()
	if err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		return errors.New("昵称不能为空")
	}
	for _, ct := range hub.Store().ListContacts() {
		if ct.FP == fp {
			ct.Name = strings.TrimSpace(name)
			return hub.Store().SaveContact(ct)
		}
	}
	return errors.New("联系人不存在")
}

// History 返回某联系人的最近 limit 条聊天记录（时间正序）。
func (c Contacts) History(fp string, limit int) ([]chat.Msg, error) {
	hub, err := c.a.get()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	return hub.Store().History(fp, limit), nil
}

// ClearHistory 清空某联系人的聊天记录。
func (c Contacts) ClearHistory(fp string) error {
	hub, err := c.a.get()
	if err != nil {
		return err
	}
	hub.Store().ClearHistory(fp)
	return nil
}

// Chat 收发消息与文件。
type Chat struct{ a *appState }

// SendText 发送文本消息，返回已记录的消息。
func (c Chat) SendText(fp, text string) (chat.Msg, error) {
	hub, err := c.a.get()
	if err != nil {
		return chat.Msg{}, err
	}
	return hub.SendText(fp, text)
}

// SendFile 发送本地文件。
func (c Chat) SendFile(fp, path string) error {
	hub, err := c.a.get()
	if err != nil {
		return err
	}
	return hub.SendFile(fp, path)
}

// PickFile 打开系统文件选择框，返回所选路径（取消时为空串）。
func (c Chat) PickFile(ctx context.Context) (string, error) {
	if _, err := c.a.get(); err != nil {
		return "", err
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: mygo.CallerWindow(ctx),
		Title:  "选择要发送的文件",
		Filters: []mygo.FileFilter{
			{Name: "所有文件", Extensions: []string{"*"}},
		},
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return paths[0], nil
}

// DefaultPort 是默认监听端口（可被用户修改；占用时自动换随机端口）。
const DefaultPort = 27950

// dataDir 决定本地数据（身份、聊天记录、下载）的默认位置：
// Windows 等桌面端放在可执行文件所在目录；Android 放在应用专属外部目录。
func dataDir() string {
	if runtime.GOOS == "android" {
		// PathDocuments 在 Android 上由宿主映射为 getExternalFilesDir（应用专属目录）。
		if d, err := mygo.App.Path(mygo.PathDocuments); err == nil {
			return d
		}
		return os.TempDir()
	}
	exe, err := os.Executable()
	if err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir := filepath.Dir(exe)
		// go run / mygo dev 的可执行文件在临时目录里，此时退回工作目录。
		if !strings.Contains(dir, string(os.PathSeparator)+".mygo") &&
			!strings.Contains(filepath.Base(filepath.Dir(dir)), "go-build") &&
			!strings.Contains(dir, os.TempDir()) {
			return dir
		}
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

func main() {
	app := mygo.App
	app.SetName("BirdNet")

	state := &appState{}
	mygo.Bind(Sys{state}, Conn{state}, Contacts{state}, Chat{state})

	app.WhenReady(func() {
		hub, err := chat.NewHub(dataDir(), "我的设备")
		if err != nil {
			log.Fatal(err)
		}
		state.mu.Lock()
		state.hub = hub
		state.mu.Unlock()

		// 默认开始监听：固定端口被占用时退回随机端口。
		if _, err := hub.Listen(DefaultPort); err != nil {
			_, _ = hub.Listen(0)
		}

		mygo.NewWindow(mygo.WindowOptions{
			Title:           "BirdNet",
			Width:           1000,
			Height:          680,
			MinWidth:        360,
			MinHeight:       520,
			BackgroundColor: "light-dark(#f4f5f7, #111214)",
			URL:             "/",
		})
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
