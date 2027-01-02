# internal/chat · share.go —— 按需分享

「推送即传」的反面：发送方创建分享后，线上**只有一张分享卡**（`Kind=share` 的消息），接收方点「下载 / 继续下载」之前没有任何文件与分块流动。点击后发送方核验「这个分享确实发给这个请求者」，再用**按接收者派生的传输 ID** 沿用既有 file/folder 传输机制搬运——接收侧带 `.part` 暂存与 sha256 验收，比普通传输更严。share 帧族的时序与校验见下文「帧处理」节，底层 file/folder 帧的时序与字段见[协议与流程](../protocol.md)「文件传输」节；传输侧的受理细节（`.part` / 验收 / 批次授权）在 [hub.go](chat.md) 的接收管道；两张新表见[数据存储](../storage.md)；文件夹标记算法包见 [internal/sharemark](sharemark.md)。

!!! warning "三条不可破坏的边界"
    1. **发送者的绝对路径永远不上线**：卡上只有名称、大小与类型；`Path` 只存发送者本地 manifest（`shares` 表）。
    2. **用户没启动过的下载绝不自动开始**：分享驱动的任务 `route=share`，不参与握手后的自动续传交换；重启后卡片只显示「继续下载」。
    3. **对端不能凭空推送伪装成分享下载的文件**：分享驱动的 begin/offer 只有在「本机确实请求过（state=active）且传输 ID 与按本机指纹派生的值一致」时才受理，否则整包拒绝、绝不落盘。

## 两种分享模式（每次必选）

界面的全部发送入口（按钮 / 拖放）都走分享，每次分享在弹窗里**显式二选一，没有默认、没有记忆**：

| 模式 | 做法 | 代价 / 风险 |
|---|---|---|
| `copy`（复制分享） | 先把源快照到 `downloads/BirdNetShares/<shareID>/`（先按传输的同一套 `spaceEnough` 预检），之后的下载都从快照出 | 多占一份磁盘；快照建立后原文件随便移动、修改或删除 |
| `link`（原地链接） | 不复制，直接以原路径为源 | 发送方必须保持在线；源被移动/修改/删除后分享失效（下载请求被拒）。文件夹在 Windows 上由 internal/sharemark 打资源管理器图标标记 |

文件夹原地链接的标记失败**不静默**：`CreateShare` 返回 `*ShareMarkError`，界面弹「仍要继续吗」征得用户明确同意后以 `allowMarkFail=true` 重试同一调用——标记只是 cosmetic（资源管理器里不显示图标），应用内的「直链共享中」徽章不受影响；除此之外的失败不该被静默放过。

## 分享卡与下载状态机

分享卡就是一条 `Kind=share` 的消息，**ID = 分享 ID**——重复投递（对方重连重发等）按 `(conv_id, sender_fp, msg_id)` 唯一索引只落一次。接收方的下载状态在 `share_downloads` 表（`share_id` + `peer` 主键）：

| state | 含义 | 卡片显示 |
|---|---|---|
| `''`（未下载） | 卡已到、用户没点过 | 「下载」 |
| `active` | 用户已启动（下载中，或中断/重启后未完成） | 「继续下载」——绝不自动开始 |
| `done` | 验收通过（收满声明字节 + 最终 sha256），`.part` 已原子改名为成品 | 「已下载」+ 落盘位置（含打开 / 复制路径入口） |
| `canceled` | 发送方取消；从未点过下载的也照样记账，否则卡片永远挂着可点的「下载」 | 「已取消」，不再提供入口 |

拒绝 / 取消没有新消息可发：`notifyShareCard` 把原分享卡消息**原样补发一次 `OnMsg`**，界面按消息 ID 原位替换、正好借它刷新卡片状态。发送侧的卡片看 manifest 是否还在：`CancelShare` 删除 manifest，缓存缺失即「已取消」，不留假按钮。

## Hub / Store API

| API | 说明 |
|---|---|
| `Hub.CreateShare(fp, path, mode, allowMarkFail)` | 生成分享：校验模式 → 要求会话在线（**分享卡走直连密文会话，中继不代传分享帧**，对方不在线直接报错）→ `stat` 定类型与名字（文件夹大小按 `dirBytes`）→ copy 先空间预检再 `copySnapshot`、link 文件夹打 sharemark 标记 → manifest 落 `shares` → 广播 `share/card` → 落发件卡消息。卡发不出去即 `rollbackShare`（删 manifest、清快照 / 取消标记），不留半成品 |
| `Hub.CancelShare(shareID)` | 取消：copy 删快照、link 文件夹取消标记（引用计数归零才真正恢复；恢复失败提示但不中断取消）→ 删 manifest → 对方在线则发 `share/cancel`。**已完成的下载不受影响** |
| `Hub.RequestShare(fp, shareID)` | 接收方显式发起（或重启后继续）：`done` / `canceled` / 传输已在进行（`transferInFlight`，防重复点击）时拒绝；否则置 `active` 并发 `share/request`。真正的传输由发送方随后推来的 file/folder 帧驱动 |
| `shareXferID(shareID, recipient)` | **按接收者派生的传输 ID**：`sha256("birdnet-share/"+shareID+"/"+recipient)[:12]` hex。同一分享发给不同的人互不相同、跨重启稳定，双方各自独立算出同一个值（发送方用会话对方指纹，接收方用本机指纹）——续传沿用原 ID |
| `Store.SaveShare` / `ShareByID` / `SharesByPeer` / `DeleteShare` | `shares` 表（发送者 manifest）CRUD；`SharesByPeer` 供界面渲染自己发出的分享卡与取消入口 |
| `Store.SetShareDownload` / `SetShareDone` / `ShareDownloadState` / `ShareDownloadsByPeer` | `share_downloads` 状态机读写；`SetShareDone` 一并记录落盘位置 |
| `Store.LoadMark` / `SaveMark` / `DropMark` | `share_marks` 账本——`Store` 实现 `sharemark.Journal`（见 [internal/sharemark](sharemark.md)） |

## 帧处理（session.handleShare）

`share` 帧都在密文会话内到达（发送者身份已被认证），再按 Action 各自校验：

| Action | 方向 | 处理 |
|---|---|---|
| `card` | 发送方 → 接收方 | `recvShareCard`：只落一条 `Kind=share` 消息，磁盘上没有任何文件与分块 |
| `request` | 接收方 → 发送方 | `serveShareRequest`：核 manifest（存在且确属请求者）与源还在（copy 的快照不该丢；link 的源移动/删除即失效，按模式给拒绝原因）→ 派生传输 ID → `shareServing` 单飞（同一分享对同一接收者同时只服务一趟，重复请求直接忽略）→ 重活放 goroutine 走 `sendFolderRun` / `sendPathRun`；不满足回 `share/reject`（附原因） |
| `reject` | 发送方 → 接收方 | `recvShareReject`：未完成的下载退回未下载（卡片重新显示「下载」），提示原因；已完成的不受影响 |
| `cancel` | 发送方 → 接收方 | `recvShareCancel`：未完成的置 `canceled`；`done` 原样保留 |

## 与传输机制的接线

- 分享驱动的传输帧（`folder/begin`、`file-offer`、`file-end`）带 `ShareID`；独立文件与文件夹 begin 的传输 ID = 派生值。**文件夹内文件的 ID 是发送方随机生成的**，靠 begin 帧的授权 + `recvDir.shareID` 一致性检查放行（`beginRecv` 拒绝批次归属不符的帧，防同一批次 ID 被跨分享 / 跨普通传输复用）
- 接收侧先写 `<落盘路径>.part` 暂存：分块序号每轮从 1 连续编号（`file-resume` 后发送方重新编号、期望值同步重置），累计字节不得超声明大小；`file-end` 验收（收满声明字节 + `.part` 完整内容的 sha256 与发送方声明一致，续传的前缀也算在内）通过才原子改名——任何一步不过：删 `.part`、文件夹标 `failed` **不按成功处理**（任务保留、不置 done，用户可「继续下载」重来，已验收的文件直接复用）
- 复用已验收的成品（`recvSkip`）同样置 `done`；`probeRecvFile` 分享下载先看 `.part` 再看成品名——成品相同发送方跳过、不同整发重下，**绝不把半截续进成品**
- **发送侧**：`shareID` 非空时不落占位气泡、不落正式消息、不走 `failPending`——分享卡就在会话里，消息由接收端分享状态机记账；`file-end` 额外带整文件 sha256（验收凭据）
- **任务表**：`SaveXfer` 带 `route=share` + `share_id`；`XferIDs`（自动续传对账列表）过滤掉 `route=share`、`handleXfer` 跳过 `route=share` 的 out 任务——见 [xfer.go](chat.md)
- **仅单聊**：群聊只有文本，输入区没有分享入口；对方不在线时创建分享直接报错（离线不可分享）

## 界面接线（internal/app）

- 发送：全部入口（分享文件 / 分享文件夹按钮、拖放）→ `openSharePicker`（后台 stat，读不到的路径略过）→ 分享方式弹窗（两种模式的代价与风险逐行写明在按钮上）→ `startShare` → `runShareBatch` 逐项 `CreateShare`；`ShareMarkError` 逐项弹「仍要继续吗」（`askShareMarkContinue`，4 分钟无应答按不继续、用户取消跳过该项），批次失败在结束后汇总提示
- 接收：分享卡按钮 → `requestShare` → `RequestShare`；下载产生的文件消息（带 `ShareID`）由 `mergeShareRecv` 并进分享卡，不另占气泡：传输中卡片自己当进度条，中断显示「继续下载」，`done` 后桌面端提供「打开所在文件夹 / 复制路径」、手机端提供「另存为 / 发给其他应用」。库里仍是两条记录，只在界面上合并；分享卡不在已加载的 200 条里时，文件消息照常单独显示
- 渲染缓存：`refreshShareCaches` 在 `openChat` 与分享相关 `OnMsg`（卡到达 / 被拒 / 被取消 / 下载完成）时一次性重建 `outShares`（manifest）与 `inShares`（下载状态）——视图逐帧只读缓存、不查库（[实现约定](../conventions.md)）；群会话不分享文件，缓存清空

## 测试

`internal/chat/share_test.go`：真实 TLS 回环（`connectedHubs`）覆盖分享卡 / 下载全链路（copy / link / 取消 / 源失效），白盒注入验证防伪装、损坏数据与路径逃逸的拒收边界。逐条登记见[测试](../testing.md)。
