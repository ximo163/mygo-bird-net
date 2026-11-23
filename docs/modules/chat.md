# internal/chat（核心枢纽）

BirdNet 的业务核心：`Hub` 管连接与会话，`Store` 管持久化。本包不依赖任何 UI——Hub 的回调都在 goroutine 上触发，由界面层负责切回主线程。

## hub.go —— Hub

### 生命周期与身份

| API | 说明 |
|---|---|
| `NewHub(dataDir)` | 加载/生成身份（internal/identity）、打开 Store；启动时清理历史遗留的自连联系人（FP==自己） |
| `Fingerprint()` / `Name()` | 本机指纹 / 当前设备名 |
| `SetName(name)` | 改设备名，持久化到身份文件，并向所有在线好友广播 `rename` 帧（对端只更新 Name，不动 Alias 备注） |

### 监听与拨号

| API | 说明 |
|---|---|
| `Listen(port)` | 监听；端口被占用自动换随机端口（返回实际端口） |
| `StopListen()` / `Listening()` | 停止监听 / 当前监听端口 |
| `Connect(addr, expectFP)` | 出站连接：TCP 拨号 10s 超时 → TLS 握手（`expectFP` 非空时钉扎校验指纹）→ 发 hello → 等对方同意（**无超时**）→ 建会话 |
| `CancelConnect()` | 取消进行中的出站连接（关闭拨号连接，Connect 返回 `errCanceled`） |

### 同意流程

入站连接（`acceptInbound`）：

1. TLS 握手 → 读对方 hello（`FP`/`Name`）
2. **自连拒绝**：hello.FP == 本机指纹 → 回发 `bye` 帧后关闭（直接关闭只会让对端报「没有完成握手」，所以显式发 bye）
3. **已是好友**：通讯录已有该指纹 → 自动同意，直接建会话（不弹窗，联系人上线状态即时更新）
4. 否则注册 pending → 回调 `OnPairRequest`（界面弹窗，无超时可等待）

`Respond(id, allow)` 答复：

- 同意：回发 hello + **保存联系人**（保证双方列表一致）→ 建会话；顺序必须是先放 pending 再答复
- 拒绝：发 `bye` 后关闭

### 会话管理

- 每个对端一个 `session`：读循环（`readLoop`）+ ping 循环（`pingLoop`）+ 写锁；**新连接替换旧连接**（同一联系人只保留最新会话）
- 在线判定：30s 保活 ping，90s 无帧判离线（`IsOnline` / `OnlineFPs`）
- `Disconnect(fp)` 主动断开

### 自动重连

- 握手 hello 交换 `Port`（监听端口）；保存联系人时用「对端 IP + 该端口」得到可重连 `ip:port`，老版本对端退回只存 IP / 拨号地址
- `StartAutoReconnect(interval)` / `StopAutoReconnect()`：后台定时（默认 4s）对离线联系人用保存地址重新拨号，已是好友自动同意、无弹窗
- 同一指纹并发只跑一个重连；等待同意 8s 超时；后台重连不占用 `CancelConnect` 的目标，且传 `expectFP` 做指纹钉扎
- 应用层在 `run()` 监听成功后调用 `StartAutoReconnect`

### 发送

| API | 说明 |
|---|---|
| `SendText(fp, text)` | 文本消息；双方各自落盘聊天记录 |
| `SendFile(fp, path)` | 发单个文件（`sendPath`：file-offer → 64KiB file-chunk × N → file-end） |
| `SendFolder(fp, dir)` | **按原目录结构发送**（不再 zip）：`WalkDir` 收集普通文件与目录 → folder/begin → folder/dir（含空目录）→ 每个文件走 offer/chunk/end（带 FolderID+RelPath）→ folder/end；接收方按 RelPath 重建层级，同名加 `.YYYYMMDDHHMMSS` 后缀（`UniqueFolderPath`）|

进度回调 `OnProgress(dir, name, sent, total)` 发送方/接收方都有，300ms 节流。

### 接收

`readLoop` 分发各帧：`text` 落盘 + 回调；文件三帧由 `beginRecv`/`recvChunk`/`endRecv` 处理——offer 到达即创建下载文件（`Store.UniquePath` 重名加 ` (1)` 后缀），收完落盘记 `Path`。`folder` 帧由 `handleFolder` 处理：begin 建根目录（`UniqueFolderPath` 同名加时间戳）、dir 建子目录（含空目录）、end 记一条 `Kind=folder` 消息；文件夹内文件按 RelPath 落盘、不单独记消息，RelPath 做 `..` 逃逸校验。

### 工具函数

- `LocalIPs()`：枚举本机私有 IPv4（GetAdaptersAddresses）；**有成本，禁止每帧调用**——界面层用缓存（见[实现约定](../conventions.md)）
- `isPrivate(ip)`：RFC1918 判断

## store.go —— Store

### 目录布局

```
<数据目录>/
├── contacts.json       # 联系人数组
├── history/<fp>.jsonl  # 每个联系人一个 JSONL 聊天记录
└── downloads/          # 收到的文件
```

### 数据结构

```go
Contact{ FP, Alias, Name, Addr, AddedAt }
// FP 指纹（唯一键）；Name 设备名（对端 rename 同步）；
// Alias 本机备注（独立字段，与 Name 互不覆盖）

Msg{ ID, Dir("in"/"out"), Kind("text"/"file"), Text, Name, Size, Path, At }
// 文件消息：Name 文件名、Size 字节、Path 本地路径（接收方=保存位置，发送方=原路径）
```

### API

| 方法 | 说明 |
|---|---|
| `ListContacts` / `SaveContact` / `RemoveContact` | 联系人 CRUD（`contacts.json`，互斥锁保护） |
| `AppendMsg(fp, msg)` | 追加一条消息（JSONL 行追加，文件句柄缓存） |
| `History(fp, limit)` | 读最近 limit 条（**倒序文件，需反转**返回正序） |
| `ClearHistory(fp)` | 清空并删除记录文件 |
| `UniquePath(name)` | downloads 下唯一文件名 |
| `DownloadsDir` / `BaseDir` | 目录路径 |

## 并发模型

- `Hub.mu` 保护：sessions、pending、accept 状态
- `Store.mu` 保护：contacts 与 JSONL 写入
- session 写操作全部经 `write()`（互斥锁），读循环独占读端
- 回调（OnMsg 等）在 goroutine 上——**禁止在回调里直接碰 UI**，界面层接线时用 `a.update` 切主线程

## 测试

`hub_test.go` 是**真实 TLS 回环集成测试**：两个 Hub 在本机互连，覆盖同意流程、取消、改名同步、自动同意、自连拒绝、文件夹打包内容校验、联系人持久化等。见[测试](../testing.md)。
