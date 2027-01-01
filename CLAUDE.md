# CLAUDE.md

给本仓库所有 coding agent 的说明，由 ./dev.sh init-repo 生成、2026-12-20 按仓填写。
各节由人维护（流水线里已保护，agent 不能改）。写清楚的地方 agent 不用猜，写错的地方
agent 会一直错下去。**AGENTS.md 是本仓对一切 AI 助手的强制约定，与本文档同读。**

## 项目结构

- 仓根 `main.go` —— 薄入口，只调 `internal/app.Run()`，错误统一 `log.Fatal`；
  main 包只 import `internal/app`，不碰任何领域包。
- `internal/app` —— 界面层单包（全部 UI 职责，包内平铺，不开 UI 子包）：
  `app.go` 状态容器、`actions.go` 用户动作、`ui_main.go` / `ui_chat.go` /
  `ui_modals.go` 视图、`ui_kit.go` 调色板与通用组件、`icons.go` 图标集、
  `data_dir.go` 数据目录（Windows exe 同级硬规则）、`instance*.go` 单实例锁。
  测试 `main_test.go` 等（ui.NewTester headless）。
- `internal/chat` —— 核心层（业务核心，不依赖 UI）：`hub.go`（Hub：监听/拨号/
  同意/会话/收发）、`store.go`（Store：SQLite 单库 birdnet.db，
  modernc.org/sqlite 纯 Go 无 cgo）、`group.go` 群聊、`share.go` 按需分享、
  `relay.go` 中继接线、`xfer.go`（断点续传）、`migrate.go`（schema 迁移）、
  `legacy.go`（旧 JSON 一次性导入）。
- `internal/proto` —— 传输帧定义与编解码（TLS 上的一行 JSON）。
- `internal/identity` —— ed25519 密钥、自签证书、指纹、设备名，及应用层加密的
  X25519 长期密钥与签名预密钥（identity.json）。
- `internal/cryptoenvelope` —— 应用层密文信封（TLS 之上第二层加密：X25519
  协商 + AES-256-GCM 信封 + Ed25519 签名握手；离线 ECIES 与群密钥信封同包）。
- `internal/relay` —— 中继服务端：TLS 服务、邮箱/能力认证、密文队列
  （TTL/配额/限流）。
- `internal/relayclient` —— 中继客户端：SPKI pin 钉扎、注册/认证、提交/轮询/
  ACK、断线退避（chat 的依赖）。
- `internal/sharemark` —— 「原地链接」分享的文件夹标记：Windows 补 desktop.ini
  图标与属性位，非 Windows 只维护账本；不依赖任何本仓上层包。
- `cmd/birdnet-relay` —— 独立中继进程（控制台程序，不在 GUI 进程内）。
- `docs/` —— MkDocs 手册（唯一文档层，兼用户手册与 agent 手册，AGENTS.md 规则一
  必读；导航 `mkdocs.yml`）。`README.md` 是快速摘要。
- `tools/mkicon` —— 一次性图标裁剪工具；`icon/` 应用图标。
- `tools/e2e` —— 三端互通测试的剧本（Windows / macOS / 安卓真实应用互发消息与文件，
  经 `.github/workflows/cross-platform.yml` 运行，见 `docs/testing.md`）。它按界面文字和
  按钮 key 定位，改这些时一起改。仓根 `automation_e2e.go` 只在 `e2e` 标签下编译。
- `plans/` —— 实施计划归档；`build/` —— mygo 构建产物（重建清空，不入库）。
- `mygo.json` —— 应用配置（名称/标识/图标/Android minSdk 与权限）。

新代码归位、建包判据、命名与测试纪律见 AGENTS.md「仓库结构与开发规范」节。动手前
按 AGENTS.md 规则一读 `docs/` 对应分册（任务类型→必读分册的对照表在
AGENTS.md）；架构总览与线程模型见 `docs/architecture.md`。

**UI 参照项目**：本应用的 UI 就是参照官方示例 **mygo-music**（调色板系统、
SVG 网格图标、组件动画、隐藏标题栏自绘顶栏、布局结构；README「UI 标准遵循
官方 mygo-music 示例实践」即指此）。流水线任务容器里它经编排器
`reference_repos` 自动落在 **`/work/refs/mygo-music/`**（只读、不进提交）——
写 UI/动画/组件前先看它怎么做的，照它的形状写；它的仓库布局（薄 main.go +
internal/app 单包 + 领域包）即本仓现行布局。详见 AGENTS.md 规则一的
「UI 参照项目」节。

## 怎么编译和测试

    go build ./...            # 纯 Go 无 cgo，Linux 容器可编译（接线时已验证）
    go vet ./...
    go test ./...             # 不依赖任何外部服务：SQLite 纯 Go、集成测试
                              # 是 TLS 回环（127.0.0.1 互连）、视图测试 headless
    go tool mygo vet          # mygo 框架 vet（依赖经 go.mod tool 指令自带）。
                              # ⚠️ 参数是「app 目录」不是包模式：mygo vet ./...
                              # 把 ./... 当目录 chdir——Linux 上确定性失败
                              # （issue #3），Windows 上「能跑」是 chdir 平台
                              # 怪癖（吞错、等效当前目录），不是正确用法。

正式产物用 `go tool mygo build`（Windows 上 = `build.cmd`：带图标、无控制台窗口，
产物在 `build/windows-amd64/`，**重建会清空该目录**——要保留数据先把 exe 复制到
长期目录再运行）；Android 用 `go tool mygo build android`（需 Android SDK/NDK，
minSdk 与权限见 `mygo.json`）。普通 `go build` 的 exe 无图标且带控制台，属正常。

## 代码生成

无构建期代码生成。两处生成物：

- `go tool mygo build` 临时生成 `.syso`（Windows 图标/资源），**用完即删、不入库**
  （.gitignore 已防御性排除）——不要把 syso 提交进来。
- `icon/icon.png` 由 `go run ./tools/mkicon <输入.png>` 一次性裁剪生成；换应用
  图标才需要，平时 `icon/` 不动。
- `internal/app/icons.go` 是手绘的 24 点网格 SVG 图标集，直接手改，没有生成器。

## 依赖

标准库优先。**官方或使用广泛的组件可以引入**（2026-12-11 所有者定的跨仓标准）：
判据＝官方出品、或社区广泛使用且积极维护；解决的是标准库不覆盖的真问题才引，
能标准库自写的不为省几行代码引依赖。引入时在收尾消息点名：依赖、版本、为什么、
放弃的备选。`go.mod`/`go.sum` 不在任务拒绝面，但也不在自动合并白名单——
依赖变更的 PR 停人工合并，由人把最后一眼。

## 约定

- **AGENTS.md 四条规则全部适用**，其中两条是硬红线：规则一（动手前读 docs/ 手册
  分册，不凭通用经验猜 immediate-mode UI / 线程模型 / 传输协议行为）与规则四
  （Windows 数据必须围绕 exe 同级：`BirdNetData/` + `downloads/` 布局，
  **禁止 `%APPDATA%`**，`internal/app/data_dir.go` 相关改动不得违背）。
- 视图层纪律（docs/conventions.md 六条）：视图代码里禁止系统调用（本机 IP 走缓存
  + 后台刷新，不逐帧执行）；输入框用稳定 key；拖放事件防重；动画照
  `internal/app/ui_kit.go` 先例（AnimateColor / AnimatePose+Snappy / reveal）；
  Hub 回调在 goroutine 上，界面一律 `a.update(fn)` 切回主线程。
- 测试风格：标准库 testing、表驱动，不引 mock/testify。核心层用真实 TLS 回环
  （internal/chat/hub_test.go 先例）；视图层用 ui.NewTester headless
  （internal/app/main_test.go 先例）。
- 提交信息：首行 `type: 中文简述`（feat / fix / refactor / docs / test / chore）。
  编排器流水线下提交、推送、PR 都归编排器管——agent 只做改动本身，不要自己
  `git commit`（AGENTS.md 规则三的「写完自动提交」是交互会话场景，流水线里不适用）。

## 文档

本仓**有用户文档层**：`docs/` 是 MkDocs 手册（「BirdNet 手册」），同时是 agent
手册（AGENTS.md 规则一指定它为动手前必读）。README.md 是快速摘要，细节以手册
为准。什么改动更新什么页（全表见 AGENTS.md 规则二）：

| 改了什么 | 同步更新 |
|---|---|
| 用户可见的功能行为 | `docs/index.md` 功能特性列表 + `README.md` 同段 + 相关流程页（`docs/protocol.md`、`docs/storage.md` 等） |
| 子系统职责、接口、行为 | 对应模块分册 `docs/modules/<模块>.md`（架构契约页＝`docs/architecture.md` + modules/） |
| 协议帧（加/改字段语义） | `docs/protocol.md` + `docs/modules/proto.md` 两处帧表；兼容性写入 `docs/roadmap.md` |
| 新增测试 | `docs/testing.md` 登记 |
| 新增模块 | `docs/modules/<模块>.md` 新分册 + `mkdocs.yml` nav + `docs/index.md` 导航表 + `README.md` 三处登记 |
| 取舍、已知限制 | `docs/roadmap.md` |

风格：写给会用命令行但不读代码的人——先给结论和命令，再给解释；描述现状不写
计划。**agent 容器有 mkdocs 装配**（编排器基础镜像自带，PR #27 的任务实测
`mkdocs build --strict` 2.8s 成功，2026-12-21 核实）——文档任务收尾前真跑一遍
`python -m mkdocs build --strict`（或 `mkdocs build --strict`），零 ERROR 零
nav 警告才算做完；本地无 requirements.txt 依赖时退回人工核对 nav 与链接。
