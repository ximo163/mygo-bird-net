# 构建与部署

## 依赖

- **Go 1.27+**——mygo 通过 go tool 机制自带构建器（`go tool mygo`）
- Android 构建：Android Studio / NDK（本机未装则跳过）

## 日常开发

```bash
go build -o BirdNet.exe .    # 输出到项目根目录（推荐）
go run .                     # 直接运行
```

> 带图标构建需先跑一次完整打包（见下）让 mygo 生成图标资源（.syso）。

## 静态检查与测试

```bash
gofmt -l .                   # 格式检查
go vet ./...                 # 标准 vet
go tool mygo vet ./...       # mygo 框架的额外检查
go test ./...                # 全部测试
```

## 完整打包（Windows）

```bash
go tool mygo build           # 产物在 build/<平台>/ 下，带图标嵌入
```

- 图标来自 `mygo.json` 的 `icon: icon/icon.png`（1024×1024，由 `tools/mkicon` 生成——裁掉 AI 生成水印后缩放）
- Android 权限在 `mygo.json` 的 `android.permissions`：CAMERA / INTERNET / ACCESS_NETWORK_STATE / ACCESS_WIFI_STATE

!!! danger "构建会清空 build/ 输出目录"

    `go tool mygo build` 重建时清空 `build/<平台>/`——数据不要放在那里。构建完成后把 exe 复制到项目根目录（根目录已列入 .gitignore）：

    ```bash
    cp build/windows-amd64/BirdNet.exe ./BirdNet.exe
    ```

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

- 「设置」里可改设备名与监听端口（默认 27950，被占用自动换随机端口）
- 防火墙首次放行：添加好友弹窗里有「复制放行命令」（UAC 提权的 `netsh advfirewall` 命令），对方或本机在管理员 PowerShell 执行即可

## 本机验证清单（发布前）

1. `gofmt -l .` 无输出、`go vet` / `mygo vet` / `go test ./...` 全绿
2. 根目录 exe 冒烟：启动 6–8s，`tasklist` 确认进程存在，`taskkill //F //IM BirdNet.exe` 清理
3. 确认数据落在 exe 所在文件夹（identity.json / contacts.json / history / downloads）
