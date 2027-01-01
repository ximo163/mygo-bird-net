# 构建与部署

## 依赖

- **Go 1.27+**——mygo 通过 go tool 机制自带构建器（`go tool mygo`）
- **modernc.org/sqlite v1.63.0**——纯 Go SQLite 驱动（无 cgo）。`CGO_ENABLED=0` 下 Windows 与 `GOOS=android GOARCH=arm64` 均已验证该包可编译；不要换成 `mattn/go-sqlite3`（需要 cgo 与目标平台 C 工具链）
- Android 构建：Android Studio / NDK（本机未装则跳过）

## 日常开发

```bash
go run .                     # 开发调试：直接运行（会带控制台窗口，正常现象）
go build -o /tmp/birdnet-dev.exe .   # 调试用构建，输出别放项目根目录
```

## 构建日常使用的 exe（带图标、无命令行窗口）

!!! warning "普通 `go build` 编出来的 exe 一定没有图标、且带命令行窗口"

    - **图标**：Windows 图标/manifest/版本信息由 `go tool mygo build` 临时生成
      `mygo_windows_amd64.syso` 资源文件嵌入（用完即删，**不需要也不应入库**）。
      没有 syso 时 `go build` 就没有图标。
    - **命令行窗口**：`go build` 默认是 console 子系统；`go tool mygo build`
      会自动加 `-H=windowsgui`（GUI 子系统）。

**一键构建（推荐）**——项目根目录的 `build.cmd`：

```bat
build.cmd
:: 等价于：go tool mygo build
```

构建完成后直接在构建目录里运行/使用：`build\windows-amd64\BirdNet.exe`。

!!! note "测试阶段的约定（当前）"

    项目处于测试阶段：构建产物位于 `build\windows-amd64\`。
    **Windows 下身份、数据库和锁文件必须放在 exe 同级 `BirdNetData/`，
    下载文件必须放在 exe 同级 `downloads/`**，不得放到 `%APPDATA%` 或其他偏离布局的位置。

    `go tool mygo build` 每次重建会清空 `build\windows-amd64\`，也会删掉放在那里的聊天数据。
    需要保留数据时，先把 `BirdNet.exe` 复制到准备长期使用的目录，再运行；数据会留在该 exe 旁边。
    Android 仍使用应用专属目录。

产物校验方法（可选）：解析 PE 头确认 `Subsystem = 2`（GUI）。引入纯 Go SQLite 驱动后体积比原先大数 MB（含图标资源，原先约 14 MB）：

```python
import struct
data = open('build/windows-amd64/BirdNet.exe','rb').read()
pe = struct.unpack_from('<I', data, 0x3c)[0]
subsys = struct.unpack_from('<H', data, pe+24+68)[0]
print(subsys)   # 2=GUI（无命令行窗口），3=console
```

## 中继服务（birdnet-relay）

中继是**独立控制台程序**（`cmd/birdnet-relay`），不走 mygo 打包（无图标、无安装器），普通 `go build` 即可：

```bash
go build -o /path/to/relaydir/birdnet-relay ./cmd/birdnet-relay   # Windows 加 .exe
```

数据目录在中继 exe 同级 `BirdNetData/`（与客户端同一硬性布局）。启动参数、pin 分发、配额与备份见[中继部署](relay-deploy.md)。

## 静态检查与测试

```bash
gofmt -l .                   # 格式检查
go vet ./...                 # 标准 vet
go tool mygo vet            # mygo 框架的额外检查（参数是 app 目录，不是包模式）
go test ./...                # 全部测试
```

## `go tool mygo build` 产物说明

- `build/windows-amd64/BirdNet.exe`：主程序（图标 + GUI 子系统 + 版本信息）；需要留存数据时先复制到长期使用目录
- `build/windows-amd64/birdnet-setup-*.exe`：NSIS 安装器（分发用）
- 图标来自 `mygo.json` 的 `icon: icon/icon.png`（1024×1024，由 `tools/mkicon` 生成——裁掉 AI 生成水印后缩放）
- Android 权限在 `mygo.json` 的 `android.permissions`：CAMERA / INTERNET / ACCESS_NETWORK_STATE / ACCESS_WIFI_STATE

!!! warning "构建会清空 build/ 输出目录"

    `go tool mygo build` 重建时清空 `build/<平台>/`。Windows 数据必须放在 exe 同级目录，
    所以放在该目录里的聊天数据也会被清掉。要保留数据，先把 exe 复制到长期使用目录再运行；
    **不得为了规避重建而改用 `%APPDATA%`**（见[数据存储](storage.md)）。
    如果用户把 exe 放进网盘同步盘或网络共享盘，只提示 WAL 依赖本地文件锁与共享内存、
    可能损坏的风险，目录位置仍按用户选择执行。

## Android

```bash
go tool mygo build android   # 产物在 build/ 下
```

需先安装 Android Studio / NDK；`mygo.json` 已配置 `minSdk: 26` 与所需权限。发布用 `go tool mygo build -platform android/arm64`，只出 arm64（原因见[已知限制](roadmap.md)）。

## macOS

```bash
go tool mygo build -platform darwin/arm64   # 产物 build/darwin-arm64/BirdNet.app 与 .dmg
```

没有苹果开发者证书，只有本地签名，所以别人从网上下载后第一次打开会被系统拦下。放行方法：把应用拖进「应用程序」，双击一次，再到「系统设置 → 隐私与安全性」点「仍要打开」。首次连接好友时系统会询问是否允许访问本地网络，要点允许。

## 发布

发布走 GitHub Actions 的「三端互通与发布」工作流（`.github/workflows/cross-platform.yml`）：

1. 改 `mygo.json` 的 `version`，合并到 `master`。
2. `gh workflow run cross-platform.yml --ref master -f release=true`。
3. 三端互通测试（见[测试](testing.md)）全部通过后，生成一份草稿 Release，产物就是通过测试的那一批。有一步没过就不会生成。
4. 写好说明后公开：`gh release edit v<版本> --draft=false`。

安卓包用仓库密钥 `ANDROID_KEYSTORE`（base64）与 `ANDROID_KEYSTORE_PASSWORD` 里的固定密钥签名。**这把密钥丢了或换了，已安装的用户就不能直接升级**，只能卸载重装并失去聊天记录。没有配置密钥时会用调试密钥，工作流会拒绝发布。

## 应用配置（mygo.json）

```json
{
  "name": "BirdNet",
  "identifier": "dev.birdnet.chat",
  "version": "0.1.0",
  "out": "build",
  "icon": "icon/icon.png",
  "android": {
    "minSdk": 26,
    "permissions": ["CAMERA", "INTERNET", "ACCESS_NETWORK_STATE", "ACCESS_WIFI_STATE"]
  }
}
```

## 运行后

- 「设置」里可改设备名、监听端口（默认 27950，**占用时弹框让你指定，不再静默换随机**；选定后固定下来，换端口会主动通知好友）与同名处理策略（自动加尾缀 / 每次询问）
- 防火墙首次放行：添加好友弹窗里有「复制放行命令」（UAC 提权的 `netsh advfirewall` 命令），对方或本机在管理员 PowerShell 执行即可

## 本机验证清单（发布前）

1. `gofmt -l .` 无输出、`go vet ./...` / `go tool mygo vet` / `go test ./...` 全绿
2. 把 exe 复制到临时冒烟目录后启动 6–8s，`tasklist` 确认进程存在，`taskkill //F //IM BirdNet.exe` 清理
3. 把 `BirdNet.exe` 复制到长期使用目录后启动，确认 `BirdNetData/identity.json` 与 `BirdNetData/birdnet.db` 出现在 exe 同级 `BirdNetData/`、下载目录为 exe 同级 `downloads/`，且 `%APPDATA%\BirdNet` 没有生成数据
