# 构建与部署

## 依赖

- **Go 1.27+**——mygo 通过 go tool 机制自带构建器（`go tool mygo`）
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

    项目处于测试阶段：**直接在 `build\windows-amd64\` 里使用 exe，不复制到代码根目录**。
    数据目录跟着 exe 走（即 `build\windows-amd64\` 里的 identity/contacts/history/downloads）。

    `go tool mygo build` 每次重建会**清空**该目录——联系人、聊天记录、身份随之丢失。
    测试阶段接受这个代价；将来转正式使用时，把数据迁到不被构建清空的目录即可
    （例如发布版的 exe 所在目录，代码无需改动——数据目录逻辑是「exe 所在文件夹」）。

产物校验方法（可选）：解析 PE 头确认 `Subsystem = 2`（GUI），文件约 14 MB（含图标资源）：

```python
import struct
data = open('build/windows-amd64/BirdNet.exe','rb').read()
pe = struct.unpack_from('<I', data, 0x3c)[0]
subsys = struct.unpack_from('<H', data, pe+24+68)[0]
print(subsys)   # 2=GUI（无命令行窗口），3=console
```

## 静态检查与测试

```bash
gofmt -l .                   # 格式检查
go vet ./...                 # 标准 vet
go tool mygo vet ./...       # mygo 框架的额外检查
go test ./...                # 全部测试
```

## `go tool mygo build` 产物说明

- `build/windows-amd64/BirdNet.exe`：主程序（图标 + GUI 子系统 + 版本信息），测试阶段直接在此目录使用
- `build/windows-amd64/birdnet-setup-*.exe`：NSIS 安装器（分发用）
- 图标来自 `mygo.json` 的 `icon: icon/icon.png`（1024×1024，由 `tools/mkicon` 生成——裁掉 AI 生成水印后缩放）
- Android 权限在 `mygo.json` 的 `android.permissions`：CAMERA / INTERNET / ACCESS_NETWORK_STATE / ACCESS_WIFI_STATE

!!! warning "构建会清空 build/ 输出目录"

    `go tool mygo build` 重建时清空 `build/<平台>/`——exe 与其旁边的数据
    （identity/contacts/history/downloads）都会被删掉重建。测试阶段接受此代价
    （见上节约定）；正式使用时再迁到不被构建清空的目录。

## Android

```bash
go tool mygo build android   # 产物在 build/ 下
```

需先安装 Android Studio / NDK；`mygo.json` 已配置 `minSdk: 26` 与所需权限。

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

1. `gofmt -l .` 无输出、`go vet` / `mygo vet` / `go test ./...` 全绿
2. 根目录 exe 冒烟：启动 6–8s，`tasklist` 确认进程存在，`taskkill //F //IM BirdNet.exe` 清理
3. 确认数据落在 exe 所在文件夹（identity.json / contacts.json / history / downloads）
