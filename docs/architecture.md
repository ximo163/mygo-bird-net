# 架构总览

BirdNet 是单项目双端应用（Windows + Android 共用同一份 Go 代码），整体分为**界面层**（main 包）与**核心层**（internal 包），两层之间只通过 Hub 的方法调用与回调通信。

## 分层架构

```
┌─────────────────────── main 包（界面层） ───────────────────────┐
│  view() 每帧重建整个界面（immediate-mode）                        │
│  app.go 状态容器 │ actions.go 动作 │ ui_*.go 视图 │ icons.go 图标 │
└──────────────┬───────────────────────────────────────────────────┘
               │ hub.SendText / Connect / Respond …（goroutine + win.Update 回主线程）
               │ hub 回调 OnMsg / OnConnState / OnPairRequest / OnProgress
┌──────────────▼──────────── internal/chat（核心层） ──────────────┐
│  Hub：监听 / 拨号 / 同意流程 / 会话管理 / 收发与进度              │
│  Store：联系人 + 聊天记录 + 传输状态（SQLite）+ 收件目录         │
└──────┬──────────────────────┬────────────────────────────────────┘
       │                      │
┌──────▼─────────┐   ┌────────▼─────────┐   ┌────────────────────┐
│ internal/      │   │ internal/proto   │   │ identity.json /    │
│ identity       │   │ TLS 上的 JSON 行 │   │ birdnet.db (WAL) / │
│ ed25519+证书   │   │ 帧编解码          │   │ downloads/         │
└──────┬─────────┘   └────────┬─────────┘   └────────────────────┘
       │                      │
┌──────▼──────────────────────▼─────────┐
│ internal/cryptoenvelope               │
│ X25519 协商 + AES-GCM 信封 + 签名握手  │
└───────────────────────────────────────┘
```

依赖方向严格单向：main → chat → {identity, proto, cryptoenvelope}；identity → cryptoenvelope（bundle/hello 结构）。cryptoenvelope、identity 和 proto 不依赖任何上层包。

加密分层：业务帧经 cryptoenvelope 密封成 `envelope` 帧（AES-256-GCM），帧行再经 TLS 传输——TLS 是第二层保护，传输路径上每跳只见密文。

## 线程模型

immediate-mode UI 的帧循环跑在**主线程**，网络事件跑在 goroutine，两者靠一个约定衔接：

- **出向**（界面触发网络操作）：动作层把 Hub 调用放进 `go func()`，不阻塞帧循环；结果通过 `a.update(fn)`（内部是 `win.Update`）切回主线程修改 `application` 状态
- **入向**（网络事件驱动界面）：Hub 的回调（`OnMsg` / `OnConnState` / `OnPairRequest` / `OnProgress`）都在 goroutine 上触发，界面层接线时（`wireHub`）一律先 `a.update(fn)` 再改状态
- **视图只读**：`view()` 每帧直接读 `application` 的字段，绝不做系统调用、绝不阻塞——这是拖动卡顿问题的根因教训（见[实现约定](conventions.md)）

```
goroutine（网络）                     主线程（UI 帧循环）
    │                                      │
    │ hub.SendText(fp, text)               │
    │ ──go func()──────────────▶ Hub      │
    │                                      │
    │ OnMsg 回调 ── a.update(fn) ────────▶ │ 修改 a.msgs → 下一帧自动重绘
```

## 状态归属

| 状态 | 归属 | 生命周期 |
|---|---|---|
| 窗口、draft、聊天滚动、弹窗开关、二维码勾选、IP 缓存、toast、传输进度 | `application`（main 包） | 进程内 |
| 会话、pending 同意请求、监听端口 | `Hub`（chat 包） | 进程内 |
| 身份、设备名 | `Identity`（identity 包） | 持久化 `identity.json` |
| 联系人、聊天记录、设置、传输任务 | `Store`（chat 包） | 持久化 `birdnet.db`（WAL） |
| 收到的文件 | `downloads/`（文件系统） | 持久化；库里只存路径与大小 |
| 实例锁 | `instance.lock`（main 包） | 进程内持有，退出删除 |

## 关键事件流

以「收到一条消息」为例，从网络到屏幕：

1. 对端 `session.readLoop()` 读到 `text` 帧（goroutine）
2. Hub 回调 `OnMsg(fp, msg)`，`Store.AppendMsg` 落盘
3. 接线层 `a.update()` 把 `appendMsg(fp, msg)` 提交到主线程
4. 下一帧 `view()` 重建，新气泡带入场动画出现

其余关键流程（配对、文件传输）见[协议与流程](protocol.md)。
