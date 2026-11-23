# 协议与通信流程

传输层：TLS 1.2+ 之上的 JSONL 帧（详见 [internal/proto](modules/proto.md)）。本页描述**谁在什么时机发什么**。

## 帧类型速查

| Type | 方向 | 含义 |
|---|---|---|
| `hello` | 双向 | 握手自报：Name / FP / Platform / Port（监听端口，供重连） |
| `rename` | → 对端 | 本机改名，对方更新联系人 Name |
| `text` | → 对端 | 文本消息 |
| `file-offer` | → 对端 | 文件预告：ID / FileName / FileSize |
| `file-chunk` | → 对端 | 分块数据 + Seq（64 KiB） |
| `file-end` | → 对端 | 传输完成 |
| `folder` | → 对端 | 文件夹传输：begin / dir / end（带 RelPath 还原结构） |
| `bye` | 双向 | 断开 / 拒绝 / 「对方是自己」 |
| `ping` | → 对端 | 30s 保活（90s 无帧判离线） |

## 配对流程（扫码）

二维码内容：`birdnet://ip1,ip2,...:port/<指纹64>/<设备名>`

```
A（被扫方）                          B（扫码方）
│  showMyQR：按勾选 IP 生成二维码      │
│  Listen 监听中                      │
│                                    │ scanQR：拍照 → gozxing 解码
│                                    │ parseQR → 得到多地址+指纹+名字
│                                    │ connectAddrs：逐个尝试
│              ◀── TCP + TLS 握手 ───│（VerifyPeerCertificate 校验
│                                    │  对端指纹 == 二维码指纹）
│              ◀──── hello ──────────│（B 自报）
│  已是好友？──是──▶ 自动同意 ──hello──▶  建会话，直接在线
│     │否                            │
│  弹「连接请求」（无超时）            │ Connect 等待中（可 CancelConnect）
│  Respond(allow=true)               │
│  保存联系人 ────hello──────────────▶  建会话
│                                    │
│              ◀═══ 双向会话 ════════▶
```

要点：

- **双向各发一次 hello**：同意方（A）同意后也必须回发 hello，否则 B 不知道 A 的设备名
- **同意方保存联系人**：保证双方通讯录一致
- **已是好友自动同意**：通讯录已有指纹 → 跳过弹窗，重连即上线
- **等待同意无超时**：B 侧可主动取消（`CancelConnect`），A 侧可一直等
- 手动 IP 直连走同样流程，只是 B 侧输入 `ip:端口` 而非扫码（此时无指纹钉扎，信任首次连接）

## 自连拒绝

```
B 扫了 A 的码，而码就是 B 自己生成的（或填了自己的 IP）
│              ◀── TCP + TLS ────────│
│  读 hello 发现 FP == 本机 ──bye────▶
│  关闭                              │ Connect 收到 bye
│                                    │ → 报「不能添加自己」，不建联系人
```

另：启动时 Hub 会清理通讯录里 FP==本机的历史联系人（旧版本 bug 遗留的「两个我的设备」）。

## 文件传输

```
发送方                                接收方
│ SendFile（单个文件）                │
│ ─── file-offer (ID/name/size) ────▶ │ beginRecv：UniquePath 预创建
│                                     │  downloads/<name>（重名加 " (1)"）
│ ─── file-chunk ×N (64KiB) ────────▶ │ recvChunk：写入 + 进度（300ms 节流）
│ ─── file-end ─────────────────────▶ │ endRecv：双方落盘聊天记录
│                                     │  接收方记保存路径 Path
│                                     │  发送方记原路径（供「打开所在文件夹」）
```

**文件夹按原结构发送**（不打包 zip，跳过符号链接）：

```
│ SendFolder（WalkDir 收集文件与目录） │
│ ─── folder/begin (ID/name/total) ─▶ │ 建根目录：同名加 .YYYYMMDDHHMMSS 后缀
│ ─── folder/dir ×N (相对路径) ─────▶ │ 显式建子目录（含空目录）
│ ─── file-offer + chunk×N + end ×N ▶ │ 按 RelPath 在根目录下还原层级
│       （带 FolderID / RelPath）      │  单个文件不单独记消息
│ ─── folder/end ───────────────────▶ │ 记一条 Kind=folder 消息（Path=根目录）
```

RelPath 统一用 `/` 分隔并做 `..` 逃逸校验；进度按整个文件夹汇总。接收方同名文件夹落盘用 `.年月日时分秒` 后缀（`UniqueFolderPath`），普通文件仍用 ` (1)`。

## 保活与离线

- 每个会话一个 ping 循环：每 30s 发 `ping`
- 读循环 90s 无任何帧 → 判离线，清会话、回调 `OnConnState(false)`
- 新连接替换旧连接：同一联系人重复连接时，旧会话被顶掉（同一时刻只有最新一条会话）

## 断线自动重连

对方下线（关进程 / 断网 / 换 WiFi）再上线后，本机无需重新扫码即可恢复会话：

- 握手时双方在 hello 里交换**监听端口**（`Port`），配合对端 IP 存成 `ip:port`，作为可重连地址（老版本对端无 Port 时退回只存 IP / 拨号地址）
- `Hub.StartAutoReconnect` 后台定时（默认 4s）检查通讯录里离线的联系人，用保存的地址重新拨号
- 已是好友会自动同意，重连成功即触发 `OnConnState(true)`，界面显示在线、可发消息
- 同一指纹同时只跑一个重连；等待对方同意设 8s 超时，避免被删好友时永久挂起
- 后台重连走指纹钉扎（传 `expectFP`），只连通讯录里已有的联系人，不弹同意框、不占用手动连接的取消目标

## 二维码与多 IP

- `LocalIPs()` 枚举本机全部私有 IPv4（多网卡/多网段环境常见多个）
- 二维码携带**全部勾选的 IP**，扫码端逐个尝试，第一个可达的生效
- IP 列表在界面层是缓存 + 后台 10s 刷新（[原因见实现约定](conventions.md)）
- 二维码弹窗支持逐个勾选 IP 后重新生成（`regenQR`），适配「只想暴露某个网段」的场景
