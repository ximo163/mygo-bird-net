# 协议与通信流程

传输层：TLS 1.2+ 之上的 JSONL 帧（详见 [internal/proto](modules/proto.md)）。本页描述**谁在什么时机发什么**。

## 帧类型速查

| Type | 方向 | 含义 |
|---|---|---|
| `hello` | 双向 | 握手自报：Name / FP / Platform / Port（监听端口，供重连）、ProtocolVersion / Suite / Hello（签名的应用层密钥材料） |
| `key-init` | 发起方 → 响应方 | X25519 密钥协商：32 字节 fresh ephemeral 公钥（明文帧，仅握手阶段允许） |
| `key-confirm` | 双向 | 应用层密钥确认：用各自发送方向密钥密封的认证标签（明文帧，仅握手阶段允许） |
| `envelope` | 双向 | 应用层密文信封：握手后**一切业务帧**的唯一载体（见「应用层密文信封」节） |
| `addr` | → 对端 | 本机监听端口变了：对方用连接 IP + Port 更新通讯录地址（已是好友直接信任） |
| `rename` | → 对端 | 本机改名，对方更新联系人 Name |
| `text` | → 对端 | 文本消息（带 ID，已读回执按它对账） |
| `read` | → 对端 | 已读回执：IDs 为已读的消息 ID 列表，发送方把对应记录标成已读 |
| `file-offer` | → 对端 | 文件预告：ID / FileName / FileSize |
| `file-reply` | ← 接收方 | 预检应答：`send` / `probe`（同名，附已有长度+hash）/ `reject`（空间不足，附 Reason） |
| `file-resume` | → 对端 | 前缀 hash 一致，从 Offset 续传 |
| `file-skip` | → 对端 | 对端已有相同文件，跳过传输直接复用 |
| `file-chunk` | → 对端 | 分块数据 + Seq（64 KiB） |
| `file-end` | → 对端 | 传输完成 |
| `folder` | → 对端 | 文件夹传输：begin / dir / end（带 RelPath 还原结构） |
| `folder-reply` | ← 接收方 | 文件夹预检应答：`send` / `reject`（整包拒绝） |
| `xfer` | 双向 | 未完成任务表：`state` + `Xfers`（本机没接收完的传输 ID），握手后双方各发一次 |
| `relay-info` | → 对端 | 本机的中继收件地址公告：RelayURL / RelayPin / RelayHandle / RelayCapability，会话建立后与配置变更时各发一次（密封在信封内） |
| `bye` | 双向 | 断开 / 拒绝 / 「对方是自己」（带签名，密封在信封内；握手前的协议版本拒绝例外，走明文） |
| `ping` | → 对端 | 30s 保活（90s 无帧判离线） |

> 表中 `addr` 及以下的业务帧**不会以明文出现在线上**：握手完成后它们全部被密封进 `envelope` 帧，表格描述的是信封内层载荷的语义。

## 配对流程（扫码）

二维码内容：`birdnet://ip1,ip2,...:port/<指纹64>/<设备名>`

```
A（被扫方）                          B（扫码方）
│  showMyQR：按勾选 IP 生成二维码      │
│  Listen 监听中                      │
│                                    │ scanQR：拍照 → gozxing 解码
│                                    │ parseQR → 得到多地址+指纹+名字
│                                    │ connectAddrs：逐个尝试
│              ◀── TCP + TLS 握手 ───│（VerifyPeerCertificate 校验
│                                    │  对端指纹 == 二维码指纹）
│              ◀──── hello ──────────│（B 自报）
│  已是好友？──是──▶ 自动同意 ──hello──▶  建会话，直接在线
│     │否                            │
│  弹「连接请求」（无超时）            │ Connect 等待中（可 CancelConnect）
│  Respond(allow=true)               │
│  保存联系人 ────hello──────────────▶  建会话
│                                    │
│              ◀═══ 双向会话 ════════▶
```

要点：

- **双向各发一次 hello**：同意方（A）同意后也必须回发 hello，否则 B 不知道 A 的设备名
- **同意方保存联系人**：保证双方通讯录一致
- **已是好友自动同意**：通讯录已有指纹 → 跳过弹窗，重连即上线
- **等待同意无超时**：B 侧可主动取消（`CancelConnect`），A 侧可一直等
- 手动 IP 直连走同样流程，只是 B 侧输入 `ip:端口` 而非扫码（此时无指纹钉扎，信任首次连接）
- 当前协议版本为 `2`、固定套件为 `BN-X25519-AESGCM-1`；版本或套件不符立即以带原因的 `bye` 拒绝，不降级
- 服务端必须取得客户端证书，且 `hello.FP` 必须等于 TLS 已验证叶证书派生的指纹——**入站与出站两个方向都强制**：会话 key、联系人身份、连接请求一律只用证书派生的 FP，hello 里自报的 FP 字符串只用于交叉比对，撒谎即断开（不建联系人、不进入密钥协商）

## 应用层密文信封（TLS 之上的第二层加密）

hello 互认之后、第一帧业务数据之前，双方完成 **X25519 密钥协商 + 双向密钥确认**；此后线上只允许 `envelope` 帧，业务帧全部密封在内。TLS 退居第二层保护：就算 TLS 被终止/旁路（如中间代理解密），线上字节里也只有信封的 nonce、计数器与密文——正文、文件名、路径、指纹都不出现。

```
发起方                                  响应方
│ ─── hello（Hello=签名密钥材料） ──────▶ │
│                                        │ 同意
│ ◀────────── hello（同上） ──────────── │
│ ─── key-init（32B fresh ephemeral） ──▶ │ 3×DH + transcript → HKDF 派生双向密钥
│ ◀──── key-confirm（B→A 方向密封） ──── │ 双方各自校验对端确认，
│ ─── key-confirm（A→B 方向密封） ──────▶ │ 失败即断开，不降级明文
│                                        │
│ ═══ 之后线上只有 envelope 帧 ═════════ │
```

**握手材料**：hello 帧的 `Hello` 字段是 JSON 编码的签名材料——密钥 bundle（指纹、deviceId、长期 X25519 公钥、轮换签名预密钥及其过期时间）加本次连接 32 字节随机 nonce，Ed25519 签名覆盖「bundle + nonce」整体（验签用 TLS 证书里的公钥，nonce 使每次连接的 transcript 唯一、签名握手不可重放）。

**密钥派生**：三个 DH（发起方 ephemeral×响应方长期身份、ephemeral×响应方签名预密钥、发起方长期身份×响应方签名预密钥）拼接后，以 transcript 哈希（版本、套件、双方 nonce、双方 bundle、ephemeral、双方 prekey ID）为 salt 经 HKDF-SHA256 派生会话密钥，再分出 **A>B / B>A 两个方向独立密钥**；同一份 transcript 哈希派生会话 ID（sid），AAD 与信封都绑定它。算法细节见 [internal/cryptoenvelope](modules/cryptoenvelope.md)。

**key-confirm 流程**：双方各用自己的**发送方向**密钥密封一条常量消息（seq 0，独立 nonce 域——与业务帧 nonce 域分离，杜绝同 key 同 nonce 的 GCM 复用），对端用对应的接收方向密钥校验。确认失败、版本不认、协商超时（15 秒）都直接断连，**不降级为明文业务帧**；确认通过前会话不入册、联系人不落库。

**信封结构**（`envelope` 帧的 `envelope` 字段，JSON）：

| 字段 | 含义 |
|---|---|
| `version` | 信封格式版本，当前 `1` |
| `mode` | `session`（在线直连会话） |
| `sid` | 会话 ID（transcript 派生），跨会话重放直接不匹配 |
| `seq` | 严格连续计数器（每方向独立，从 0 起） |
| `nonce` | 12 字节：`"BNv"` 前缀 + 大端 seq（每 key 唯一） |
| `data` | AES-256-GCM 密文（内层是业务帧的 canonical JSON） |

**AAD 绑定面**：`"BirdNet session v1\x00" + 发送者 FP + 接收者 FP + sid + seq`——方向（谁发给谁）、会话、计数器全部参与认证，改任何一项解密即失败。

**计数器纪律**：每方向独立、必须严格连续。重复（重放）、跳跃（乱序/空洞）、跨会话（sid 不符）、篡改密文/AAD、握手后出现的任何明文业务帧——接收方一律立即断开，消息不落库，不静默纠错。TCP 保序 + 单会话单写者使正常路径的计数器天然连续。

**已知边界**：这层信封不是 Signal 级 E2EE——没有 Double Ratchet、不提供前向保密（长期 X25519 私钥泄露可解历史会话）；它保证的是「传输路径上的每一跳都只见密文」。

## 密文中继协议（离线私聊）

离线私聊走**独立中继服务**（`birdnet-relay`，部署见[中继部署](relay-deploy.md)）：对方不在线时，文本消息经 ECIES 信封密封后投递进对方在中继上的邮箱；对方轮询取回、验签解密落库。中继是**独立进程、独立协议**——TLS 上的 JSONL（与点对点协议同风格，无 WebSocket），帧族与点对点完全分开。实现见 [internal/relay](modules/relay.md) 与 [internal/relayclient](modules/relayclient.md)。

### 中继帧族

| Type | 方向 | 含义 | 关键字段 |
|---|---|---|---|
| `auth-challenge` | 服务端 → 客户端 | 连接建立后下发 32 字节认证随机数（每连接一次） | Nonce |
| `register-inbox` | 客户端 → 服务端 | 注册邮箱（幂等：同 handle 同哈希重试成功，哈希不符拒绝） | Handle / SecretHash / CapHash |
| `auth-response` | 客户端 → 服务端 | 邮箱持有者挑战应答：`HMAC-SHA256(key=SHA256(secret), 域+handle+nonce)`——secret 永不上线 | Handle / HMAC |
| `submit` | 任何人 → 服务端 | 凭 scoped capability 投递已密封信封（**只收信封，明文业务帧协议层拒绝**）；同 `(handle,msgId)` 幂等 | Handle / Capability / MsgID / Envelope / Digest |
| `poll` | 客户端 → 服务端 | 拉取排队消息（需先完成本连接的邮箱认证） | Handle / Limit |
| `messages` | 服务端 → 客户端 | poll 的应答批：`{id, envelope, digest}[]` | Messages |
| `ack` | 客户端 → 服务端 | 幂等确认已处理的消息 ID——只有 ack 才真正删除（at-least-once） | Handle / MsgIDs |
| `cancel` | 投递者 → 服务端 | 凭 capability 撤回还没被 poll 过的消息 | Handle / Capability / MsgID |
| `revoke` | 客户端 → 服务端 | `rotate-capability` 轮换投递能力 / `delete-inbox` 删邮箱连消息 | Handle / Action / CapHash |
| `group-admin` | — | 群聊阶段（阶段 4）启用，当前显式返回未启用 | — |
| `ping` | 双向 | 保活 | — |
| `result` | 服务端 → 客户端 | 请求应答，`id` 原样带回对账；失败带 `err` | ID / OK / Err |

限制：帧上限 6 MiB；信封上限 4 MiB；信封 JSON 只允许 `version/mode/sid/seq/nonce/data/mac/ephemeral/signature` 字段（白名单外一律拒绝）。

### 邮箱与能力认证

- 客户端生成随机三元组：**handle**（16 字节随机 hex，路由句柄，无身份含义）、**secret**（32 字节，邮箱所有权凭证）、**capability**（32 字节，scoped 投递令牌）。凭证只存客户端本地，**中继只存 SHA-256 哈希**
- 认证是挑战应答：`HMAC-SHA256(key=SHA256(secret), "BirdNet relay auth v1\x00" + handle + "\x00" + nonce)`——线上不出现 secret，窃听者拿不到重放材料（nonce 每连接随机）
- **读写权限分离**：poll/ack/revoke 需要邮箱认证（owner）；submit/cancel 只需 capability（投递者）。capability 经密文会话发给联系人（`relay-info` 帧），泄露了可以 rotate，不影响邮箱所有权
- 投递方撤回窗口：消息一旦被 poll 过就不能 cancel（已经「递出去」了）

### pin 钉扎（禁止静默 TOFU）

- 中继 TLS 用自签 Ed25519 证书；客户端**钉扎证书 SPKI 的 SHA-256**（跳过系统 CA，有效期仍校验）
- 首次配置必须用户粘贴/扫码 `bnrelay://主机:端口/<pin>` 并确认；**地址可变，pin 不可静默变**——重配时 pin 与已存配置不同即拒绝，必须先显式清除（用户动作）再重配
- 同一数据目录重启 pin 不变（身份密钥持久化在 `identity.json`）；错误 pin 下注册/认证/提交/保活全部在建连阶段失败

### 离线投递时序

```
Alice（发送方）                 birdnet-relay                Bob（接收方）
│ 配置中继（粘贴 URL+pin）         │                            │ 配置中继
│ register-inbox（幂等）          │                            │ register-inbox
│                                │                            │ 长连接：auth → 定时 poll
│ ◀═══ 直连会话（在线时） ════════════════════════════════════▶ │ 双方交换 relay-info
│  （relay-info：handle+capability+对端 bundle 缓存）            │
│                                │                            │ ── Bob 离线 ──
│ SendText：对方不在线            │                            │
│ ECIES 密封（对端 bundle）        │                            │
│ ── submit(handle,cap,msgID) ──▶ │ 校验信封白名单+配额           │
│   （失败进退避队列重试）          │ 密文入队（TTL 7 天）          │
│                                │ ◀── poll ───────────────── │ Bob 上线轮询
│                                │ ── messages ──────────────▶ │ 逐只试解密：验签+AEAD
│                                │                            │ 落库（按 msgID 去重）
│                                │ ◀── ack(msgIDs) ────────── │ 幂等确认 → 中继删除
```

要点：

- **在线永远优先直连**：中继只接住离线场景；离线消息立即记入本机发件（语义：已投到本机发件队列，不代表对方已读）
- **at-least-once + 幂等**：未 ack 的消息每次 poll 都会再取出；重复投递/重试不产生重复气泡——接收端按消息 ID 去重（`HasMsg`），重复提交同 `(handle,msgId)` 中继侧幂等成功
- **离线信封外层无发送者身份**（中继不可见）：接收方对通讯录里每个有加密材料的联系人逐个试开，验 Ed25519 签名归属发送者；解不开的（垃圾/过期 prekey）确认丢弃，不占配额反复投递
- **加密材料刷新**：对端公钥/deviceId/签名 bundle 只在直连握手时缓存（轮换预密钥会过期）——从来没有直连过的联系人无法离线投递，报错不含糊
- 阶段 3 只支持离线**文本**；file-offer/folder 等业务帧不在离线通道受理

## 自连拒绝

```
B 扫了 A 的码，而码就是 B 自己生成的（或填了自己的 IP）
│              ◀── TCP + TLS ────────│
│  读 hello 发现 FP == 本机 ──bye────▶
│  关闭                              │ Connect 收到 bye
│                                    │ → 报「不能添加自己」，不建联系人
```

另：启动时 Hub 会清理通讯录里 FP==本机的历史联系人（旧版本 bug 遗留的「两个我的设备」）。

## 文件传输

每次传输都先**预检**再发数据：接收方检查磁盘空间与同名策略，回一帧后才开始分块。

```
发送方                                接收方
│ SendFile（单个文件）                │
│ ─── file-offer (ID/name/size) ────▶ │ beginRecv：空间检查 + 同名决策
│                                     │ ── file-reply(send) ──▶ 创建目标文件
│  ◀── file-reply(probe, offset/hash) ─│ 同名且选覆盖/续传：报已有长度+sha256
│ ── file-skip / file-resume(offset) ▶ │ 复用相同文件 / 从断点续传
│ ─── file-chunk ×N (64KiB) ────────▶ │ recvChunk：写入 + 进度（300ms 节流）
│ ─── file-end ─────────────────────▶ │ endRecv：双方落盘聊天记录
│                                     │  接收方记保存路径 Path
│                                     │  发送方记原路径（供「打开所在文件夹」「复制路径」）
│  ◀── file-reply(reject, reason) ────│ 空间不足：一个文件都不建，发送方整包收手
```

**文件夹按原结构发送**（不打包 zip，跳过符号链接）：

```
│ SendFolder（WalkDir 收集文件与目录） │
│ ─── folder/begin (ID/name/total) ─▶ │ 空间预检 + 整个文件夹的同名决策
│  ◀── folder-reply(send / reject) ───│ 不足则整包拒绝，不建根目录
│ ─── folder/dir ×N (相对路径) ─────▶ │ 显式建子目录（含空目录）
│ ─── file-offer + reply + chunk×N + end ×N ▶ │ 按 RelPath 还原层级，逐文件可复用/续传
│       （带 FolderID / RelPath）      │  单个文件不单独记消息
│ ─── folder/end ───────────────────▶ │ 记一条 Kind=folder 消息（Path=根目录）
```

RelPath 统一用 `/` 分隔并做 `..` 逃逸校验；进度按整个文件夹汇总（复用/续传跳过的部分也计入）。文件夹/文件名只挡空名与 `.`/`..`（回退兜底名），点开头的隐藏名（`.cargo`、`.gitignore`）原样保留。

### 空间预检与断点续传

- `spaceEnough` 用 `availableBytes`（Windows `GetDiskFreeSpaceEx`，Unix `Statfs`）检查可用空间，预留 1 MiB；文件夹按**总字节数**一次性检查，不足回 `reject`，发送方中止，不留半成品
- 连接中断时 `cleanupRecv` 只关闭句柄、**保留半成品文件**；下次传同一文件时接收方在 `file-reply(probe)` 里报出已有长度与 sha256
- 发送方比对：整文件 hash 相同 → `file-skip` 直接复用；续传模式下前 N 字节 hash 相同 → `file-resume(offset)` 从断点补；否则从头发。**不清理对端目录里任何多余文件**
- 同名策略在设置里选：默认「自动加尾缀」（文件夹 `.年月日时分秒`、普通文件 ` (1)`），或「每次询问」（整个文件夹只问一次；可选覆盖复用 / 断点续传 / 新尾缀）
- 接收方 waiting 应答期间不阻塞其它会话；发送方最多等 5 分钟（给用户弹窗时间），连接断开立即返回

### 关机 / 断线后自动续传（沿用同一个传输 ID）

一次传输在**开始时就登记成一条任务**（`transfers` 表，事务落库），正常完成才删。所以「接收方关机 → 开机上线」不需要任何人重新点发送：

```
接收方（重启后上线）                    发送方（一直在线）
│ 握手完成                            │
│ ── xfer(state, Xfers=[A,B]) ──────▶ │ 对账自己的发送任务：
│                                     │   交集 A,B → 自动续传（不必用户操作）
│                                     │   有任务但对方没列 → 判为已完成，删任务
│ ◀── folder/begin(ID=A, 同上次的ID) ──│ 续传沿用原 ID
│ 命中本机任务 A 的 ID → 认领原落盘目录 │ （不走同名策略，不另存 .年月日时分秒）
│ ◀── file-offer / chunk … ───────────│ 已收完的文件 hash 相同 → file-skip 跳过
│                                     │ 半成品 → 前缀校验通过 → file-resume(offset)
│ ◀── folder/end ─────────────────────│ 双方删掉这条任务
```

要点：

- **ID 是唯一的锚点**：续传必须沿用上次的 `FolderID` / 文件 `ID`，接收方据此认领上次那个落盘目录/半成品，发送方据此和对方报上来的列表对账。新 ID 会被当成一次新的发送（走同名策略、另存一份）
- **对端列表是权威**：发送方只续传「对方仍列为未完成」的任务；其余任务判为对方已收完，直接删掉，绝不重发（避免重复弹问/重复落盘）
- **空列表也要发**：它是对端清理陈旧任务的依据；`xfer` 是老版本不认识的帧，会被忽略，因此与老版本对端互通时只是**没有**自动续传，其余流程不变
- 任务表 7 天过期（`xferTTL`），避免换设备/删好友后任务和半成品无限堆积；半成品文件本身仍按原约定保留在 `downloads/` 里，应用不主动删除
- 续传时空间预检按**缺口**算（`总大小 − 已收字节`），否则快收完的大文件会被误判空间不足

## 已读回执与未读计数

- 每条消息都有 ID（`newID` 随机生成）：发送侧在 `text`/`file-offer`/`folder` 帧里带上，收发双方的聊天记录存同一个 ID
- 接收方打开会话（或会话开着时收到新消息）→ 发 `read` 帧，IDs 为本机已加载历史里对方发来的消息 ID；重复回执幂等无害
- 发送方收到 `read` → `Store.MarkMsgsRead` 按 ID 把对应消息标 `Read=true`（一条带索引的 SQL `UPDATE`，不再重写记录文件），回调 `OnRead` 刷新界面
- 气泡回执：发出消息时间旁单对钩=已发送、双对钩=对方已读；老版本对端发的消息没有 ID，不参与回执但收发一切照旧
- 未读计数持久化在 `conv_state.unread`：用户当前不在某会话时收到消息计数 +1，打开会话清零；侧栏有未读时设备名加粗并显示强调色徽章

## 保活与离线

- 每个会话一个 ping 循环：每 30s 发 `ping`
- 读循环 90s 无任何帧 → 判离线，清会话、回调 `OnConnState(false)`
- 新连接替换旧连接：同一联系人重复连接时，旧会话被顶掉（同一时刻只有最新一条会话）

## 断线自动重连

对方下线（关进程 / 断网 / 换 WiFi）再上线后，本机无需重新扫码即可恢复会话：

- 握手时双方在 hello 里交换**监听端口**（`Port`），配合对端 IP 存成 `ip:port`，作为可重连地址（老版本对端无 Port 时退回只存 IP / 拨号地址）
- `Hub.StartAutoReconnect` 后台定时（默认 4s）检查通讯录里离线的联系人，用保存的地址重新拨号
- 已是好友会自动同意，重连成功即触发 `OnConnState(true)`，界面显示在线、可发消息
- 同一指纹同时只跑一个重连；等待对方同意设 8s 超时，避免被删好友时永久挂起
- 后台重连走指纹钉扎（传 `expectFP`），只连通讯录里已有的联系人，不弹同意框、不占用手动连接的取消目标
- **同一保存地址出现新身份时停止自动重连**：重连握手撞上指纹不匹配（`ErrFingerprintMismatch`）时，把该联系人标记为「身份待确认」，提示一次「请重新扫码配对或等对方主动连接后重新确认」并停止后续反复拨号——既不静默重试，更不静默信任新身份；原联系人记录保留。之后对方携同一身份回来或用户重新配对成功、会话重新建立时，标记清除，自动重连恢复

## 监听端口固定与变更通知

端口不再"占用就静默换随机"，而是**持久化 + 用户协商**，避免好友保存的地址因重启漂移：

- 启动时读 `settings` 表的 `listen_port`（首次为默认 27950，见 `DefaultPort`）；端口可用则监听并把实际端口写回设置固定下来
- 端口被占用时弹框让用户输入一个空闲端口（`1-65535`），确认后重试；仍占用则再弹框，直到成功（用户也可选随机端口）
- 设置里手动改端口走 `Relisten`：先在**新端口监听成功**再关旧监听，新端口占用时旧服务不受影响，并同样弹框让用户重选
- 监听就绪后才启动自动重连与地址广播，确保握手 `hello.Port` 是实际端口

端口变化后主动同步给好友（`Hub.AnnouncePort`）：

```
本机换端口                          好友
│ 在线会话：── addr(Port=新端口) ──▶│ 用连接里的本机 IP + 新端口更新通讯录地址
│ 离线好友：── 主动拨号重连 ───────▶│ hello 带新端口，Respond 时更新地址（已是好友自动同意）
```

- `addr` 帧只更新通讯录里**已是好友**的记录（能建会话即已信任），保留备注与设备名；老版本好友忽略该帧，重连握手仍能更新地址，向后兼容
- 这样对方通讯录里的地址始终是本机当前 `ip:port`，下次上线可直接拨号，无需重新扫码加好友

## 二维码与多 IP

- `LocalIPs()` 枚举本机全部私有 IPv4（多网卡/多网段环境常见多个）
- 二维码携带**全部勾选的 IP**，扫码端逐个尝试，第一个可达的生效
- IP 列表在界面层是缓存 + 后台 10s 刷新（[原因见实现约定](conventions.md)）
- 二维码弹窗支持逐个勾选 IP 后重新生成（`regenQR`），适配「只想暴露某个网段」的场景
