package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"birdnet/internal/chat"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// DefaultPort 是默认监听端口（被占用时自动换随机端口）。
const DefaultPort = 27950

// msgView 是聊天列表里的一条消息，带本地序号作为列表键。
type msgView struct {
	chat.Msg
	id    int
	fresh bool // 刚收到/发出：入场时上浮淡入一次
}

// application 持有全部应用状态；view 每帧由它构建界面。
// 一切读写都在主线程上：视图直接读，goroutine 通过 update 进来。
type application struct {
	hub *chat.Hub
	win *mygo.Window

	isMobile bool // Android 上为 true：侧栏与聊天互斥显示

	contacts    []chat.ContactInfo
	contactList ui.ListState
	msgs        []msgView
	msgSeq      int
	chatList    ui.ListState
	current     string // 当前打开聊天的联系人指纹
	inChat      bool   // 移动端：正在显示聊天窗格
	draft       string

	showAdd    bool
	addScan    bool
	scanMsg    string
	manualAddr string
	manualFP   string
	connecting bool

	qrBitmap     *ui.Bitmap
	qrAddrs      []string // 本机全部局域网 IP（不带端口）
	qrSel        []bool   // 每个地址是否放进二维码
	qrShownKey   string   // 当前二维码对应的勾选集合，变化时重新生成
	qrPortSuffix string   // ":端口"
	showQR       bool

	showSettings bool
	nick         string
	port         string

	// 端口协商：启动时若选定/默认端口被占用，弹框让用户输入端口。
	showPort  bool
	portMsg   string // 占用提示，如「端口 27950 已被占用」
	portUsed  int    // 本次尝试失败的端口（弹框预填）
	portInput string // 端口弹窗输入框的稳定绑定值
	portCh    chan int
	// conflictPolicy 是设置里的同名策略：suffix（自动尾缀）/ ask（每次询问）。
	conflictPolicy string
	// conflictMu 串行化同名询问，避免两个联系人同时传文件时弹窗互相顶掉。
	conflictMu   sync.Mutex
	showConflict bool
	conflictReq  *chat.ConflictRequest
	conflictCh   chan chat.ConflictDecision

	showPeer  bool
	peerAlias string

	showReq bool
	req     *chat.PairRequest

	progress *chat.Progress // 当前聊天最近的文件传输进度

	failPort   string // 最近一次连接失败的目标端口（用于给出防火墙放行命令）
	connectErr string // 最近一次连接失败的错误（显示在添加好友弹窗内）

	ips []string // 本机局域网 IP 缓存（后台定时刷新，视图每帧只读缓存）

	lastDropKey string    // 最近一次拖放的路径集合（同帧防重）
	lastDropAt  time.Time // 最近一次拖放的处理时间

	toast string
}

// update 在主线程上运行 fn 并重绘（win 尚未创建时忽略）。
func (a *application) update(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
	}
}

// startListening 在后台完成监听端口协商：优先用设置里持久化的端口（首次为
// DefaultPort），被占用时弹框让用户输入新端口，循环直到成功。成功后把实际
// 端口写回设置持久化，并通知好友更新地址。
// 运行在 goroutine 上，UI 交互经 a.update + channel 完成。
func (a *application) startListening(hub *chat.Hub) {
	port := hub.Settings().ListenPort
	if port <= 0 {
		port = DefaultPort
	}
	for {
		got, err := hub.Listen(port)
		if err == nil {
			// 持久化端口：之后每次启动都固定用这个端口，不会因占用与否漂移。
			s := hub.Settings()
			if s.ListenPort != got {
				s.ListenPort = got
				_ = hub.SaveSettings(s)
			}
			a.update(func() { a.port = strconv.Itoa(got) })
			// 监听就绪后：先把本机新地址主动同步给好友，再启动自动重连。
			// 这样离线好友会由 AnnouncePort 立即拨号，hello 帧带上的是实际端口。
			hub.AnnouncePort()
			hub.StartAutoReconnect(chat.DefaultReconnectInterval)
			return
		}
		// 端口被占用：弹框让用户输入。用一次性 channel 把结果送回本 goroutine。
		ch := make(chan int, 1)
		a.update(func() {
			a.portUsed = port
			a.portMsg = fmt.Sprintf("端口 %d 已被占用，请换一个端口", port)
			a.portInput = strconv.Itoa(port + 1) // 预填一个相邻端口，用户可直接改
			a.portCh = ch
			a.showPort = true
		})
		picked := <-ch
		// picked>0 用用户指定端口；<=0 用随机端口。无论哪种，
		// 只要仍被占用，下一轮 Listen 会再次失败并再次弹框，直到成功。
		port = picked
	}
}

// answerPort 把用户在端口弹窗里的选择送回等待中的 startListening goroutine。
// port<=0 表示换一个（随机端口）。
func (a *application) answerPort(port int) {
	a.showPort = false
	if a.portCh != nil {
		ch := a.portCh
		a.portCh = nil
		ch <- port
	}
}

// changePort 处理设置里手动改端口：新端口可用则切换并持久化、通知好友；
// 被占用则弹框让用户重新指定（复用启动时的协商弹窗），保持旧监听不中断。
func (a *application) changePort(port int) {
	got, err := a.hub.Relisten(port)
	if err != nil {
		ch := make(chan int, 1)
		a.update(func() {
			a.portUsed = port
			a.portMsg = fmt.Sprintf("端口 %d 已被占用或未授权，请换一个端口", port)
			a.portInput = strconv.Itoa(port + 1)
			a.portCh = ch
			a.showPort = true
		})
		picked := <-ch
		a.update(func() { a.port = strconv.Itoa(a.hub.Listening()) })
		if picked > 0 {
			go a.changePort(picked)
		}
		return
	}
	s := a.hub.Settings()
	s.ListenPort = got
	_ = a.hub.SaveSettings(s)
	a.update(func() { a.port = strconv.Itoa(got) })
	a.hub.AnnouncePort()
	a.update(func() { a.toast = fmt.Sprintf("监听端口已改为 %d，已通知好友", got) })
}

// localIPs 返回缓存的本机局域网 IP。视图每帧调用，
// 绝不能在这里做 net.Interfaces() 这类系统调用（Windows 上单次可达几毫秒，
// 逐帧调用会导致拖动/点击明显卡顿），所以只在缓存为空时同步兜底一次。
func (a *application) localIPs() []string {
	if len(a.ips) == 0 {
		a.ips = chat.LocalIPs()
	}
	return a.ips
}

// refreshIPsInBackground 每 10 秒在后台刷新一次本机 IP 缓存，
// 变化时触发重绘（如连上新的 Wi-Fi 后底部地址栏自动更新）。
func (a *application) refreshIPsInBackground() {
	tick := time.NewTicker(10 * time.Second)
	go func() {
		for range tick.C {
			ips := chat.LocalIPs()
			a.update(func() { a.ips = ips })
		}
	}()
}

// refreshContacts 从存储与枢纽重建联系人列表（在线的排前面）。
func (a *application) refreshContacts() {
	list := a.hub.Store().ListContacts()
	out := make([]chat.ContactInfo, 0, len(list))
	for _, ct := range list {
		out = append(out, chat.ContactInfo{Contact: ct, Online: a.hub.IsOnline(ct.FP)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].Name < out[j].Name
	})
	a.contacts = out
}

// contactName 返回联系人的显示名（备注优先）。
func (a *application) contactName(fp string) string {
	for _, c := range a.contacts {
		if c.FP == fp {
			return displayName(c)
		}
	}
	return "好友 " + shortFP(fp)
}

// contactAlias 返回联系人备注（可为空）。
func (a *application) contactAlias(fp string) string {
	for _, c := range a.contacts {
		if c.FP == fp {
			return c.Alias
		}
	}
	return ""
}

// contactDeviceName 返回联系人设备名。
func (a *application) contactDeviceName(fp string) string {
	for _, c := range a.contacts {
		if c.FP == fp {
			return c.Name
		}
	}
	return ""
}

// displayName 返回显示名：备注优先，其次设备名，最后是短指纹。
func displayName(c chat.ContactInfo) string {
	if c.Alias != "" {
		return c.Alias
	}
	if c.Name != "" {
		return c.Name
	}
	return "好友 " + shortFP(c.FP)
}

func shortFP(fp string) string {
	if len(fp) > 8 {
		return fp[:8]
	}
	return fp
}

// openChat 打开某个联系人的聊天。清零未读计数，并把对方发来的消息
// 回执已读（对方气泡上的单对钩变双对钩）。
func (a *application) openChat(fp string) {
	a.current = fp
	a.inChat = true
	a.msgs = nil
	a.msgSeq = 0
	for _, m := range a.hub.Store().History(fp, 200) {
		a.msgSeq++
		a.msgs = append(a.msgs, msgView{Msg: m, id: a.msgSeq})
	}
	a.chatList = ui.ListState{} // 重置滚动位置
	a.chatList.FollowEnd = true // 跟随最新消息
	a.draft = ""                // 换聊天清空输入框（编辑器元素保持不变，不丢焦点）
	a.progress = nil
	a.peerAlias = a.contactAlias(fp)
	a.hub.Store().ClearUnread(fp)
	a.refreshContacts()
	go a.sendReceipts(fp)
}

// sendReceipts 把当前已加载的对方发来的消息（带 ID 的）回执已读。
// 重复回执无害——对方只按 ID 标记，历史回执幂等。
func (a *application) sendReceipts(fp string) {
	var ids []string
	for _, mv := range a.msgs {
		if mv.Dir == "in" && mv.ID != "" {
			ids = append(ids, mv.ID)
		}
	}
	a.hub.SendRead(fp, ids)
}

// appendMsg 把一条消息加入当前聊天（或刷新联系人列表 + 未读计数）。
// 带同 ID 的消息（传输中占位 → 完成/失败）在原位替换，不重复添加。
func (a *application) appendMsg(fp string, m chat.Msg) {
	if m.ID != "" {
		for i := range a.msgs {
			if a.msgs[i].ID == m.ID {
				a.msgs[i].Msg = m
				a.msgs[i].fresh = false
				return
			}
		}
	}
	if fp == a.current {
		a.msgSeq++
		a.msgs = append(a.msgs, msgView{Msg: m, id: a.msgSeq, fresh: true})
		// 正在看这个会话：消息即视为已读，回执给对方。
		if m.Dir == "in" && m.ID != "" {
			go a.sendReceipts(fp)
		}
	} else if !m.Pending && !m.Failed {
		// 占位/失败消息不进别的会话的未读计数——正式消息随后会来。
		a.hub.Store().BumpUnread(fp)
	}
	a.refreshContacts()
}

// markRead 处理对方的已读回执：更新当前会话里对应消息的已读状态，
// 让发出的气泡从单对钩变双对钩。
func (a *application) markRead(fp string, ids []string) {
	if fp != a.current {
		return
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	for i := range a.msgs {
		if a.msgs[i].Dir == "out" && want[a.msgs[i].ID] {
			a.msgs[i].Read = true
		}
	}
}

func fmtSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	}
}

// dataDir 返回数据目录：PC 是 exe 所在文件夹（聊天记录跟着应用走）；
// go run / mygo dev / 冒烟测试的 exe 在临时目录里，退回工作目录。
// Android 是应用专属目录。
//
// 注意：`go tool mygo build` 重建时会清空 build/ 下的输出目录——
// 长期使用请把 exe 放在固定文件夹（项目根目录已放一份），否则重建
// 会连同旁边的聊天数据一起删掉。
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
		if !strings.Contains(dir, os.TempDir()) &&
			!strings.Contains(filepath.Base(filepath.Dir(dir)), "go-build") &&
			!strings.Contains(filepath.Base(dir), ".staging-") {
			migrateAppDataData(dir)
			return dir
		}
	}
	if wd, err := os.Getwd(); err == nil {
		migrateAppDataData(wd)
		return wd
	}
	return "."
}

// migrateAppDataData 把此前临时存放在 %APPDATA%\BirdNet 的数据
// （身份/联系人/聊天记录/下载）搬回 exe 所在文件夹。只在 exe 目录
// 还没有身份文件时做一次，搬完原目录保持原样。
func migrateAppDataData(dst string) {
	if _, err := os.Stat(filepath.Join(dst, "identity.json")); err == nil {
		return
	}
	if runtime.GOOS != "windows" {
		return
	}
	src := filepath.Join(os.Getenv("APPDATA"), "BirdNet")
	if src == "" {
		return
	}
	if _, err := os.Stat(filepath.Join(src, "identity.json")); err != nil {
		return
	}
	if err := copyTree(src, dst); err != nil {
		log.Printf("迁移数据失败（从 %s 到 %s）: %v", src, dst, err)
		return
	}
	log.Printf("已把数据从 %s 迁移回 %s", src, dst)
}

// copyTree 递归复制 src 下的普通文件与目录到 dst（不跟随符号链接）。
func copyTree(src, dst string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if !st.IsDir() {
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm())
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	}
	if err := os.MkdirAll(dst, st.Mode().Perm()); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// run 启动应用：初始化枢纽、开窗口、默认开始监听。
func run() {
	app := mygo.App
	app.SetName("BirdNet")

	a := &application{}
	app.WhenReady(func() {
		hub, err := chat.NewHub(dataDir())
		if err != nil {
			log.Fatal(err)
		}
		a.attachHub(hub)

		opts := mygo.WindowOptions{
			Title:           "BirdNet",
			Width:           1020,
			Height:          700,
			MinWidth:        760,
			MinHeight:       540,
			StateKey:        "main",
			BackgroundColor: "light-dark(#ffffff, #141416)",
			Content:         ui.View(a.view),
		}
		// 桌面端隐藏标题栏，由界面自己留出顶部条（官方实践）。
		if !a.isMobile {
			opts.TitleBarStyle = mygo.TitleBarHidden
			opts.TitleBarHeight = topBarHeight
		}
		a.win = mygo.NewWindow(opts)

		// 端口协商：用持久化的固定端口，被占用则弹框让用户输入，直到成功。
		// 监听成功后才启动自动重连与地址广播（握手时 hello.Port 必须是实际端口）。
		go a.startListening(hub)
		// 本机 IP 缓存的后台定时刷新（视图每帧只读缓存，避免逐帧系统调用）。
		a.refreshIPsInBackground()
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

// attachHub 把枢纽接入应用状态并做启动初始化。
// 启动时必须先把磁盘里的联系人读进内存：a.contacts 只由 refreshContacts
// 填充，而后者此前只在收到消息/连接变化/添加好友时被调用，导致重开应用后
// 列表一直是空的（"还没有好友"），直到某个事件触发刷新。
func (a *application) attachHub(hub *chat.Hub) {
	a.hub = hub
	a.isMobile = runtime.GOOS == "android"
	a.conflictPolicy = hub.Settings().ConflictPolicy
	a.refreshContacts()
	wireHub(a)
}

// answerConflict 把用户在弹窗里的选择送回等待中的接收 goroutine。
func (a *application) answerConflict(action string) {
	a.showConflict = false
	a.conflictReq = nil
	if a.conflictCh != nil {
		ch := a.conflictCh
		a.conflictCh = nil
		ch <- chat.ConflictDecision{Action: action}
	}
}

// wireHub 把聊天事件接到窗口更新上。
func wireHub(a *application) {
	hub := a.hub
	hub.OnPairRequest = func(r chat.PairRequest) {
		a.update(func() {
			req := r
			a.req = &req
			a.showReq = true
		})
	}
	hub.OnConnState = func(st chat.ConnState) {
		a.update(func() {
			a.refreshContacts()
			// 已是好友的对方重连上线时：如果当前没在聊天，直接打开与其的聊天窗，
			// 让对方上线即可看到消息，不再重复弹同意框。
			if st.Online && a.current == "" {
				for _, ct := range a.contacts {
					if ct.FP == st.FP {
						a.openChat(ct.FP)
						break
					}
				}
			}
		})
	}
	hub.OnMsg = func(ev chat.MsgEvent) {
		a.update(func() { a.appendMsg(ev.FP, ev.Msg) })
	}
	hub.OnRead = func(fp string, ids []string) {
		a.update(func() { a.markRead(fp, ids) })
	}
	hub.OnProgress = func(p chat.Progress) {
		a.update(func() {
			if p.FP == a.current {
				pp := p
				a.progress = &pp
				if p.Done {
					a.progress = nil
				}
			}
		})
	}
	// 同名策略为「每次询问」时，接收 goroutine 在这里等 UI 的选择。
	hub.OnConflict = func(req chat.ConflictRequest) chat.ConflictDecision {
		a.conflictMu.Lock()
		defer a.conflictMu.Unlock()
		ch := make(chan chat.ConflictDecision, 1)
		a.update(func() {
			r := req
			a.conflictReq = &r
			a.conflictCh = ch
			a.showConflict = true
		})
		select {
		case d := <-ch:
			return d
		case <-time.After(4 * time.Minute):
			// 用户没理（或把弹窗关了）：按最安全的另存处理。
			a.update(func() { a.answerConflict("suffix") })
			return chat.ConflictDecision{Action: "suffix"}
		}
	}
	hub.OnNotice = func(text string) {
		a.update(func() { a.toast = text })
	}
}

// palOf 取出当前帧的调色板并设好主题（每个视图入口都从这里开始）。
func palOf(c *ui.Context) palette {
	t := *c.Theme()
	p := paletteFor(&t)
	useAccent(&t, p)
	t.Selection = p.accent.Alpha(0.3)
	c.SetTheme(&t)
	return p
}
