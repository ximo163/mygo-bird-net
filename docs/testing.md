# 测试

运行全部测试：`go test ./...`（本机无 gcc，race 检测跳过）。

## 集成测试（internal/chat/hub_test.go）

**真实 TLS 回环**：在测试进程内起两个 Hub，通过 127.0.0.1 互连——不是 mock，证书、握手、同意、帧编解码全走真实路径。

| 测试 | 覆盖 |
|---|---|
| 文本/文件收发 | `SendText` / `SendFile` 帧序列、双方聊天记录落盘 |
| `TestSendFolder` | 文件夹按原结构发送：两层目录文件内容、空目录还原、符号链接跳过、同名加时间戳后缀 |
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
