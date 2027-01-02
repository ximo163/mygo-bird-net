# internal/chat（核心枢纽）

BirdNet 的业务核心：`Hub` 管连接与会话，`Store` 管持久化。本包不依赖任何 UI——Hub 的回调都在 goroutine 上触发，由界面层负责切回主线程。

## hub.go —— Hub

### 生命周期与身份

| API | 说明 |
|---|---|
| `NewHub(dataDir, windowsDownloads...)` | 加载/生成身份（internal/identity）、打开 Store；显式传下载目录（Windows 为 exe 同级 `downloads/`，`run()` 在所有平台都带参调用、非 Windows 传空串——空串等同不传，回落 `dataDir/downloads`）；启动时清理历史遗留的自连联系人（FP==自己） |
| `Fingerprint()` / `Name()` | 本机指纹 / 当前设备名 |
| `SetName(name)` | 改设备名，持久化到身份文件，并向所有在线好友广播 `rename` 帧（对端只更新 Name，不动 Alias 备注、可重连地址 `addr` 与加好友时间 `addedAt`——`addr` 是自动重连唯一依赖的持久化状态） |

### 监听与拨号

| API | 说明 |
|---|---|
| `Listen(port)` | 监听并返回实际端口；`port=0` 为随机端口。占用时返回错误（由应用层弹框协商，不静默换随机） |
| `Relisten(port)` | 换端口：先在**新端口监听成功**再关旧监听；失败时旧监听不变。返回实际端口 |
| `StopListen()` / `Listening()` | 停止监听 / 当前监听端口 |
| `Connect(addr, expectFP)` | 出站连接：TCP 拨号 10s 超时 → TLS 握手（`expectFP` 非空时钉扎校验指纹）→ 发 hello（携带签名的应用层密钥材料）→ 等对方同意（**无超时**）→ 校验对方 hello 与密钥材料 → **X25519 密钥协商 + 双向 key-confirm**（`establishInitiator`，15s 时限）→ 建会话。读到的 hello 除版本/套件校验外，还要求 `hello.FP == TLS 已验证证书指纹`——出站方向同样绑定；会话 key、联系人身份只用证书派生 FP，不接受自报字符串。密钥协商失败即断连，不建会话、不存联系人、不降级明文 |
| `CancelConnect()` | 取消进行中的出站连接（关闭拨号连接，Connect 返回 `errCanceled`） |

### 同意流程

入站连接（`acceptInbound`）：

1. TLS 握手（服务端强制客户端证书）→ 读对方 hello（`FP`/`Name` + 签名的应用层密钥材料 `Hello`）；版本/套件不符回带原因的 `bye`；`hello.FP` 必须等于 TLS 已验证叶证书派生的指纹，不符直接断开——**身份只认证书派生 FP**，PairRequest、会话 key、联系人全用它。密钥材料同时验签（Ed25519 签名覆盖 bundle+nonce，验签公钥取自 TLS 证书），签名无效或 bundle 指纹与证书不符同样断开
2. **自连拒绝**：对端证书 FP == 本机指纹 → 回发 `bye` 帧后关闭（直接关闭只会让对端报「没有完成握手」，所以显式发 bye）
3. **已是好友**：通讯录已有该指纹 → 自动同意，直接建会话（不弹窗，联系人上线状态即时更新）
4. 否则注册 pending → 回调 `OnPairRequest`（界面弹窗，无超时可等待）

`Respond(id, allow)` 答复：

- 同意：回发 hello（带本机签名密钥材料）→ **X25519 密钥协商 + 双向 key-confirm**（`establishResponder`，15s 时限，失败即断连且会话不入册）→ **保存联系人**（保证双方列表一致）→ 建会话；顺序必须是先放 pending 再答复
- 拒绝：发 `bye` 后关闭

### 应用层密钥协商与密文边界

hello 互认之后、业务帧启动之前，会话必须完成 X25519 密钥协商与双向 key-confirm——**这是建会话的前置条件，失败即断连，不降级明文**（信封结构与算法见 [internal/cryptoenvelope](cryptoenvelope.md) 与[协议与流程](../protocol.md)「应用层密文信封」节）：

- `establishInitiator`（出站）/ `establishResponder`（入站）：发起方发 `key-init`（32 字节 fresh ephemeral），双方各自算三个 DH、以 transcript 派生双向独立会话密钥与 sid，随后**双向 key-confirm**——各自用发送方向密钥密封常量消息、校验对端确认。两侧都是先写后读，无顺序死锁
- **协商时限 15 秒**（`keyExchangeTimeout`，测试可替换缩短，同 `diskFree` 先例）：对端不发或拖延确认不能让用户同意后的会话永久挂起，超时按确认失败断开
- key-confirm 校验失败、协商超时、密钥材料无效——一律断连：**会话不入册、联系人不落库**，不留下「在线但实际已死」的僵死会话（readLoop 尚未启动，没人清理它）。出站方向 `Connect` 直接把错误返回给调用方
- 入站侧沿用 `acceptInbound` 读 hello 的同一个 reader 进会话：对端流水化发来的 `key-init` 可能已缓冲在里面，新建 reader 会丢掉这些字节、协商永远等不到
- **联系人在 `registerSession`/`start` 之前落库**：会话一启动 readLoop 就可能处理对端的 `addr`/`rename` 帧，它们只更新已在通讯录的记录——联系人还没落库时收到的更新会被静默丢弃
- **同一好友有两条连接时怎么取舍**（`session.replaces`）：登记先后不等于连接先后，所以按连接开始的时刻比。同方向留后开始的，迟到的旧连接不会顶掉新连接；双方同时互拨（方向相反、时间交叠，窗口 5 秒）时，两端都留指纹较小的一方发起的那条，避免各留一条又互相关掉。没登记上的那次连接按成功处理，因为好友已经在线

建会话之后，线上进入**密文边界**：

- `session.write()` 是**一切业务帧的唯一出口**（文本/文件/文件夹/续传/改名/addr/已读回执/ping/xfer/bye 全部在内）：统一 `SealSession` 密封成 `envelope` 帧写出——会话密钥未建立时直接报错，不存在明文旁路；只有握手阶段的 `hello`/`key-init`/`key-confirm` 走 `writeClear` 明文帧
- `readLoop` 是**一切输入的唯一入口**：只接受 `envelope` 帧——握手后收到任何明文业务帧立即断开（fail-closed）；信封经 `OpenSession` 校验版本/模式/sid/严格连续计数器后 AEAD 解开，篡改/重放/乱序/跨会话信封都解不开，同样立即断开、不落库；解出的内层帧若是 `hello`/`key-init`/`key-confirm`/`envelope`（嵌套信封）也视为攻击，断开
- 因此协议层的 `text`/`file-*`/`folder` 等帧永远不会以明文出现在线上——TLS 退居第二层保护，线上字节里只有信封的 nonce/计数器/密文

### 会话管理

- 每个对端一个 `session`：读循环（`readLoop`）+ ping 循环（`pingLoop`）+ 写锁；**新连接替换旧连接**（同一联系人只保留最新会话）
- 在线判定：30s 保活 ping（经 `write()` 密封在信封内发出），90s 无帧判离线（`IsOnline` / `OnlineFPs`）
- `Disconnect(fp)` 主动断开

### 自动重连

- 握手 hello 交换 `Port`（监听端口）；保存联系人时用「对端 IP + 该端口」得到可重连 `ip:port`，老版本对端退回只存 IP / 拨号地址
- `StartAutoReconnect(interval)` / `StopAutoReconnect()`：后台定时（默认 4s）对离线联系人用保存地址重新拨号，已是好友自动同意、无弹窗
- 重连重新保存联系人（入站自动同意走 `Respond`、出站拨号走 `connect`）时，已是好友的记录从旧记录带回 `AddedAt`（加好友时间）——`SaveContact` 是整行 UPSERT、空值也覆盖，不带回原值，老好友每次重连都会把加好友时间改写成本次连接时间（issue #37，与 rename 帧的保留字段面同族）
- 同一指纹并发只跑一个重连；等待同意 8s 超时；后台重连不占用 `CancelConnect` 的目标，且传 `expectFP` 做指纹钉扎
- **同一保存地址出现新身份即停连**：重连撞上指纹不匹配（`identity.ErrFingerprintMismatch`，`errors.Is` 识别）时把联系人记入 `staleIdentity`，提示一次重新确认并停止后续拨号——不静默重试、不静默信任；`registerSession` 在该指纹的会话重新建立时清除标记（对方携同一身份回来或重新配对成功后恢复自动重连）
- 应用层在端口协商（`startListening`）成功后才调用 `StartAutoReconnect`，确保握手 `hello.Port` 是实际端口

### 端口固定与地址同步

- 监听端口持久化在 `settings` 表的 `listen_port`；启动时固定用它，占用则弹框让用户输入空闲端口（`1-65535`），循环直到成功
- `AnnouncePort()`：端口确定/变化后调用——在线会话发 `addr` 帧即时更新；离线好友主动拨号重连，握手 `hello.Port` 带新端口。好友关系自动信任，保留备注/设备名；老版本好友忽略 `addr` 帧但重连仍能更新地址
- `readLoop` 收到 `addr` 帧由 `updatePeerAddr` 处理：用 TLS 连接的对端 IP + 帧里的 Port 更新通讯录地址

### 发送

| API | 说明 |
|---|---|
| `SendText(fp, text)` | 文本消息（生成消息 ID 供已读回执）；在线时双方各自落盘聊天记录。对方不在线时走中继离线路径（见 relay.go 一节）：有对方中继材料则密封投递并入本机发件，没有则报「对方不在线/缺中继材料」 |
| `SendRead(fp, ids)` | 已读回执：把已读的消息 ID 发给对方（离线/为空是空操作） |
| `SendFile(fp, path)` | 发单个文件：`file-offer` → 等 `file-reply` → 视情况 `file-skip`/`file-resume` → 64KiB `file-chunk` × N → `file-end` |
| `SendFolder(fp, dir)` | **按原目录结构发送**（不再 zip）：`WalkDir` 收集文件与目录 → 登记任务 → `folder/begin` → 等 `folder-reply`（空间预检）→ `folder/dir`（含空目录）→ 每个文件走 offer/reply/chunk/end（带 FolderID+RelPath）→ `folder/end`；完成才删任务，中断则留着重连自动续传 |

`prepareSend` 是两种发送共用的预检：收到 `probe`（对端已有同名）时比对 sha256——整文件一致就发 `file-skip` 复用；续传模式下前缀一致则发 `file-resume(offset)` 从断点补；都不一致则从头发。`reject` 直接返回错误，整包收手。

**应答分发（awaitReply / dispatchReply）**：发送方写请求后调 `awaitReply(id)` 等应答，readLoop 读到的 `file-reply`/`folder-reply` 由 `dispatchReply` 按 ID 分发。「写请求」与「注册等待 channel」之间存在窗口，CPU 饥饿下对端应答可能先于注册到达——`dispatchReply` 找不到等待者时**缓冲进 `earlyReplies` 而不是丢弃**（上限 128 条防垃圾泛洪），`awaitReply` 注册时先取缓冲。丢弃早到应答曾让发送方挂到 awaitReply 超时（issue #17 根因）。

**占位消息（传输中气泡）**：发送方 `SendFolder` / `sendPath` 与接收方 `handleFolder(begin)` / `beginRecv`（单独文件）都会先回调 `OnMsg` 一条 `Pending=true` 的占位消息（仅 UI，不落盘），完成时按同一 ID 回调正式消息（接收方 `AppendMsg` 落盘），失败则回调 `Failed=true`（不落盘）并结束进度。界面层按消息 ID 原位替换，气泡即进度条；连接断开时 `cleanupRecv` 把没走完的占位标成失败。

进度回调 `OnProgress(dir, name, sent, total)` 发送方/接收方都有：块级事件按整个传输共享节流 300ms（文件夹里大量小文件若按单文件节流，整个传输一个事件都发不出来），且**每个文件边界无条件推进一次**（次数受文件数限制）；传输开始先发一条初始事件。复用与续传跳过的字节也计入，进度能走到 100%。

### 接收

`readLoop` 分发各帧：`text` 落盘 + 回调（带 ID，老版本对端不带 ID 就本机生成，只是没有回执）；`read` 帧由 `recvRead` 处理——`Store.MarkMsgsRead` 按 ID 标记已读并回调 `OnRead`；`group-envelope` / `group-state` 帧分流到群受理管道（见 [group.go](#groupgo)）；文件帧由 `beginRecv`/`recvChunk`/`endRecv`/`recvResume`/`recvSkip` 处理。`beginRecv` 先做空间预检（`spaceEnough`，Windows `GetDiskFreeSpaceEx` / Unix `Statfs`，预留 1 MiB）与同名决策，再回 `file-reply`，不足直接 `reject` 且不创建任何文件。`folder` 帧由 `handleFolder` 处理：begin 按**文件夹总字节数**一次性预检、决定整个文件夹的同名策略（只弹一次窗），dir 建子目录（含空目录），end 记一条 `Kind=folder` 消息；文件夹内文件按 RelPath 落盘、不单独记消息，RelPath 做 `..` 逃逸校验。

`recvResume` 打开已有半成品并 `Seek` 到断点；`recvSkip` 保留原文件一个字节都不写；`cleanupRecv` 断开时只关句柄、**保留半成品**供下次续传，对端目录里多出来的文件一律不动。

**续传认领**：`handleFolder(begin)` / `beginRecv(offer)` 先按 ID 查任务表，命中本机未收完的任务就直接用记录里的落盘路径与 `resume` 模式（不弹同名窗、不另存），空间预检按「总量 − 已收」算缺口。详见 [xfer.go](#xfergo)。

### 设置与回调

| 项 | 说明 |
|---|---|
| `Settings` / `SaveSettings` | 读写 `settings` 表单行：`ConflictPolicy`（`ConflictSuffix` 默认自动加尾缀 / `ConflictAsk` 每次询问）+ `ListenPort`（固定监听端口，0=未确定） |
| `OnConflict` | 接收方遇到同名且策略为 ask 时回调；UI 阻塞等用户点「覆盖复用 / 断点续传 / 新尾缀」，未接 UI 时兜底为另存 |
| `OnNotice` | 把「磁盘空间不足，已拒绝」等提示回传 UI |
| `OnRead(fp, ids)` | 对方回执已读时触发：UI 把对应发出的消息从单对钩改成双对钩（群聊里 fp 为群 ID，配合 `GroupReadCounts` 刷新「已读 x/n」） |
| `OnGroupEvent(groupID)` | 群列表/成员/状态变化时触发（建群、入群、成员变更、ownerless 公告等）：UI 据此刷新群列表与群管理弹窗缓存 |

### 工具函数

- `LocalIPs()`：枚举本机私有 IPv4（GetAdaptersAddresses）；**有成本，禁止每帧调用**——界面层用缓存（见[实现约定](../conventions.md)）
- `isPrivate(ip)`：RFC1918 判断

## store.go —— Store（SQLite 单库）

### 数据文件

Windows 固定布局（见 [数据存储](../storage.md)）：

```
<exe 所在目录>/
├── BirdNetData/
│   ├── birdnet.db      # 主数据库（WAL 模式）
│   ├── birdnet.db-wal  # 运行时 WAL 日志
│   ├── birdnet.db-shm  # 运行时共享内存索引
│   └── identity.json   # 身份（仍由 internal/identity 直接管理，不入库）
└── downloads/          # 收到的文件（文件本体不入库）
```

驱动 `modernc.org/sqlite`（纯 Go，无 cgo）。`NewStore` 打开数据库后建表、设置
`journal_mode=WAL` / `busy_timeout=5000` / `foreign_keys=ON` / `synchronous=NORMAL`，
连接级的几项写在打开参数里、对每条连接生效；`SetMaxOpenConns(4)` 支持读并发；写事务由 `Store.mu` 串行（SQLite 单写者）。
用普通文件路径打开，不用 `file:` URI（Windows 路径转义坑）。

### 表与数据结构

```go
Contact{ FP, Alias, Name, Addr, AddedAt }
Msg{ ID, Dir, Kind, Text, Name, Size, Path, At, Read, Pending, Failed,
     SenderFP, SenderDeviceID, GroupEpoch } // v2 起：发送者归属与群密钥世代
```

当前 schema 版本为 **v2**（`meta.schema_version`；v1 是引导基线，迁移机制见下文 [migrate.go](#migratego-schema-runner)）。

| 表 | 内容 |
|---|---|
| `contacts` | 联系人（`fp` 主键；`alias` 备注与 `name` 设备名独立字段）。v2 起兼存中继材料：`pubkey` / `device_id` / 签名 `bundle` / `bundle_verified`（离线 ECIES 密封目标，直连握手时验签缓存）+ 对端中继地址 `relay_url` / `relay_pin` / `relay_handle` / `relay_cap` |
| `conversations` | 会话；单聊 `id = 对端指纹`（`kind=direct`），群聊 `id = g: 前缀群 ID`（`kind=group`，含 `creator` / `ownerless` / `revision` / `epoch`） |
| `messages` | 消息，`seq` 自增主键 + `(conv_id, seq DESC)` 索引；v2 起带发送者归属 `sender_fp` / `sender_device_id` 与 `group_epoch`，并有 `(conv_id, sender_fp, msg_id)` 部分唯一索引（重复投递幂等兜底）；`Pending`/`Failed` 仅 UI 用，正常不落盘 |
| `conv_state` | 每会话 `unread` / `last_read_seq` / `pinned` |
| `settings` | 单行设置（`conflict_policy` / `listen_port`） |
| `transfers` | 未完成传输任务 |
| `relay_config` | 本机中继配置单行（`id=1`）：URL / pin / 邮箱 handle / secret / capability（凭证只存本机，中继只存哈希） |
| `relay_outbox` | 待投递的离线信封（私聊/群聊共用；密封信封 + 退避状态）；`UNIQUE(peer, msg_id)` 入队幂等 |
| `conversation_members` | 群成员快照：`conv_id` + `fp` 主键，`role`（creator/member）/ `state`（member/left）/ `device_id` / `name` |
| `read_receipts` | 群聊按成员的已读回执：`conv_id` + `msg_id` + `fp`（阅读者）主键，重复回执幂等（单聊仍用 `messages.read`） |
| `group_keys` | epoch 群密钥：`group_id` + `epoch` 主键；旧世代保留到中继 TTL（7 天）供迟到消息解密，过期启动时清理 |
| `crypto_replay` | 群序号状态：`conv_id` + `sender_fp` 主键（发送侧是本机的持久序号计数器，接收侧记每个发送者已见的最大序号） |
| `envelope_dedup` | 已受理信封的摘要（`digest` 主键）：中继 at-least-once 重投的第一道去重，按 TTL 清理 |
| `share_keys` / `share_marks` / `files` / `transfer_pieces` | 分享 / BT 预留，当前不写入 |
| `meta` | `legacy_migrated`（旧 JSON 导入）与 `schema_version`（结构迁移）两个独立标记 |

### API（签名与旧版 JSON 存储完全一致）

| 方法 | 说明 |
|---|---|
| `ListContacts` / `SaveContact` / `RemoveContact` | 联系人 CRUD（`contacts` 表；删联系人时一并清消息/未读/会话） |
| `AppendMsg(fp, msg)` | 追加消息：短事务里写 `conversations` + `messages` 两条 SQL |
| `History(fp, limit)` | 走 `(conv_id, seq DESC)` 索引 `LIMIT`，反转成正序；`limit<=0` 返回全部 |
| `MarkMsgsRead(fp, ids)` | 一条带索引的 `UPDATE ... WHERE msg_id IN (...)`，返回实际新标记数（旧版要重写整个 jsonl） |
| `Unread` / `BumpUnread` / `ClearUnread` | `conv_state.unread`（UPSERT / UPDATE） |
| `ClearHistory(fp)` | `DELETE FROM messages WHERE conv_id=?` |
| `UniquePath(name)` / `UniqueFolderPath(name)` | downloads 下唯一文件名 / 文件夹名（空名或 `.`/`..` 才回退兜底名，点开头的隐藏名如 `.cargo` 原样保留）；`beginRecv` / `handleFolder` 落盘后按实际路径名记消息，气泡名与「已保存到 …」始终一致 |
| `SaveXfer` / `DropXfer` / `XferByID` / `Xfers` / `XferIDs` | `transfers` 表的增删查（见 [xfer.go](#xfergo)） |
| `Settings` / `SaveSettings` | `settings` 表单行读写 |
| `DownloadsDir` / `BaseDir` / `Close` | 下载目录（Windows 为 exe 同级 `downloads/`）/ 结构化数据目录（Windows 为 exe 同级 `BirdNetData/`）/ 关闭数据库（WAL checkpoint） |

### legacy.go —— 旧 JSON 数据迁移

首次启动（或 `meta.legacy_migrated` 缺失）时，在**单个事务**里把 `contacts.json` /
`settings.json` / `unread.json` / `transfers.json` / `history/*.jsonl` 导入对应表，
成功才写标记并把旧文件移到 `legacy-backup/`（保留不删）；失败回滚，下次启动重试。
`pruneExpiredXfers` 在启动时清掉超过 `xferTTL`（7 天）的任务。

## relay.go —— 密文中继接线（离线私聊）

私聊中继是**可选项**：对端在线时永远走直连；对方不在线时，若手头有它的中继收件地址（`relay-info`）与签名密钥 bundle，文本消息用 ECIES 信封密封后投进它在中继上的邮箱。协议与部署见[协议与流程](../protocol.md)「密文中继协议」节、[中继部署](../relay-deploy.md)；客户端封装见 [internal/relayclient](relayclient.md)。

存储已并入正式 schema：`relay_config` / `relay_outbox` 两表建库即有；每个联系人的加密材料与投递地址存 `contacts` 正式列（v1→v2 迁移把阶段 3 的临时表 `relay_peers` 合并进去后删除，孤儿指纹先补成行不静默丢失——见 [migrate.go](#migratego-schema-runner)）。`SaveRelayPeerCrypto` / `RelayPeer` 等 API 在 contacts 列上读写。

| API | 说明 |
|---|---|
| `Hub.ConfigureRelay(rawURL)` | 配置本机中继：用户已粘贴/扫码 `bnrelay://` URL+pin（客户端层没有无 pin 的路径）。先验证连通与 pin 再注册/复用邮箱；同地址重配沿用原邮箱，**pin 不同必须先 `ClearRelay`**（显式用户动作，pin 不可静默变）。配置后立即向全部在线好友公告 `relay-info` |
| `Hub.ClearRelay()` / `RelayConfigured()` | 清除配置并停后台循环（中继上的存量消息由 TTL 自然过期）/ 是否已配置 |
| `Hub.SendText` 离线路径 | 对方不在线 → `sendTextOffline`：ECIES 密封（目标=缓存的对端 bundle）→ 入 `relay_outbox` 队列 + 立即尝试一次投递。消息立即记入本机发件并上屏——语义是「已投到本机发件队列」，不代表对方已收到；无中继材料时报错不静默丢 |
| `relayOutboxLoop` | 后台循环：扫到期的 outbox 项逐条 `Submit`；失败按指数退避（5s 翻倍封顶 30 分钟）推迟，成功删项。中继不可达不丢消息 |
| `relayPollLoop` | 长连接轮询本机邮箱：取回的信封按 `mode` 分流受理（见下）；私聊文本落库上屏（**按消息 ID 幂等去重**），解不开的确认丢弃。所有取回消息一律 ack（解不开的永远不会变得可解，留着只占配额）。断线按退避重连 |
| `session.announceRelayInfo` / `handleRelayInfo` | 会话建立后公告本机收件地址；对端的公告经密文会话到达（身份已认证，不是网络 TOFU），存为离线投递的目标地址 |

**加密材料缓存**：每次直连握手后缓存对端公钥/deviceId/签名 bundle（`cachePeerCrypto`）——轮换预密钥会过期，在线会话是唯一的刷新渠道；从来没直连过的联系人无法离线投递。

中继接收管道按信封 `mode` 分流：`prekey` 走私聊文本落库；`group` 走群消息受理管道（`recvGroupEnvelope`，见 [group.go](#groupgo)）；解出的 ECIES 明文若是 `group-state` 帧则走群状态受理（`recvGroupState`）。

## migrate.go —— schema 迁移 runner

`dbSchema`（store.go）是 **v1 引导基线**：新装机器先建出这一套，再由 `migrateSchema(ownerFP)` 按 `meta.schema_version` 逐级升到当前版本（`schemaVersion`，当前 2）。`schema_version` 与 `legacy_migrated` 是两个独立标记：后者只表示「旧版 JSON 数据已导入」（legacy.go），结构版本归本 runner 独家维护。启动顺序：`initSchema` → `importLegacy` → `migrateSchema` → `pruneExpiredXfers` / `pruneExpiredCrypto`。失败冒泡成启动错误（`NewStore` → `NewHub` → 界面层 startupErr 错误面板），绝不带病运行。

- **每步一个事务**：失败整体回滚（错误信息明确写「已回滚」），不留下半个迁移的库
- **迁移前备份**：对「之前版本的程序写过的」库（有 schema_version 标记，或无标记但 `userDataPresent`——有联系人/消息/会话/传输/待投递、配过中继、动过设置，或带阶段 3 的 relay_peers 表），先 `VACUUM INTO` 在 `BirdNetData/backups/` 生成完整备份（`birdnet-v<N>-<纳秒时间戳>.db`，WAL 内容一并打包的紧凑单文件）。全新安装的引导基线没有可失去的状态，不备份（**注意不能看 legacy_migrated**——全新安装也写那个标记）。备份绝不写系统 Temp（AGENTS.md 规则四）
- **版本过新即拒绝启动**：库的 schema_version 比程序支持的高时明确报错，不瞎猜结构
- **v1 → v2 内容**（`migrateV1ToV2`）：messages 加 `sender_fp`/`sender_device_id`/`group_epoch`/分享与传输关联列（`share_id`/`xfer_id` 为阶段 5 预留）/`env_digest`；contacts 加 deviceId/pubkey/bundle/验证状态/relay 地址列；conversations 加 creator/ownerless/revision/epoch；conversation_members 加 deviceId/name/state/joined_rev 等；transfers 加阶段 5 预留列；新建 `group_keys`/`share_keys`/`crypto_replay`/`envelope_dedup`/`share_marks`；阶段 3 的 `relay_peers` 并入 contacts 后 DROP（孤儿指纹先补成联系人行）；旧消息按方向回填发送者（收到 = 对端指纹即 conv_id，发出 = 本机 ownerFP——所以 `NewStore` 需要本机指纹参数）；去重后建 `(conv_id, sender_fp, msg_id)` 部分唯一索引（`msg_id = ''` 的历史行不进索引）
- **过期密码材料清理**（`pruneExpiredCrypto`，启动时跑，失败只记日志下次重试）：`envelope_dedup` 摘要与非当前世代的旧 `group_keys` 按中继 TTL（7 天）保留——离线成员最迟在 TTL 内取走延迟消息与密钥；当前 epoch 的密钥永远保留

## group.go —— 去中心化群聊

群聊没有服务端，也没有中继侧的管理帧：全部状态同步与消息分发都在成员之间点对点完成（在线直连透传，离线投中继邮箱）。中继协议的 `group-admin` 始终未启用——群对中继不可见。协议细节（帧字段表、epoch 语义、接收管道）见[协议与流程](../protocol.md)「去中心化群聊」节；群信封算法（`SealGroup`/`OpenGroup`）见 [internal/cryptoenvelope](cryptoenvelope.md)。

### 群身份与成员模型

- **群 ID 独立命名空间**：`g:` + 24 字节随机 hex（`newGroupID`），不复用联系人指纹；`IsGroupID` 判断会话种类
- **创建者管理**：`CreateGroup` / `InviteGroupMember` / `RemoveGroupMember` / `RenameGroup` 只有创建者可用（`mutateGroupAsCreator` 统一骨架：落库 → 全量重发状态）；普通成员只能 `LeaveGroup`
- **邀请前提 `CanInvite`**：被邀请者必须是缓存过**已验签** prekey bundle 的联系人（`contacts.bundle_verified`，来自至少一次直连握手）——群密钥要经 ECIES 发给它，没有材料就发不出去，邀请在落地前报错
- **ownerless**：创建者 `LeaveGroup` 不解散群——会话行标 `ownerless=1`，邀请/移除/改名全部拒绝（报错「创建者已退出，群管理已暂停」），普通聊天继续，**不自动选举**新管理员
- **revision 只由创建者推进**：成员对「他人退出」的本地标注不改 revision（否则多写者并发时序号错位，创建者后续状态帧会被误判为旧状态丢弃）；创建者状态帧带严格递增 revision，乱序/重复的不应用

### epoch 群密钥

- 每群一把当前 epoch 的 AES-256 密钥（`group_keys` 表按 `(group_id, epoch)` 留存）；成员变更（邀请/移除/退出）时创建者 `RotateGroupKey` 出新世代并全量重发状态；改名不换密钥
- 旧世代保留到中继 TTL（7 天）供离线成员的迟到消息解密，过期由 `pruneExpiredCrypto` 清理；接收时 `GroupEpochKeys` 逐代试解密
- **密钥绝不进群信封**：只经点对点密封信道分发——在线成员走会话信封（`session.write`），离线成员把 group-state 帧 JSON 用 ECIES 密封后投中继邮箱（`distributeGroupState`，与离线私聊同一条 outbox 退避队列）

### 群消息收发

- **发送**（`SendGroupText`）：本机留档先落库（`AppendGroupMsg`——失败即报错，绝不「已发送但静默落库失败」），然后**冻结当前成员快照**逐成员提交：在线直连透传 `group-envelope` 帧（会话信封里装群信封 JSON），离线投中继邮箱；逐收件人如实记录 `delivered`/`queued`/`stored`/`failed`（`GroupDelivery` 可查），不谎报全员送达。新成员只收入群后的消息（按冻结快照投递，不补历史）
- **群信封**（cryptoenvelope `mode=group`）：负载 `proto.GroupPayload` 自报发送者指纹 + Ed25519 公钥（公钥 SHA-256 必须等于自报指纹，自证身份）+ 对「域+群ID+epoch+序号+明文」的签名——共享群密钥无法归属发送者，签名是第二重证明。序号为发送者持久序号（`crypto_replay` 单调递增；群密文不要求严格连续，双路可能乱序到）
- **接收管道**（`recvGroupEnvelope` → `openGroupEnvelope` → `commitGroupInbound`）：验外层 mode/sid → 逐世代试 AEAD → 验签名 + 发送者仍在册（被移除者用旧密钥发的消息在此被拒）→ 双重去重（`envelope_dedup` 信封摘要 + `(conv_id, sender_fp, msg_id)` 唯一索引）→ 短事务落库。中继路径落库成功后才 ack；落库失败不 ack，中继重投有幂等兜底
- **暂存重试**：新世代密文先于状态帧到达时（解不开），暂存有界队列（32 封 / 10 分钟，`groupStash`），状态帧落地后 `retryStashedGroups` 重试
- **群已读**（`SendGroupRead` / `SaveGroupRead`）：已读 ID 列表装群信封发全部在册成员；`read_receipts` 主键幂等记账，发送方按 `GroupReadCounts` 显示「已读 x/n」

### 群状态受理（recvGroupState）

信任边界：信道已认证发送者（会话证书指纹 / ECIES 验签）。规则：**未知群**只受理创建者亲自发来的、且自己在成员快照里的邀请（必须带初始密钥）；**已知群**创建者的全量状态可信（成员/密钥/改名/ownerless），但只应用严格递增 revision——乱序/重复的旧状态丢弃，防止成员表与密钥回滚；**普通成员的帧**只可信它「自报退出」（成员表里它标 left 且不带密钥），其余字段一概不应用，防止伪造退出帧抹掉别人。创建者收到成员退出公告后轮换世代并重发状态（`rotateAfterLeave`）。

## xfer.go —— 传输任务表（断点续传）

跨「关机 / 断线」续传的实现：**传输一开始就登记任务，正常完成才删**，重连后双方交换任务表自动接着传。

```go
Xfer{ ID, Dir("in"/"out"), Kind("file"/"folder"), Peer, Name, Path, Size, At }
// Path：out=本地源路径，in=落盘路径（文件夹为根目录）
// 超过 xferTTL（7 天）在启动时清理
```

| 函数 / 方法 | 说明 |
|---|---|
| `Store.SaveXfer` / `DropXfer` / `XferByID` / `Xfers` / `XferIDs(dir, peer)` | 任务表的增删查（`transfers` 表，单条 UPSERT / DELETE） |
| `session.announceXfers()` | 握手后（`start()`）把「本机未接收完的 ID 列表」发给对端，空列表也发 |
| `session.handleXfer(f)` | 收到对端列表：交集 → `resumeBatch` 续传；自己的其它 out 任务 → 判为对方已完成，删掉不重发 |
| `Hub.resumeBatch(fp, tasks)` | 同一对端串行续传（`resuming` 防并发），单个失败只提示不中断其它任务 |
| `Hub.resumeTransfer(t)` | 源文件还在 → 用**原 ID** 重走 `sendFolderRun` / `sendPathRun` |
| `sendFolderRun` / `sendPathRun` | 发送主体，ID 由调用方给定（首次是新 ID，续传是上次的 ID）——接收方靠它认领原落盘目录 |
| `dirBytes(root)` | 统计目录现有字节，续传时按缺口做空间预检 |

接收侧认领逻辑：`handleFolder(begin)` 与 `beginRecv(offer)` 先查 `XferByID(f.ID)`，命中 `in` 且同对端时直接用任务里的 `Path`、进入 `resume` 模式（**跳过同名策略**，不另存 `.年月日时分秒`）；`folder/end` / `endRecv` / `recvSkip` 收完删任务。

**踩坑**：`handleXfer` 跑在 `readLoop` 上，续传必须另起 goroutine——否则续传里的 `awaitReply` 等应答会读不到帧，整个会话卡死。

## 并发模型

- `Hub.mu` 保护：sessions、pending、accept 状态
- `Store.mu` **只串行写事务**（SQLite 单写者）；读操作不加锁，靠 WAL 快照与写并发
- session 写操作全部经 `write()`（互斥锁 + 统一 SealSession 密封，计数器在锁内递增），读循环独占读端
- 事务里只放几条 SQL，禁止文件/网络 IO 与等用户弹窗；退出走 `Hub.Close()` 关库（见[实现约定](../conventions.md)）
- 回调（OnMsg 等）在 goroutine 上——**禁止在回调里直接碰 UI**，界面层接线时用 `a.update` 切主线程

## 测试

`hub_test.go` 是**真实 TLS 回环集成测试**：两个 Hub 在本机互连（信封路径下），覆盖同意流程、取消、改名同步、自动同意、自连拒绝、文件夹打包内容校验、联系人持久化等。`envelope_wire_test.go` 是**应用层信封线上集成测试**：手工编写的线上对端走完整握手接入被测 Hub，做抓包面验证（线上只见 envelope、不见业务明文）与篡改/重放/乱序/跨会话/坏 key-confirm 负路径。`tls_security_test.go` 覆盖 TLS 身份绑定与协议版本拒绝。`relay_e2e_test.go` 是**中继离线私聊端到端测试**：真实中继服务 + 两个真实 Hub，覆盖离线文本全链路（含中继库哨兵扫描）、幂等去重、无路由报错、outbox 退避补投、pin 纪律。`group_test.go` 是**群聊三客户端回环测试**：三个真实 Hub 直连 + 真实 loopback 中继，覆盖建群/邀请/移除/退出、ownerless、离线群消息、重复投递幂等、部分已读。`migrate_test.go` 是 **schema v1→v2 迁移测试**：真实 v1 旧库验证备份生成、回填去重、relay_peers 合并、失败回滚。`runtime_proc_test.go` 是**运行时进程验收测试**：三个客户端核心子进程 + 仓外构建的真实 `cmd/birdnet-relay` 进程（re-exec 手法，`go test ./...` 常规执行），覆盖掉线/重启恢复/中继取回/分享下载/密文哨兵/磁盘布局的进程级全链路。见[测试](../testing.md)。
