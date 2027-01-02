# 数据存储

BirdNet 把身份、联系人、聊天记录、传输任务与收到的文件都存在**本地**，没有服务端、没有云端。

**硬性规则：Windows 下身份、数据库和锁文件放在 exe 同级的 `BirdNetData/`，下载文件仍放在 exe 同级的 `downloads/`。** 不得改到 `%APPDATA%` 或其他偏离该布局的位置；Android 仍使用应用专属目录。本规则优先于构建便利性和目录稳定性考虑。

从本版起，**结构化数据统一放在单个 SQLite 数据库 `birdnet.db`**（WAL 模式），文件本体仍留在 `downloads/`。旧版散落的 `contacts.json` / `unread.json` / `transfers.json` / `history/*.jsonl` 在首次启动时一次性导入，然后归档到 `legacy-backup/`（保留不删，便于回退）。

## 目录布局

Windows：

```text
<exe 所在目录>/
├── BirdNet.exe
├── BirdNetData/
│   ├── identity.json    # 本机身份（私钥 + 设备名）——仍由 internal/identity 直接管理
│   ├── birdnet.db       # 主数据库（WAL 模式）
│   ├── birdnet.db-wal   # WAL 日志（运行时出现，最后一个连接关闭时 checkpoint）
│   ├── birdnet.db-shm   # WAL 共享内存索引（运行时出现）
│   ├── instance.lock    # 单实例锁（写有 PID，退出时删除）
│   ├── backups/         # schema 迁移前的 VACUUM INTO 完整备份（仅升级旧库时生成）
│   └── legacy-backup/   # 导入成功后归档的旧 JSON 数据（可选，旧版升级才有）
│       ├── contacts.json
│       ├── settings.json
│       ├── unread.json
│       ├── transfers.json
│       └── history/
└── downloads/           # 收到的文件 / 文件夹（按原目录结构落盘）
```

> **目录位置仍按用户选择执行**。如果 exe 位于网盘同步盘（OneDrive / 坚果云）或网络共享盘，应提示风险：WAL 依赖本地文件锁与 `-shm` 共享内存，同步客户端可能在写入中途复制 `.db` 而忽略 `-wal`，导致库损坏。备份请用 SQLite 的 `.backup` / `VACUUM INTO`，不要直接复制运行中的库文件；不得因此擅自把数据搬到其他目录。

## 三端位置

| 平台 | 数据目录 | 说明 |
|---|---|---|
| **Windows** | 身份/数据库/锁：exe 同级 `BirdNetData/`；下载：exe 同级 `downloads/` | 用户硬性要求；不得使用 `os.UserConfigDir()` / `%APPDATA%`，也不自动搬往其他位置 |
| **macOS** | 数据：`~/Library/Application Support/BirdNet`；下载：`~/Downloads/BirdNet` | 不能放在程序旁边：那是 `BirdNet.app` 包内部，更新应用会整个替换掉，从 dmg 里打开时还是只读的。系统不允许访问「下载」时，下载改放数据目录的 `downloads/` |
| **Android** | 应用私有目录 `files/Documents`，下载在其中的 `downloads/` | `mygo.App.Path(PathDocuments)`；其它应用与文件管理器进不去，用户经「另存为」取出；卸载即清除 |

Windows 由 `internal/app/data_dir.go` 的 `dataDir()` 通过 `os.Executable()` 获取 exe 路径，再返回其父目录下的 `BirdNetData/`；同文件的 `downloadsDir()` 把 exe 同级 `downloads/` 传给 `NewHub` / `NewStore`，与结构化数据目录分离。开发调试使用 `go run .` 时，数据落在 Go 生成的临时 exe 目录下；需要留存或查看数据时，先构建正式 exe 并复制到目标目录再运行。

旧 JSON 到 SQLite 的导入仍保留：`internal/chat/legacy.go` 的 `NewStore` 在单个事务里导入，成功才写 `meta.legacy_migrated=1` 并归档旧文件；失败回滚，下次启动重试。应用尚未正式投产，不再保留历史上在 `%APPDATA%` 与 exe 目录之间自动搬迁数据的逻辑。

!!! warning "构建会清空 exe 所在目录中的产物"
    `go tool mygo build` 会清空 `build/windows-amd64/`。如果直接把该目录里的 exe 当日常程序使用，重建会连同旁边的 `BirdNetData/` 与 `downloads/` 一起删除。需要保留数据时，先把 `BirdNet.exe` 复制到准备长期使用的目录，再运行；数据会按固定布局留在那个 exe 旁边。不得通过改用 `%APPDATA%` 来规避此限制。

## 数据库设计

驱动为 **`modernc.org/sqlite v1.63.0`**：SQLite C 源码转译成纯 Go，**无 cgo**，`CGO_ENABLED=0` 可直接交叉编译（Windows / android-arm64 均已验证该包可编译）。`mattn/go-sqlite3` 需要 cgo 与目标平台 C 工具链，与「双端共用一份 Go 代码」冲突，故不采用。

连接配置（`NewStore`，`internal/chat/store.go`）：

| 项 | 值 | 说明 |
|---|---|---|
| `journal_mode` | `WAL` | 库级持久设置：读写不互斥，多读并行 |
| `busy_timeout` | `5000` | 连接级：别人持锁时最多等 5s，不立刻报 `database is locked` |
| `foreign_keys` | `ON` | 连接级 |
| `synchronous` | `NORMAL` | 连接级：WAL 下应用崩溃不损坏，整机断电更保守可用 `FULL` |
| `MaxOpenConns` | `4` | 读并发；写事务由 `Store.mu` 串行，SQLite 保证单写者 |

用**普通文件路径**而不是 `file:` URI 打开：Windows 路径里的盘符、空格与中文在 URI 里容易踩转义坑。`journal_mode=WAL` 是库级持久设置，对所有连接生效；`busy_timeout` / `foreign_keys` / `synchronous` 是**连接级**，写在文件名后面的 `?_pragma=` 参数里，驱动每新建一条连接都会执行。不要改成打开后用 `db.Exec` 设置：那只落在连接池的一条连接上，重开应用时会偶发 `database is locked`（issue #67）。

### 表

当前 schema 版本为 **v3**（`meta.schema_version`；v1 是引导基线，迁移机制见下一节）。

| 表 | 内容 |
|---|---|
| `meta` | `legacy_migrated` / `schema_version` 标记 |
| `contacts` | 联系人（`fp` 主键；`alias` 备注与 `name` 设备名独立字段）。v2 起兼存中继材料：公钥 `pubkey` / `device_id` / 签名 `bundle` / `bundle_verified`（离线 ECIES 密封目标，直连配对时验签缓存）+ 对端中继地址 `relay_url` / `relay_pin` / `relay_handle` / `relay_cap`（relay-info 帧同步） |
| `conversations` | 会话：`id`（**单聊 = 对端指纹，群聊 = `g:` 前缀群 ID**）、`kind`（`direct` / `group`）、`title`；v2 起群会话含 `creator` / `ownerless` / `revision` / `epoch`（群状态序号与密钥世代；同批的 `relay_handle` 列尚未启用） |
| `messages` | 消息：`seq` 自增主键、`conv_id`、`msg_id`、`dir`、`kind`、`text/name/path/size`、`at`、`read/pending/failed`；v2 起 `sender_fp` / `sender_device_id`（群消息归属，单聊也记录）、`group_epoch`（消息所属密钥世代）、`env_digest`（信封去重摘要）；阶段 5（按需分享）起写入 `share_id`（分享卡 `kind=share` 消息的分享 ID，与普通文件消息的区分键），`xfer_id` 列尚未启用 |
| `conv_state` | 每会话的 `unread`、`last_read_seq`、`pinned` |
| `settings` | 单行（`id=1`）：`conflict_policy` / `listen_port` |
| `transfers` | 未完成的传输任务（断点续传锚点）；v2 起的 `conv_id` / `recipient` / `resume_state` 列尚未启用；阶段 5 起 `share_id` / `route` 活跃写入——分享驱动的任务带 `route=share`，续传对账列表（`XferIDs`）把它们排除，用户没点过的下载绝不自动开始 |
| `relay_config` | 本机中继配置单行（`id=1`）：URL / pin / 邮箱 `handle` / `secret` / `capability`——**凭证只存本机**，中继只存它们的哈希 |
| `relay_outbox` | 待投递的离线信封：`peer` / `msg_id` / `envelope`（已密封信封 BLOB）/ 退避状态；`UNIQUE(peer, msg_id)` 入队幂等 |
| `conversation_members` | 群成员快照：`conv_id` + `fp` 主键，`role`（creator/member）/ `state`（member/left）/ `device_id` / `name` / 中继地址列 / `joined_rev` / `last_read_seq` |
| `read_receipts` | 群聊按成员的已读回执：`conv_id` + `msg_id` + `fp`（阅读者）主键，重复回执幂等（单聊仍用 `messages.read`） |
| `group_keys` | epoch 群密钥：`group_id` + `epoch` 主键；旧世代保留到中继 TTL（7 天）供迟到消息解密，过期启动时清理 |
| `crypto_replay` | 群序号状态：`conv_id` + `sender_fp` 主键，`max_seq` 为每个发送者已见的最大群序号（发送侧是本机的持久序号计数器） |
| `envelope_dedup` | 已受理信封的摘要（`digest` 主键 + `seen_at`）：中继 at-least-once 重投的第一道去重，按 TTL 清理 |
| `share_keys` | 分享密钥（由 v1→v2 迁移建出，v2 起存在），尚未启用 |
| `share_marks` | 原地链接的文件夹标记账本（阶段 5 起读写）：`path` 主键、打标记前 `desktop.ini` 的原始内容、原始属性、引用计数——`chat.Store` 用它实现 `sharemark.Journal`（见 [internal/sharemark](modules/sharemark.md)） |
| `shares` | 发送者的分享 manifest（v3 新增）：`id` 主键（= 分享卡消息 ID）、`peer`、`kind`（file/folder）、`name`、`path`（发送者本地源或快照路径，**只存本地、不上线**）、`mode`（copy/link）、`size`、`created_at`；`idx_shares_peer` 按对端查 |
| `share_downloads` | 接收者的分享下载状态机（v3 新增）：`(share_id, peer)` 主键、`state`（空 = 未下载 / active = 用户已启动 / done = 验收完成 / canceled = 发送方取消）、`path`（done 后的落盘位置）、`updated_at` |
| `files` / `transfer_pieces` | **预留**（BT 分片阶段）：文件元数据 / per-peer 分片状态，当前不写入 |

阶段 3 的临时表 `relay_peers` 已在 v1→v2 迁移中并入 `contacts` 正式列并删除：孤儿指纹（曾直连配对但不是好友）先补成联系人行再合并材料，不静默丢失。`relay_outbox` 里存的是**已密封的信封 BLOB**（不是明文）——即使离线消息在队列里等待投递，本机数据库里也只有密文 + 明文在 `messages` 表的本机发件记录（与在线消息同等处理）。

索引：`(conv_id, seq DESC)` 让 `History` 的分页变成 `WHERE conv_id=? ORDER BY seq DESC LIMIT ?`，只取需要的行，不再读整个历史文件；`(conv_id, msg_id)` 支撑已读回执的 `UPDATE ... WHERE msg_id IN (...)`；v2 起还有**部分唯一索引** `idx_messages_conv_sender_msg ON messages(conv_id, sender_fp, msg_id) WHERE msg_id <> ''`——同一条消息无论被中继重复投递还是直连+中继双路到达，数据库层面只落一次（幂等兜底）；v3 起还有 `idx_shares_peer`（按对端列分享 manifest，界面渲染发出的分享卡用）。

### schema 迁移 runner（migrate.go）

`dbSchema` 是 v1 引导基线：新装机器先建出这一套，再由 `migrateSchema(ownerFP)` 逐级升到当前版本（`schemaVersion`，当前 3）；已有机器按 `meta.schema_version` 找到起点。启动顺序：`initSchema` → `importLegacy`（旧 JSON 一次性导入）→ `migrateSchema` → `pruneExpiredXfers` / `pruneExpiredCrypto`。

- **每步一个事务**：失败整体回滚并把错误冒泡成启动错误（界面层渲染 startupErr），绝不带病运行
- **迁移前备份**：对「之前版本的程序写过的」库（有 schema_version 标记，或无标记但 `userDataPresent`——有联系人/消息/会话/传输/待投递、配过中继、动过设置、或带阶段 3 的 relay_peers 表），先 `VACUUM INTO` 在 `BirdNetData/backups/` 下生成完整备份（`birdnet-v<N>-<时间戳>.db`，WAL 内容一并打包的紧凑单文件）；全新安装的引导基线没有可失去的状态，不备份。**备份绝不写系统 Temp**（AGENTS.md 规则四）
- **版本过新即拒绝启动**：库的 schema_version 比程序支持的高时明确报错「请升级 BirdNet 后再启动」，不瞎猜结构
- **v1 → v2 内容**：群聊/分享需要的列（messages 发送者归属与世代、contacts 中继材料、conversations 群状态、conversation_members 快照字段）一次到位；relay_peers 合并删除；旧消息按方向回填 `sender_fp`（收到 = 对端指纹，发出 = 本机 `ownerFP`——所以 `NewStore` 需要本机指纹参数）；去重后建 `(conv_id, sender_fp, msg_id)` 部分唯一索引
- **v2 → v3 内容**：按需分享（阶段 5）落地——建 `shares`（发送者 manifest）与 `share_downloads`（接收者下载状态机）两表 + `idx_shares_peer` 索引。无数据回填、无表删除；v2 建出的 `share_marks` 表与 `messages.share_id` / `transfers.share_id` / `transfers.route` 列由分享机制开始真正读写
- **过期密码材料清理**（`pruneExpiredCrypto`，启动时跑，失败只记日志）：`envelope_dedup` 摘要与非当前世代的旧 `group_keys` 都按中继 TTL（7 天）保留——离线成员最迟在 TTL 内取走延迟消息与密钥；当前 epoch 的密钥永远保留

### 关键行为变化（对外 API 不变）

| 操作 | 旧版 JSON | 现在 |
|---|---|---|
| `History(fp, limit)` | 整文件 `ReadFile` + 全行解析后切尾部 | 索引分页查询，O(limit) |
| `MarkMsgsRead` | 读全文件 + **重写整个 jsonl** | 一条带索引的 `UPDATE`，返回实际变更数 |
| `SaveContact` / `BumpUnread` / `SaveSettings` | 全量重写各自 JSON 文件 | 单条 UPSERT / UPDATE |
| `SaveXfer` / `DropXfer` | 原子替换整个 `transfers.json` | 单条 UPSERT / DELETE |
| 崩溃一致性 | 追加半行可能损坏；`os.WriteFile` 非原子 | 事务 + WAL，半截写入不会破坏库 |

`Store` 的查询/写入方法签名沿用旧版（`History` / `AppendMsg` / `MarkMsgsRead` / `Unread` / `ClearHistory` / `UniquePath` / `Xfers` 等）；构造函数 `NewStore(base, ownerFP, ...)` 自 v2 起多一个本机指纹参数（迁移回填与群消息发送者归属用）。

## 各文件内容

### identity.json

```json
{
  "privateKey": "-----BEGIN PRIVATE KEY-----...（PKCS#8 PEM）",
  "deviceName": "Swift-Falcon-37"
}
```

见 [internal/identity](modules/identity.md)。**丢失 = 身份重建**：指纹变化，对端会视为新设备，需重新同意或扫码。它不进数据库，仍由 `internal/identity` 直接读写。

### 联系人 / 设置 / 未读（原 JSON 文件）

字段含义不变，只是搬进了表：

```json
// contacts.json（旧）→ contacts 表
[{ "fp": "64位十六进制指纹", "alias": "本机备注（可空）", "name": "对方设备名（rename 同步）",
   "addr": "192.168.1.5:27950（最近地址）", "addedAt": "2026-11-23T09:00:00+08:00" }]

// settings.json（旧）→ settings 表
{ "conflictPolicy": "suffix", "listenPort": 27950 }

// unread.json（旧）→ conv_state.unread
{ "<指纹>": 3 }
```

- 显示优先级：`alias`（备注）> `name`（设备名），两者互不覆盖
- `conflictPolicy`：`suffix`（默认）= 同名自动加尾缀另存；`ask` = 每次同名弹窗
- `listenPort`：固定的监听端口（`0` 或缺失 = 尚未确定，首次用默认 27950）；端口占用时应用弹框让用户改端口，选定后写回。换端口会主动通知好友更新地址
- 未读计数：用户不在某会话时收到消息 +1，打开清零，删除联系人时清掉

### history/&lt;fp&gt;.jsonl（旧）→ messages 表

旧格式每行一条消息（JSONL，追加写）：

```json
{"id":"...","dir":"in","kind":"text","text":"你好","at":"..."}
{"id":"...","dir":"out","kind":"file","name":"报表.xlsx","size":12345,"path":"D:\\原路径","at":"..."}
```

导入时按文件行序插入，`seq` 递增，与旧版 `History` 的返回顺序一致。接收的文件消息 `path` = 保存位置（downloads 下）；发送的 = 原文件路径——「打开所在文件夹」「复制路径」按钮依赖它。每条消息都有 `id`（双方一致，已读回执对账键）。

### downloads/

收到的文件统一落在这里；普通文件重名自动加 ` (1)` 后缀（`UniquePath`）；文件夹按原目录结构落盘，同名文件夹加 `.年月日时分秒` 后缀（`UniqueFolderPath`），不覆盖前一次接收。**点开头的隐藏名（`.cargo`、`.gitignore`）是合法名字，原样保留**。同名策略为「每次询问」时由用户决定覆盖复用 / 断点续传 / 新尾缀存放；连接中断时半成品保留供续传，应用不主动清理。接收前按总大小预检磁盘空间，不足整包拒绝。

分享下载（接收方点分享卡的「下载」后）验收比普通传输更严：分块先写 `<落盘路径>.part` 暂存，序号每轮从 1 连续、累计不得超声明大小，`file-end` 收满声明字节且整文件 sha256 与发送方一致才原子改名为成品——任何一步不过即删 `.part`、不落成品、状态不置 done（可「继续下载」重来）。「复制分享」的发送方快照也在这里：创建分享时先把源复制到 `downloads/BirdNetShares/<分享ID>/`，之后所有下载都从快照出，取消分享时删除；「原地链接」不复制，直接以原路径为源。

文件本体**不入库**：库里只存 `path` 与 `size`，避免大 Blob 撑大数据库、拖慢备份。

### transfers.json（旧）→ transfers 表

断点续传的任务表：每开始一次传输写一条，正常完成删除；中断/退出留下记录，重连握手后双方交换任务 ID（`xfer` 帧）自动续传。

| 字段 | 说明 |
|---|---|
| `id` | 传输 ID（文件夹为 FolderID，单文件为文件 ID）——续传**沿用** |
| `dir` | `in` 本机在收 / `out` 本机在发 |
| `kind` | `file` / `folder` |
| `peer` | 对端指纹 |
| `name` | 文件夹名 / 文件名（展示用） |
| `path` | 发送方是本地源路径；接收方是落盘路径（文件夹为根目录） |
| `size` | 总字节数 |
| `at` | 创建时间（RFC3339）；超过 7 天（`xferTTL`）在启动时清理 |

续传认领、对端列表权威、空列表也要发等规则见 [协议与流程](protocol.md)。

## 并发与稳定性约定

详细纪律见 [实现约定](conventions.md)，这里列与存储直接相关的：

- **写事务必须短**：事务里只放几条 SQL，禁止文件 IO、网络等待、`a.update`、等用户弹窗（`OnConflict` 阻塞等待是 UI 层的事，绝不包在事务里）
- **视图禁止查库**：DB 查询也是系统调用，`view()` 每帧重建，只能读 `application` 缓存；后台查好经 `a.update` 写回
- **单实例**：`instance.lock`（`internal/app/instance.go`）用 PID 锁保证同一数据目录只有一个进程；崩溃残留的陈旧锁会自动清理
- **关闭**：`Hub.Close()` 停重连与监听后调用 `Store.Close()`，让 WAL 完成 checkpoint；测试用 `t.Cleanup(h.Close)` 释放临时目录句柄
