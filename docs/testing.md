# 测试

运行全部测试：`go test ./...`。竞态检测：`go test -race ./...`（全仓纯 Go 无 cgo，CI 容器可跑，阶段 6 起作为加固验收项）。

## 集成测试（internal/chat/hub_test.go）

**真实 TLS 回环**：在测试进程内起两个 Hub，通过 127.0.0.1 互连——不是 mock，证书、签名 hello、X25519 密钥协商、双向 key-confirm、同意、信封封解与帧编解码全走真实路径（所有业务收发都在 envelope 密封之下完成）。

| 测试 | 覆盖 |
|---|---|
| 文本/文件收发 | `SendText` / `SendFile` 帧序列、双方聊天记录落盘 |
| `TestSendFolder` | 文件夹按原结构发送：两层目录文件内容、空目录还原、符号链接跳过、同名加时间戳后缀 |
| `TestHiddenFolderNameKept` | 隐藏名原样保留：`.cargo` 与其中的 `.gitignore` 首次传输不改名（不回退成「文件夹」/「未命名文件」） |
| `TestHiddenFolderRepeatKeepsName` | 隐藏名同名重发：第二次落盘为 `.cargo.年月日时分秒`、文件为 `.gitignore (1)`，不出现「文件夹」目录 |
| `TestDiskFullRejectsWholeFolder` | 空间不足整包拒绝：发送方收到「空间不足」，接收方不建任何目录/文件（替换 `diskFree` 模拟） |
| `TestFileResume` | 半成品文件续传：只补缺口、复用原路径、不留副本 |
| `TestFolderResumeAfterRestart` | 接收方重启后自动续传：任务表交换 → 沿用原 ID 认领原目录、已收完文件跳过、不另存带时间戳副本、双方任务清空 |
| `TestFileResumeAfterRestart` | 单文件重启后续传：认领原半成品（不另存 ` (1)`）、对端没列出的陈旧任务被清掉不重发 |
| `TestFolderResumeAfterInterrupt` | 真实链路中断线（接收方中途「关机」）→ 重连后不调用发送接口即自动续传完整，200 个文件内容逐个校验 |
| `TestReplyBeforeWaiterNotLost` | 应答先于等待者注册到达时不丢失：`dispatchReply` 缓冲、`awaitReply` 先取（issue #17 根因守卫：丢答复会让发送方挂到 awaitReply 超时） |
| `TestResumeWrongPrefixFallsBackToFull` | 同名同长度但内容不同：前缀 hash 校验失败 → 全量覆盖为标准内容 |
| `TestOverwriteReusesIdenticalFile` | 选覆盖且内容相同：直接复用原文件（mtime 不变），不另存 |
| `TestAskNewSuffixKeepsOriginal` | 选新尾缀：原文件不动，另存新文件 |
| `TestFolderOverwriteReuseKeepsExtraFiles` | 文件夹只问一次；相同文件复用、新文件送达、对端多余文件保留 |
| `TestSettingsPersist` | 同名策略写入 `settings` 表，重开 Hub 仍在 |
| `TestReadReceipt` | 已读回执链路：发文本带 ID → 对方收到同 ID → `SendRead` → 发送方记录标 `Read` 且持久化 |
| `TestUnreadCounter` | 未读计数：累加/清零/重启保留/删除联系人清掉 |
| `TestAddrUpdateOnPortChange` | 本机换端口后 `AnnouncePort` 通过 addr 帧让好友通讯录更新为新 `ip:port` |
| `TestRelistenKeepsOldOnFailure` | 换端口失败（占用）时旧监听与旧会话不受影响，仍可拨号 |
| 同意流程 | 入站弹请求 → Respond 同意 → 双方都保存联系人、双向 hello |
| 同意方落盘 | `TestResponderSavesContact`：同意后联系人出现在通讯录 |
| `TestCancelConnectWhileWaitingConsent` | 等待同意期间取消，Connect 返回取消错误 |
| `TestRenamePropagation` | SetName 广播 rename，对端更新 Name 且不动 Alias；设备注夹具照生产 `renameCurrent`（internal/app/actions.go）取整条旧记录只改 Alias，并断言夹具不得把握手保存的可重连地址抹空（issue #42：#33/#37「整行 UPSERT 空 Addr 抹持久化字段」同族坑的测试夹具面残留——只带 FP/Alias 的写法会抹空 `contacts.addr`，谁日后在这条测试上补重连断言就会撞上神秘失败） |
| `TestKnownContactAutoAccept` | 已是好友重连：自动同意，不再弹请求，状态即时上线 |
| `TestReconnectStopsOnFingerprintChange` | 同一保存地址出现新身份：自动重连撞上指纹不匹配 → 提示重新确认恰好一次并停止反复拨号、绝不与新身份建会话、原联系人保留待确认 |
| `TestRestartSameDirRestoresBothSides` | issue #33 对照组：A 退出后同数据目录原地重启（无任何持久化状态损坏）→ 双向在线恢复、A 给 B 发消息直连送达、不弹同意——钉住「重启 → 重连」机器本身无恙 |
| `TestRestartReconnectAfterRename` | **issue #33 根因守卫**：双方各自改设备名后，对端处理 rename 帧只许更新 Name——修复前处理器用只有 Name 的记录整行 UPSERT，把通讯录里唯一持久化的可重连地址 `contacts.addr` 抹空（改名当下双在线无感，重启后自动重连互相拨不出，双向在线永久卡死、发消息落离线路径报「没有对方的中继收件地址或加密材料」）；测试随后按字面场景重启 A，断言地址保留、双向恢复在线、消息直连送达、不弹同意 |
| `TestRespondKeepsAddedAtOnReconnect` | **issue #37 同意入册路径守卫**：已是好友的对端重拨进来（自动同意走 `Respond`）后，通讯录里它的 `AddedAt`（加好友时间）必须不变——修复前 Respond 保存联系人只带回 Name/Alias，`SaveContact` 整行 UPSERT 见空值填当前时间，老好友每次重连加好友时间都被改写成本次连接时间；测试用「把记录改写成哨兵时间再重连」比对 |
| `TestConnectKeepsAddedAtOnReconnect` | **issue #37 拨号路径守卫**：已有联系人重新拨号（出站走 `connect`）后，拨号方通讯录里的 `AddedAt` 同样不变——与 rename 抹 addr（#33）同族：凡「更新个别字段的路径」必须从旧记录带回其余持久化字段，`Addr` 例外（两条重连路径都按当前连接现算，比旧值可靠） |
| `TestSelfConnectRejected` | 连自己：报「不能添加自己」，不建联系人 |
| `TestRandomDeviceName` | 随机名不重复、重开不变、改名持久化 |
| `TestContactPersistence` | Store 重开后联系人仍在（注意用假指纹，真指纹会被自连清理） |
| 协议帧往返 | Frame Read/Write 往返一致 |
| TLS 双向认证 | `internal/identity`：服务端要求客户端证书、指纹钉扎、过期证书拒绝、无证书客户端拒绝 |
| TLS 身份绑定（入站） | `TestInboundRejectsForgedHelloFingerprint`：伪造 `hello.FP` 被关闭且不写联系人 |
| TLS 身份绑定（出站） | `TestOutboundRejectsForgedHelloFingerprint`：rogue 服务端证书合法、密钥材料真实但 `hello.FP` 撒谎 → 出站直接拒绝（报「自报身份与证书不一致」）、不进入密钥协商（对方收不到 key-init）、伪造指纹不进联系人 |
| 协议拒绝 | `TestInboundRejectsUnsupportedProtocol`：旧版本/套件收到带原因的 `bye` |

测试辅助：`newTestHub(t)` 在临时目录建自动同意的 Hub；`waitFor` 轮询条件。

**等待时限分三档**（`waitQuick` 30s / `waitXfer` 60s / `waitResume` 120s，定义在 `hub_test.go`）：空载下这些条件毫秒到秒级就满足，时限的唯一职责是兜死锁、不是卡负载——CI 里测试与打包并发，CPU 饥饿会把毫秒级往返拉成秒级（空载 ~8s 的整包实测在高负载下跑过 316s），所以一律按「负载下也有余量」给足。等待「确实进入某状态」一律用 `waitFor` 轮询真条件，不用固定 `time.Sleep` 赌调度（赌输了是偶发超时）。中继端到端测试用 `fastRelayTicks(t)` 把轮询/投递/退避间隔缩到毫秒级：送达路径上固定间隔占主导，不缩短的话留给负载抖动的余量全被间隔吃掉。

## 应用层信封线上集成测试（internal/chat/envelope_wire_test.go）

`wirePeer` 是测试内手工编写的「线上对端」：用**真实 TLS + 完整握手**（签名 hello、X25519 key-init、双向 key-confirm）接入被测 Hub——不是 mock，协商路径与被测代码完全对称。它能逐行抓取 Hub 写出的原始线上字节（验证密文边界），也能注入篡改/重放/乱序/跨会话的信封与明文帧（验证 fail-closed）。

| 测试 | 覆盖 |
|---|---|
| `TestWireCarriesOnlySealedEnvelopes` | **抓包面验证**（三向互证）：文本 + 单文件（跨多个分块）+ 文件夹（含相对路径）三条链路走完后——①握手后 Hub 写出的每一行都是 envelope 帧；②线上字节不含任何业务明文哨兵（正文/文件名/文件夹名/相对路径）；③信封逐只解开后能恢复出同样的业务字段（证明内容确实在信封内而非丢失） |
| `TestHubRejectsPlaintextBusinessFrames` | 握手完成后注入明文业务帧 → Hub 立即断开（密文边界 fail-closed），消息不落库 |
| `TestHubRejectsTamperedEnvelope` | 信封密文翻转一字节 → AEAD 校验失败，断开且不落库 |
| `TestHubRejectsReplayedEnvelope` | 同一只信封字节原样重发 → 计数器不连续断开；重放不重复落库（全库恰好 1 条） |
| `TestHubRejectsOutOfOrderEnvelope` | 扣下 seq 0 直发 seq 1 → 计数器空洞，断开，乱序消息不落库 |
| `TestHubRejectsCrossSessionEnvelope` | 同一身份重连（新握手、新密钥、新 sid）后重放上一会话的信封 → sid 不匹配断开、不落库；并断言两次握手 sid 必不同（双方 nonce 都进 transcript） |
| `TestHubRejectsBadKeyConfirmInbound` | 入站方向：hello 与 key-init 合法、key-confirm 是垃圾 → 确认失败即断连，会话不入册、联系人不落库 |
| `TestHubRejectsBadKeyConfirmOutbound` | 出站方向：rogue 服务端 TLS 证书合法、密钥材料真实、key-confirm 是垃圾 → Connect 报「密钥确认」错误，不建会话、不存联系人 |
| `TestKeyExchangeHasDeadline` | key-init 后对端沉默不再发 key-confirm：协商时限内 Hub 必须主动断开（测试把 `keyExchangeTimeout` 缩短到 1.5s，同 `diskFree` 替换先例）；无时限则连接永久挂起 |

负测试统一的双重断言：**连接断开**（`expectClosed`：读最终以 EOF/对端重置收尾，超时未断即失败）+ **数据不落库/会话不入册**。

## 中继离线私聊端到端测试（internal/chat/relay_e2e_test.go）

**真实中继服务 + 两个真实 Hub**：中继是 TLS 回环上的完整 `internal/relay` 服务，客户端两端的配对、信封握手、relay-info 交换、ECIES 密封、投递、轮询、解密、落库全走真实路径。

| 测试 | 覆盖 |
|---|---|
| `TestRelayOfflineTextE2E` | **验收主测**：在线配对交换 relay-info → 断开 → 离线文本经中继全链路送达（密封→outbox→submit→poll→解密→落库→ack）；随后扫描中继 relay.db/WAL——明文哨兵与邮箱 secret/capability **绝不可出现**（密文存储验证） |
| `TestRelayOfflineDedupe` | 同一离线消息处理两次：按消息 ID 幂等去重只落一次库（at-least-once 的接收端兜底） |
| `TestRelayOfflineNoRoute` | 对方没有中继材料时离线发送报清晰错误（含「中继」），不静默丢消息、不落库 |
| `TestRelayOutboxRetry` | 中继不可达时消息留在 outbox 退避重试；同数据目录重启中继（pin 不变）后补投成功送达 |
| `TestConfigureRelayPinImmutable` | pin 纪律：换 pin 重配必须显式拒绝；同地址重配沿用原邮箱；显式清除后可换中继并生成新邮箱 |
| `TestRelayInfoFrameShape` | 未配置中继不产生 relay-info 帧；配置后帧携带 pin/handle/capability |

## 群聊三客户端回环测试（internal/chat/group_test.go）

**三个真实 Hub（TLS 回环两两直连）+ 真实 loopback 中继**：建群、状态分发、epoch 轮换、群信封封解、投递、落库全走真实路径（重复投递与拒收负路径用白盒构造信封直接喂受理管线）。

| 测试 | 覆盖 |
|---|---|
| `TestGroupCreateChatAndPartialRead` | **验收主测**：建群（含邀请分发）→ 群文本送达两名成员（发送者归属正确）→ 逐收件人投递状态如实（在线 = delivered）→ **部分已读**：只有一人读时「已读 x」如实记 1，第二人读后变 2（按人记账不按回执次数） |
| `TestGroupNewMemberNoHistory` | 新成员只收入群后的消息：邀请前进群的历史它看不到，老成员照常 |
| `TestGroupRemoveMember` | 移除成员：世代轮换；留下的成员收到新快照（被移除者不在其中）；被移除者解不开新消息，且用旧世代密钥伪造/重发的消息因「发送者已不在册」被其他成员拒收 |
| `TestGroupLeaveRotatesKey` | 普通成员退出：本地立即标 left、此后发送报错；创建者受理公告并轮换世代；留下的成员拿到新密钥照常聊天 |
| `TestGroupCreatorLeavesOwnerless` | 创建者退出：群不解散、转 ownerless 公告到各成员；管理暂停（无人能邀请/移除/改名，含已退出的创建者本人）；普通聊天继续；成员仍可退出 |
| `TestGroupOfflineViaRelay` | 离线群消息：入群状态经 ECIES 投中继邮箱；群文本逐成员提交——在线 = delivered、离线 = queued→stored；离线成员轮询取回 mode=group 信封落库；**中继库明文哨兵扫描**（密文存储验证） |
| `TestGroupDuplicateDelivery` | 重复投递幂等：同一信封原文两次受理只落一条（envelope_dedup）；同消息 ID 重密封（不同 nonce/序号）被 `(conv_id, sender_fp, msg_id)` 唯一索引挡下 |
| `TestGroupSeqMonotonic` | 群序号（crypto_replay）同发送者严格单调递增 |
| `TestGroupNonMemberCannotSend` | 非成员/未受邀者不能发群消息；未知群的信封直接丢弃（不解、不炸） |
| `TestGroupCreatorOfflineInvite` | 创建者离线时群照常运转：成员间互发不受影响（发送者逐成员提交，不经创建者中转）；离线创建者的投递状态不谎报 delivered |

## schema 迁移测试（internal/chat/migrate_test.go）

**真实 v1 旧库**（v1 引导基线手工建出，不带 schema_version 标记）走完整迁移 runner：

| 测试 | 覆盖 |
|---|---|
| `TestMigrateV1ToV2` | **验收主测**：带用户数据的 v1 库迁到 v2——`backups/` 生成恰好 1 个迁移前备份且内容完整（3 条消息原样）；schema_version 落定；发送者按方向回填（收 = 对端指纹、发 = 本机）；同 ID 重复消息去重后只剩一条；唯一索引立得住（手工插重复被拒）；新表新列齐备 |
| `TestMigrateRelayPeersMerge` | 阶段 3 形状的库：relay_peers 材料并入 contacts 正式列；不在通讯录的孤儿指纹补成行不丢失；表删除 |
| `TestMigrateFailureRollback` | 迁移中途确定性失败：整体回滚——不留半个迁移的库（v2 列/新表都不在）、数据完好、schema_version 不落，错误明确写「已回滚」 |
| `TestMigrateFreshInstallNoBackup` | 全新安装：引导基线无用户数据直接迁移，**不生成备份**（没有可失去的东西）；schema 落定 v2 |
| `TestMigrateConfiguredRelayCountsAsUserData` | 只配过中继、没有任何消息的库也算用户数据，迁移前必须备份 |

## 按需分享端到端测试（internal/chat/share_test.go）

**真实 TLS 回环**（`connectedHubs`，同 hub_test.go 先例）：两个 Hub 互连走分享全链路（建分享 → 卡到达 → 点下载 → 验收落盘）；负路径（防伪装、损坏数据、路径逃逸）用白盒注入直接喂受理管线。

| 测试 | 覆盖 |
|---|---|
| `TestShareCardArrivesEmpty` | **验收主测**：分享卡到达时接收方磁盘上**没有任何文件与分块**——点「下载」之前线上只有一张卡（按需分享的硬性要求） |
| `TestShareFileCopyEndToEnd` | 复制分享的单文件全链路：快照独立（分享后改源不影响下载内容）、验收置 done、落盘内容字节一致 |
| `TestShareFolderCopyEndToEnd` | 复制分享的文件夹全链路；文件夹内文件的传输 ID 是发送方随机生成的——断言它们被批次授权放行（而不是要求等于派生传输 ID）。issue #8 评审抓出的致命回归的守护测试：修复前每个文件都被「没有这个分享的下载请求」拒绝，一个字节都传不过去 |
| `TestShareLinkModeEndToEnd` | 原地链接不做快照：发送方下载目录里没有 BirdNetShares 副本，但下载照常完成、内容一致 |
| `TestShareLinkSourceGoneRejects` | 原地链接的源被删除后分享失效：下载请求被拒、接收端状态退回未下载（重新显示下载按钮），不落任何文件 |
| `TestShareCancelPropagates` | 发送方取消分享：接收端卡片状态变已取消，再点下载直接被本地拒绝 |
| `TestShareNotAutoResumed` | 分享驱动的传输不参与握手后的自动续传交换：接收侧 `route=share` 任务不出现在对账 ID 列表里（重启后只显示「继续下载」，绝不自动开始用户没启动过的下载） |
| `TestShareRequestGuard` | 状态机门槛：未请求过/已取消的分享帧被拒收——对端不能凭空把文件推送成「分享下载」 |
| `TestShareRecvCorruption` | 分享下载的验收负例表：错序号、超声明大小、截断、错哈希、缺哈希——任何一种都必须删半成品、不落成品、状态机不置 done |
| `TestSharePathEscape` | 分享（与普通传输共用的）路径清洗负例：文件夹内文件的 RelPath 尝试逃逸落盘根目录时必须被丢弃，根目录之外一个字节都不写 |
| `TestSafePathUnits` | 路径清洗原语（`safeRelPath` / `safeNameComponent`）的单元负例表 |
| `TestShareXferIDDerivation` | 派生传输 ID 的稳定性与区分性：同一分享同一接收者跨调用稳定（续传的关键），不同接收者/不同分享互不相同 |
| `TestShareStoreRoundTrip` | 分享 manifest（shares）与下载状态（share_downloads）的持久化往返 |
| `TestShareDoubleRequestRejected` | 重复点击下载防抖：同一派生传输已在接收中时第二次请求报「正在下载中」。直接注入 in-flight 记录（白盒），不靠传输速度窗口——回环传输太快时靠竞速的写法在快机器上永远失败 |

## 分享文件夹标记测试（internal/sharemark/sharemark_test.go）

表驱动 + `t.TempDir()`，用语义与 `share_marks` 表一致的内存账本 `memJournal`（`original` 用 nil/非 nil 区分「动手前没有这个文件」）；合并/恢复逻辑在所有平台执行（attrs 操作在非 Windows 是空实现，不影响内容断言），**Linux 上全量可跑**。

| 测试 | 覆盖 |
|---|---|
| `TestMarkCreatesIniAndRestoresByDelete` | 原本没有 desktop.ini：打标记创建带图标行的 ini（账记 original=nil），取消后整份删除 |
| `TestMarkPreservesOriginalContent` | 原本就有 desktop.ini（用户自定义过）：原内容逐字节保留、只在合适位置补图标行，取消后原样写回 |
| `TestMarkKeepsExistingIconResource` | 用户已自定义过图标（任意大小写、任意小节）：文件一个字节都不动，但记账照记（取消时原样写回） |
| `TestMarkUTF16LEMerges` | UTF-16LE（FF FE BOM，Windows 本地化注释的标准编码）的 desktop.ini：按原编码合并，合并后仍是合法 UTF-16LE 且原有文本可还原 |
| `TestMarkUTF16BERejected` | UTF-16BE（FE FF BOM）无法安全合并：Mark 报错，文件一个字节都不动，账本也不留（回滚干净） |
| `TestMarkRefcounting` | 同一目录被多个分享引用：引用计数升降，最后一次取消才真正恢复文件 |
| `TestUnmarkWithoutRecord` | 从未标记过的目录直接 Unmark：报错而不是静默成功（状态不一致不能吞掉） |
| `TestMarkEmptyIconPathJournalOnly` | iconPath 为空（非 Windows 平台）：只记账、不碰 desktop.ini——应用内徽章的唯一依据是账本 |
| `TestMarkMissingDir` | 目录不存在：报错 |

## 中继服务测试（internal/relay）

`relay_internal_test.go`（存储层单测，`nowFunc` 假时钟）+ `relay_e2e_test.go`（真实 TLS 回环端到端，明文拒绝测试按验收要求独立成测）：

| 测试 | 覆盖 |
|---|---|
| `TestValidateEnvelope` | 信封白名单：合法信封放行；明文业务帧（text/file-offer/folder/relPath）、缺版本/模式、nonce 长度错、空密文、超体积全部拒绝 |
| `TestStoreSubmitPollAck` / `TestStoreDuplicateSubmit` | 提交→取出字节一致→ack 删除；未 ack 重复取出（at-least-once）；同 msgID 重复提交队列仍只有一条 |
| `TestStoreQuotas` / `TestStoreTTLExpiry` | 条数/字节配额拒绝超限；假时钟推进过 TTL 后过期消息清掉、配额释放 |
| `TestStoreCancel` / `TestStoreRegisterIdempotent` / `TestStoreAuth` / `TestStoreRotateCapability` / `TestStoreDeleteInbox` | 撤回窗口（投递后不可撤）、注册幂等与撞号拒绝、挑战应答正误、能力轮换旧令牌即失效、删邮箱连消息清除 |
| `TestAuthHMACVectors` | 挑战应答域分隔与 handle 绑定：换 handle 应答失效、跨连接 nonce 不同应答不同 |
| `TestE2EHappyPath` | 注册→认证→投递→拉取→确认全链路（含幂等重注册/重提交/重 ack） |
| `TestE2ERejectsPlaintextBusinessFrames` | **中继显式拒绝明文业务帧**：text/file-offer/folder/带路径帧全部被拒且不入队 |
| `TestE2ECiphertextOnlyStorage` | **密文存储验证**：投递密文 + 尝试明文后扫描 relay.db/WAL——secret/capability/正文/文件名/路径/群名哨兵全部不得出现；反向佐证密文摘要确实在库（扫描有效） |
| `TestE2EAuthFailure` | 错误 secret、未注册邮箱认证失败；未认证 poll/ack/revoke 协议层拒绝（裸连接验证服务端防线） |
| `TestE2EWrongPin` | **错误 pin 全失败路径**：Ping/Register/Connect/Submit 全部在建连阶段失败（`ErrPinMismatch`），正确 pin 对照组能通 |
| `TestE2EWrongCapability` / `TestE2EQuota` / `TestE2ETTL` / `TestE2ECancelAndRevoke` / `TestE2EGroupAdminUnimplemented` / `TestE2ERateLimit` / `TestE2ECancelRateLimit` / `TestE2EPinStableAcrossRestart` | 错误 capability 拒绝、服务端配额生效、短 TTL 过期取不出、撤回与吊销全路径、group-admin 显式未启用、限流令牌桶、**cancel 亦耗限流令牌**（连续撤回抽干小桶后被拒；对照组 poll/ack 不耗令牌不受限流影响）、同数据目录重启 pin 不变 |

## 中继客户端测试（internal/relayclient/client_test.go）

| 测试 | 覆盖 |
|---|---|
| `TestParseURL` / `TestFormatURLRoundTrip` | `bnrelay://` URL 解析校验（无 pin/非法 pin 拒绝）与拼接往返 |
| `TestNewRequiresPin` | **pin 纪律核心断言**：不存在无 pin 的连接路径——空 pin、短 pin、非法 hex 构造即报错 |
| `TestGenerateCredentials` / `TestBackoff` | 凭证随机唯一；退避从 min 翻倍封顶 max、Reset 归零 |

## 身份与应用层加密（internal/identity、internal/cryptoenvelope）

| 测试 | 覆盖 |
|---|---|
| `TestTLSConfigRequiresClientCertificateOnServer` / `TestTLSServerRejectsClientWithoutCertificate` | 服务端强制客户端证书，无证书连接被拒 |
| `TestTLSConfigRejectsMissingCertificateAndInvalidFingerprint` / `TestTLSConfigRejectsExpiredCertificate` / `TestTLSMutualAuthentication` | 指纹钉扎与双向认证：无证书、指纹不符（`ErrFingerprintMismatch`）、过期证书全部拒绝 |
| `TestIdentityPersistsPrivateKey` | identity.json 持久化与重载一致 |
| `TestIdentityRetainsPreviousPrekeyAfterRotation` | 预密钥轮换：剩余不足 24h 换新、未过期上一把仍可取、未知/过期 prekey 必须拒绝、有效期持久化 |
| `TestSessionHelloAndBundleRejectWrongIdentity` | 签名握手：错误证书拒绝 hello、正确证书接受；篡改 deviceId / 错误身份的 bundle 拒绝 |
| `TestSessionHandshakeAndBidirectionalEnvelope`（cryptoenvelope） | X25519 握手 + AES-GCM 信封双向收发 |
| `TestSessionRejectsTamperReplayAndWrongContext` / `TestKeyConfirmContextBinding` / `TestHelloRejectsTamperAndWrongIdentity` / `TestECIESRoundTripAndNegativeCases` | 密文篡改、重放、错误会话上下文、key-confirm 绑定、hello 篡改与 ECIES 负路径 |
| `TestKeyConfirmDoesNotReuseTrafficNonce` | nonce 域分离守卫：key-confirm 与首个业务信封都发生在 seq 0、同一方向密钥——判据是 key-confirm 密文绝不能被当作 seq 0 业务信封解开（能解开即同 key 同 nonce 的灾难性 GCM 复用）；同时钉死正常路径不受影响 |

## 存储层与启动测试（internal/chat/store_test.go / internal/app/data_dir_test.go）

| 测试 | 覆盖 |
|---|---|
| `TestStoreLegacyImport` | 旧 `contacts/settings/unread/transfers/history` 一次性导入：字段完整、顺序一致、过期任务丢弃、旧文件归档到 `legacy-backup/`、重开不重复导入 |
| `TestStoreHistoryPaging` | 500 条消息分页只取最后 50 条且正序；`MarkMsgsRead` 变成 UPDATE、重复回执幂等 |
| `TestStoreConcurrentReadWrite` | 8 个写 goroutine + 4 个读 goroutine 并发，不丢消息、不报 `database is locked` |
| `TestStoreWALMode` | 库确实运行在 WAL 模式，全新安装也写入 `legacy_migrated` 标记 |
| `TestStoreXferCRUD` | 传输任务表增删改查、按方向/对端筛选 |
| `TestStoreWindowsDownloadsDir` | Windows 下载目录独立于 `BirdNetData/`：显式传入的 exe 同级 `downloads/` 被采用、不再创建 `base/downloads`（`NewStore` 不按 GOOS 分叉，Linux 上同样可钉住该形状） |
| `TestNewHubEmptyDownloadsArg` | **生产调用形状根因守卫**：`internal/app` 的 `Run()` 在所有平台都带参调用 `NewHub`（非 Windows 上传空串），空串必须与不传参同形——阶段 6 曾因空串被当成「显式指定的空路径」`mkdir ""` 失败，应用在 Linux/macOS/Android 一启动就报初始化失败；`NewStore(base, fp, "")` 同形一并钉住 |
| `TestDataDirUsesExecutableDirectory` | Windows 数据目录必须等于 exe 同级 `BirdNetData/`，禁止回退到 `%APPDATA%` 或跟随工作目录 |
| `TestAcquireInstanceLock` / `TestAcquireInstanceLockStale` | 第二个实例被 PID 锁拒绝；陈旧锁（进程已不存在）自动清理后可启动 |
| `TestStartupErrorView` | 启动失败（锁冲突 / 库打不开）时窗口内显示原因，不白屏、不静默退出 |

## 客户端布局测试（internal/app/layout_test.go + cmd/birdnet-relay）

阶段 6 验收项「客户端布局作为测试」：磁盘布局逐项钉在测试里，谁改谁红。

| 测试 | 覆盖 |
|---|---|
| `TestClientLayoutExeAdjacent` | **布局验收主测**：按 `Run()` 的 Windows 接线在模拟 exe 目录完整启动真实栈（实例锁 + 身份 + Store + 真实写入）——`identity.json`、`birdnet.db*`、`instance.lock` 全在 exe 同级 `BirdNetData/`，下载走 exe 同级 `downloads/`，exe 目录下不出现布局之外的任何条目 |
| `TestClientLayoutDefaultDownloads` | 不显式传下载目录（桌面 Linux/macOS 接线）时默认 `base/downloads`——两种平台形态都钉住 |
| `TestNoAppDataWiring` | 规则四机械守卫：扫描生产 `.go` 源，禁止出现 `os.UserConfigDir(` / `Getenv("APPDATA")`（即 `%APPDATA%` 路径）；「%APPDATA% 目录零数据」的运行时断言只能在真实 Windows 上核实 |
| `TestDataDirUsesExecutableDirectory`（cmd/birdnet-relay） | 中继程序同一布局规则：`dataDir()` 等于 exe 同级 `BirdNetData/`，`relay.db` 与 `identity.json` 落在其中 |

## 运行时进程验收测试（internal/chat/runtime_proc_test.go）

阶段 6 验收项「三客户端 + 真实中继的运行时脚本化验证（隔离目录起进程，尽量自动化为
Go 测试）」：**真实进程级**全链路——不是进程内回环。随 `go test ./...` 常规执行
（本页所有等待时限的理由同前：兜死锁不卡负载，空载实测全场景约 5s）。

- **中继是真实程序**：测试内 `go build` 把 `cmd/birdnet-relay` 编进测试临时目录
  （构建到仓外、零仓内产物），隔离目录里作为真实进程启动，数据走它自己的默认
  布局（exe 同级 `BirdNetData/`）；分发 URL 从它的真实 stdout 解析。
- **三个客户端是真实子进程**：go test 标准的 re-exec 手法——测试二进制以
  `-test.run=^TestRuntimeClientProcess$` 自启为客户端核心进程（未设环境变量时该
  测试自跳过），各自隔离数据目录（`BirdNetData/` + `downloads/`，接线与 internal/app 的
  `Run()` 同形）、真实身份/Store/TLS 监听、固定端口（重启后地址不变）、真实自动重连。
  父进程经 stdin/stdout 的 JSON 行驱动与断言。

| 场景步骤 | 断言 |
|---|---|
| 两两配对 | 三对真实 TLS + X25519 握手；relay-info（离线投递材料）双向缓存齐 |
| 建群邀请 | 群状态经直连到达两名成员 |
| 在线群消息 | 直连送达双方 |
| 成员真掉线 | SIGKILL 子进程（真实「断电」，非优雅关闭）；甲乙感知离线 |
| 掉线期间群消息 | 在线成员直连收到；离线成员那份经**真实中继进程**暂存 |
| 重启恢复 | 同数据目录/同端口重启：自动重连修回会话（真实路径），中继轮询取回离线群消息（发送者归属仍正确） |
| 创建者退出 | ownerless 后群聊继续；已退出的创建者**不再**收到群消息（负断言带宽限） |
| 分享 → 显式下载 | 复制分享快照真实落在发送方 `downloads/BirdNetShares/`；卡片到达时接收方磁盘零文件（按需分享硬性要求）；点「下载」后内容逐字节验收落盘 |
| 密文存储哨兵 | 硬杀中继保留 WAL 残留后扫真盘 `relay.db*` 与运行日志：群名/正文/文件名/源路径/指纹/设备名等哨兵零命中，扫描面非空自检 |
| 磁盘布局 | 三个客户端隔离目录逐目录断言：只有 `BirdNetData/` + `downloads/`，身份与库都在 `BirdNetData/` 里；中继数据目录 `relay.db` + `identity.json` 在位 |

桌面端「真实界面」的人工验收不在此测试范围（headless 容器无显示）：界面行为由
internal/app headless 视图测试覆盖，真机项登记在 plans/resilient-shimmying-steele.md
验收对账的漏点清单。

所有 Store 单测都用 `t.TempDir()` + `defer s.Close()`；Windows 上不关数据库连接会导致临时目录清理失败。

## 视图测试（internal/app，headless）

`ui.NewTester` 无窗口渲染视图，断言文本/交互：

| 测试 | 覆盖 |
|---|---|
| `TestViewSidebar` | 侧栏渲染（随机设备名出现）、空状态文案 |
| `TestFileRowReveal` | 文件气泡显示「打开所在文件夹」、发送文件夹入口存在、消息区可接收拖放 |
| `TestFileRowCopyPath` | 文件气泡「复制路径」按钮存在且可点：点击后完整路径进剪贴板（`Tester.Clipboard`）、「已复制」提示出现 |
| `TestDropWithoutContact` | 未选联系人时拖放不崩溃（`Tester.DropFiles` headless 模拟） |
| `TestFocusAfterEnterSend` | 聚焦输入框 → 输入 → 回车发送 → 再输入，断言焦点仍在（输入元素不重建） |
| `TestAnimatedModalsRender` | 全部弹窗能渲染、同名弹窗三个按钮点击能回话 |
| `TestModalEntranceAnimation` | 弹窗入场动画**确实在播**：打开后 `Tester.Advance(60ms)` 前后比对 `Image().Pix` 像素必须变化，收敛后弹窗仍在（挡住「写了动画但被框架跳过」的假实现） |
| `TestPortOccupiedDialog` | 端口占用弹窗渲染、点「使用此端口」回传输入值、关掉弹窗回传 0（不卡协商 goroutine） |
| `TestListenPortPersist` | 固定监听端口写入 `settings` 表，重开 Hub 仍在 |
| `TestCreateGroupModalRender` | 建群弹窗渲染：群名输入、成员勾选列表；无加密材料的联系人禁选并标注「需先直连配对」；勾选/取消勾选写回 `groupSel` |
| `TestCreateGroupModalAction` | 点「创建群聊」真实建群：未选成员不落群（hub 校验至少一名成员）；勾选后库里真实出现群且成员在册 |
| `TestGroupManageModalCreator` | 创建者视角群管理弹窗：成员列表/邀请/移除/改名/退出齐全且点击后真实落地（成员入册退册、群名变更）；创建者退出后群转 ownerless——管理区消失、显示管理暂停提示 |
| `TestGroupManageModalMemberView` | 普通成员视角：只读成员列表 + 退出，无邀请/移除/改名入口；退出后自己的记录变 left |
| QR 相关（internal/app/main_qr_test.go） | `parseQR` 解析、`firewallCommand` 命令生成 |

## 分享视图测试（internal/app/share_ui_test.go，headless）

`ui.NewTester` 无窗口渲染分享相关界面（同 internal/app/main_test.go 先例）：

| 测试 | 覆盖 |
|---|---|
| `TestSharePickModalRender` | 分享方式弹窗每次必选：两种模式都列出、各自的代价与风险提示都在（复制=磁盘代价；链接=在线/源失效/文件夹标记）、待分享清单可见；点「复制分享」启动批次并关闭弹窗、清空批次状态 |
| `TestShareCardInStates` | 收到的分享卡按下载状态机渲染：未下载显示「下载」、active 显示「继续下载」、done 显示「已下载」与打开入口、canceled 显示「已取消」；点「下载」不会 panic（对方不在线时后台报错，headless 不可见） |
| `TestShareCardOutStates` | 发出的分享卡按 manifest 缓存渲染：生效中的原地链接带「直链共享中」徽章（应用内可靠标识）与「取消分享」按钮；复制分享标注模式；缓存里找不到的（manifest 已删 = 已取消）只显示「已取消」 |
| `TestShareMarkAskModal` | 标记失败确认弹窗：显示失败原因、点「仍要继续」回 true、点「取消这项」回 false、直接关掉弹窗也按 false（不继续）回话——三条路径都不能让分享 goroutine 干等 |
| `TestShareMsgCopyText` | 分享卡右键复制取分享名（没有 Text 正文可复制） |

## 中继配置视图测试（internal/app/relay_ui_test.go，headless）

设置弹窗的中继行 + 独立的中继配置弹窗（阶段 6 UI 收尾补齐的最后一个弹窗）。`newRelayUIApp` 造真实 Hub + 真实回环中继，配对走真网络动作；headless 下 `a.update` 回调回写会丢（`a.win == nil`），测试轮询真实 hub 状态到手后手动落定 UI 状态（同 `TestGroupManageModalCreator` 先例）：

| 测试 | 覆盖 |
|---|---|
| `TestRelaySettingsEntry` | 设置弹窗显示中继当前状态（未配置/已配置）；点「配置…」打开中继弹窗并关掉设置弹窗（不叠两个弹窗） |
| `TestRelayModalRenderNotConfigured` | 未配置弹窗：标题、未配置提示、URL 输入框、pin 纪律说明齐全；空输入提交同步给出行内错误（reveal 过渡），弹窗保持打开；无「清除配置」按钮 |
| `TestRelayModalConfigureE2E` | 点「配置中继」真实走通：hub 向真实回环中继注册邮箱、配置持久化到 settings 层；重开弹窗按已配置状态渲染（当前 URL、清除入口），不再显示未配置提示 |
| `TestRelayModalBusyGuard` | 配置进行中（relayBusy）防重复：按钮变「配置中…」并禁用；动作层直接调用也被挡下；busy 解除后配置正常落地（pin/URL 与真实中继一致） |
| `TestRelayModalClear` | 点「清除配置」真实清掉 hub 配置，弹窗回到未配置状态、清除按钮消失 |

## 模糊测试（Go 原生 fuzzing，无第三方依赖）

阶段 6 加固验收项「envelope 解析 fuzz」。种子语料入库（`testdata/fuzz/<目标名>/`，corpus 文件 + `f.Add` 内联种子双轨），种子模式随 `go test ./...` 常规执行；持续 fuzz 手动跑：

```bash
go test -fuzz FuzzEnvelopeParseAndOpen -fuzztime 60s ./internal/cryptoenvelope
go test -fuzz FuzzValidateEnvelope -fuzztime 60s ./internal/relay
```

| 目标 | 不变量 |
|---|---|
| `FuzzEnvelopeParseAndOpen`（internal/cryptoenvelope/fuzz_test.go） | 任意字节 → JSON 解码成 `Envelope` → 按自报 mode 走三条解密管线（session/prekey/group，密钥确定性派生、与输入无关）：任何输入不 panic、不挂死，解不开一律以错误返回（fail-closed）——线上到达的正是这类字节（直连信封与中继投递的离线信封原文） |
| `FuzzValidateEnvelope`（internal/relay/fuzz_test.go） | submit 进中继的信封原文是完全不可信的网络输入：任意字节不 panic；放行的一定是「只含白名单字段的合法信封」（字段白名单在测试里独立钉一份契约，实现放松校验当场红）——明文业务帧（text/file-offer/folder/relPath）绝不放行 |

## 冒烟测试（手动）

```bash
go build -o /tmp/smoke.exe . && (/tmp/smoke.exe &) && sleep 6 && tasklist | grep -i smoke && taskkill //F //IM smoke.exe
```

启动 → 进程存在 → 结束，一条命令内完成（Git Bash 后台进程会随命令终止）。**不截屏**——验证 UI 效果由用户自行查看反馈。

## 新增测试的约定

- 协议/核心逻辑 → 加进 `hub_test.go` 的回环集成测试
- UI 行为 → `ui.NewTester` headless 断言；涉及异步的用 `waitFor` 风格轮询
- 存储层 → `store_test.go`，数据目录 / 实例锁 → internal/app 的 `data_dir_test.go`；一律 `t.TempDir()`，绝不污染真实数据
- 建了 `Store` / `Hub` 就必须释放：`defer s.Close()` 或 `t.Cleanup(h.Close)`，否则 Windows 上数据库句柄占住 `t.TempDir()` 导致清理失败

## 三端互通测试（tools/e2e）

在 GitHub 的三台机器上跑**真实应用**：Windows、macOS（Apple 芯片）、arm64 Linux 上的安卓 14（redroid 容器，原生运行手机用的那份 arm64 包）。剧本像人一样操作界面，再核对对方收到的内容。

```bash
gh workflow run cross-platform.yml --ref master                 # 只测试
gh workflow run cross-platform.yml --ref master -f release=true # 测试全过后生成草稿 Release
```

结果在运行页面的摘要里，逐步列出通过与否；三端的截图、元素树、日志在产物 `logs-*` 里。

| 步骤 | 验证什么 |
|---|---|
| 启动、改昵称与端口 | 三端能启动、设置能生效；macOS 的数据不在 `.app` 包里 |
| 显示本机地址 | 安卓能读到自己的局域网地址 |
| 两两加好友 | IP 直连 + 指纹校验，对方弹窗点同意 |
| 六个方向互发消息 | 内容一致（含中文与表情），发送方变成「对方已读」 |
| 六个方向互发文件 | 在系统文件框里选 3–18 MB 的文件，「复制分享」与「原地链接」各半，收到后核对 SHA-256，且接收方只有一个气泡 |
| 安卓另存为 | 在系统保存框里存到公共目录，核对 SHA-256 |
| 发送文件夹 | Windows ↔ macOS、Windows → 安卓；多层目录、空文件、隐藏文件逐个核对 |
| 安卓屏幕键盘 | 在屏幕键盘上逐键打字、不敲空格直接点发送，对方收到完整的词 |
| 群聊 | 三人群各发一条，全员收到，已读 2/2 |
| 强制结束后重开 | 好友与记录还在，自动重连后能继续收发 |
| 中继 | 安卓离线时发给它的消息，上线后补收 |
| 正式包 | 安装包、免安装 exe、dmg、apk 都能安装并启动 |

**三台机器怎么连到一起**：它们的网络互不相通。Linux 开一条临时隧道（cloudflared + chisel），另两台连进来。三端用不同的监听端口（27951 / 27952 / 27953），每台机器的 `127.0.0.1` 上这三个端口都指向对应设备，所以应用记下的好友地址在重连时依然有效。

**测试包与正式包的差别**：测试包用 `-tags=e2e` 和 `MYGO_INSPECTOR=1` 构建，多出界面自动化接口（`automation_e2e.go`）。正式包里没有它。

**为什么不用安卓模拟器**：GitHub 上能用的模拟器是 x86_64 的。x86_64 包一启动就被系统杀掉（见[已知限制](roadmap.md)）；用它转译 arm64 包，转译器又不认识 Go 运行时读时钟频率的指令（`CNTFRQ_EL0`）。两条路都和真手机不一样。

**测不到的**：真实局域网里的防火墙与 macOS「本地网络」授权、安卓真机的后台限制、相机扫码。这些要在真机上验。

**没跑起来时**：macOS 机器紧张时会排不上队，15 分钟后被 GitHub 取消，与代码无关，重跑即可（`gh run rerun <编号> --failed`）。

改了界面文字、按钮的 key 或弹窗流程后，`tools/e2e` 里按它们定位的地方要一起改。
