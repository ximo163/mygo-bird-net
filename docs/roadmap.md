# 已知限制与路线

## 当前限制

| 项 | 说明 |
|---|---|
| 扫码添加仅 Android | 依赖相机权限；PC 端只能通过 IP 直连添加（可复制自己的地址发给对方） |
| 文件夹内符号链接跳过 | 只传普通文件与目录，避免把系统别处内容卷进来 |
| 「打开所在文件夹」「复制路径」仅桌面端 | Android 无资源管理器概念，定位按钮隐藏；「复制路径」与它同组并排，同样只在桌面端显示 |
| 单会话 | 同一联系人同一时刻只保留最新一条会话（新连接顶掉旧连接） |
| 无群聊 | 点对点模型，多人群发 = 逐个发送 |
| 无消息撤回/已读 | 协议未定义相应帧 |
| 手机号/账号体系 | 无——纯局域网身份（指纹即身份） |
| 传输预检需双方新版本 | `file-reply` / `folder-reply` 是新帧；旧版本接收方不回帧，发送方会等到 5 分钟超时 |
| 自动续传需双方新版本 | `xfer` 帧老版本会忽略：此时中断的传输不会自动继续（半成品仍在 `downloads/`，手动重发可续传），不影响其它流程 |
| 端口变更通知对老版本好友 | `addr` 帧老版本不认识会忽略，但换端口后的主动重连握手（`hello.Port`）仍能更新地址，向后兼容；若老版本好友也长期离线，需其上线后重连才会更新 |
| 磁盘空间检查按总量 | 文件夹按总字节数预检，不逐文件精确计算复用后省下的空间（偏保守，不会误放） |
| 数据目录禁止放网盘同步盘 / 网络共享 | WAL 依赖 `-shm` 共享内存与本地文件锁，同步客户端中途复制 `.db` 而忽略 `-wal` 会损坏库；`instance.lock` 只能挡多进程，挡不住外部同步 |
| Android 完整构建仍需 NDK | `go tool mygo build android` 需要 Android Studio / NDK；裸 `GOOS=android GOARCH=arm64 go build ./...` 会失败在 mygo 框架自身的 `purego`/`internal/mobile` 依赖（**SQLite 驱动本身已验证纯 Go 可交叉编译**） |
| 群聊 / BT 的表已建但未启用 | `conversation_members` / `read_receipts` / `files` / `transfer_pieces` 为后续阶段预留，当前版本不写入 |
| 消息列表仍是固定 200 条窗口 | 数据库已支持索引分页，但 UI 还没做「向上滚动加载更多」 |

## 可能的改进方向

以下按「改动范围从小到大」排列，做之前先读[实现约定](conventions.md)：

- **消息撤回**：加 `recall` 帧（带目标消息 ID），现在只需事务内 UPDATE 或追加 tombstone，不再重写文件
- **图片预览**：file-offer 带类型标记，气泡内缩略图（immediate-mode 下注意每帧解码成本——同样要缓存）
- **阶段 2 会话抽象**：把 `conv_id` 从「对端指纹」升级为通用会话 ID；UI 加向上滚动分页，`conv_state.last_read_seq` 取代全量已读回执
- **群聊**：`conversations.kind=group` / `conversation_members` / `read_receipts` 已建好，再补 group 帧、多会话组播、消息幂等（`UNIQUE(conv_id, sender_fp, msg_id)`）与侧栏分组
- **BT 传文件**：数据通道换二进制帧（长度前缀 + 原始 piece），用 `files` / `transfer_pieces` 记 per-peer 位图；每片状态在内存聚合后节流批量落盘，**禁止一片一个事务**
- **续传进度可见**：目前续传时进度从已收字节开始，可在气泡上标注「已续传 N%」
- **Android 相册发送**：接入系统相册选择器（imagepicker 已有依赖基础）

## 维护提醒

- `mygo` 升级：注意 `go tool mygo` 行为变化（如构建清空输出目录的约定是否改变），回归测试全量跑
- 新增依赖前确认与 Android 交叉编译兼容（纯 Go 或有 NDK 工具链支持）
- 协议改动（帧新增/字段变化）→ 更新 [protocol.md](protocol.md) 与 [modules/proto.md](modules/proto.md)，并保持新旧版本兼容（`omitempty` + 忽略未知字段）
