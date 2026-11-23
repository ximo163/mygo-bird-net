# AGENTS.md — BirdNet 项目协作约定

本文件是本项目对所有 AI 编码助手 / 代理的强制约定。**任何任务开始前必须遵守以下三条规则**，不得以“改动小”“时间紧”为由跳过。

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
| UI / 视图 / 交互 / 动画 | `docs/conventions.md`（六条纪律：immediate-mode 五条 + 存储层一条）+ `docs/modules/main.md` |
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

## 交付自检清单

每次功能改动交付前逐项确认：

- [ ] 动手前读过 handbook 中相关分册
- [ ] 文档已按规则二同步（功能说明 / 模块分册 / 协议帧表 / 测试清单 / 导航登记）
- [ ] `gofmt` 已执行，`go test ./...` 通过，`go vet ./...` 无输出
- [ ] 已按规则三自动提交，`git status --short` 为空，回复中给出提交哈希
- [ ] 需要发布时，用 `go tool mygo build`（或 `build.cmd`）重建 `build/windows-amd64/` 产物并校验 GUI 子系统

> 测试阶段约定：直接在 `build/windows-amd64/` 里使用 exe，不复制到代码根目录；重建会清空该目录，但聊天数据已存放在 `%APPDATA%\BirdNet`，**不会丢失**。同一数据目录有单实例锁，别同时启动两个实例。
