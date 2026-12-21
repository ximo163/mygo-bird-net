# internal/proto（传输帧）

应用层协议的编解码：**一行 JSON 经 TLS 收发，换行分隔**（JSONL over TLS）。文件分块的二进制数据由 JSON 序列化自动 base64。本包只有三个函数和几个纯数据结构，无状态。

帧分两层：**握手帧**（`hello` / `key-init` / `key-confirm`，明文但 hello 携带签名密钥材料）与**信封帧**（`envelope`，握手完成后一切业务帧的唯一载体——业务帧密封后线上不再单独出现，详见[协议与流程](../protocol.md)的「应用层密文信封」节）。

## Frame 结构

```go
type Frame struct {
    Type     string `json:"type"`                // 帧类型，见下表
    ID       string `json:"id,omitempty"`        // 消息/传输 ID（随机 hex）
    Name     string `json:"name,omitempty"`      // hello: 设备名 / rename: 新名字 / file: 文件名
    FP       string `json:"fp,omitempty"`        // hello: 本机指纹
    Platform string `json:"platform,omitempty"`  // hello: GOOS
    Port     int    `json:"port,omitempty"`      // hello / addr: 本机监听端口（重连 + 地址变更通知）
    ProtocolVersion int `json:"protocolVersion,omitempty"` // 当前为 2
    Suite string `json:"suite,omitempty"` // 固定 BN-X25519-AESGCM-1
    Hello    json.RawMessage `json:"hello,omitempty"`   // hello: 签名的应用层密钥材料（bundle+nonce）
    Envelope json.RawMessage `json:"envelope,omitempty"` // envelope: 密文信封（见 cryptoenvelope.Envelope）
    Signature []byte `json:"signature,omitempty"` // bye: 对 Bye JSON 的 ed25519 签名
    Bye      json.RawMessage `json:"bye,omitempty"`     // bye: 断开原因（FP/Reason）
    Reason string `json:"reason,omitempty"` // reject 原因
    Text     string `json:"text,omitempty"`      // text: 消息内容
    IDs      []string `json:"ids,omitempty"`    // read: 已读的消息 ID 列表
    FileName string `json:"fileName,omitempty"`  // file-offer: 文件名
    FileSize int64  `json:"fileSize,omitempty"`  // file-offer: 字节数
    Seq      int    `json:"seq,omitempty"`       // file-chunk: 块序号
    Data     []byte `json:"data,omitempty"`      // file-chunk: 分块数据 / key-init: ephemeral / key-confirm: 认证标签
    // 文件夹传输：
    FolderID     string `json:"folderId,omitempty"`     // 批次 ID
    FolderName   string `json:"folderName,omitempty"`   // 文件夹名
    FolderAction string `json:"folderAction,omitempty"` // begin / dir / end
    RelPath      string `json:"relPath,omitempty"`      // 文件/目录在文件夹内的相对路径
    TotalSize    int64  `json:"totalSize,omitempty"`    // begin 帧：总字节数
    // 预检 / 同名策略 / 断点续传：
    Action     string `json:"action,omitempty"`     // reply: send / probe / reject；xfer: state；share: card / request / reject / cancel
    Mode       string `json:"mode,omitempty"`       // probe: overwrite / resume
    Offset     int64  `json:"offset,omitempty"`     // probe: 对端已有长度；resume: 续传起点
    Hash       string `json:"hash,omitempty"`       // probe: 对端文件 sha256（hex）
    Xfers      []string `json:"xfers,omitempty"`    // xfer(state): 本机未接收完的任务 ID
    // relay-info（中继收件地址公告，只经密文会话传输）：
    RelayURL        string `json:"relayUrl,omitempty"`        // 中继地址（host:port）
    RelayPin        string `json:"relayPin,omitempty"`        // 中继证书 SPKI 的 SHA-256（hex）
    RelayHandle     string `json:"relayHandle,omitempty"`     // 对端在中继上的收件邮箱句柄
    RelayCapability string `json:"relayCapability,omitempty"` // 向该邮箱投递的 scoped capability
    // group-state（群状态帧，经会话信封或 ECIES 点对点密封传输，群成员/密钥同步）：
    GroupID        string        `json:"groupId,omitempty"`        // 群 ID（g: 前缀）
    GroupTitle     string        `json:"groupTitle,omitempty"`     // 群名称（改名/建群时携带）
    GroupEpoch     uint32        `json:"groupEpoch,omitempty"`     // 本状态对应的群密钥世代
    GroupRevision  int64         `json:"groupRev,omitempty"`       // 成员/状态变更序号（每次变更 +1）
    GroupCreator   string        `json:"groupCreator,omitempty"`   // 创建者指纹（群生命周期内不变）
    GroupOwnerless bool          `json:"groupOwnerless,omitempty"` // 创建者已退出：管理暂停
    GroupMembers   []GroupMember `json:"groupMembers,omitempty"`   // 成员快照（含 left 状态）
    GroupKey       []byte        `json:"groupKey,omitempty"`       // epoch 群密钥（32 字节，只经点对点密封出现）
    // 按需分享（阶段 5）：
    ShareID   string `json:"shareId,omitempty"`   // 分享驱动的传输帧（folder/begin、file-offer）携带的所属分享 ID
    ShareKind string `json:"shareKind,omitempty"` // share(card): file / folder
}

// GroupMember 是群成员快照里的一名成员（group-state 帧）：
//   FP 成员指纹（证书派生）/ Name 设备名 / DeviceID 设备 ID / Role（creator/member）/ State（member/left）

// GroupPayload 是群密文信封（envelope mode=group）里的明文负载，不经 Frame 传输——
// 它密封在群信封内层：Type（text 群文本 / read 已读回执）、SenderFP 与 SenderPub
// （自报指纹 + Ed25519 公钥，公钥 SHA-256 必须等于自报指纹，自证身份，并对
// 「域+群ID+epoch+序号+明文」签名）、SenderDev / SenderName、ID 与 Text（text）、
// Read（read：已读的消息 ID 列表）。
```

## 帧类型

| Type | 方向 | 含义 | 关键字段 |
|---|---|---|---|
| `hello` | 双向 | 握手自报家门（同意后双向各发一次） | Name / FP / Platform / Port / ProtocolVersion / Suite / Hello |
| `key-init` | 发起方 → 响应方 | X25519 密钥协商：32 字节 fresh ephemeral 公钥 | Data |
| `key-confirm` | 双向 | 应用层密钥确认：各自发送方向密钥密封的认证标签 | Data |
| `envelope` | 双向 | 应用层密文信封：握手后一切业务帧的唯一载体 | Envelope（version/mode/sid/seq/nonce/data） |
| `addr` | → 对端 | 本机端口变了，对方用连接 IP + Port 更新通讯录地址（好友自动信任） | Port |
| `rename` | → 对端 | 本机改了设备名，对方更新联系人 Name（不动备注） | Name |
| `text` | → 对端 | 文本消息（带 ID，回执按它对账） | ID / Text |
| `read` | → 对端 | 已读回执：对方查看会话后把已读消息 ID 通知发送方 | IDs |
| `file-offer` | → 对端 | 文件预告，接收方据此做空间/同名预检 | ID / FileName / FileSize |
| `file-reply` | ← 接收方 | 预检应答：send / probe（附 Offset+Hash）/ reject（附 Reason） | ID / Action / Mode / Offset / Hash / Reason |
| `file-resume` | → 对端 | 前缀校验通过，从 Offset 续传 | ID / Offset |
| `file-skip` | → 对端 | 对端已有相同文件，直接复用免传 | ID |
| `file-chunk` | → 对端 | 分块数据 | ID / Seq / Data |
| `file-end` | → 对端 | 传输完成，双方落盘聊天记录 | ID |
| `folder` | → 对端 | 文件夹传输控制：begin / dir / end，按 RelPath 还原目录结构 | ID / FolderName / FolderAction / RelPath / TotalSize |
| `folder-reply` | ← 接收方 | 文件夹预检应答：send / reject（空间不足整包拒绝） | ID / Action / Reason |
| `xfer` | 双向 | 握手后交换未完成任务表：本机没接收完的传输 ID 列表，对端据此自动续传 | Action(state) / Xfers |
| `share` | 双向 | 按需分享：`card` 分享卡广播（ShareKind/Name/FileSize）/ `request` 下载请求 / `reject` 拒绝（附 Reason）/ `cancel` 取消分享；分享驱动的传输帧（folder/begin、file-offer）ID 为按接收者派生的传输 ID 并带 ShareID | ID / Action / ShareID / ShareKind / Name / FileSize / Reason |
| `relay-info` | → 对端 | 本机中继收件地址公告（离线消息可经此投递；只经密文会话传输） | RelayURL / RelayPin / RelayHandle / RelayCapability |
| `group-state` | 创建者 → 各成员 | 群状态：成员快照 + epoch 群密钥 + revision（建群/邀请/移除/改名/退出公告；只经点对点密封信道传输——直连走会话信封，离线走 ECIES 信封投中继邮箱） | GroupID / GroupTitle / GroupEpoch / GroupRevision / GroupCreator / GroupOwnerless / GroupMembers / GroupKey |
| `group-envelope` | 成员 → 成员 | 群密文信封经直连会话透传（Envelope 字段装群信封 JSON，外层仍是会话信封；离线路径不走本帧，群信封直接投中继邮箱） | Envelope（mode=group：内层为 GroupPayload） |
| `bye` | 双向 | 断开 / 拒绝同意 / 「对方是自己」信号（Bye 带签名） | Bye / Signature / Reason |
| `ping` | → 对端 | 30s 保活（90s 无帧判离线） | — |

> 自 `addr` 起的业务帧在线上**只作为 `envelope` 帧的密文载荷出现**；本表描述的是信封内层帧的语义。握手后收到明文业务帧即断开，不降级。

## 限制

当前协议版本 `2`，固定套件 `BN-X25519-AESGCM-1`。不支持的版本/套件必须关闭连接，不静默降级。协议 v2 与信封出现之前的旧客户端**完全不互通**：旧客户端没有密钥材料，握手在 hello 校验处即失败。

| 项 | 值 |
|---|---|
| 帧上限 | 4 MiB（含 base64 膨胀后的整行） |
| 文件分块 | 64 KiB（原文，base64 后约 87 KiB） |
| 编码 | UTF-8 JSON，`\n` 分隔 |

## API

| 函数 | 说明 |
|---|---|
| `Write(w, frame)` | 序列化 + 写入 + `\n`（调用方持有写锁——session.write） |
| `Read(r *bufio.Reader)` | 按行读取 + 反序列化；行超限报错 |
| `readLine(r)` | 底层按字节读到 `\n`（处理 reader 边界） |

## 设计取舍

- **JSONL 而非二进制 TLV**：调试可直接抓包看明文帧结构（TLS 外层之外仍可 MOCK），字段演进向后兼容（`omitempty`）
- **file-offer 先行**：接收方在收到第一个分块前就知道文件名与大小，可预创建文件、显示进度、重名去重
- **bye 显式信号**：自连拒绝必须发 bye——直接关闭 TCP 只会让对端读到「握手失败」，无法给出「不能添加自己」的准确提示

协议变更请同步更新 [协议与流程](../protocol.md)。
