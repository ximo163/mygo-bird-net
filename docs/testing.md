# 测试

运行全部测试：`go test ./...`（本机无 gcc，race 检测跳过）。

## 集成测试（internal/chat/hub_test.go）

**真实 TLS 回环**：在测试进程内起两个 Hub，通过 127.0.0.1 互连——不是 mock，证书、握手、同意、帧编解码全走真实路径。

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
| `TestRenamePropagation` | SetName 广播 rename，对端更新 Name 且不动 Alias |
| `TestKnownContactAutoAccept` | 已是好友重连：自动同意，不再弹请求，状态即时上线 |
| `TestReconnectStopsOnFingerprintChange` | 同一保存地址出现新身份：自动重连撞上指纹不匹配 → 提示重新确认恰好一次并停止反复拨号、绝不与新身份建会话、原联系人保留待确认 |
| `TestSelfConnectRejected` | 连自己：报「不能添加自己」，不建联系人 |
| `TestRandomDeviceName` | 随机名不重复、重开不变、改名持久化 |
| `TestContactPersistence` | Store 重开后联系人仍在（注意用假指纹，真指纹会被自连清理） |
| 协议帧往返 | Frame Read/Write 往返一致 |
| TLS 双向认证 | `internal/identity`：服务端要求客户端证书、指纹钉扎、过期证书拒绝、无证书客户端拒绝 |
| TLS 身份绑定（入站） | `TestInboundRejectsForgedHelloFingerprint`：伪造 `hello.FP` 被关闭且不写联系人 |
| TLS 身份绑定（出站） | `TestOutboundRejectsForgedHelloFingerprint`：rogue 服务端证书合法、密钥材料真实但 `hello.FP` 撒谎 → 出站直接拒绝（报「自报身份与证书不一致」）、不进入密钥协商（对方收不到 key-init）、伪造指纹不进联系人 |
| 协议拒绝 | `TestInboundRejectsUnsupportedProtocol`：旧版本/套件收到带原因的 `bye` |

测试辅助：`newTestHub(t)` 在临时目录建自动同意的 Hub；`waitFor` 轮询条件。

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

## 存储层与启动测试（store_test.go / data_dir_test.go）

| 测试 | 覆盖 |
|---|---|
| `TestStoreLegacyImport` | 旧 `contacts/settings/unread/transfers/history` 一次性导入：字段完整、顺序一致、过期任务丢弃、旧文件归档到 `legacy-backup/`、重开不重复导入 |
| `TestStoreHistoryPaging` | 500 条消息分页只取最后 50 条且正序；`MarkMsgsRead` 变成 UPDATE、重复回执幂等 |
| `TestStoreConcurrentReadWrite` | 8 个写 goroutine + 4 个读 goroutine 并发，不丢消息、不报 `database is locked` |
| `TestStoreWALMode` | 库确实运行在 WAL 模式，全新安装也写入 `legacy_migrated` 标记 |
| `TestStoreXferCRUD` | 传输任务表增删改查、按方向/对端筛选 |
| `TestDataDirUsesExecutableDirectory` | Windows 数据目录必须等于 exe 同级 `BirdNetData/`，禁止回退到 `%APPDATA%` 或跟随工作目录 |
| `TestStoreWindowsDownloadsDir` | Windows 下载目录独立于 `BirdNetData/`，确认使用传入的 exe 同级 `downloads/` |
| `TestAcquireInstanceLock` / `TestAcquireInstanceLockStale` | 第二个实例被 PID 锁拒绝；陈旧锁（进程已不存在）自动清理后可启动 |
| `TestStartupErrorView` | 启动失败（锁冲突 / 库打不开）时窗口内显示原因，不白屏、不静默退出 |

所有 Store 单测都用 `t.TempDir()` + `defer s.Close()`；Windows 上不关数据库连接会导致临时目录清理失败。

## 视图测试（main 包，headless）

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
| QR 相关（main_qr_test.go） | `parseQR` 解析、`firewallCommand` 命令生成 |

## 冒烟测试（手动）

```bash
go build -o /tmp/smoke.exe . && (/tmp/smoke.exe &) && sleep 6 && tasklist | grep -i smoke && taskkill //F //IM smoke.exe
```

启动 → 进程存在 → 结束，一条命令内完成（Git Bash 后台进程会随命令终止）。**不截屏**——验证 UI 效果由用户自行查看反馈。

## 新增测试的约定

- 协议/核心逻辑 → 加进 `hub_test.go` 的回环集成测试
- UI 行为 → `ui.NewTester` headless 断言；涉及异步的用 `waitFor` 风格轮询
- 存储层 → `store_test.go`，数据目录 / 实例锁 → `data_dir_test.go`；一律 `t.TempDir()`，绝不污染真实数据
- 建了 `Store` / `Hub` 就必须释放：`defer s.Close()` 或 `t.Cleanup(h.Close)`，否则 Windows 上数据库句柄占住 `t.TempDir()` 导致清理失败
