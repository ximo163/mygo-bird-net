# 架构总览

BirdNet 是单项目三端应用（Windows、macOS、Android 共用同一份 Go 代码），整体分为**界面层**（internal/app，仓根只剩调用 `app.Run()` 的薄 `main.go`）与**核心层**（internal 包），两层之间只通过 Hub 的方法调用与回调通信。

## 分层架构

```
┌────────────────── internal/app（界面层，仓根仅薄 main.go） ─────┐
│  view() 每帧重建整个界面（immediate-mode）                        │
│  app.go 状态容器 │ actions.go 动作 │ ui_*.go 视图 │ icons.go 图标 │
└──────────────┬───────────────────────────────────────────────────┘
               │ hub.SendText / Connect / Respond …（goroutine + win.Update 回主线程）
               │ hub 回调 OnMsg / OnConnState / OnPairRequest / OnProgress / OnGroupEvent
┌──────────────▼──────────── internal/chat（核心层） ──────────────┐
│  Hub：监听 / 拨号 / 同意流程 / 会话管理 / 收发与进度 / 群聊        │
│  Store：联系人 + 聊天记录 + 群与传输状态（SQLite）+ 收件目录      │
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

┌── cmd/birdnet-relay（独立中继进程） ──┐
│  internal/relay：TLS 服务 + 邮箱/能力  │
│  认证 + 密文队列（TTL/配额/限流）      │
└───────────────────────────────────────┘
        ▲ TLS + pin 钉扎
        │ （bnrelay:// URL，禁止静默 TOFU）
┌───────┴───────────────────────────────┐
│ internal/relayclient（chat 的依赖）    │
│ 注册/认证/提交/轮询/ACK + 断线退避     │
└───────────────────────────────────────┘
```

依赖方向严格单向：app → chat → {identity, proto, cryptoenvelope, relayclient, sharemark}；relayclient → relay（共享帧定义）；relay → identity（中继身份复用同一套证书体系）；identity → cryptoenvelope（bundle/hello 结构）；sharemark 不依赖任何本仓上层包（仅标准库与 `golang.org/x/sys/windows`，由 chat 的 share.go 调用给原地链接的文件夹打标记）。cryptoenvelope、identity 和 proto 不依赖任何上层包。仓根 main 包只 import internal/app，不碰任何领域包。

**中继是独立进程**（`cmd/birdnet-relay` 控制台程序），不在 GUI 进程内：它只存储/转发已密封的信封，只见路由句柄与密文大小，看不到正文/文件名/路径/群名。离线私聊的路径是：发送方 ECIES 密封 → relayclient 投递 → 中继密文队列 → 接收方轮询取回验签解密（见[协议与流程](protocol.md)「密文中继协议」节）。群聊没有服务端：群状态（成员快照 + epoch 群密钥）在成员间点对点密封分发（直连会话信封 / 离线 ECIES 投中继邮箱），群消息用共享 epoch 密钥密封后由发送者逐成员投递，中继对群的存在不可见（见同页「去中心化群聊」节）。

加密分层：业务帧经 cryptoenvelope 密封成 `envelope` 帧（AES-256-GCM），帧行再经 TLS 传输——TLS 是第二层保护，传输路径上每跳（包括中继）只见密文。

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
| 窗口、draft、聊天滚动、弹窗开关、二维码勾选、IP 缓存、toast、传输进度 | `application`（internal/app） | 进程内 |
| 会话、pending 同意请求、监听端口 | `Hub`（chat 包） | 进程内 |
| 身份、设备名 | `Identity`（identity 包） | 持久化 `identity.json` |
| 联系人（兼中继材料）、聊天记录、群与群成员/群密钥、设置、传输任务、分享 manifest 与下载状态、中继配置/离线投递队列 | `Store`（chat 包） | 持久化 `birdnet.db`（WAL；schema 版本化，启动时按 migrate.go 迁移） |
| 收到的文件 | `downloads/`（文件系统） | 持久化；库里只存路径与大小 |
| 中继密文队列、中继身份 | `relay` 包的 `relay.db` / `identity.json`（独立中继进程，exe 同级 `BirdNetData/`） | 持久化；TTL 过期即清 |
| 实例锁 | `instance.lock`（internal/app） | 进程内持有，退出删除 |

## 关键事件流

以「收到一条消息」为例，从网络到屏幕：

1. 对端 `session.readLoop()` 读到 `text` 帧（goroutine）
2. Hub 回调 `OnMsg(fp, msg)`，`Store.AppendMsg` 落盘
3. 接线层 `a.update()` 把 `appendMsg(fp, msg)` 提交到主线程
4. 下一帧 `view()` 重建，新气泡带入场动画出现

其余关键流程（配对、文件传输）见[协议与流程](protocol.md)。
