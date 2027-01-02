// BirdNet —— 局域网点对点聊天与文件传输（原生 UI 版，Windows / macOS / Android 三端）。
//
// 界面由 MyGo 的 package ui 直接用 Go 绘制：没有 webview、没有前端构建。
// UI 标准遵循 mygo-music 的官方实践（调色板、SVG 图标、组件动画、隐藏标题栏）。
// 连接方式：不扫描网段，凭对方提供的 ip:端口 直连；首次连接需对方同意；
// 传输全程 TLS 加密（ed25519 指纹校验）。
//
// 文件分工：
//   - app.go        应用状态、生命周期、事件接线
//   - actions.go    连接 / 二维码 / 扫码 / 设置等动作
//   - ui_kit.go     调色板与通用组件（图标按钮、胶囊按钮）
//   - icons.go      24 点网格 SVG 图标集
//   - ui_main.go    根视图与侧栏
//   - ui_chat.go    聊天窗格与气泡
//   - ui_modals.go  全部弹窗
package app

import (
	"fmt"
	"log"
	"runtime"
	"sort"
	"strconv"
	"sync"
	"time"

	"birdnet/internal/chat"
	"birdnet/internal/proto"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// defaultPort 是默认监听端口（被占用时弹框重选）。
const defaultPort = 27950

// msgView 是聊天列表里的一条消息，带本地序号作为列表键。
type msgView struct {
	chat.Msg
	id    int
	fresh bool // 刚收到/发出：入场时上浮淡入一次
	// recv 仅收到的分享卡有：下载它产生的文件消息（传输中或已完成）。并进
	// 分享卡显示，不另占一个气泡。零值表示没有。
	recv chat.Msg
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
	current     string // 当前打开聊天的联系人指纹或群 ID（g: 前缀）
	inChat      bool   // 移动端：正在显示聊天窗格
	draft       string

	// 群聊：侧栏群列表与当前群的成员/已读缓存（openChat 与群事件时刷新，
	// 视图每帧只读缓存，不逐帧查库）。
	groups          []chat.GroupInfo
	groupList       ui.ListState
	groupMembers    []proto.GroupMember // 当前群的成员快照缓存（群管理弹窗/发送者名用）
	groupMembersN   int                 // 当前群的除我外在册成员数（已读 x/n 的分母）
	groupReadCounts map[string]int      // 当前群消息的已读人数（key 消息 ID）
	invitable       map[string]bool     // 联系人可邀请入群缓存（refreshContacts 时重建）
	showCreateGroup bool
	groupTitle      string          // 建群弹窗的群名输入
	groupSel        map[string]bool // 建群弹窗勾选的成员（key 指纹）
	showGroupManage bool
	renameTitle     string // 群管理弹窗的改名输入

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

	// 密文中继（可选）：设置里的中继配置弹窗。relayConf 缓存当前配置
	// （打开弹窗/配置/清除时一次性查询重建，视图每帧只读缓存不查库——
	// 中继配置在 settings 单行表里，与联系人列表缓存同一纪律）；
	// relayBusy 在异步配置/清除进行中挡住重复点击；relayErr 是行内错误。
	showRelay  bool
	relayInput string
	relayBusy  bool
	relayErr   string
	relayConf  *chat.RelayConfig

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

	// 按需分享（阶段 5）：每次分享必须由用户在弹窗里显式二选一（复制/原地
	// 链接），没有默认、没有记忆——shareItems 是本批要分享的路径（stat 已
	// 在后台完成），shareFP 是打开弹窗时的会话对象。
	showShare  bool
	shareFP    string
	shareItems []sharePickItem
	// 原地链接文件夹标记失败时的阻塞询问（与同名冲突同一模式：markAskMu
	// 串行化，接收 goroutine 在 channel 上等 UI 的选择）。
	markAskMu   sync.Mutex
	showMarkAsk bool
	markAskName string
	markAskErr  string
	markAskCh   chan bool
	// 分享卡渲染缓存：openChat 与分享相关消息事件时一次性查询重建，视图
	// 逐帧只读缓存、不查库。outShares 按分享 ID 存发送方 manifest（缓存里
	// 找不到 = 已取消：取消分享即删除 manifest）；inShares 按分享 ID 存
	// 接收方下载状态（"" 未下载 / active / done / canceled）。
	outShares map[string]chat.Share
	inShares  map[string]chat.ShareDownload

	progress *chat.Progress // 当前聊天最近的文件传输进度

	failPort   string // 最近一次连接失败的目标端口（用于给出防火墙放行命令）
	connectErr string // 最近一次连接失败的错误（显示在添加好友弹窗内）

	ips []string // 本机局域网 IP 缓存（后台定时刷新，视图每帧只读缓存）

	lastDropKey string    // 最近一次拖放的路径集合（同帧防重）
	lastDropAt  time.Time // 最近一次拖放的处理时间

	toast string

	startupErr string // 启动失败原因（实例锁冲突 / 初始化失败）：全屏显示
}

// update 在主线程上运行 fn 并重绘（win 尚未创建时忽略）。
func (a *application) update(fn func()) {
	if a.win != nil {
		a.win.Update(fn)
	}
}

// startListening 在后台完成监听端口协商：优先用设置里持久化的端口（首次为
// defaultPort），被占用时弹框让用户输入新端口，循环直到成功。成功后把实际
// 端口写回设置持久化，并通知好友更新地址。
// 运行在 goroutine 上，UI 交互经 a.update + channel 完成。
func (a *application) startListening(hub *chat.Hub) {
	port := hub.Settings().ListenPort
	if port <= 0 {
		port = defaultPort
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
// 顺带重建「可邀请入群」缓存：CanInvite 是库查询，视图（建群/邀请勾选列表）
// 每帧只读缓存，不逐帧查库。
func (a *application) refreshContacts() {
	list := a.hub.Store().ListContacts()
	out := make([]chat.ContactInfo, 0, len(list))
	inv := make(map[string]bool, len(list))
	for _, ct := range list {
		out = append(out, chat.ContactInfo{Contact: ct, Online: a.hub.IsOnline(ct.FP)})
		inv[ct.FP] = a.hub.CanInvite(ct.FP)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].Name < out[j].Name
	})
	a.contacts = out
	a.invitable = inv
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

// refreshGroups 从存储重建群列表（建群/入群/成员变化时调用）。
func (a *application) refreshGroups() {
	a.groups = a.hub.Groups()
}

// isGroupChat 判断当前打开的是不是群会话。
func (a *application) isGroupChat() bool { return chat.IsGroupID(a.current) }

// currentGroup 返回当前群的列表行信息。
func (a *application) currentGroup() (chat.GroupInfo, bool) {
	for _, g := range a.groups {
		if g.ID == a.current {
			return g, true
		}
	}
	return chat.GroupInfo{}, false
}

// senderName 解析群消息发送者的展示名：通讯录备注/设备名优先，
// 其次成员快照里携带的设备名，最后是短指纹。成员快照用缓存
// （refreshGroupRead 维护），视图不逐帧查库。
func (a *application) senderName(groupID, fp string) string {
	for _, c := range a.contacts {
		if c.FP == fp {
			return displayName(c)
		}
	}
	if fp == a.hub.Fingerprint() {
		return a.hub.Name()
	}
	if groupID == a.current {
		for _, m := range a.groupMembers {
			if m.FP == fp && m.Name != "" {
				return m.Name
			}
		}
	}
	return "好友 " + shortFP(fp)
}

// refreshGroupRead 重新统计当前群的已读人数与成员数并缓存成员快照
// （开群/收到回执/成员变化时调用；按当前加载的消息 ID 一次查询，不逐帧查库）。
func (a *application) refreshGroupRead() {
	if !a.isGroupChat() {
		return
	}
	ids := make([]string, 0, len(a.msgs))
	for _, mv := range a.msgs {
		if mv.Dir == "out" && mv.ID != "" {
			ids = append(ids, mv.ID)
		}
	}
	a.groupReadCounts = a.hub.GroupReadCounts(a.current, ids)
	a.groupMembers = a.hub.GroupMembers(a.current)
	n := 0
	for _, m := range a.groupMembers {
		if m.State == "member" && m.FP != a.hub.Fingerprint() {
			n++
		}
	}
	a.groupMembersN = n
}

// refreshShareCaches 重建当前会话的分享卡缓存：发出的 manifest（徽章与取消
// 入口）与收到的下载状态（下载/继续下载/已下载/已取消）。openChat 与分享
// 相关消息事件（分享卡到达/被拒/被取消/下载完成）时调用——事件驱动的一次
// 性查询，视图逐帧渲染时只读缓存、不查库。群聊不分享文件，缓存清空。
func (a *application) refreshShareCaches() {
	if a.isGroupChat() || a.current == "" || a.hub == nil {
		a.outShares = nil
		a.inShares = nil
		return
	}
	out := map[string]chat.Share{}
	for _, sh := range a.hub.Store().SharesByPeer(a.current) {
		out[sh.ID] = sh
	}
	a.outShares = out
	in := a.hub.Store().ShareDownloadsByPeer(a.current)
	if in == nil {
		in = map[string]chat.ShareDownload{}
	}
	a.inShares = in
}

// refreshRelayStatus 把本机中继配置读进缓存（打开设置/中继弹窗与配置、清除
// 完成时的一次性动作查询；视图每帧只读缓存，不逐帧查库）。未配置时缓存为 nil。
func (a *application) refreshRelayStatus() {
	if a.hub == nil {
		return
	}
	if cfg, ok := a.hub.Store().RelayConfig(); ok {
		c := cfg
		a.relayConf = &c
		return
	}
	a.relayConf = nil
}

// answerMarkAsk 把用户在「标记失败仍要继续吗」弹窗里的选择送回等待中的
// 分享 goroutine（与 answerConflict 同一模式）。
func (a *application) answerMarkAsk(cont bool) {
	a.showMarkAsk = false
	a.markAskName = ""
	a.markAskErr = ""
	if a.markAskCh != nil {
		ch := a.markAskCh
		a.markAskCh = nil
		ch <- cont
	}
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

// openChat 打开某个联系人或群的聊天。清零未读计数，并把对方发来的消息
// 回执已读（单聊：对方气泡上的单对钩变双对钩；群聊：记入已读 x/n）。
func (a *application) openChat(fp string) {
	a.current = fp
	a.inChat = true
	a.msgs = nil
	a.msgSeq = 0
	for _, m := range a.hub.Store().History(fp, 200) {
		if a.mergeShareRecv(m) {
			continue
		}
		a.msgSeq++
		a.msgs = append(a.msgs, msgView{Msg: m, id: a.msgSeq})
	}
	a.chatList = ui.ListState{} // 重置滚动位置
	a.chatList.FollowEnd = true // 跟随最新消息
	a.draft = ""                // 换聊天清空输入框（编辑器元素保持不变，不丢焦点）
	a.progress = nil
	a.peerAlias = a.contactAlias(fp)
	a.groupReadCounts = nil
	a.groupMembers = nil
	if a.isGroupChat() {
		a.refreshGroupRead()
	}
	a.refreshShareCaches()
	a.hub.Store().ClearUnread(fp)
	a.refreshContacts()
	go a.sendReceipts(fp)
}

// sendReceipts 把当前已加载的对方发来的消息（带 ID 的）回执已读。
// 重复回执无害——对方只按 ID 标记，历史回执幂等。群聊里回执是群信封
// （SendGroupRead），发给全部在册成员；单聊是单聊 read 帧。
func (a *application) sendReceipts(fp string) {
	var ids []string
	for _, mv := range a.msgs {
		if mv.Dir == "in" && mv.ID != "" {
			ids = append(ids, mv.ID)
		}
	}
	if chat.IsGroupID(fp) {
		_ = a.hub.SendGroupRead(fp, ids)
		return
	}
	a.hub.SendRead(fp, ids)
}

// mergeShareRecv 把下载分享产生的文件消息并进对应的分享卡，返回是否已并入。
// 分享卡不在已加载的消息里时不并，照常单独显示。
func (a *application) mergeShareRecv(m chat.Msg) bool {
	if m.Dir != "in" || m.ShareID == "" || m.Kind == "share" {
		return false
	}
	for i := range a.msgs {
		card := &a.msgs[i]
		if card.Kind == "share" && card.Dir == "in" && card.ShareID == m.ShareID {
			if m.Failed {
				m = chat.Msg{} // 中断：卡片按下载状态显示「继续下载」
			}
			card.recv = m
			return true
		}
	}
	return false
}

// appendMsg 把一条消息加入当前聊天（或刷新联系人列表 + 未读计数）。
// 带同 ID 的消息（传输中占位 → 完成/失败）在原位替换，不重复添加。
func (a *application) appendMsg(fp string, m chat.Msg) {
	// 分享相关消息（分享卡到达/被拒/被取消后 Hub 的原卡重播、下载完成后
	// 带 share_id 的完成消息）都可能改变卡片状态：重建一次缓存（事件驱动
	// 的一次性查询），发出的分享取消后没有事件，由取消动作自己刷新。
	if (m.Kind == "share" || m.ShareID != "") && fp == a.current {
		a.refreshShareCaches()
		if a.mergeShareRecv(m) {
			return
		}
	}
	if m.ID != "" {
		for i := range a.msgs {
			if a.msgs[i].ID == m.ID {
				a.msgs[i].Msg = m
				a.msgs[i].fresh = false
				if a.msgs[i].recv.Pending {
					a.msgs[i].recv = chat.Msg{} // 分享被取消或拒绝：这次下载到此为止
				}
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

// markRead 处理已读回执：单聊更新消息的对钩（单钩→双钩）；
// 群聊重新统计已读人数（已读 x/n）。
func (a *application) markRead(fp string, ids []string) {
	if fp != a.current {
		return
	}
	if chat.IsGroupID(fp) {
		a.refreshGroupRead()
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

// Run 启动应用：初始化枢纽、开窗口、默认开始监听。
func Run() error {
	mg := mygo.App
	mg.SetName("BirdNet")

	a := &application{isMobile: runtime.GOOS == "android"}
	dir := dataDir()
	release, lockErr := acquireInstanceLock(dir)
	if lockErr == nil {
		defer release()
	}

	mg.WhenReady(func() {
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

		// 启动失败也要开窗口：GUI 子系统没有控制台，错误必须画在界面上。
		if lockErr != nil {
			a.startupErr = lockErr.Error()
			a.win = mygo.NewWindow(opts)
			return
		}
		hub, err := chat.NewHub(dir, downloadsDir())
		if err != nil {
			a.startupErr = fmt.Sprintf("初始化失败：%v", err)
			log.Printf("初始化失败: %v", err)
			a.win = mygo.NewWindow(opts)
			return
		}
		a.attachHub(hub)
		a.win = mygo.NewWindow(opts)

		// 端口协商：用持久化的固定端口，被占用则弹框让用户输入，直到成功。
		// 监听成功后才启动自动重连与地址广播（握手时 hello.Port 必须是实际端口）。
		go a.startListening(hub)
		// 本机 IP 缓存的后台定时刷新（视图每帧只读缓存，避免逐帧系统调用）。
		a.refreshIPsInBackground()
	})
	if err := mg.Run(); err != nil {
		return err
	}
	return nil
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
	a.refreshGroups()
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
	hub.OnGroupEvent = func(groupID string) {
		a.update(func() {
			a.refreshGroups()
			if a.current == groupID {
				a.refreshGroupRead()
			}
		})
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
