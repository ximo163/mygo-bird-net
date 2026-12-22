# AGENTS.md — BirdNet 项目协作约定

本文件是本项目对所有 AI 编码助手 / 代理的强制约定。**任何任务开始前必须遵守以下四条规则**，不得以“改动小”“时间紧”为由跳过。

---

## 规则一：动手前先读取 handbook

> **动手前先读取 handbook**

在修改任何代码、配置或文档之前，必须先阅读项目手册（handbook），确认现状、约定与既有设计，再动手。

**handbook 入口与导航：**

- 入口：[`docs/index.md`](docs/index.md)（MkDocs 站点「BirdNet 手册」），导航配置见 [`mkdocs.yml`](mkdocs.yml)
- 快速摘要可看 [`README.md`](README.md)，但**细节以 handbook 为准**
- 按任务类型读取对应分册：

| 任务范围 | 必读文档 |
|---|---|
| UI / 视图 / 交互 / 动画 | `docs/conventions.md`（六条纪律：immediate-mode 五条 + 存储层一条）+ `docs/modules/app.md` |
| 协议 / 连接 / 收发 / 传输 | `docs/protocol.md` + `docs/modules/proto.md` + `docs/modules/chat.md` |
| 身份 / 加密 / 设备名 | `docs/modules/identity.md` |
| 存储 / 数据目录 / 持久化 | `docs/storage.md` |
| 构建 / 打包 / 部署 | `docs/build.md` |
| 测试 | `docs/testing.md` |
| 已知限制与取舍 | `docs/roadmap.md` |

**要求：**

1. 先读与本次任务相关的分册，必要时顺着文档内的链接继续读，直到理解现有实现与设计意图。
2. 文档与代码冲突时，以**代码现状 + 文档中的踩坑结论**为准，并在交付时指出该冲突。
3. 不要凭通用经验臆测项目行为（尤其是 immediate-mode UI、线程模型、传输协议细节）。

**UI 参照项目（mygo-music）**：本应用的 UI 就是参照官方示例 [mygo-music](https://github.com/egoist/mygo-music) 做的——调色板系统、SVG 网格图标、组件动画（悬停/按压/入场）、隐藏标题栏自绘顶栏、布局结构全部以它为先例（README「UI 标准遵循官方 mygo-music 示例实践」即指此）。

- 流水线任务环境里它经编排器 `reference_repos` 自动落在 **`/work/refs/mygo-music/`**（只读，永远不进提交）：写 UI/动画/组件前先看它怎么做的，照它的形状写；它的仓库布局（薄 main.go + internal/app 单包 + 领域包）就是本仓现行布局——issue #28 迁移已完成对齐，规范见下文「仓库结构与开发规范」节。
- 本地开发环境没有该目录时，克隆一份参考：`git clone https://github.com/egoist/mygo-music`。
- 它是**资料来源，不是改动范围**：不要照它的结构评判本仓的既有代码，也不要在它的语境里写本仓的改动。它的 AGENTS.md 里「测试纪律」（什么值得测/不值得测、`ui.NewTester` 用法、`-count=5` 防抖）对本仓同样适用，值得照读。

---

## 规则二：功能变更必须同步更新文档

> **修改功能时需要同步更新文档，如果新增功能就新增对应的功能说明，新增模块也要新增对应的模块**

代码改完不算完成，**文档同步是交付的一部分**。具体要求：

### 1. 修改已有功能

同步更新手册中对应的描述段落，至少覆盖：

- `docs/index.md` / `README.md` 的「功能特性」列表
- 相关流程 / 协议章节（如 `docs/protocol.md`、`docs/storage.md`）
- 对应模块分册 `docs/modules/*.md` 的职责、函数表与行为说明
- `docs/testing.md` 中该功能的测试覆盖条目

避免同一事实在多处表述不一致。

### 2. 新增功能

在手册中**新增对应的功能说明**，不能只改代码：

- 在 `docs/index.md` 与 `README.md` 的「功能特性」中加入条目
- 在相关流程 / 协议 / 存储文档中补上行为、帧字段或落盘格式说明
- 在 `docs/testing.md` 中登记新增测试及其覆盖点
- 若改变了用户可配置项，同步 `docs/build.md` / `README.md` 的运行说明

### 3. 新增模块

新建 `docs/modules/<模块>.md` 分册，并完成登记：

- 在 `mkdocs.yml` 的 `nav` 中加入该分册
- 在 `docs/index.md` 的「手册导航」表中加入链接
- 在 `README.md` 的「目录结构」与「模块详解」中补充
- 在 `docs/architecture.md` 的分层图 / 依赖方向中体现（若影响架构）

### 4. 协议变更（加帧、改字段、改语义）

必须同时更新 `docs/protocol.md` 与 `docs/modules/proto.md` 的帧表和字段说明；涉及兼容性的，写入 `docs/roadmap.md` 的已知限制。

### 5. 踩坑与约定

新发现的、跨会话有价值的实现纪律，沉淀到 `docs/conventions.md`，不要只留在提交信息或对话里。

---

## 规则三：写完自动提交（不需要再问）

> **任务写完后自动 commit，不要停下来问「要我提交吗」**

一次任务（代码 + 文档 + 测试）做完即视为交付完成，**直接提交到本地 git 仓库**，无需征求同意。

**提交前必须满足：**

1. `gofmt -l .` 无输出；`go test ./...` 全绿；`go vet ./...` 无输出（**纯文档改动可跳过**这三项，但需确认没有夹带代码变更）。
2. 文档同步已完成（规则二）——不允许“先提交代码、文档下次补”。
3. `git status --short` 里没有不该入库的东西（`build/` 产物、`identity.json`、`birdnet.db*`、`instance.lock`、`downloads/`、`legacy-backup/` 等用户数据；旧版 `contacts.json` / `history/` / `transfers.json` 同理）。

**提交要求：**

1. 只提交到**本地仓库**，**不 push、不建 PR**（本项目无远程协作流程，除非用户明确要求）。
2. 一次任务一个提交；多个不相关的改动不混在一个提交里。
3. 提交信息沿用现有风格：首行 `type: 中文简述`（`feat` / `fix` / `refactor` / `docs` / `test` / `chore`），正文用 bullet 说明「根因 / 改法 / 影响面 / 测试」。
4. 提交后用 `git status --short` 确认工作区干净，并在回复里给出**提交哈希 + 首行摘要 + 改动文件数**。

**例外（此时不提交，先报告）：**

- 测试或 vet 未通过、问题未定位；
- 改动只是半成品、需要用户决策（方案未定）；
- 用户明确说了「先别提交」。

> 提交并不代表“能直接跑”：测试阶段仍需 `go tool mygo build` 重建 exe 才能验证实际行为。

---

## 规则四：Windows 数据必须围绕 exe 放在固定目录

> **这是用户的硬性要求，任何改动都不得违背。**

- Windows 下，正在运行的 exe 所在目录固定采用以下布局：

  ```text
  <exe 所在目录>/
  ├── BirdNet.exe
  ├── BirdNetData/       # identity.json、birdnet.db（含 WAL / SHM）、instance.lock
  └── downloads/         # 接收的文件 / 文件夹
  ```

- 身份、数据库和锁文件必须放在 exe 同级的 `BirdNetData/`；下载文件必须继续放在 exe 同级的 `downloads/`，不得收进 `BirdNetData/`。
- **禁止**把 Windows 数据目录改为 `%APPDATA%\BirdNet`、`os.UserConfigDir()` 或任何偏离上述布局的位置；也不得自动搬迁到这些位置。
- Android 仍使用应用专属目录。
- `go tool mygo build` 会清空 `build/windows-amd64/`；需要保留聊天数据时，先把 `BirdNet.exe` 复制到准备长期使用的目录，再运行，数据会按上述布局落在该 exe 旁边。
- 不得以“重建会丢数据”“WAL 不适合网盘”等理由推翻本规则；若 exe 放在网盘同步目录，必须提示风险，但目录位置仍由用户决定。

---

## 仓库结构与开发规范

2026-12 结构迁移（issue #28：界面层迁入 internal/app）后，本仓布局定型为
**仓根薄 `main.go` + `internal/app` 界面单包 + `internal/<领域>` 领域包**——
即官方示例 mygo-music 的仓库形状。新代码按本节归位，拿不准就照先例写。

### 新代码放哪

- **UI 层（视图/动作/界面状态）一律进 `internal/app` 单包**——文件平铺在
  包内是官方认可形状（mygo-music 即此形状），不要再开 UI 子包，更不要为 UI
  单独造 `pkg/`。
- **能脱离 UI 独立测试的领域逻辑进 `internal/<领域>/`**——先例：`chat` /
  `identity` / `proto` / `cryptoenvelope` / `relay` / `relayclient` /
  `sharemark`。
- **独立可执行程序进 `cmd/<名字>/`**——先例 `cmd/birdnet-relay`（中继服务，
  控制台程序）：后台服务不塞进 GUI 进程。
- **开发用脚本进 `scripts/`**——需要时才建，不强造（本仓暂无此目录）。
- **一次性工具进 `tools/`**——先例 `tools/mkicon`。

### 什么时候建新包

只有**能脱离 UI 独立测试的领域能力**才配建 `internal/` 新包。为切而切、
迫使符号大面积导出的拆分禁止——反例教训：`ui_kit.go`、`icons.go` 与
`application` 状态容器同包耦合是**正常形状**，不为它们开包；`internal/app`
至今除 `Run()` / `DefaultPort` 外全部未导出，单包平铺正是符号保持包内私有的原因。

### 命名约定

- 包名一律小写单词（`app`、`chat`、`relayclient`……），不造驼峰目录。
- 平台差异走成对分文件 + build tag：`_windows.go` 配 `_unix.go` 或
  `_other.go`——先例 `internal/app/instance_*`（单实例锁）、
  `internal/chat/disk_*`（空间预检）、`internal/sharemark/attrs_*`
  （Explorer 属性位）。
- UI 文件用 `ui_<窗格>.go` 前缀：`ui_main.go` / `ui_chat.go` / `ui_modals.go`
  是窗格视图，`ui_kit.go` 是调色板与通用组件。
- 实现接口的包挂零成本哨兵断言 `var _ Iface = (*T)(nil)`——先例
  `internal/chat/share.go`（`var _ sharemark.Journal = (*Store)(nil)`）。

### 测试纪律

照 mygo-music 的「测试纪律」执行（规则一已声明其适用），本仓落地为：

- **只测真的会坏的行为**：输入驱动的行为、不依赖视图的逻辑、刚修的回归——
  回归测试的注释写明当初坏在哪（先例 `TestRestartReconnectAfterRename`）。
- **不测**：文案列表、默认值、框架本身（mygo 的动画/弹簧这类）、依赖墙钟的相位。
- 核心层用真实 TLS 回环（`internal/chat/hub_test.go` 先例），不引 mock 框架；
  视图层用 `ui.NewTester` headless（`internal/app/main_test.go` 先例）。
- 新 UI 测试提交前先 `-count=5` 跑过防抖；flaky 测试修或删，不 retry。

---

## 交付自检清单

每次功能改动交付前逐项确认：

- [ ] 动手前读过 handbook 中相关分册
- [ ] 文档已按规则二同步（功能说明 / 模块分册 / 协议帧表 / 测试清单 / 导航登记）
- [ ] `gofmt` 已执行，`go test ./...` 通过，`go vet ./...` 无输出
- [ ] 已按规则三自动提交，`git status --short` 为空，回复中给出提交哈希
- [ ] 需要发布时，用 `go tool mygo build`（或 `build.cmd`）重建 `build/windows-amd64/` 产物并校验 GUI 子系统
- [ ] Windows 已确认身份/数据库/锁位于 exe 同级 `BirdNetData/`、下载位于 exe 同级 `downloads/`，未使用或迁移到 `%APPDATA%`

> 测试阶段构建产物位于 `build/windows-amd64/`。Windows 数据必须放在 exe 同级目录，而重建会清空该构建目录；若要保留数据，先把 `BirdNet.exe` 复制到准备长期使用的目录再运行，**不要覆盖正在运行或已保存数据的 exe**。同一数据目录有单实例锁，别同时启动两个实例。
