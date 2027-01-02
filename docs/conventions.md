# 实现约定

BirdNet 是 **immediate-mode UI**：`view()` 每帧重建整个视图树，拖动、悬停、点击都触发整帧重建。以下六条纪律直接决定性能与正确性，全部来自项目踩过的真实坑或存储改造的结论——前五条是 UI 纪律，第 6 条是存储层纪律——**改 UI / 存储代码前先读这页**。

## 1. 视图代码里禁止系统调用

每帧都会执行 `view()`，任何系统调用都被放大为每帧一次：

- 曾因 `chat.LocalIPs()`（`GetAdaptersAddresses`，单次几毫秒）被逐帧调用，导致窗口拖动、按钮点击全面卡顿（CPU/GPU 占用却不高）
- **正确做法**：昂贵数据放 `application` 缓存，后台协程定时刷新后经 `a.update` 写回

```go
// 错：视图里直接枚举网卡
ips := chat.LocalIPs()

// 对：视图只读缓存
ips := a.ips   // 后台 10s 刷新
```

同类候选：`os.Stat`、`filepath.Walk`、注册表/环境变量读取——一律不进视图。

## 2. 输入框用稳定 key

mygo 的 TextArea 与 `*value` 指针共享内容：外部修改指针指向的字符串，编辑器会自动同步，**元素保持存活**。

- 曾因发送后 `inputSession++` 给输入框换 key，元素被重建导致**丢焦点**
- **正确做法**：固定 `c.Key("draft")`，清空只改 `a.draft = ""`；换聊天也不换 key

## 3. 拖放事件要防重

一帧内可能多次构建视图（pass 机制），`DroppedFiles()` 会重复返回同一批文件：

- **正确做法**：用「内容 + 时间窗」去重（如记录上次投放指纹，1 秒窗口内忽略重复）后再触发发送

## 4. 动画模式

| 场景 | 用法 |
|---|---|
| 悬停变色 | `AnimateColor`（约 120ms） |
| 按压/入场位移 | `AnimatePose` + 弹簧（多数用 `ui.Snappy`；弹窗面板入场用拉大行程的 `modalSpring`） |
| 内容出现/消失（同帧新建的子树里） | 共享的 `reveal`（`ElementTransition` Collapse 语义），如连接中提示、错误条、防火墙提示 |
| 一次性入场（气泡、面板、tab 内容） | `ui.Local` 局部状态 + 首帧设起始 pose + `c.Invalidate()`，次帧回原位 |
| 弹窗遮罩淡入淡出 | `ElementTransition` 挂在 **backdrop**（overlay 直接子节点）上，退场 ghost 连同面板子树一起播 |

动画参数沿用 mygo-music 官方实践的节奏，不要发明新的时长体系。

### ⚠️ mygo v0.10 的 Transition 陷阱（踩过的坑）

`ElementTransition.Enter/Exit` 只在「元素本帧新生、**且父节点上一帧就在**」时触发
（`ui/transition.go` 的 `appears` 判定）。因此：

- `DialogBase` 的 `panel` 父节点是全屏 backdrop，二者**同帧新建** → 挂在 panel 上的 `Enter/Exit` 会被跳过。
  曾在 panel 上写 `Transition{Enter/Exit}`，代码能编译、弹窗能显示，但**实际硬切无动画**。
- 正确做法（见 `animatedModal`）：
  1. **入场**：panel 用官方 flyout 配方——`ui.Local(panel, "…", false)` + 首帧 `ui.Pose{Y:14, Scale:0.92, Fade:1}`（行程拉到可感知；Fade 是 0=不透明、1=消失，取 1 才是全程淡入）+ `c.Invalidate()` + `panel.AnimatePose(pose, modalSpring)`，次帧归位。
  2. **退场**：`Transition` 挂在 **backdrop** 上（`Enter/Exit` 均为 `Opacity:0`），backdrop 的父是 overlay，享有框架特例，退场 ghost 会连同面板一起淡出；不必自己延迟 `open=false`。
- `Pose.Fade` 语义与直觉相反：**0 = 不透明，1 = 消失**；`Motion.Opacity` 则是 0 = 透明，1 = 不透明，别混用。
- 校验动画不能只测「弹窗能渲染」，要用 `Tester.Advance()` 推进时间并比对 `tt.Image().Pix` 像素是否变化（见 `TestModalEntranceAnimation`）。

## 5. Hub 回调在 goroutine 上，界面必须切回主线程

Hub 的四个回调（`OnPairRequest` / `OnConnState` / `OnMsg` / `OnProgress`）都在 goroutine 上触发：

- **正确做法**：接线层（`wireHub`）一律先 `a.update(fn)`（内部 `win.Update`）再改 `application` 状态
- 视图每帧直接读状态，不做任何同步原语等待

## 6. 存储层：短事务、读并发、视图不查库

聊天数据落在 `birdnet.db`（SQLite WAL）。这几条是「稳定支撑大量好友/聊天记录 + 后续群聊/BT」的前提：

- **写事务必须短**：事务里只放几条 SQL，禁止文件 IO、网络等待（`awaitReply`）、大文件 sha256、`a.update`、等用户弹窗。`OnConflict` 是 UI 阻塞等用户点击，绝不能包在事务里——毫秒事务被拖成秒级，其它写全堵
- **`Store.mu` 只串行写**：写事务排队（SQLite 单写者）；读操作不加锁，靠 WAL 快照与写并发。不要把读写都锁成一串
- **视图禁止查库**：DB 查询也是系统调用，和 `LocalIPs()` 一样会被每帧放大。后台查好 → `a.update` 写回 `application` 缓存；`a.msgs` 只保留窗口（当前 200 条），向上滚动再分页加载
- **用普通文件路径打开库**：`file:` URI 在 Windows 盘符/空格/中文路径上容易踩转义坑。连接级 PRAGMA 写在文件名后的 `?_pragma=` 参数里，对每条连接生效（用 `db.Exec` 只管到一条）；`journal_mode=WAL` 是库级持久设置，执行一次即可
- **Windows 数据固定在 exe 同级固定布局**：身份、`birdnet.db`、WAL/SHM 与 `instance.lock` 放在 exe 同级 `BirdNetData/`，下载文件仍放在 exe 同级 `downloads/`，这是用户硬性规则；禁止改到 `%APPDATA%` 或其他位置。构建会清空输出目录，需保留数据时先把 exe 复制到长期使用目录再运行。若用户把 exe 放在网盘同步盘或网络共享盘，只提示 WAL/文件锁风险，不得擅自搬走数据
- **单实例**：`instance.lock` 用 PID 锁挡住「两个进程写同一份数据」；Android 使用应用专属目录
- **退出要关库**：`Hub.Close()` 停重连/监听后 `Store.Close()`，让 WAL checkpoint；测试一律 `defer s.Close()` / `t.Cleanup(h.Close)`，否则 Windows 上 `t.TempDir()` 清理会因句柄未释放失败
- **大文件不入库**：`downloads/` 里的内容只把 `path`/`size` 存进消息，别把文件字节塞进 Blob

## 附加小约定

- **头部布局**：不固定高度（固定 Height + inset 会溢出错位）；文本 `SingleLine().Shrink(1).MinWidth(0)` 防长名撑破
- **自连/异常信号**：需要对方给出准确错误提示时显式发协议帧（如自连回 `bye`），不要只关闭连接——对端只会读到「握手失败」
- **后台进程清理**（开发冒烟测试）：Git Bash 后台启动的进程在命令结束会被终止——启动/检查/清理必须在同一条命令内完成
- **传输 ID 是续传的锚点**：续传必须沿用上次的 `FolderID` / 文件 `ID`（`sendFolderRun` / `sendPathRun` 的参数），接收方靠它认领原落盘目录、发送方靠它和对端任务表对账；续传里再 `newID()` 会被当成一次新发送（另存副本、进度全丢）
- **readLoop 里的续传要另起 goroutine**：`handleXfer` 跑在读循环上，续传内部的 `awaitReply` 需要读循环继续收帧，同步执行会死锁
- **应答先于等待者到达时不得丢弃**：发送方写请求与注册等待 channel 是两步，中间窗口里对端应答可能先到（CPU 饥饿下窗口会被拉长到必然命中）。`dispatchReply` 找不到等待者必须缓冲进 `earlyReplies` 而不是丢弃，`awaitReply` 注册时先取缓冲——丢弃会让发送方挂到超时（issue #17 根因：高负载下续传/发送偶发 5 分钟级挂起）。任何新增「写请求-等应答」协议交互都走同一条路径，不要自写注册逻辑
- **测试时限只兜死锁不卡负载**：CI 里测试与打包并发，CPU 饥饿会把毫秒级往返拉成秒级（空载 8s 的包实测跑过 316s）。等待条件用 `waitFor` 并给足余量（`waitQuick`/`waitXfer`/`waitResume` 三档），不要写秒级小字面量；等待「确实进入某状态」用 `waitFor` 轮询真条件，不要用固定 `time.Sleep` 赌调度
- **文件名兜底逻辑只有一处口径**：空名 / `.` / `..` 才回退兜底名，点开头的隐藏名（`.cargo`、`.gitignore`）一律原样保留。目前实现在 `chat.safeFileName`，`Store.UniquePath` / `UniqueFolderPath` 复用它——**不要在新代码里另写 `strings.HasPrefix(name, ".")` 判断**（曾经 `safeFileName` 修好了、两个 Unique* 漏改，导致第二次发送 `.cargo` 变成「文件夹」）。改这类逻辑后全仓 grep 兜底字面量（「文件夹」/「未命名文件」）确认无遗漏。
- **引号**：代码/配置里只用 ASCII 直引号
