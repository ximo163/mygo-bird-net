# 数据存储

BirdNet 把身份、联系人、聊天记录与收到的文件都存在**数据目录**里，没有服务端、没有云端。

## 目录布局

```
<数据目录>/
├── identity.json        # 本机身份（私钥 + 设备名）——设备唯一凭证
├── contacts.json        # 联系人列表
├── history/
│   └── <指纹>.jsonl     # 每个联系人一个 JSONL 聊天记录
└── downloads/           # 收到的文件（文件夹收到的是 zip）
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

## ⚠️ 重要：mygo build 会清空 build/ 输出目录

`go tool mygo build` 每次重建都会**清空** `build/` 下的输出目录（如 `build/windows-amd64/`）。如果数据放在那里，**重建一次 = 联系人、聊天记录、身份全部丢失**（项目真实踩过的坑）。

因此：

!!! danger "日常使用请用项目根目录的 `BirdNet.exe`"

    项目根目录永远不会被构建清空。根目录的 exe 从 `build/windows-amd64/` 复制而来（带图标），数据随 exe 留在根目录，重建安全。

    `build/` 里的产物仅用于打包分发，**不要**在里面长期聊天。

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

### history/&lt;fp&gt;.jsonl

每行一条消息（JSONL，追加写）：

```json
{"id":"...","dir":"in","kind":"text","text":"你好","at":"..."}
{"id":"...","dir":"out","kind":"file","name":"报表.xlsx","size":12345,"path":"D:\\原路径","at":"..."}
```

- 接收的文件消息 `path` = 保存位置（downloads 下）；发送的 = 原文件路径——「打开所在文件夹」按钮依赖它
- `History(fp, limit)` 读最近 limit 条后反转为正序

### downloads/

收到的文件统一落在这里；重名自动加 ` (1)` 后缀（`UniquePath`）；文件夹收下来是 zip，暂不自动解压。
