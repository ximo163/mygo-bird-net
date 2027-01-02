# internal/relay（密文中继服务）

BirdNet 的**独立密文中继**：TLS 服务 + 邮箱/能力认证 + 密文队列（TTL/配额/限流）。编译产物是独立控制台程序 `cmd/birdnet-relay`（部署与运维见[中继部署](../relay-deploy.md)），不塞进 GUI 进程。

中继的设计前提是**只见密文**：它能观察到路由句柄、IP、时间、密文大小和队列状态，但看不到正文、文件名、路径、群名或已读状态。为此协议层有两条硬防线：

1. **信封白名单校验**（`ValidateEnvelope`）：submit 进来的字节必须是合法的应用层信封 JSON——只允许 `version/mode/sid/seq/nonce/data/mac/ephemeral/signature` 这些信封字段，缺版本/模式、nonce 长度不对、密文为空都拒绝。明文业务帧（`text`/`file-offer`/`folder` 等）带白名单外字段，在协议门口就被拒，中继绝不充当明文搬运工。
2. **凭证只存哈希**：邮箱 secret 与投递 capability 在中继库里只出现 SHA-256 哈希，原文不出客户端设备。

!!! warning "中继不是匿名网络"
    恶意中继可以延迟、丢弃或分区消息（可用性攻击），但**不能读取内容、不能伪造通过端到端认证的信封**——密文的完整性由 cryptoenvelope 的 AEAD 与发送者签名端到端保证，中继无法伪造或篡改而不被接收方发现。

## 协议（TLS 上的 JSONL）

与点对点协议同风格：一行 JSON 一帧，换行分隔，无 WebSocket。帧上限 `MaxFrameBytes` 6 MiB，信封上限 `MaxEnvelopeBytes` 4 MiB。客户端一侧的实现见 [internal/relayclient](relayclient.md)，逐字段表见[协议与流程](../protocol.md)「密文中继协议」节。

| 帧 | 方向 | 含义 |
|---|---|---|
| `auth-challenge` | 服务端 → 客户端 | 连接建立后下发 32 字节认证随机数（每连接一次） |
| `register-inbox` | 客户端 → 服务端 | 注册邮箱：`handle`（随机 32 hex）+ secret/capability 的 SHA-256 哈希。**幂等**：同 handle 且哈希完全一致重试成功，哈希不符说明撞了别人的邮箱，拒绝 |
| `auth-response` | 客户端 → 服务端 | 邮箱持有者的挑战应答：`HMAC-SHA256(key=SHA256(secret), 域分隔符 + handle + nonce)`——secret 本身永不上线 |
| `submit` | 任何人 → 服务端 | 凭 scoped capability 向某邮箱投递已密封信封（不需要邮箱认证——投递者本来就不是邮箱主人）。同 `(handle, msgId)` 重复提交幂等：按成功应答，队列不产生第二条 |
| `poll` / `messages` | 双向 | 邮箱持有者拉取排队消息（需先认证）；应答是一批 `Message{id, envelope, digest}` |
| `ack` | 客户端 → 服务端 | 确认已处理的消息 ID（幂等）；只有 ack 过的消息才真正删除——**at-least-once** 语义：未 ack 的消息每次 poll 都会再次取出 |
| `cancel` | 投递者 → 服务端 | 凭 capability 撤回**还没被 poll 过**的消息（已投递的不在撤回窗口内） |
| `revoke` | 邮箱持有者 → 服务端 | `rotate-capability`（轮换投递能力，旧令牌立即失效）/ `delete-inbox`（删除邮箱与全部排队消息） |
| `group-admin` | — | **始终未启用**：显式返回「尚未启用」而不是静默成功——群聊（阶段 4 已落地）的状态同步走成员间点对点密封分发（group-state），不经中继管理；群对中继不可见，它只看到普通密文信封 |
| `ping` | 双向 | 保活 |
| `result` | 服务端 → 客户端 | 对请求帧的应答，`id` 原样带回供对账 |

**认证模型**：中继不要求客户端 TLS 证书——客户端是匿名的，身份认证在应用层用邮箱/能力做。pin 校验在客户端一侧：客户端钉扎中继证书 SPKI 的 SHA-256，不匹配即拒绝握手（见 [internal/relayclient](relayclient.md)）。

## 密文队列（store.go）

SQLite（`modernc.org/sqlite` 纯 Go 驱动，与客户端同一个），库文件 `relay.db` 在中继数据目录。表结构有意**只存**：

| 表 | 列 |
|---|---|
| `inboxes` | `handle` / `secret_hash` / `cap_hash`（都是哈希，不是原文）/ `created_at` |
| `messages` | `handle` / `msg_id` / `envelope`（密文 BLOB）/ `digest` / `size` / `expires_at` / `delivered` / `created_at` |

没有任何明文业务内容的列。PRAGMA 与客户端一致（WAL / busy_timeout / synchronous=NORMAL，连接级的写在打开参数里、对每条连接生效），另有 **`secure_delete=ON`**——删除时覆写被删页；但**不宣称 forensic 擦除**：WAL 与 free-page 里仍可能留有历史密文副本（好在那些也只是密文）。

投递语义：

- **at-least-once**：`poll` 取出消息只标 `delivered`（影响 cancel 窗口），**不删除**；`ack` 才删除。接收方崩溃在 ack 之前 → 下次 poll 会再取到，重复由接收端按消息 ID 去重（见 [internal/chat](chat.md) 的中继接线）
- **TTL**：`expires_at` 到期即清理（每次写入/拉取前 purge），默认 7 天
- **配额**：每邮箱字节数与条数双上限（默认 64 MiB / 10,000 条），写满拒绝新投递，不影响其它邮箱
- **限流**：每个远端 IP 一只令牌桶（默认每秒补 30、容量 5），注册/认证尝试/提交/撤回各耗一个令牌——挡无脑爆破与垃圾投递

以上全部可在 `Options` / 命令行参数配置（见[中继部署](../relay-deploy.md)）。

## 服务端（server.go）

| API | 说明 |
|---|---|
| `NewServer(dataDir, opts)` | 加载/生成中继身份（`identity.json`，与客户端同一套 `internal/identity`）、打开密文队列；计算 SPKI pin |
| `Listen(addr)` | TCP 监听后逐连接 TLS 服务：握手（30s 时限）→ 下发 `auth-challenge` → 循环读帧分发；连接沉默 2 分钟清理 |
| `Pin()` / `Addr()` | SPKI SHA-256 pin（hex，运维分发给用户）/ 监听地址。同一数据目录重启 pin 不变（身份密钥持久化） |
| `Close()` | 停监听、断全部连接、关库（WAL checkpoint） |

分发纪律：`poll`/`ack`/`revoke` 必须先完成本连接的邮箱认证（`auth-response` 绑定连接）；`submit`/`cancel` 只需 capability，不认证邮箱；未知帧类型返回错误应答。

## 数据目录

与 Windows 客户端同一硬性布局规则：中继 exe 同级 `BirdNetData/`（`cmd/birdnet-relay/data_dir.go`，客户端目录完全不动）。客户端的同名实现随界面层迁至 `internal/app/data_dir.go`，中继这份仍是**独立的同规则实现**——两处 `dataDir()` 的复制关系保持原状，统一复用不属任何在办任务的范围，动它需要单独说明：

```
<relay exe 所在目录>/
├── birdnet-relay(.exe)
└── BirdNetData/
    ├── identity.json   # 中继身份（重启 pin 不变的关键）
    └── relay.db        # 密文队列（WAL 模式）
```

## 测试

`relay_internal_test.go`（存储层单测：配额/TTL/幂等/撤回/轮换/挑战应答向量）与 `relay_e2e_test.go`（真实 TLS 回环端到端：全链路、明文拒绝、密文存储哨兵扫描、认证失败、错误 pin、配额、TTL、限流、重启 pin 稳定）。逐条登记见[测试](../testing.md)。
