# 数据存储

BirdNet 把身份、联系人、聊天记录与收到的文件都存在**数据目录**里，没有服务端、没有云端。

## 目录布局

```
<数据目录>/
├── identity.json        # 本机身份（私钥 + 设备名）——设备唯一凭证
├── contacts.json        # 联系人列表
├── settings.json        # 用户设置（同名处理策略 / 监听端口）
├── unread.json          # 每个联系人的未读消息数
├── history/
│   └── <指纹>.jsonl     # 每个联系人一个 JSONL 聊天记录
└── downloads/           # 收到的文件 / 文件夹（按原目录结构落盘）
```

## 双端位置

| 平台 | 数据目录 | 说明 |
|---|---|---|
| **Windows** | **exe 所在文件夹** | 聊天记录跟着应用走；`dataDir()`（app.go）返回 exe 目录 |
| **Android** | 应用专属目录 | `mygo.App.Path(PathDocuments)` 映射到 `getExternalFilesDir`，卸载即清除 |

## 迁移逻辑

历史上数据目录换过两个位置，当前版本保留了自动迁移：

1. **`%APPDATA%\BirdNet` → exe 所在文件夹**：`migrateAppDataData`（app.go）在稳定目录还没有 `identity.json` 时，把 APPDATA 里的身份/联系人/记录/下载整体 `copyTree` 迁回 exe 目录
2. 迁移只做一次（以目标目录已有 identity 为准），旧目录保留不删（便于回退）

## ⚠️ 注意：数据在 build/ 输出目录里会被重建清空

当前处于**测试阶段**，约定：直接在 `build\windows-amd64\` 里使用 exe，数据随 exe 落在该目录。

`go tool mygo build` 每次重建都会**清空** `build/` 下的输出目录——**重建一次 = 联系人、聊天记录、身份全部丢失**（项目真实踩过的坑）。测试阶段接受此代价（见[构建与部署](build.md)）。

!!! note "转正式使用时"

    把数据迁到不被构建清空的目录（例如发布版 exe 的安装目录）即可，代码无需改动——
    数据目录逻辑是「exe 所在文件夹」，exe 放哪数据就跟到哪。历史上
    `%APPDATA%\BirdNet` 与项目根目录两种位置都验证过。

## 各文件内容

### identity.json

```json
{
  "privateKey": "-----BEGIN PRIVATE KEY-----...（PKCS#8 PEM）",
  "deviceName": "Swift-Falcon-37"
}
```

见 [internal/identity](modules/identity.md)。**丢失 = 身份重建**：指纹变化，对端会视为新设备，需重新同意或扫码。

### contacts.json

```json
[
  {
    "fp": "64位十六进制指纹",
    "alias": "本机备注（可空）",
    "name": "对方设备名（rename 同步）",
    "addr": "192.168.1.5:27950（最近地址）",
    "addedAt": "2026-11-23T09:00:00+08:00"
  }
]
```

显示优先级：`alias`（备注）> `name`（设备名）。备注与设备名是独立字段，互不覆盖。

### settings.json

```json
{ "conflictPolicy": "suffix", "listenPort": 27950 }
```

- `conflictPolicy`：`suffix`（默认）= 同名自动加尾缀另存；`ask` = 每次同名弹窗让用户选覆盖复用 / 断点续传 / 新尾缀
- `listenPort`：固定的监听端口（`0` 或缺失 = 尚未确定，首次用默认 27950）。端口被占用时应用弹框让用户改端口，选定后写回这里，之后每次启动都用该端口——这样好友保存的 `ip:port` 不会因重启漂移。文件不存在或损坏时按默认值处理。

### history/&lt;fp&gt;.jsonl

每行一条消息（JSONL，追加写）：

```json
{"id":"...","dir":"in","kind":"text","text":"你好","at":"..."}
{"id":"...","dir":"out","kind":"file","name":"报表.xlsx","size":12345,"path":"D:\\原路径","at":"..."}
```

- 接收的文件消息 `path` = 保存位置（downloads 下）；发送的 = 原文件路径——「打开所在文件夹」按钮依赖它
- 每条消息都有 `id`（双方一致，已读回执对账键）；发出的消息被对方回执已读后 `read` 变 true（气泡单对钩→双对钩）
- `History(fp, limit)` 读最近 limit 条后反转为正序

### unread.json

```json
{ "<指纹>": 3 }
```

- 用户当前**不在**某联系人的会话里时收到消息，计数 +1；打开会话清零
- 侧栏未读徽章从这里读；删除联系人时对应条目一并删除；文件损坏当空表处理

### downloads/

收到的文件统一落在这里；普通文件重名自动加 ` (1)` 后缀（`UniquePath`）；文件夹按原目录结构落盘，同名文件夹加 `.年月日时分秒` 后缀（`UniqueFolderPath`），不覆盖前一次接收。**点开头的隐藏名（`.cargo`、`.gitignore`）是合法名字，原样保留**——这两个函数只在名字为空或 `.` / `..` 时才回退成「未命名文件」/「文件夹」，否则同名重发隐藏文件夹会得到 `文件夹` 目录、原名丢失。

若设置里选了「每次询问」，同名时由用户决定：覆盖（内容完全相同则直接复用，其余覆盖）、断点续传（保留半成品，下次只补缺口）、新尾缀存放。**连接中断时半成品文件会保留在 downloads 里**（供续传），应用不会主动清理目录里对端多出来的文件。接收前会按总大小预检磁盘空间，不足则整包拒绝、不落任何文件。
