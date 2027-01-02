# internal/app（界面层）

internal/app 承担**全部界面职责**：状态容器、用户动作、视图构建、组件库；仓根只留一个薄 `main.go`（仅调用 `app.Run()`，错误统一 `log.Fatal`）。所有文件都建立在 mygo 的 immediate-mode UI（package ui）之上——`view()` 每帧重建整个视图树。

> 纪律速查：视图代码里禁止系统调用、输入框用稳定 key、拖放要防重。详见[实现约定](../conventions.md)。

## 文件一览

除仓根的 `main.go` 外全部在 `internal/app/`；文件名与分工沿用迁移前的形状：

| 文件 | 行数约 | 职责 |
|---|---|---|
| `main.go`（仓根） | 13 | 薄入口，只调 `internal/app.Run()` |
| `app.go` | ~730 | `application` 状态容器、生命周期、Hub 事件接线、启动错误面板；`Run()` 是包的唯一导出符号 |
| `actions.go` | ~690 | 用户动作实现：连接/扫码/二维码/发文件/防火墙/定位文件/中继配置 |
| `ui_main.go` | 316 | 根视图 `view()`：双端布局切换、侧栏、toast |
| `ui_chat.go` | ~500 | 聊天窗格：头部/消息列表/进度条/输入区/拖放投放 |
| `ui_modals.go` | ~700 | 十二个弹窗（含建群/群管理/密文中继） |
| `ui_kit.go` | 174 | 调色板系统 + 通用组件 + 过渡动画 |
| `icons.go` | 48 | 24 点网格 SVG 图标集 |
| `data_dir.go` | 40 | 各平台的数据目录与下载目录；Windows 固定 exe 同级（硬性规则） |
| `instance.go` + `instance_*.go` | ~85 | 单实例 PID 锁（`acquireInstanceLock`）与跨平台进程存活检测（`processAlive`） |
| `data_dir_test.go` | ~75 | 数据目录必须为 exe 同级目录、实例锁（含陈旧锁清理）、启动错误面板测试 |
| `layout_test.go` | ~140 | 布局验收：exe 同级 BirdNetData/ + downloads/ 全量断言、`%APPDATA%` 源码守卫 |
| `relay_ui_test.go` | ~205 | 中继配置界面 headless 测试（设置入口/配置/清除/busy 防重，真实回环中继） |
| `share_ui_test.go` | ~200 | 分享界面 headless 测试（分享方式弹窗/分享卡状态/标记询问弹窗） |
| `main_test.go` 等 | ~850 | headless 视图测试（见[测试](../testing.md)） |

## app.go —— 状态容器与事件接线

**`application` 结构**持有全部界面状态：

- 会话相关：当前联系人/群 `current`、消息列表 `msgs`、聊天滚动 `chatList`、输入草稿 `draft`、移动端在聊天页标记 `inChat`
- 群聊：`groups`（群列表缓存，群排在侧栏联系人上方）、`groupMembers`（当前群成员快照缓存）、`groupReadCounts`/`groupMembersN`（群已读 x/n 的缓存——视图不逐帧查库）、`groupTitle`/`groupSel`（建群弹窗状态）、`invitable`（各联系人可否邀请入群的缓存）
- 分享（阶段 5）：`showShare`/`shareFP`/`shareItems`（分享方式弹窗：每次显式二选一）、`showMarkAsk*`（原地链接标记失败的阻塞询问，channel 回话）、`outShares`/`inShares`（发出/收到分享卡的渲染缓存——openChat 与分享事件时重建，视图不逐帧查库）
- 中继：`showRelay`/`relayInput`/`relayBusy`/`relayErr`/`relayConf`——中继配置弹窗的状态；`relayConf` 是当前配置的缓存（打开设置/弹窗、配置、清除时一次性查询重建，视图每帧只读缓存不查库，与联系人列表缓存同一纪律）
- 连接过程：`connecting`（手动连接中的弹窗状态）、`respond`（入站同意请求状态）
- 二维码：生成的 PNG、地址勾选集合
- 基础设施：`hub`、`contacts`（联系人缓存）、`ips`（本机 IP 缓存 + 后台 10s 刷新）、`toast`、`progress`（传输进度）

**关键方法**：

| 方法 | 说明 |
|---|---|
| `update(fn)` | 把 goroutine 事件切回主线程执行（内部 `win.Update`）——所有 Hub 回调的必经之路 |
| `wireHub` | 把 Hub 的回调（OnPairRequest/OnConnState/OnMsg/OnProgress/OnRead/OnConflict/OnNotice/OnGroupEvent）接线到界面状态 |
| `openChat(fp)` | 切换到某联系人/群的聊天：清零未读计数、把对方发来的消息回执已读（重置滚动、跟随最新消息；群会话回执走 `SendGroupRead`） |
| `refreshGroups` / `refreshGroupRead` | 群列表缓存 / 当前群成员快照与已读 x/n 缓存的重建（群事件、打开群、收到群消息时调用；视图只读缓存不查库） |
| `refreshRelayStatus` | 中继配置缓存重建（打开设置/弹窗、配置、清除时调用；视图只读缓存不查库） |
| `senderName(groupID, fp)` | 群消息气泡的发送者展示名（成员快照的设备名优先，回退通讯录备注） |
| `appendMsg` | 追加消息到当前聊天（触发气泡入场动画）；不在该会话时 `BumpUnread` 未读计数 +1 |
| `sendReceipts(fp)` | 把当前会话里对方发来的带 ID 消息回执已读（打开会话/收到新消息时调用，幂等） |
| `markRead(fp, ids)` | 处理对方的已读回执：更新当前会话里发出消息的已读状态（单对钩→双对钩） |
| `localIPs` | 读 IP 缓存（视图安全）；后台协程每 10s 通过 `chat.LocalIPs()` 刷新并 `update` 写回 |
| `dataDir()`（`data_dir.go`） | Windows 必须返回正在运行的 exe 同级 `BirdNetData/`（用户硬性规则，禁止使用 `os.UserConfigDir()` / `%APPDATA%`）；macOS 返回 `~/Library/Application Support/BirdNet`；Android 返回应用私有目录；不再自动搬迁历史数据 |
| `downloadsDir()`（`data_dir.go`） | Windows 为 exe 同级 `downloads/`；macOS 为 `~/Downloads/BirdNet`，建不出来就返回空串；空串表示用数据目录下的 `downloads/` |
| `acquireInstanceLock()`（`instance.go`） | 启动时的 PID 锁：同一数据目录只允许一个进程，陈旧锁自动清理；被占用或库打开失败时在界面上显示错误面板而非白屏 |

## actions.go —— 用户动作

全部动作都在 goroutine 里调用 Hub，结果经 `a.update` 回主线程：

| 动作 | 说明 |
|---|---|
| `connect(addr, fp)` / `connectAddrs(addrs, fp)` | 发起连接；多地址（来自二维码）依次尝试；期间弹「等待对方同意」弹窗，可取消 |
| `cancelConnect` | 取消进行中的出站连接（`Hub.CancelConnect`） |
| `respond(allow)` | 答复入站同意请求 |
| `showMyQR` / `regenQR` | 按勾选的 IP 集合生成二维码；`qrSelKey`/`selectedQRIPs`/`setAllQRSelected` 管理勾选状态 |
| `scanQR` | 相机拍照 → `decodeQRImage`（gozxing）→ `parseQR` → 发起连接 |
| `sendFile` / `sendFolder` | 文件多选 / 目录选择；文件夹走 `Hub.SendFolder`（按原结构发送） |
| `sendDropped(paths)` | 拖放文件的发送入口（含防重） |
| `sendPaths(fp, paths)` | 统一的批量发送：文件夹按原结构、文件直发 |
| `revealPath(path)` | Windows `explorer /select,`、macOS `open -R` 定位文件；文件消失退回打开原目录 |
| `saveCopy(path)` / `sendToApp(path)` | 安卓取出收到的文件：系统保存框（`mygo.Dialog.SaveCopy`）/ 系统分享框（`mygo.Shell.OpenPath`） |
| `copyPath(c, path)` | 文件完整路径写进系统剪贴板（ui.Context 剪贴板通道，与「复制地址」「复制消息」同款）并提示「已复制」 |
| `saveSettings` / `renameCurrent` | 保存设置（端口、同名策略等）/ 给当前联系人改名；改端口走 `changePort`（占用则弹框协商） |
| `startListening(hub)` | 后台端口协商：固定端口→占用弹框→成功持久化并启动重连/地址广播 |
| `changePort(port)` / `answerPort(port)` | 改端口（失败弹框重选，≤0 表示换随机）/ 把端口弹窗的选择送回协商 goroutine |
| `answerConflict(action)` | 把同名弹窗里选的「覆盖复用 / 断点续传 / 新尾缀」送回等待中的接收 goroutine |
| `firewallCommand(port)` | 生成 UAC 提权的防火墙放行命令 |
| `createGroup` | 建群弹窗的提交：勾选的成员 + 群名交给 `Hub.CreateGroup`（成员资格/密钥分发失败都由 hub 报错，界面 toast 提示） |
| `inviteToGroup` / `removeFromGroup` / `renameGroup` / `leaveCurrentGroup` | 群管理弹窗的动作：邀请/移除/改名（创建者专属，ownerless 群 hub 侧拒绝）/ 退出（创建者退出不解散群，转 ownerless） |
| `openRelayModal` | 从设置弹窗打开中继配置弹窗：重建 `relayConf` 缓存、清空输入与错误、关掉设置弹窗（不叠两个弹窗） |
| `configureRelay` | 提交中继 URL：空输入同步报行内错误；非空则异步走 `Hub.ConfigureRelay`（连接中继、注册邮箱、持久化、启动轮询），成功关弹窗 + toast，失败行内显示；`relayBusy` 挡重复点击 |
| `clearRelay` | 清除中继配置（`Hub.ClearRelay`）：异步执行，成功 toast「已清除」；`relayBusy` 挡重复点击 |

**QR 格式**：`birdnet://ip1,ip2,...:port/<指纹64>/<设备名>`

## ui_main.go —— 根视图

`view()` 是每帧重建的入口：

- **移动端**：侧栏/聊天互斥显示，切换带滑动过渡；侧栏顶部是「我的二维码」与状态
- **桌面端**：左侧栏（**群列表排在联系人上方**——群行为群图标 + 群名 + 成员数（ownerless 标注「创建者已退出」）；联系人列表 + 在线状态 + 未读徽章 + 本机指纹摘要）+ 右聊天窗格，切换带模糊交叉过渡。「添加好友」旁有「新建群聊」入口
- toast 通知分发；自绘顶栏（`TitleBarHidden` + 40px 系统按钮条 + `DragWindow()`）
- **启动错误面板**：`a.startupErr` 非空时优先渲染「BirdNet 无法启动 + 原因」（实例锁冲突 / 数据库打不开）。GUI 子系统没有控制台，不这样处理就是无声退出

## ui_chat.go —— 聊天窗格

- **头部**：对方显示名（备注优先）、在线状态、「在线 · TLS 加密」标识；群会话显示群名 + 「N 名成员 · 群密钥加密」（ownerless 群标注「创建者已退出（管理暂停）」），头部右侧有「群管理」入口；自适应高度 + `Shrink(1).MinWidth(0)` 防溢出
- **窗口拖动**：打开聊天后的头部条（`head.DragWindow()`）与未选联系人的空态整列都是拖动区——空态无任何交互控件/滚动区会吃掉拖动，整列 DragWindow 穿透图标与文字（mygo-music 整列拖动先例）；桌面端专属，`isMobile` 跳过（拖窗是桌面行为）
- **消息列表**：`ui.List` + 按 `msg.id` 的稳定 key + `FollowEnd`；`msgRow` 气泡——发出=强调色/收到=灰底，`Selectable` 可拖选复制，右键气泡弹「复制消息」菜单（文本取原文、文件/文件夹取保存路径，另含 `EditItems` 保留复制选中文字等编辑命令），新消息 `ui.Local` 入场动画；发出的消息时间旁带回执对钩（单钩=已发送 / 双钩=对方已读），气泡辅助色由 `onAccent` 派生保证明暗模式可读；**群聊里收到的消息标注发送者名**（单聊气泡方向已够区分），**群发出的消息显示「已读 x/n」**（x=读过的人数，n=除我外的在册成员数）
- **传输中气泡即进度条**：发出与接收的文件/文件夹在预检通过后立即出现 `Pending` 占位气泡（仅 UI 不落盘），气泡背景用 `LinearGradient` 双色硬停靠点按已传比例从左往右填充强调色（发出方向「等待发送 / 发送中 N%」，接收方向「准备接收 / 接收中 N%」），完成后按消息 ID 原位替换成正式气泡，失败换成淡红「发送失败」样式；「打开所在文件夹」收进气泡内部作文字按钮（双方都有），不再挤在气泡外导致对不齐，「复制路径」按钮并排放它旁边（key `copy-path-<id>`），点击经 `copyPath` 把完整路径写进剪贴板并提示「已复制」
- **输入区**：发送按钮 + 多行 TextArea（Enter 发送，稳定 key 保焦点）+ 发文件/发文件夹入口
- **拖放投放**：消息区整体是投放目标，`FileDragOver` 悬停高亮（边框变绿 + 提示条「松开发送到…」），松开经 `sendDropped` 发送

## ui_modals.go —— 弹窗

| 弹窗 | 内容 |
|---|---|
| 添加好友 | 「扫码添加 / IP 直连」两个 tab；直连含地址输入与防火墙提示（复制 `firewallCommand`） |
| 我的二维码 | 两栏布局：左侧白底二维码卡片（172px），右侧本机地址勾选列表（多 IP 逐个勾选，重新生成） |
| 设置 | 设备名、监听端口、**同名处理策略**（自动加尾缀 / 每次询问）、**密文中继**行（当前状态 + 「配置…」/「管理…」入口）、数据目录展示 |
| 联系人选项 | 改备注、清空聊天记录、删除联系人 |
| 连接请求 | 入站同意弹窗（同意/拒绝）；出站等待同意弹窗（可取消） |
| 同名询问 | 收到同名文件/文件夹时让用户选：覆盖复用 / 断点续传 / 新尾缀存放；关掉弹窗按另存处理 |
| 端口占用 | 启动/改端口时端口被占用，输入空闲端口（1-65535）或换随机端口；关掉弹窗按换随机端口处理（不让协商 goroutine 卡死） |
| 新建群聊 | 群名输入 + 成员勾选列表（无已验证加密材料的联系人禁选并标注「需先直连配对」——群密钥经 ECIES 点对点分发，没有材料发不过去）；「创建群聊」提交给 `createGroup` |
| 群管理 | 成员列表（含已退出/被移除标注 + ownerless 暂停提示）+ 创建者专属的邀请候选/移除按钮/改名输入（ownerless 或普通成员不显示）+ 退出群聊（创建者退出不解散群的说明文案） |
| 密文中继 | 配置弹窗：已配置时显示当前 URL 与清除入口；未配置时提示离线消息无处暂存；URL 输入（`bnrelay://主机:端口/<pin>`）+ pin 纪律说明（pin 是中继身份指纹，换中继/换 pin 须先显式清除，不静默信任）；配置/清除进行中按钮禁用（「配置中…」），错误行内显示（reveal 过渡） |

所有弹窗统一走 `animatedModal`（`ui.DialogBase`）：面板用 `ui.Local` + `AnimatePose` 一次性入场——行程拉到可感知（缩放 0.92 + 上浮 14px + 淡入走满全程，即不透明度 0→1），由 400ms 周期 / Bounce 0.3 的弹簧（`modalSpring`）拉回原位出「弹入」感；遮罩用挂在 backdrop 上的 `ElementTransition` 整体淡入淡出，走 180ms EaseOut 短曲线（退场 ghost 连同面板一起播、面板微缩到 0.97）；添加好友的两个 tab 切换用 `enterFromX` 横向滑入。`conflictMu` 串行化同名询问，避免多人同时传文件时弹窗互相顶掉。

> ⚠️ 不要在 panel 上直接挂 `ElementTransition{Enter/Exit}` —— mygo v0.10 会因父节点同帧新建而跳过，实际硬切（详见[实现约定](../conventions.md)的 Transition 陷阱）。

## ui_kit.go —— 组件库与调色板

- `paletteFor(light bool)`：明暗两套完整调色板（背景/表面/文字/强调/悬停/发丝线…）
- `useAccent`：绿色强调色系统（基础色 + 悬停态 + 按压态，`AnimateColor` 120ms）
- `iconButton`：图标按钮，悬停浮起 + 按压缩放动画
- `pillButton`：胶囊按钮
- `reveal`：共享的 `ElementTransition`（Collapse 语义），同帧新建子树里的内容出现/消失（连接中提示、错误条等）
- `modalBackdrop`：弹窗遮罩的淡入淡出过渡，挂在 backdrop（overlay 直接子节点）上
- `animatedModal`：带入场/退场动画的弹窗包装；面板用 `ui.Local` + `AnimatePose` 一次性入场
- `enterFromX`：内容块横向滑入（tab 切换），同样用一次性姿态
- `topBarHeight = 40`：自绘顶栏高度常量

## icons.go —— 图标集

`strokeIcon` / `fillIcon` 两个工厂 + 24 点网格 SVG 手绘图标（`MustParseSVG`，启动时解析失败直接 panic——图标错误属编程错误）。新增图标：照抄现有条目，path 数据画在 24×24 网格内。
