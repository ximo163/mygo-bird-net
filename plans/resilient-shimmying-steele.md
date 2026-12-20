# BirdNet 群聊、密文中继与按需分享实施计划

## Context

BirdNet 目前只有“一个联系人一条 TLS 会话”的单聊模型；`conversations`、`conversation_members`、`read_receipts` 虽是预留表，但从未启用。现有文件/文件夹流程会在用户选择后立即推送，接收方没有独立的“分享卡片 → 主动下载”阶段。

用户新增要求：

- 支持去中心化群聊：建群、邀请、移除、退出、群文本、群名称、成员展示、未读与持久化。
- 创建者管理群成员；创建者退出**不解散群**，群暂时无主，邀请/移除/改名暂停，普通聊天继续。
- 提供**独立中继服务 + 客户端**。群聊必须经过中继；私聊中继为可选项，用于对方离线时存储消息。
- 中继只能存储和转发密文，不能读取正文、文件名、路径、群名或已读状态。
- 群文件/文件夹改为分享消息，接收方主动下载；发送方每次必须选择“复制到 exe 同级 `downloads/`”或“原地链接”。
- 原地链接每次都提示风险；文件夹同时在应用内标记，并在 Windows 资源管理器中显示可恢复的自定义图标。
- Windows 数据布局仍是硬性规则：客户端 `BirdNetData/` + `downloads/`，禁止 `%APPDATA%`。
- 不新增第三方依赖，不安装工具链；Android NDK 仍未准备，本轮不做 Android 真机开发。

已批准的 Signal 级 E2EE + SQLCipher 方案保存在 `docs/security-e2ee-plan.md`，继续作为后续独立工作。本计划先提供“中继只见密文”的应用层信封，**不声称 Signal 级 E2EE、不提供前向保密，也不加密本地数据库**。

## 推荐方案

### 1. 组件与边界

- 保留现有按联系人建立的 TLS 直连，在线时优先直连。
- 新增独立可执行程序 `cmd/birdnet-relay`，不把中继塞进 GUI 进程。
- 新增 `internal/relay`：TLS 服务、邮箱/能力认证、密文队列、配额与 TTL。
- 新增 `internal/relayclient`：固定证书 pin、注册/认证、提交/轮询/ACK、断线退避。
- 新增 `internal/cryptoenvelope`：X25519 + HKDF-SHA256 + AES-256-GCM + Ed25519 签名。
- `internal/chat` 增加群状态、密文中继队列、分享状态；网络会话仍按联系人指纹索引。
- 客户端 SQLite 继续使用 `modernc.org/sqlite`；中继也使用同一纯 Go 驱动。
- 中继数据库放中继 exe 同级 `BirdNetData/relay.db`，客户端位置完全不变。

中继能看到路由句柄、群成员关系、IP、时间、密文大小和队列状态；看不到业务明文。它能丢包、延迟或拒绝服务，但不能伪造通过认证的群管理操作或业务密文。

### 2. 先修身份与 TLS 缺口

涉及 `internal/identity/identity.go`、`internal/chat/hub.go`：

- 服务端启用 `tls.RequireAnyClientCert`；客户端继续出示设备证书。
- 校验证书有效期、Ed25519 公钥类型和 `expectFP`；空 `expectFP` 只表示“尚无参考指纹”，不表示免除证书。
- 从 `tls.ConnectionState().PeerCertificates[0]` 计算已验证 FP，强制 `hello.FP == verifiedFP`；入站/出站都绑定。
- `PairRequest`、session key、联系人、群发送者身份只使用证书派生 FP，不接受 hello 自报字符串。
- 增加 `protocolVersion` /固定 `suite`；不认识的版本明确拒绝，不降级为明文业务帧。
- 修 `expectFP[:12]` 在非法短指纹输入时的 panic；同一 IP/端口出现新 FP 时停止自动重连并走重新确认。

### 3. 应用层密文信封

身份文件在保留现有 Ed25519 私钥和指纹的基础上增加：

- 持久 `deviceId`；
- 长期 X25519 私钥；
- 定期轮换的签名预密钥（保留上一把直到过期）；
- 对公钥 bundle、nonce、版本、套件、FP、deviceId 的 Ed25519 签名。

握手后完成 X25519 密钥协商与双向 key-confirm，派生独立双向会话密钥。在线业务帧在 `session.write` / `readLoop` 统一 Seal/Open；TLS 成为第二层保护。

离线私聊使用每条消息 fresh ephemeral 的 ECIES 风格信封，接收方重启后仍可解密；不持久化旧在线会话密钥。

群聊使用创建者生成、每次成员变更轮换的群密钥；每个成员通过 ECIES 取得密钥。群正文带发送者 Ed25519 签名，避免共享密钥下无法归属发送者。每组发送者维护持久序号与接收去重窗口。

所有信封 AAD 绑定版本、模式、发送者/接收者、deviceId、会话/群/分享 ID、计数器/epoch。中继外层只出现随机邮箱句柄、群句柄、计数器、nonce、密文和 tag，不出现 FP、昵称、正文、文件名、RelPath 或已读 ID。

### 4. 独立中继服务

中继协议为 TLS 上的 JSONL，复用项目现有帧风格，不引入 WebSocket：

- `register-inbox` / `auth-challenge` / `auth-response`；
- `submit` / `poll`（或 `wait`）/ `ack`；
- `group-admin` / `revoke` / `cancel` / `ping`。

客户端生成随机 inbox handle、inbox secret 与 scoped submit capability；中继只保存 secret/capability 的哈希。挑战响应使用 `HMAC-SHA256(secret, nonce)`。

中继 TLS 使用自己的自签 Ed25519 证书；客户端 pin SPKI SHA-256。首次配置必须用户粘贴/扫码 URL + pin 并确认，禁止静默 TOFU；地址可变但 pin 不可静默变化。

中继只接受已密封 envelope，拒绝明文 `text`、`file-offer`、`folder` 等业务帧。建议默认值：TTL 7 天、每邮箱 64 MiB/10,000 条、外层 4 MiB、基础限流；均可配置。

中继表仅保存邮箱/能力/群句柄、成员句柄、密文 BLOB、摘要、大小、过期时间与投递状态。开启 `secure_delete=ON`，但不宣称能 forensic 擦除 WAL/free-page。

### 5. 群语义

- 群 ID 使用独立命名空间（如 `g:<24字节hex>`），不复用联系人 FP。
- 群成员必须是已绑定证书身份的联系人；邀请前交换并验证签名 prekey bundle。
- 创建者可邀请/移除/改名；普通成员只能退出。
- 创建者退出：保留群和普通聊天，标记 `ownerless`，撤销管理能力；邀请/移除/改名暂停，不自动选举。
- 成员变更生成新 epoch/key；旧 epoch 密钥保留至中继 TTL 结束，保证离线成员可解密延迟消息。
- 发送方冻结当前成员快照，逐成员提交密文；记录 each recipient 的 queued/stored/delivered/failed，不谎报全员送达。
- 入站先验签、验 AEAD、验成员/epoch、去重，然后在短事务内落库并推进 replay 状态，最后才 ACK。
- 已读使用 `read_receipts`，显示“已读 x/n”；发送者变化用 `messages.sender_fp` 标识。
- 新成员只接收后续消息/状态，不承诺从服务器补全全部历史。

### 6. 按需文件/文件夹分享

新增持久 `shares` 与 `share_downloads`，与现有 active `transfers` 分开：

- 分享卡先生成、持久化、广播；此时不在接收端创建文件或传输任务。
- 发送方每次必须选择：
  - **复制分享**：先复制到 exe 同级 `downloads/BirdNetShares/<shareID>/`，以快照为源；提示额外占用磁盘。
  - **原地链接**：不复制；每次提示发送者需在线、移动/修改/删除会破坏分享、接收者下载时获得内容、源文件夹会被标记。
- 接收方点击“下载”后才发加密 `share-request`；发送方在线则直连或经中继回传，离线则请求排队。
- 每个接收者独立 transfer ID（`shareID + recipient`），不复用全局主键；只续传已经用户启动的下载，重启后显示“继续下载”，不自动开始未接受的分享。
- 复用现有 `prepareSend`、`beginRecv`、`handleFolder`、分块、进度、冲突策略、空间预检与目录还原，但抽出共享的预检/落盘目标逻辑，避免复制一套。
- 分块先认证再写；校验序号、偏移、声明大小和最终签名 SHA-256。分享下载使用 `.part` 暂存，验证后原子改名为最终文件/目录；失败不把半成品当成功文件。
- 文件夹保留空目录、隐藏名，跳过符号链接；阻止 `..`、绝对路径、ADS、Windows 保留名和 reparse point 逃逸。
- 中继 envelope 不含发送者绝对路径；路径只存发送者本地 manifest。copy/link 只改变发送者本地源，不暴露给接收方。

Windows 原地链接文件夹标记：

- 通过 `desktop.ini` 的 `[.ShellClassInfo] IconResource=<BirdNet.exe>,0` 实现；
- 操作前保存原始字节/属性到 SQLite journal，保留已有 `desktop.ini`，引用计数管理多个分享；
- 提供“取消链接标记”，恢复原始内容/属性或删除由 BirdNet 创建的 `desktop.ini`；
- 调用现有 `golang.org/x/sys/windows` 的 shell 通知刷新资源管理器；
- 应用内“直链共享中”徽章始终作为可靠标识；非 Windows 仅应用内标记；
- 标记失败不静默：提示用户，但仍允许其明确确认继续（不把 cosmetic marker 当安全控制）。

### 7. 客户端存储迁移

在现有单实例锁下新增真正的 schema migration runner（`internal/chat/migrate.go`）：

- `meta.schema_version` 从 1 升到 2；与 `legacy_migrated` 分离；
- `messages` 增加 `sender_fp`、`sender_device_id`、`group_epoch`、分享/传输关联与 envelope digest；
- `contacts` 增加 deviceId、签名公钥 bundle、验证状态、relay URL/pin/handle；
- `conversations` 增加 creator、ownerless、relay group handle、revision、epoch；
- `conversation_members` 增加 deviceId、relay handle、membership state、joined revision；
- `transfers` 增加 conv_id、recipient、share_id、route、resume state；
- 新增 `group_keys`、`share_keys`、`crypto_replay`、`envelope_dedup`、`relay_outbox`、`share_marks`；
- 复用 `read_receipts`；新增 `(conv_id, sender_fp, msg_id)` 唯一索引，旧数据回填 sender 后去重；
- 迁移前用 SQLite backup/`VACUUM INTO` 在 `BirdNetData/backups/` 生成备份；失败回滚并显示启动错误；临时文件不放系统 Temp。

关键写 API（群消息、outbox、replay、share 状态）改为返回错误；不能“已发送但静默落库失败”。现有私聊 API 保持外层签名兼容。

## 关键文件

- `internal/identity/identity.go`：证书绑定、X25519/deviceId/prekey、原子身份写入。
- `internal/proto/proto.go`：版本/套件、群/分享/中继 envelope 字段。
- `internal/chat/hub.go`：握手、统一加解密边界、群/分享分发、关闭活动会话。
- `internal/chat/store.go`、`legacy.go`、`xfer.go`：schema、迁移、群/分享/outbox、recipient-scoped 续传。
- 新增 `internal/chat/group.go`、`share.go`、`relay.go`、`migrate.go`。
- 新增 `internal/cryptoenvelope/`、`internal/relayclient/`、`internal/relay/`、`internal/sharemark/`。
- 新增 `cmd/birdnet-relay/main.go`。
- `app.go`、`actions.go`、`ui_main.go`、`ui_chat.go`、`ui_modals.go`、`icons.go`：会话类型、群侧栏/成员/邀请、relay 状态、分享卡与下载、copy/link 弹窗。
- `data_dir.go`：客户端目录保持不变；新增中继自身 exe 相对目录 helper。

## 实施阶段

1. **身份与协议地基**：客户端证书、hello 绑定、版本/套件、negative tests。
2. **密文信封与在线直连**：身份扩展、X25519 握手、统一 Seal/Open、现有私聊/文件全回归。
3. **中继与离线私聊**：独立服务、pin、邮箱/能力、outbox/inbox、幂等 ACK、密文存储验证。
4. **群聊**：schema、creator/ownerless 状态、epoch key、邀请/移除/退出/改名、文本/已读/未读、离线队列。
5. **按需分享**：copy/link、分享卡、显式下载、per-recipient ID、完整性/暂存/续传、Windows 可恢复图标。
6. **UI、迁移、文档与加固**：所有弹窗与缓存、backup/rollback、race/fuzz、构建与运行时验收。

每个阶段单独提交，测试未通过不进入下一阶段。

## 验证与验收

### 自动检查

- `gofmt -l .` 无输出；`go vet ./...`、`go tool mygo vet ./...`、`go test ./...` 全绿。
- HKDF/X25519/AES-GCM 标准向量；篡改版本、AAD、counter、recipient、epoch、tag、签名全部失败；重放/乱序不重复落库。
- 无客户端证书、伪造 hello.FP、错误 pin、过期 prekey、跨会话/跨接收者解密均失败。
- 三客户端 + 真实 loopback 中继覆盖邀请、移除、退出、创建者离线/退出、ownerless、重复/离线消息、部分已读。
- 分享卡收到时接收端零文件；点击前零分块；copy/link 源行为正确；错误 hash/截断/序号/路径不产生成功文件。
- `desktop.ini` 原有内容、属性、重复引用与取消恢复均有测试。

### 运行时验证

- 分别构建 GUI 与 `birdnet-relay`，在隔离目录启动真实中继和至少三个客户端进程。
- 用真实界面完成建群、邀请、离线收消息、发送者退出后继续群聊、分享/下载/续传。
- 检查中继 SQLite/WAL/日志无正文、文件名、路径、群名哨兵字符串。
- 检查客户端 Windows 布局：`BirdNetData/identity.json`、`birdnet.db*`、`instance.lock` 与 exe 同级 `downloads/`；`%APPDATA%` 无数据。
- 验证 GUI PE subsystem 仍为 `2`；relay 为控制台程序。
- Android 仅确认不引入 cgo/新第三方依赖，NDK 就绪后再做真机验证。

## 主要风险与限制

- 该信封不是 Signal 级 E2EE：没有 Double Ratchet/前向保密；本地 identity、SQLite、群/分享密钥和下载文件仍为明文。
- 中继不是匿名网络，能看到路由关系、IP、大小和时间；恶意中继可延迟/丢弃/分区。
- ownerless 群无法重新分配管理权或加密轮换；voluntary departure 后 relay ACL 是主要限制边界。
- 被移除成员保留已下载内容和旧密钥；不能撤回。
- 原地链接依赖发送者在线与源文件不变；Windows 图标标记是 cosmetic，可能被同步客户端覆盖。
- 协议 v2 与旧客户端不互通；需明确提示升级，不静默降级。
- 中继运维、证书 pin 分发、配额/备份/滥用防护需要独立文档与部署流程。
