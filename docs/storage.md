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
│   └── legacy-backup/   # 导入成功后归档的旧 JSON 数据（可选，旧版升级才有）
│       ├── contacts.json
│       ├── settings.json
│       ├── unread.json
│       ├── transfers.json
│       └── history/
└── downloads/           # 收到的文件 / 文件夹（按原目录结构落盘）
```

> **目录位置仍按用户选择执行**。如果 exe 位于网盘同步盘（OneDrive / 坚果云）或网络共享盘，应提示风险：WAL 依赖本地文件锁与 `-shm` 共享内存，同步客户端可能在写入中途复制 `.db` 而忽略 `-wal`，导致库损坏。备份请用 SQLite 的 `.backup` / `VACUUM INTO`，不要直接复制运行中的库文件；不得因此擅自把数据搬到其他目录。

## 双端位置

| 平台 | 数据目录 | 说明 |
|---|---|---|
| **Windows** | 身份/数据库/锁：exe 同级 `BirdNetData/`；下载：exe 同级 `downloads/` | 用户硬性要求；不得使用 `os.UserConfigDir()` / `%APPDATA%`，也不自动搬往其他位置 |
| **Android** | 应用专属目录 | `mygo.App.Path(PathDocuments)` 映射到 `getExternalFilesDir`，卸载即清除 |

Windows 由 `data_dir.go` 的 `dataDir()` 通过 `os.Executable()` 获取 exe 路径，再返回其父目录下的 `BirdNetData/`；`app.go` 把 exe 同级 `downloads/` 传给 `NewHub` / `NewStore`，与结构化数据目录分离。开发调试使用 `go run .` 时，数据落在 Go 生成的临时 exe 目录下；需要留存或查看数据时，先构建正式 exe 并复制到目标目录再运行。

旧 JSON 到 SQLite 的导入仍保留：`internal/chat/legacy.go` 的 `NewStore` 在单个事务里导入，成功才写 `meta.legacy_migrated=1` 并归档旧文件；失败回滚，下次启动重试。应用尚未正式投产，不再保留历史上在 `%APPDATA%` 与 exe 目录之间自动搬迁数据的逻辑。

!!! warning "构建会清空 exe 所在目录中的产物"
    `go tool mygo build` 会清空 `build/windows-amd64/`。如果直接把该目录里的 exe 当日常程序使用，重建会连同旁边的 `BirdNetData/` 与 `downloads/` 一起删除。需要保留数据时，先把 `BirdNet.exe` 复制到准备长期使用的目录，再运行；数据会按固定布局留在那个 exe 旁边。不得通过改用 `%APPDATA%` 来规避此限制。

## 数据库设计

驱动为 **`modernc.org/sqlite v1.63.0`**：SQLite C 源码转译成纯 Go，**无 cgo**，`CGO_ENABLED=0` 可直接交叉编译（Windows / android-arm64 均已验证该包可编译）。`mattn/go-sqlite3` 需要 cgo 与目标平台 C 工具链，与「双端共用一份 Go 代码」冲突，故不采用。

连接配置（`NewStore`，`internal/chat/store.go`）：

| 项 | 值 | 说明 |
|---|---|---|
| `journal_mode` | `WAL` | 库级持久设置：读写不互斥，多读并行 |
| `busy_timeout` | `5000` | 连接级：多进程偶发锁竞争时重试 5s |
| `foreign_keys` | `ON` | 连接级 |
| `synchronous` | `NORMAL` | 连接级：WAL 下应用崩溃不损坏，整机断电更保守可用 `FULL` |
| `MaxOpenConns` | `4` | 读并发；写事务由 `Store.mu` 串行，SQLite 保证单写者 |

用**普通文件路径**而不是 `file:` URI 打开：Windows 路径里的盘符、空格与中文在 URI 里容易踩转义坑。`journal_mode=WAL` 是库级持久设置，对所有连接生效；`busy_timeout` / `foreign_keys` / `synchronous` 是**连接级**，这里在初始化时对池里的第一条连接显式执行。写事务已由 `Store.mu` 串行，读不互相持锁，因此不依赖 `busy_timeout` 兜底；若将来放开并发写，应把这几条 PRAGMA 放进每条新连接的初始化钩子（或用 DSN 参数），不要只在启动时执行一次。

### 表

| 表 | 内容 |
|---|---|
| `meta` | `legacy_migrated` / `schema_version` 标记 |
| `contacts` | 联系人（`fp` 主键；`alias` 备注与 `name` 设备名独立字段） |
| `conversations` | 会话：`id`（**单聊 = 对端指纹**）、`kind`（`direct`，群聊预留 `group`）、`title` |
| `messages` | 消息：`seq` 自增主键、`conv_id`、`msg_id`、`dir`、`kind`、`text/name/path/size`、`at`、`read/pending/failed` |
| `conv_state` | 每会话的 `unread`、`last_read_seq`、`pinned` |
| `settings` | 单行（`id=1`）：`conflict_policy` / `listen_port` |
| `transfers` | 未完成的传输任务（断点续传锚点） |
| `relay_config` | 本机中继配置单行（`id=1`）：URL / pin / 邮箱 `handle` / `secret` / `capability`——**凭证只存本机**，中继只存它们的哈希 |
| `relay_peers` | 每个联系人的中继材料：公钥 / `device_id` / 签名 `bundle`（离线 ECIES 密封目标）+ 中继 `relay_url` / `relay_pin` / `relay_handle` / `relay_cap`（投递地址） |
| `relay_outbox` | 待投递的离线消息：`peer` / `msg_id` / `envelope`（已密封信封 BLOB）/ 退避状态；`UNIQUE(peer, msg_id)` 入队幂等 |
| `conversation_members` | **预留**：群成员与各自的已读位点 |
| `read_receipts` | **预留**：群聊按成员的已读回执（当前单聊用 `messages.read`） |
| `files` | **预留**：文件元数据（`sha256` / `size` / `rel_path` / `ref_count`），大 Blob 不入库 |
| `transfer_pieces` | **预留**：BT 分片的 per-peer 状态 |

预留表在本次一并建好，是为了后续群聊 / BT 不再做二次迁移；当前版本不写入。

中继三表（`relay_config` / `relay_peers` / `relay_outbox`）是**临时结构**：直接在 `dbSchema` 里随库建好，阶段 4 的 schema 迁移框架落地时会把它们并入正式迁移链。`relay_outbox` 里存的是**已密封的信封 BLOB**（不是明文）——即使离线消息在队列里等待投递，本机数据库里也只有密文 + 明文在 `messages` 表的本机发件记录（与在线消息同等处理）。

索引：`(conv_id, seq DESC)` 让 `History` 的分页变成 `WHERE conv_id=? ORDER BY seq DESC LIMIT ?`，只取需要的行，不再读整个历史文件；`(conv_id, msg_id)` 支撑已读回执的 `UPDATE ... WHERE msg_id IN (...)`。

### 关键行为变化（对外 API 不变）

| 操作 | 旧版 JSON | 现在 |
|---|---|---|
| `History(fp, limit)` | 整文件 `ReadFile` + 全行解析后切尾部 | 索引分页查询，O(limit) |
| `MarkMsgsRead` | 读全文件 + **重写整个 jsonl** | 一条带索引的 `UPDATE`，返回实际变更数 |
| `SaveContact` / `BumpUnread` / `SaveSettings` | 全量重写各自 JSON 文件 | 单条 UPSERT / UPDATE |
| `SaveXfer` / `DropXfer` | 原子替换整个 `transfers.json` | 单条 UPSERT / DELETE |
| 崩溃一致性 | 追加半行可能损坏；`os.WriteFile` 非原子 | 事务 + WAL，半截写入不会破坏库 |

`Store` 的全部对外方法签名保持不变（`History` / `AppendMsg` / `MarkMsgsRead` / `Unread` / `ClearHistory` / `UniquePath` / `Xfers` 等），所以 Hub 与界面层零改动。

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
- **单实例**：`instance.lock`（`instance.go`）用 PID 锁保证同一数据目录只有一个进程；崩溃残留的陈旧锁会自动清理
- **关闭**：`Hub.Close()` 停重连与监听后调用 `Store.Close()`，让 WAL 完成 checkpoint；测试用 `t.Cleanup(h.Close)` 释放临时目录句柄
