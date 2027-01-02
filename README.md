# BirdNet

局域网**点对点**聊天与文件传输工具（Windows / macOS / Android 三端），基于 [mygo](https://github.com/egoist/mygo) 框架的原生 UI（package ui）实现——**没有 webview、没有前端构建链**，整个应用就是一口 Go。

UI 标准遵循官方 [mygo-music](https://github.com/egoist/mygo) 示例实践：调色板系统、SVG 网格图标、交互动画、隐藏标题栏自绘顶栏。

> 📖 **项目手册**：结构化的模块文档在 [`docs/`](docs/index.md)（MkDocs 维护，`docs/index.md` 是总览入口；本地预览：`pip install -r requirements.txt && mkdocs serve`）。本 README 是快速摘要，细节以手册为准。

## 功能特性

- **点对点直连**：不扫描网段，凭对方提供的 `ip:端口` 直接连接
- **连接需同意**：首次连接对方必须点「同意」，已是好友自动通过（不重复弹窗）
- **全程加密**：所有帧经 TLS 1.2+ 传输，ed25519 身份 + 指纹校验（详见[安全模型](#安全模型)）
- **应用层密文信封**：业务帧在 TLS 之上再经 X25519 协商 + AES-256-GCM 密封，传输路径上只见密文（正文、文件名、路径不出现在线上字节里）；篡改/重放/乱序即断连，不降级明文
- **离线私聊（密文中继）**：可选配置独立中继服务后，对方不在线也能发文本——消息经 ECIES 信封密封后投进对方的中继邮箱（中继只见密文，明文业务帧协议层拒绝），对方上线后轮询取回、验签解密落库；pin 钉扎禁止静默 TOFU，at-least-once 投递 + 幂等去重，不丢不重
- **中继配置界面**：设置弹窗的「密文中继」行显示当前状态（未配置/已配置），点开配置弹窗粘贴 `bnrelay://` URL 即可配置或清除；pin 是中继身份指纹，换中继/换 pin 必须先显式清除配置（不静默信任新中继）；配置/清除进行中按钮禁用防重复，错误行内显示
- **去中心化群聊**：建群/邀请/移除/退出/改名（创建者管理，普通成员可退出）；创建者退出不解散群——标记 ownerless、管理暂停、聊天继续、不自动选举；成员变更自动轮换 epoch 群密钥（旧世代保留到中继 TTL），被移除/退出者此后解不开新消息；群消息经群密文信封逐成员分发（在线直连、离线投中继邮箱，中继只见密文），已读按人记账显示「已读 x/n」
- **文本 + 分享**：聊天式收发文本；文件与文件夹经分享卡发出（支持多选、拖拽进窗口），接收方按需下载
- **分享卡按需下载**：发送后聊天里只出现一张分享卡，对方点「下载」才开始传输——发送方逐次选择「复制分享」（快照到独立目录，之后源随便移动/删除）或「原地链接」（零复制，但发送方须保持在线、源不能移动/删除；Windows 上被链接的文件夹带资源管理器图标标记）。点过的下载中断/重启后显示「继续下载」，发送方取消后卡片如实显示「已取消」；下载内容经分块序号 + 大小 + 整文件 sha256 验收，不合格不落成品
- **文件夹发送**：按原目录结构发送（空目录也保留、跳过符号链接）
- **空间预检 + 断点续传**：接收前按总量检查磁盘，不足整包拒绝；中断的半成品保留，重传只补缺口；**对方关机/断线再上线后自动继续传**（不需要重新点发送，文件夹同样支持；例外：分享下载不参与自动续传——重启后卡片只显示「继续下载」，绝不自动开始用户没启动过的下载）
- **同名可选策略**：默认自动加尾缀；也可在设置里改为每次询问（覆盖复用 / 断点续传 / 新尾缀）
- **文件定位 + 复制路径**：聊天里收到的/发出的文件旁有「打开所在文件夹」按钮（Windows 资源管理器 / macOS 访达定位）和「复制路径」按钮（完整路径一键进剪贴板并提示「已复制」）
- **安卓取出文件**：收到的文件存在应用私有目录里，点「另存为」存到手机的公共目录，或「发给其他应用」
- **二维码配对**：二维码内含本机全部局域网 IP，扫码端逐个尝试可达地址
- **固定端口 + 自动重连**：监听端口持久化，占用时弹框让你指定、不再静默换随机；换端口会主动通知好友更新地址（好友自动信任）。好友下线再上线自动恢复会话，无需重新扫码
- **未读计数 + 已读回执**：侧栏联系人显示未读徽章（打开会话清零，重启保留）；发出的消息单对钩=已发送、双对钩=对方已读
- **聊天记录本地留存**：单文件 SQLite（WAL，事务化 + 索引分页）；Windows 的身份与数据库放在 exe 同级 `BirdNetData/`、下载文件放在 exe 同级 `downloads/`（用户硬性规则，禁止使用 `%APPDATA%`）；macOS 数据在 `~/Library/Application Support/BirdNet`、下载在 `~/Downloads/BirdNet`；Android 存应用专属目录；旧 JSON 记录首次启动自动导入归档，PID 锁阻止两个实例写同一份数据
- **随机默认设备名**：首次运行生成 LocalSend 风格名字（如 `Swift-Falcon-37`），开箱即互相区分；改名自动同步给好友，本机还可给好友设备注

## 安全模型

| 环节 | 做法 |
|---|---|
| 身份 | 每台设备一对 ed25519 密钥，持久化在 `identity.json` |
| 指纹 | 公钥 SHA-256 的 64 位十六进制，二维码里携带、UI 里展示 |
| 传输 | TLS 1.2+，证书为密钥自签发；跳过系统 CA，改由指纹校验对端 |
| 应用层信封 | TLS 之上第二层：X25519（长期密钥 + 轮换预密钥 + fresh ephemeral）+ AES-256-GCM，业务帧全部密封，计数器严格连续，握手后明文帧即断开 |
| 中间人防护 | 扫码连接时校验对端指纹 == 二维码内指纹，不符即断开并提示 |
| 首次信任 | 面对面扫码 / 双方核对指纹；之后指纹变化会触发重新确认 |
| 中继（可选） | 离线消息经 ECIES 信封密封后投递，中继只见密文；客户端钉扎中继证书 SPKI pin（禁止静默 TOFU）；邮箱 secret/capability 中继只存哈希，认证用 HMAC 挑战应答 |

## 架构总览

```
┌────────────────── internal/app（界面层，仓根仅薄 main.go） ─────┐
│  view() 每帧重建整个界面（immediate-mode）                        │
│  app.go 状态容器 │ actions.go 动作 │ ui_*.go 视图 │ icons.go 图标 │
└──────────────┬───────────────────────────────────────────────────┘
               │ hub.SendText / Connect / Respond …（goroutine + win.Update 回主线程）
               │ hub 回调 OnMsg / OnConnState / OnPairRequest / OnProgress
┌──────────────▼──────────── internal/chat（核心层） ──────────────┐
│  Hub：监听 / 拨号 / 同意流程 / 会话管理 / 收发与进度              │
│  Store：联系人 + 聊天记录 + 传输状态（SQLite）+ 收件目录         │
└──────┬──────────────────────┬────────────────────────────────────┘
       │                      │
┌──────▼─────────┐   ┌────────▼─────────┐   ┌────────────────────┐
│ internal/      │   │ internal/proto   │   │ identity.json /    │
│ identity       │   │ TLS 上的 JSON 行 │   │ birdnet.db (WAL) / │
│ ed25519+证书   │   │ 帧编解码          │   │ downloads/         │
└──────┬─────────┘   └────────┬─────────┘   └────────────────────┘
       │                      │
┌──────▼──────────────────────▼─────────┐
│ internal/cryptoenvelope               │
│ X25519 协商 + AES-GCM 信封 + 签名握手  │
└───────────────────────────────────────┘

┌── cmd/birdnet-relay（独立中继进程） ──┐
│  internal/relay：TLS 服务 + 邮箱/能力  │
│  认证 + 密文队列（TTL/配额/限流）      │
└───────────────────────────────────────┘
        ▲ TLS + pin 钉扎（禁止静默 TOFU）
┌───────┴───────────────────────────────┐
│ internal/relayclient（chat 的依赖）    │
│ 注册/认证/提交/轮询/ACK + 断线退避     │
└───────────────────────────────────────┘
```

加密分层：业务帧经 cryptoenvelope 密封成 `envelope` 帧（AES-256-GCM），帧行再经 TLS 传输——TLS 是第二层保护，传输路径上每跳（包括中继）只见密文。中继是独立进程，只存储/转发已密封信封：它能看到路由句柄、时间与密文大小，看不到正文、文件名、路径或群名。

**线程模型**：`Hub` 的回调全部在 goroutine 上触发；界面层通过 `win.Update(fn)` 切回主线程修改 `application` 状态。视图每帧直接读状态，**视图代码里绝不做系统调用**（见[实现约定](#关键实现约定)）。

## 目录结构

```
mygo-bird-net/
├── main.go                  # 薄入口，只调 internal/app.Run()（界面层全部在 internal/app，照 mygo-music 形状）
├── mygo.json                # 应用配置：名称/标识/图标/Android 权限
├── icon/icon.png            # 应用图标（1024×1024）
├── build/                   # mygo 构建产物（重建会清空；需保留数据时先把 exe 复制到长期使用目录）
└── internal/
    ├── app/                 # 界面层单包（原仓根平铺文件整体迁入，文件名与分工不变）
    │   ├── app.go           # application 状态容器、生命周期（Run()）、Hub 事件接线
    │   ├── data_dir.go      # 各平台的数据目录与下载目录；Windows 固定 exe 同级（硬性规则）
    │   ├── instance*.go     # 单实例 PID 锁（跨平台进程存活检测）
    │   ├── actions.go       # 动作：连接/扫码/二维码/发文件/防火墙命令/定位文件
    │   ├── ui_main.go       # 根视图（移动端切换/桌面端布局）+ 侧栏
    │   ├── ui_chat.go       # 聊天窗格、消息气泡、输入区、拖放投放
    │   ├── ui_modals.go     # 全部弹窗（添加好友/二维码/设置/同名询问/联系人选项/连接请求/端口占用/建群/群管理），带缩放淡入过渡
    │   ├── ui_kit.go        # 调色板系统 + 通用组件（图标按钮/胶囊按钮/过渡）
    │   ├── icons.go         # 24 点网格 SVG 图标集
    │   └── *_test.go        # 视图测试（ui.NewTester headless）/ 布局验收 / 数据目录与实例锁测试
    ├── identity/identity.go # ed25519 密钥、自签证书、指纹、设备名、应用层 X25519 密钥材料
    ├── proto/proto.go       # 传输帧定义与编解码
    ├── cryptoenvelope/      # 应用层密文信封：envelope.go（协商/签名/ECIES）+ session.go（会话密钥与密封）+ group.go（群 epoch 密钥信封）
    ├── relay/               # 密文中继服务：TLS 服务 + 邮箱/能力认证 + 密文队列（TTL/配额/限流）+ 信封白名单
    ├── relayclient/         # 中继客户端：pin 钉扎、注册/认证、提交/轮询/ACK、断线退避
    ├── sharemark/           # 分享文件夹标记：journal 账本 + desktop.ini 合并 + 引用计数（原地链接）
    └── chat/
        ├── hub.go           # Hub 核心：监听/拨号/同意/会话/收发
        ├── store.go         # Store：SQLite 单库（联系人/消息/设置/传输状态/中继两表/分享两表）+ 收件目录
        ├── migrate.go       # schema 迁移 runner：v1→v2→v3 结构迁移 + 迁移前备份/失败回滚
        ├── group.go         # 去中心化群聊：群生命周期、epoch 群密钥、群消息收发
        ├── legacy.go        # 旧 JSON/JSONL 一次性导入与归档
        ├── xfer.go          # 传输任务表：断点续传（transfers 表 + 重连对账）
        ├── relay.go         # 密文中继接线：离线私聊/群聊密封/投递/轮询/幂等落库
        ├── share.go         # 按需分享：分享卡 / manifest / 派生传输 ID / 下载状态机
        └── store_test.go / hub_test.go / envelope_wire_test.go / relay_e2e_test.go / group_test.go / migrate_test.go / share_test.go # 存储层单测 / 真实 TLS 回环集成测试 / 信封线上集成测试 / 中继端到端测试 / 群聊三客户端回环测试 / 迁移测试 / 按需分享端到端测试

cmd/birdnet-relay/           # 独立中继服务（控制台程序）：main.go + data_dir.go（exe 同级 BirdNetData/）
```

## 模块详解

### internal/app —— 界面层

仓根只剩薄 `main.go`（调 `app.Run()`，错误统一 `log.Fatal`）；以下文件全部在 `internal/app/`，`Run()` 是包的唯一导出符号：

| 文件 | 职责 |
|---|---|
| `app.go` | `application` 结构持有全部状态；`update()` 把 goroutine 事件切回主线程；`Run()` 启动应用；本机 IP 缓存 + 后台 10s 刷新；启动时取 `BirdNetData/` 并指定 exe 同级 `downloads/`、加单实例锁，失败时显示错误面板 |
| `data_dir.go` / `instance*.go` | Windows 身份/数据库/锁必须是 exe 同级 `BirdNetData/`，下载为 exe 同级 `downloads/`（用户硬性规则，禁止 `%APPDATA%`）；Android 使用应用专属目录；PID 锁阻止两个实例写同一份 `birdnet.db` |
| `actions.go` | 用户动作的实现：`connectAddrs`（多地址依次尝试，等待同意期间弹窗可取消）、`scanQR`（相机拍照 → gozxing 解码）、`showMyQR`/`regenQR`（按勾选 IP 集合生成二维码）、`sendFile`/`sendFolder`/`sendDropped`/`sendPaths`（发送入口，文件夹按原结构发送）、`revealPath`（`explorer /select` 定位）、`firewallCommand`（UAC 提权放行命令） |
| `ui_main.go` | 根视图 `view()`：移动端侧栏/聊天互斥 + 滑动过渡；桌面端侧栏 + 聊天双栏；toast 分发 |
| `ui_chat.go` | `chatPane`：头部（在线状态/TLS 标识）、消息列表、传输进度条、输入区；`msgRow` 气泡（发出=强调色/收到=灰底，`Selectable` 可复制，新消息入场动画，文件旁定位按钮）；消息区是**拖放投放目标**（悬停高亮 + 提示条，松开发送） |
| `ui_modals.go` | 十二个弹窗；添加好友含「扫码添加 / IP 直连」两个 tab 与防火墙提示；二维码弹窗为「左二维码卡片 + 右地址勾选列表」两栏布局；建群弹窗为群名输入 + 成员勾选（无可验证加密材料的联系人禁选并标注「需先直连配对」）；群管理弹窗为成员列表 + 创建者的邀请/移除/改名 + 退出（ownerless 群显示管理暂停提示） |
| `ui_kit.go` | `paletteFor` 明暗两套调色板、`useAccent`（绿强调色及其悬停/按压态）、`iconButton`（悬停浮起+按压缩放动画）、`pillButton`、`reveal`（展开收起过渡）、`modalBackdrop`（弹窗遮罩淡入淡出过渡）、`animatedModal`（带入场/退场动画的弹窗包装）、`modalSpring`（弹窗入场弹簧）、`topBarHeight`（自绘顶栏高度） |
| `icons.go` | `strokeIcon`/`fillIcon`：24 点网格 SVG 手绘图标集 |

### internal/identity —— 身份与加密

- `Load(dir)`：读取/生成 `identity.json`（PKCS#8 PEM 私钥 + 设备名 + 应用层 X25519 长期密钥/轮换签名预密钥/deviceId）；设备名缺失时随机生成（`RandomName`：形容词-名词-编号）；缺失的 X25519/prekey/deviceId 字段自动补齐写回
- `TLSConfig(expectFP, isServer)`：TLS 配置；`VerifyPeerCertificate` 用 ed25519 公钥重算指纹并与 `expectFP` 比对（扫码连接时必填）
- `SignedBundle` / `SessionHello` / `VerifySessionHello` / `PrekeySecrets`：应用层密钥协商的签名材料供给与验签（bundle + 每次连接随机 nonce，签名覆盖整体防重放）
- `SetDeviceName`：改名并持久化

### internal/proto —— 传输帧

一行 JSON 经 TLS 收发，换行分隔；文件分块的 `Data` 由 JSON 自动 base64。帧上限 4 MiB，文件分块 64 KiB。帧分两层：**握手帧**（`hello` / `key-init` / `key-confirm`，明文但 hello 携带签名密钥材料）与**信封帧**（`envelope`，握手完成后一切业务帧的唯一载体——业务帧密封后线上不再单独出现，正文、文件名、路径、指纹只见于信封内部的密文）。

| Type | 方向 | 含义 |
|---|---|---|
| `hello` | 双向 | 握手自报：Name / FP / Platform / Port（监听端口，供重连）、ProtocolVersion / Suite / Hello（签名的应用层密钥材料） |
| `key-init` | 发起方 → 响应方 | X25519 密钥协商：32 字节 fresh ephemeral 公钥（明文帧，仅握手阶段允许） |
| `key-confirm` | 双向 | 应用层密钥确认：用各自发送方向密钥密封的认证标签（明文帧，仅握手阶段允许） |
| `envelope` | 双向 | 应用层密文信封：握手后**一切业务帧**的唯一载体（version/mode/sid/seq/nonce/data） |
| `addr` | → 对端 | 本机端口变了：对方用连接 IP + Port 更新通讯录地址（好友直接信任） |
| `rename` | → 对端 | 本机改了设备名，对方更新联系人 Name（不动备注） |
| `text` | → 对端 | 文本消息（带 ID，回执按它对账） |
| `read` | → 对端 | 已读回执：IDs 为已读的消息 ID，发送方把对应记录标成已读 |
| `file-offer` | → 对端 | 文件预告：ID / FileName / FileSize |
| `file-reply` | ← 接收方 | 预检应答：send / probe（同名，报长度+hash）/ reject（空间不足） |
| `file-resume` | → 对端 | 前缀校验通过，从 Offset 续传 |
| `file-skip` | → 对端 | 对端已有相同文件，直接复用免传 |
| `file-chunk` | → 对端 | 分块数据 + Seq |
| `file-end` | → 对端 | 传输完成 |
| `folder` | → 对端 | 文件夹传输：begin / dir / end（按 RelPath 还原结构） |
| `folder-reply` | ← 接收方 | 文件夹预检应答：send / reject（空间不足整包拒绝） |
| `xfer` | 双向 | 未完成任务表：握手后双方各发一次，供断线自动续传对账 |
| `relay-info` | → 对端 | 本机中继收件地址公告：RelayURL / RelayPin / RelayHandle / RelayCapability（只经密文会话传输） |
| `bye` | 双向 | 断开 / 拒绝 / 「对方是自己」信号（带签名，密封在信封内；握手前的协议版本拒绝例外，走明文） |
| `ping` | → 对端 | 30s 保活（90s 无帧判离线） |

> 表中 `addr` 及以下的业务帧**不会以明文出现在线上**：握手完成后它们全部被密封进 `envelope` 帧，表格描述的是信封内层载荷的语义；握手后收到明文业务帧即断开，不降级。当前协议版本 `2`、固定套件 `BN-X25519-AESGCM-1`，版本或套件不符立即拒绝，与信封出现之前的旧客户端不互通。

### internal/cryptoenvelope —— 应用层密文信封

TLS 之上的**第二层应用层加密**：X25519 密钥协商 + HKDF-SHA256 派生双向会话密钥 + AES-256-GCM 信封 + Ed25519 签名握手。纯算法包，无网络、无状态持久化；密钥材料来自 internal/identity，接线在 internal/chat。

- **密钥协商**：hello 携带签名的密钥 bundle（指纹/deviceId/长期 X25519 公钥/轮换签名预密钥）+ 每次连接随机 nonce；发起方再出 fresh ephemeral，三个 DH 拼合后以 transcript 哈希为 salt 经 HKDF 派生 **A>B / B>A 两个方向独立密钥**与会话 ID（sid）——每次连接密钥全新，跨会话重放必然失败
- `EstablishInitiator` / `EstablishResponder`：协商两侧入口（生成 ephemeral、验证签名 hello、算 DH、派生密钥与 sid）
- `SealSession` / `OpenSession`：业务帧 canonical JSON → AES-256-GCM 密封/解开；nonce 由严格连续计数器派生（`"BNv"` 域），AAD 绑定发送者/接收者指纹 + sid + seq——篡改、重放、乱序、跨会话一律拒绝
- `KeyConfirm` / `CheckConfirm`：握手后的双向密钥确认（独立 `"BNc"` nonce 域，杜绝与业务帧同 key 同 nonce 的 GCM 复用）
- `SealECIES` / `OpenECIES`：离线单条消息信封（fresh ephemeral + 发送者签名 + MAC），密文中继的离线私聊载体——`Seq` 携带目标预密钥 ID，接收方按它取预密钥试解密

### internal/chat —— 核心枢纽

**Hub**（`hub.go`）：

- `Listen(port)` 监听（占用返回错误，由应用层弹框协商）、`Relisten(port)` 换端口（先在新端口监听成功再关旧的，失败不影响旧服务）；`Connect(addr, expectFP)` 拨号（TCP 10s 超时；握手/发 hello 30s；**等待对方同意无超时**，用户可 `CancelConnect` 取消）
- 同意流程：入站先注册 pending 再回调 `OnPairRequest` 等界面答复；`Respond(id, allow)` 同意路径回发 hello + 保存联系人，保证双方列表一致
- **应用层密钥协商**：hello 互认后经 `key-init` + 双向 `key-confirm`（15 秒时限）用 cryptoenvelope 派生双向会话密钥；失败/版本不认/超时即断连，不降级明文。协商通过后 `session.write` / 读循环统一 `SealSession`/`OpenSession`——线上业务帧只见 envelope 密文，篡改/重放/乱序/明文帧一律断开且不落库
- **已是好友自动同意**：通讯录里已有对端指纹则跳过询问（对方重连即自动上线）
- **禁止自连**：入站发现对端指纹 == 本机 → 回 `bye`；出站收到 `bye` 或本机指纹 → 报「不能添加自己」；启动时清理历史自连联系人
- 发送：`SendText`（消息带 ID）；`SendFile` / `SendFolder`（先经 `file-reply`/`folder-reply` 做空间与同名预检，再发分块；文件夹按原结构、空目录也还原、跳过符号链接）；相同文件直接复用、半成品可断点续传；300ms 节流的进度回调（文件夹按整体汇总）
- **已读回执**：`SendRead` 发 `read` 帧，对方按 ID 把消息标成已读并回调 `OnRead`——气泡上单对钩=已发送、双对钩=对方已读；老版本对端的消息没有 ID，不参与回执
- 会话：每对端一个 `session`（读循环 + ping 循环 + 写锁），新连接替换旧连接
- **断线自动重连**：hello 交换监听端口存成可重连 `ip:port`；`StartAutoReconnect` 后台每 4s 对离线好友重试，已是好友自动同意、无弹窗，恢复后即显示在线可发消息
- **固定端口 + 地址同步**：监听端口写入 `settings` 表（`listen_port`），占用时弹框让你指定而非静默换随机；换端口后 `AnnouncePort` 通过 `addr` 帧通知在线好友、主动重连离线好友，通讯录地址始终是当前 `ip:port`。监听就绪后才启动重连，确保握手端口正确

**群聊**（`group.go`）：群 ID 独立命名空间 `g:<24字节hex>`；创建者可邀请/移除/改名，普通成员只能退出；**创建者退出不解散群**——标记 ownerless、管理暂停、聊天继续。每群一把 epoch 群密钥（AES-256-GCM），成员变更即轮换、旧世代保留到中继 TTL；密钥只经点对点密封信道分发（在线会话信封/离线 ECIES），绝不进群信封。群消息装 `mode=group` 密文信封（发送者 Ed25519 签名 + 公钥自证指纹），发送方冻结成员快照逐成员投递（在线直连透传 / 离线投中继邮箱），逐人如实记录 delivered/queued/stored/failed；接收侧验签/验 AEAD/验成员、双重去重（信封摘要 + `(conv_id, sender_fp, msg_id)` 唯一索引）后短事务落库。群已读按人记账，发出气泡显示「已读 x/n」；新成员只收入群后的消息。

**schema 迁移**（`migrate.go`）：`meta.schema_version` 驱动的迁移 runner（当前 v3）。每步迁移一个事务、失败回滚冒泡成启动错误；对写过数据的旧库先 `VACUUM INTO` 备份到 `BirdNetData/backups/`（不写系统 Temp）；v1→v2 补齐群聊/中继列、合并删除临时表 `relay_peers`、旧消息按方向回填发送者并去重后建唯一索引；v2→v3 落地按需分享的持久表（`shares` / `share_downloads`）。

**Store**（`store.go`）：单个 **SQLite 数据库 `birdnet.db`**（WAL 模式，纯 Go 驱动 `modernc.org/sqlite`，无 cgo），对外 API 签名与旧版 JSON 存储完全一致。

| 表 | 内容 |
|---|---|
| `contacts` | 联系人（FP 唯一键；`Name` 设备名由对端同步，`Alias` 本机备注独立字段互不覆盖） |
| `messages` / `conversations` | 聊天记录（`seq` 自增 + `(conv_id, seq DESC)` 索引分页）；单聊 `conv_id = 对端指纹`，群聊 `conv_id = g: 前缀群 ID`（`conversation_members` 群成员快照、`read_receipts` 群已读记账均随群聊启用）；消息带发送者归属 `sender_fp` 与 `(conv_id, sender_fp, msg_id)` 部分唯一索引（重复投递幂等兜底） |
| `conv_state` | 每个会话的未读数（打开清零，重启保留） |
| `settings` | 同名处理策略（suffix / ask）+ 固定监听端口（`listen_port`） |
| `transfers` | 未完成的传输任务（ID/方向/对端/路径/大小），重连后据此自动续传，完成即删，7 天过期；`files` / `transfer_pieces` 为 BT 预留 |
| `relay_config` / `relay_outbox` | 中继两表：本机中继配置与邮箱凭证 / 待投递的密封信封队列（入队幂等 + 退避重试）。对端的离线加密材料与投递地址存 `contacts` 正式列（v1→v2 迁移把阶段 3 的临时表 `relay_peers` 合并进去后删表） |
| `group_keys` / `crypto_replay` / `envelope_dedup` | 群聊密码学状态：epoch 群密钥（旧世代保留到中继 TTL）/ 群序号计数器 / 信封摘要 dedup（中继重投去重） |
| `downloads/` | 收到的文件（重名加 ` (1)`）；文件夹按原结构落盘（同名加 `.年月日时分秒`）；点开头的隐藏名（`.cargo`）加尾缀后仍保留原名；半成品保留供续传。**文件本体不入库**，库里只存路径与大小 |

首次启动由 `legacy.go` 在**一个事务**里导入旧 `contacts.json` / `history/*.jsonl` / `unread.json` / `settings.json` / `transfers.json`，成功后归档到 `legacy-backup/`（保留不删）；失败回滚下次重试。详见[数据存储](docs/storage.md)。

### internal/relay —— 密文中继服务

独立控制台程序 `cmd/birdnet-relay`（不塞进 GUI 进程）：TLS 服务（自签 Ed25519 证书，同数据目录重启 pin 不变）+ 邮箱/能力认证 + 密文队列。协议为 TLS 上的 JSONL（无 WebSocket）：`register-inbox` / `auth-challenge` / `auth-response` / `submit` / `poll` / `ack` / `cancel` / `revoke` / `ping`（`group-admin` 始终未启用——群状态经点对点密封分发（group-state），不经中继管理，中继对群不可见）。

- **只见密文**：信封白名单校验拒绝一切明文业务帧（text/file-offer/folder 等）；表只存句柄/哈希/密文 BLOB/摘要/大小/过期时间；`secure_delete=ON`（不宣称 forensic 擦除 WAL/free-page）
- **邮箱/能力认证**：handle/secret/capability 三元组由客户端随机生成，中继只存 SHA-256 哈希；认证是 HMAC 挑战应答（`HMAC-SHA256(key=SHA256(secret), 域+handle+nonce)`），secret 永不上线；读写分离——poll/ack/revoke 需邮箱认证，submit/cancel 只需 scoped capability
- **配额与 TTL**：默认每邮箱 64 MiB / 10,000 条、TTL 7 天、信封上限 4 MiB、每 IP 令牌桶限流——全部命令行可配
- **at-least-once**：poll 不删除，ack 才删；重复提交同 `(handle,msgId)` 幂等
- 部署与运维（pin 分发、备份、滥用防护）见手册[中继部署](docs/relay-deploy.md)

### internal/relayclient —— 中继客户端

- **pin 纪律**：`New(addr, pin)` 的 pin 必填（SPKI SHA-256，64 hex）——不存在无 pin 的连接路径，禁止静默 TOFU；TLS 跳过系统 CA 改由 SPKI pin 钉扎，证书有效期仍校验；地址可变，pin 不可静默变
- `Register`（幂等注册）/ `Connect`（认证长连接）/ `Poll` / `Ack`（幂等）/ `Submit` / `Cancel` / `Ping` / `RotateCapability` / `DeleteInbox`；同连接请求串行对账，单次往返限 30 秒
- `NewBackoff`：断线退避（翻倍封顶，成功归零）
- `bnrelay://主机:端口/<pin>` URL：`ParseURL` / `FormatURL`——中继启动时打印，由运维分发给用户粘贴

### internal/chat 的中继接线（relay.go）

私聊中继为可选：在线永远优先直连；对方不在线时，文本消息经 ECIES 信封密封后投递到对方的中继邮箱（`relay-info` 帧在密文会话里交换收件地址，对端加密材料在每次直连握手时缓存）。离线消息立即记入本机发件（语义：已投到本机发件队列）+ 入 `relay_outbox` 退避重试队列；接收侧长连接轮询取回，逐只试解密验签落库（按消息 ID 幂等去重）后 ack。离线通道受理三类信封：私聊文本（ECIES）、群文本/群已读（mode=group 群信封）、ECIES 密封的 group-state 帧；文件传输不在离线通道受理。

### internal/chat · share.go —— 按需分享

发送文件/文件夹的入口统一走分享：线上只出现一张 `kind=share` 的分享卡，接收方点「下载」才开始传输。每次分享显式选「复制分享」（快照到 `downloads/BirdNetShares/<分享ID>/`，之后源随便移动/删除）或「原地链接」（零复制，发送方须在线、源不能动；Windows 上文件夹由 internal/sharemark 打资源管理器图标标记）。传输 ID 按接收者派生（`sha256("birdnet-share/"+分享ID+"/"+接收者)` 取前 12 字节 hex），双方独立算出同值、跨重启稳定，续传沿用；接收侧 `.part` 暂存 + 分块序号 + 声明大小 + 整文件 sha256 验收通过才原子落盘，`route=share` 的任务不参与自动续传（重启后只显示「继续下载」）。发送者本地路径只存 manifest（`shares` 表），不上线。手册：[docs/modules/share.md](docs/modules/share.md)。

### internal/sharemark —— 分享文件夹标记

「原地链接」在 Windows 资源管理器里给被分享的文件夹打自定义图标（desktop.ini 的 `IconResource`）。journal-first：先记账（`share_marks` 表）后动文件，崩溃后可恢复；原文已有 IconResource 或 UTF-16BE 编码绝不碰文件；同一目录被多个分享引用时计数，归零才恢复；非 Windows 平台只记账（应用内「直链共享中」徽章的唯一依据）。手册：[docs/modules/sharemark.md](docs/modules/sharemark.md)。

## 通信流程

**配对（扫码）**：
```
A 生成二维码 birdnet://ip1,ip2,...:port/<指纹64>/<设备名>
B 扫码解析 → 依次尝试各地址 TCP 连接 → TLS 握手（校验指纹）
A 弹「连接请求」（已是好友则自动同意）→ 同意 → 双向 hello → X25519 密钥协商 + 双向 key-confirm → 会话建立（此后线上只有 envelope 密文帧）
```

**发文件**：`file-offer(ID/name/size)` → 接收方立即创建下载文件 → `file-chunk×N` → `file-end` → 双方各自记入聊天记录（接收方记 `Path`，发送方记原路径）。

## 数据存储

```
<Windows exe 所在目录>\       # 用户硬性要求；Android 为应用专属目录
├── BirdNet.exe
├── BirdNetData/
│   ├── identity.json         # 本机身份（私钥 + 设备名，仍由 internal/identity 直接管理）
│   ├── birdnet.db            # 主数据库（WAL 模式）
│   ├── birdnet.db-wal / -shm # 运行时 WAL 日志与共享内存索引
│   ├── instance.lock         # 单实例 PID 锁（退出删除）
│   └── legacy-backup/        # 旧 JSON 数据导入后归档（可选）
└── downloads/                # 收到的文件 / 文件夹
```

- **Windows**：身份/数据库/锁必须放在 exe 同级 `BirdNetData/`，下载放在 exe 同级 `downloads/`；**禁止改为 `%APPDATA%` 或其他位置**。`go tool mygo build` 会清空 `build/windows-amd64/`，需要保留数据时先把 exe 复制到长期使用目录再运行
- **Android**：应用专属目录（`getExternalFilesDir`）

> ⚠️ 不要把数据目录放进网盘同步盘（OneDrive / 坚果云）或网络共享盘：WAL 依赖本地文件锁与 `-shm`，同步客户端可能只复制 `.db` 而忽略 `-wal` 导致库损坏。备份请用 SQLite 的 `.backup` / `VACUUM INTO`。目录位置仍按用户选择执行，只提示风险，不自动搬迁。
> 同一数据目录有单实例锁，不能同时启动两个实例。

## 构建与运行

```bash
# 依赖：Go 1.27+（mygo 通过 go tool 机制自带构建器）

# 开发调试（带控制台窗口，无图标，正常现象）
go run .

# 构建正式测试用的 exe（带图标、无命令行窗口），直接在构建目录里使用
build.cmd        # Windows：等价于 go tool mygo build

# 静态检查与测试
go vet ./...
go tool mygo vet
go test ./...

# Android：需 Android Studio / NDK
go tool mygo build android   # 产物在 build/ 下

# 中继服务（独立控制台程序，不走 mygo 打包）
go build -o /path/to/relaydir/birdnet-relay ./cmd/birdnet-relay
# 部署与 pin 分发见手册「中继部署」页
```

> 注意：普通 `go build` 编出的 exe **没有图标且带命令行窗口**——图标等 Windows 资源
> 由 `go tool mygo build` 临时生成嵌入（syso 用完即删，不入库）。详见手册[构建与部署](docs/build.md)。

运行后在「设置」里可改设备名、监听端口（默认 27950，被占用时弹框让你指定而非静默换随机）与同名处理策略（自动加尾缀 / 每次询问）。

## 关键实现约定

BirdNet 是 immediate-mode UI，以下纪律直接决定性能与正确性：

1. **视图代码里禁止系统调用**。每帧都会重建整个界面——曾经 `net.Interfaces()`（GetAdaptersAddresses，单次几毫秒）被逐帧调用导致拖动卡顿。现在本机 IP 走 `application.ips` 缓存 + 后台 10s 刷新。
2. **输入框用稳定 key**。清空文本靠 `*draft` 指针同步（编辑器与指针共享字符串），不要换 key 重建元素——那会丢失焦点。
3. **拖放事件要防重**。一帧内可能多次构建视图，`DroppedFiles()` 会重复返回同一批文件，用「内容 + 时间窗」去重后再发送。
4. **动画模式**：悬停变色用 `AnimateColor`；按压/入场用 `AnimatePose` + 弹簧（`ui.Snappy`；弹窗面板入场用拉大行程的 `modalSpring`）；出现/消失用共享的 `reveal`（`ElementTransition` Collapse）；气泡入场用 `ui.Local` + 首帧起始姿态 + `c.Invalidate()`。
5. **Hub 回调在 goroutine 上**，界面层一律 `a.update(fn)`（内部 `win.Update`）切回主线程。

## 测试

- `internal/chat/hub_test.go`：**真实回环集成测试**——两个 Hub 通过 TLS 回环连接（完整信封握手），覆盖文本/文件/文件夹传输、同意流程、取消连接、改名同步、自动同意、自连拒绝、随机命名、联系人持久化、协议帧往返
- `internal/chat/envelope_wire_test.go`：**信封线上集成测试**——手工编写的线上对端经真实 TLS + 完整协商接入 Hub，断言线上字节只有密文信封（不含正文/文件名/指纹），并注入篡改/重放/乱序/跨会话信封与明文帧验证 fail-closed（断开且不落库）
- `internal/chat/relay_e2e_test.go`：**中继离线私聊端到端测试**——真实中继服务 + 两个真实 Hub，覆盖离线文本全链路（含中继库明文哨兵扫描）、幂等去重、outbox 退避补投、pin 纪律
- `internal/chat/group_test.go`：**群聊三客户端回环测试**——三个真实 Hub（TLS 直连）+ 真实 loopback 中继，覆盖建群/邀请/移除/退出、创建者退出转 ownerless、离线群消息经中继（密文哨兵扫描）、重复投递幂等、部分已读记账、新成员无历史、非成员拒收
- `internal/chat/migrate_test.go`：**schema v1→v2 迁移测试**——真实旧库（v1 引导基线手工建出）验证备份生成、发送者回填、重复消息去重后唯一索引、relay_peers 合并、失败整体回滚、新装不备份
- `internal/chat/share_test.go`：**按需分享端到端测试**——真实 TLS 回环：分享卡（点下载前零文件流动）、复制/原地链接下载全链路、取消传播、源失效拒绝、不自动续传、损坏数据拒收、路径逃逸防护；`internal/sharemark/sharemark_test.go`：文件夹标记账本（Linux 全量可跑）
- `internal/app/share_ui_test.go`：headless 视图测试——分享方式弹窗、分享卡各状态渲染、标记失败确认弹窗、分享卡右键复制
- `internal/relay/`：**中继服务测试**——真实 TLS 回环端到端：全链路、明文业务帧显式拒绝、密文存储哨兵验证、认证失败、错误 pin 全失败路径、配额/TTL/限流/撤回/吊销
- `internal/relayclient/`：URL 解析、pin 必填纪律、凭证生成、退避序列
- `internal/app/main_test.go` 等：`ui.NewTester` headless 视图测试，覆盖界面渲染、文件气泡定位按钮、拖放接收、回车发送后焦点保持；另有 `layout_test.go`（exe 同级布局 + `%APPDATA%` 源码守卫）、`data_dir_test.go`（数据目录/实例锁/启动错误面板）、`relay_ui_test.go`（中继配置弹窗）
- 运行：`go test ./...`

## 已知限制

- 扫码添加依赖 Android 相机权限；PC 端只能通过 IP 直连添加
- 文件夹内符号链接跳过，只传普通文件与目录
- 「打开所在文件夹」「复制路径」仅在桌面端提供；手机上用「另存为」取出文件，不支持发送文件夹
- 同一时刻每个联系人只保留最新一条会话（旧连接被顶掉）
