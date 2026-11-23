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
| `TestSettingsPersist` | 同名策略写入 settings.json，重开 Hub 仍在 |
| `TestReadReceipt` | 已读回执链路：发文本带 ID → 对方收到同 ID → `SendRead` → 发送方记录标 `Read` 且持久化 |
| `TestUnreadCounter` | 未读计数：累加/清零/重启保留/删除联系人清掉 |
| `TestAddrUpdateOnPortChange` | 本机换端口后 `AnnouncePort` 通过 addr 帧让好友通讯录更新为新 `ip:port` |
| `TestRelistenKeepsOldOnFailure` | 换端口失败（占用）时旧监听与旧会话不受影响，仍可拨号 |
| 同意流程 | 入站弹请求 → Respond 同意 → 双方都保存联系人、双向 hello |
| 同意方落盘 | `TestResponderSavesContact`：同意后联系人出现在通讯录 |
| `TestCancelConnectWhileWaitingConsent` | 等待同意期间取消，Connect 返回取消错误 |
| `TestRenamePropagation` | SetName 广播 rename，对端更新 Name 且不动 Alias |
| `TestKnownContactAutoAccept` | 已是好友重连：自动同意，不再弹请求，状态即时上线 |
| `TestSelfConnectRejected` | 连自己：报「不能添加自己」，不建联系人 |
| `TestRandomDeviceName` | 随机名不重复、重开不变、改名持久化 |
| `TestContactPersistence` | Store 重开后联系人仍在（注意用假指纹，真指纹会被自连清理） |
| 协议帧往返 | Frame Read/Write 往返一致 |

测试辅助：`newTestHub(t)` 在临时目录建自动同意的 Hub；`waitFor` 轮询条件。

## 视图测试（main 包，headless）

`ui.NewTester` 无窗口渲染视图，断言文本/交互：

| 测试 | 覆盖 |
|---|---|
| `TestViewSidebar` | 侧栏渲染（随机设备名出现）、空状态文案 |
| `TestFileRowReveal` | 文件气泡显示「打开所在文件夹」、发送文件夹入口存在、消息区可接收拖放 |
| `TestDropWithoutContact` | 未选联系人时拖放不崩溃（`Tester.DropFiles` headless 模拟） |
| `TestFocusAfterEnterSend` | 聚焦输入框 → 输入 → 回车发送 → 再输入，断言焦点仍在（输入元素不重建） |
| `TestAnimatedModalsRender` | 全部弹窗能渲染、同名弹窗三个按钮点击能回话 |
| `TestModalEntranceAnimation` | 弹窗入场动画**确实在播**：打开后 `Tester.Advance(60ms)` 前后比对 `Image().Pix` 像素必须变化，收敛后弹窗仍在（挡住「写了动画但被框架跳过」的假实现） |
| `TestPortOccupiedDialog` | 端口占用弹窗渲染、点「使用此端口」回传输入值、关掉弹窗回传 0（不卡协商 goroutine） |
| `TestListenPortPersist` | 固定监听端口写入 settings.json，重开 Hub 仍在 |
| QR 相关（main_qr_test.go） | `parseQR` 解析、`firewallCommand` 命令生成 |

## 冒烟测试（手动）

```bash
go build -o /tmp/smoke.exe . && (/tmp/smoke.exe &) && sleep 6 && tasklist | grep -i smoke && taskkill //F //IM smoke.exe
```

启动 → 进程存在 → 结束，一条命令内完成（Git Bash 后台进程会随命令终止）。**不截屏**——验证 UI 效果由用户自行查看反馈。

## 新增测试的约定

- 协议/核心逻辑 → 加进 `hub_test.go` 的回环集成测试
- UI 行为 → `ui.NewTester` headless 断言；涉及异步的用 `waitFor` 风格轮询
- 涉及数据目录的用 `t.TempDir()`，绝不污染真实数据
