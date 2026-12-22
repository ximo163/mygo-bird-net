# issue #29 成稿：AGENTS.md「仓库结构与开发规范」节 + CLAUDE.md「项目结构」节重写

> **这份文件是什么**：issue #29（仓库结构重构 2/3：开发规范立法）的交付成稿。
> CLAUDE.md 与 AGENTS.md 在 `pipeline.yaml` 与 `docs.yaml` 的 protected 清单内
> （「人填好、人来改」「同 CLAUDE.md，人维护」），agent 不能直接写这两个文件——
> 按 issue 验收第 4 条的通道，成稿落在这里并贴进 PR 描述，**由人亲手落到两文件**。
>
> 应用方式二选一：文末附录补丁在仓根 `git apply`（对 e818e79 `--check` 通过，
> 且已在干净副本上验证逐字节复现本稿），或按下述块状对照手改。
> **应用完成后删除本文件**——它是交接载体，不是归档。

## 改动一：AGENTS.md 新增「仓库结构与开发规范」节

插入位置：`## 规则四` 节之后、`## 交付自检清单` 之前。整节成稿如下：

```markdown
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
```

## 改动二：AGENTS.md 规则一「UI 参照项目」第二枚 bullet 改写

issue 第 5 要点：「结构重组参照它的仓库布局」从指令改写为已完成的现状描述。新 bullet 全文：

```markdown
- 流水线任务环境里它经编排器 `reference_repos` 自动落在 **`/work/refs/mygo-music/`**（只读，永远不进提交）：写 UI/动画/组件前先看它怎么做的，照它的形状写；它的仓库布局（薄 main.go + internal/app 单包 + 领域包）就是本仓现行布局——issue #28 迁移已完成对齐，规范见下文「仓库结构与开发规范」节。
```

（旧句尾巴是「结构重组参照它的仓库布局（薄 main.go + internal/app 单包 + 领域包）。」）

## 改动三：CLAUDE.md「项目结构」节整节重写

旧节（`根目录 *.go` 平铺描述 + 四个 internal 包，cryptoenvelope 还写着 WIP）整节
替换为下稿——即仓内现行布局：

```markdown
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
```

## 改动四：CLAUDE.md 其余四处过时引用补 `internal/app/` 前缀

| 节 | 旧 | 新 |
|---|---|---|
| 代码生成 | `` `icons.go` 是手绘的 24 点网格 SVG 图标集 `` | `` `internal/app/icons.go` 是手绘的 24 点网格 SVG 图标集 `` |
| 约定（规则四条） | `` `data_dir.go` 相关改动不得违背 `` | `` `internal/app/data_dir.go` 相关改动不得违背 `` |
| 约定（视图层纪律条） | 动画照 `ui_kit.go` 先例 | 动画照 `internal/app/ui_kit.go` 先例 |
| 约定（测试风格条） | `（main_test.go 先例）` | `（internal/app/main_test.go 先例）` |

「怎么编译和测试」节的 `go tool mygo vet` 警告（参数是 app 目录）不需改：app
目录仍是仓根（薄 main.go 在仓根），语义未变。「文档」节的 mkdocs 装配说法按
issue 要求保持原样。

## 顺手项（可选，不在 #29 命题内，采纳与否由人定）

AGENTS.md 规则一任务类型表里的 `docs/modules/main.md` 自 #28 起已更名
`docs/modules/app.md`（`mkdocs.yml` nav 现为 `modules/app.md`），该行链接指向
不存在的页面。一行修正：

- 旧（现 AGENTS.md :21）：`……+ docs/modules/main.md |`
- 新：`……+ docs/modules/app.md |`

## 与 issue 验收对照

1. `grep -n '仓库结构与开发规范' AGENTS.md` 命中——改动一落库后有两处（新节
   标题 + 改动二的交叉引用）。
2. `grep -n 'internal/app' CLAUDE.md` 命中——改动三落库后 8 处起；「根目录
   `*.go`」平铺描述已删。
3. 两份文件相互一致、与实际布局一致——成稿事实底座逐条对过仓：
   `ls internal/`＝app/chat/cryptoenvelope/identity/proto/relay/relayclient/
   sharemark 八包；`ls internal/app/` 19 文件与 bullet 一致；`internal/app`
   导出面 grep 仅 `Run()`（app.go:561）与 `DefaultPort`（app.go:37）；平台分
   文件三组 `instance_*` / `disk_*` / `attrs_*` 均带 `//go:build` tag；哨兵
   断言在 `internal/chat/share.go:227`；`TestRestartReconnectAfterRename` 在
   `internal/chat/hub_test.go:658` 且带「根因守卫」注释；措辞与
   `docs/architecture.md`、`docs/modules/*.md`、README「目录结构」对齐——文档
   层 #28 已同步，本任务不重复改。
4. 「测试现状（2026-12-20 接线时记录…届时删除本段）」整段——master 2b95e43
   （2026-12-22，人工提交）已删，本稿无需再动，该验收项当前即满足。

## 附：git apply 补丁（对 e818e79 验证可干净应用）

本文件不能直接 `git apply`——先从下方 diff 补丁块剪出内容存成补丁文件（从
`--- a/AGENTS.md` 起到块尾），再在仓根 `git apply <补丁文件>`。已在干净副本上
验证：应用后两文件逐字节等于本稿各块；`git apply --check` 对仓当前 HEAD 通过。

```diff
--- a/AGENTS.md
+++ b/AGENTS.md
@@ -34,7 +34,7 @@
 
 **UI 参照项目（mygo-music）**：本应用的 UI 就是参照官方示例 [mygo-music](https://github.com/egoist/mygo-music) 做的——调色板系统、SVG 网格图标、组件动画（悬停/按压/入场）、隐藏标题栏自绘顶栏、布局结构全部以它为先例（README「UI 标准遵循官方 mygo-music 示例实践」即指此）。
 
-- 流水线任务环境里它经编排器 `reference_repos` 自动落在 **`/work/refs/mygo-music/`**（只读，永远不进提交）：写 UI/动画/组件前先看它怎么做的，照它的形状写；结构重组参照它的仓库布局（薄 main.go + internal/app 单包 + 领域包）。
+- 流水线任务环境里它经编排器 `reference_repos` 自动落在 **`/work/refs/mygo-music/`**（只读，永远不进提交）：写 UI/动画/组件前先看它怎么做的，照它的形状写；它的仓库布局（薄 main.go + internal/app 单包 + 领域包）就是本仓现行布局——issue #28 迁移已完成对齐，规范见下文「仓库结构与开发规范」节。
 - 本地开发环境没有该目录时，克隆一份参考：`git clone https://github.com/egoist/mygo-music`。
 - 它是**资料来源，不是改动范围**：不要照它的结构评判本仓的既有代码，也不要在它的语境里写本仓的改动。它的 AGENTS.md 里「测试纪律」（什么值得测/不值得测、`ui.NewTester` 用法、`-count=5` 防抖）对本仓同样适用，值得照读。
 
@@ -135,6 +135,57 @@
 
 ---
 
+## 仓库结构与开发规范
+
+2026-12 结构迁移（issue #28：界面层迁入 internal/app）后，本仓布局定型为
+**仓根薄 `main.go` + `internal/app` 界面单包 + `internal/<领域>` 领域包**——
+即官方示例 mygo-music 的仓库形状。新代码按本节归位，拿不准就照先例写。
+
+### 新代码放哪
+
+- **UI 层（视图/动作/界面状态）一律进 `internal/app` 单包**——文件平铺在
+  包内是官方认可形状（mygo-music 即此形状），不要再开 UI 子包，更不要为 UI
+  单独造 `pkg/`。
+- **能脱离 UI 独立测试的领域逻辑进 `internal/<领域>/`**——先例：`chat` /
+  `identity` / `proto` / `cryptoenvelope` / `relay` / `relayclient` /
+  `sharemark`。
+- **独立可执行程序进 `cmd/<名字>/`**——先例 `cmd/birdnet-relay`（中继服务，
+  控制台程序）：后台服务不塞进 GUI 进程。
+- **开发用脚本进 `scripts/`**——需要时才建，不强造（本仓暂无此目录）。
+- **一次性工具进 `tools/`**——先例 `tools/mkicon`。
+
+### 什么时候建新包
+
+只有**能脱离 UI 独立测试的领域能力**才配建 `internal/` 新包。为切而切、
+迫使符号大面积导出的拆分禁止——反例教训：`ui_kit.go`、`icons.go` 与
+`application` 状态容器同包耦合是**正常形状**，不为它们开包；`internal/app`
+至今除 `Run()` / `DefaultPort` 外全部未导出，单包平铺正是符号保持包内私有的原因。
+
+### 命名约定
+
+- 包名一律小写单词（`app`、`chat`、`relayclient`……），不造驼峰目录。
+- 平台差异走成对分文件 + build tag：`_windows.go` 配 `_unix.go` 或
+  `_other.go`——先例 `internal/app/instance_*`（单实例锁）、
+  `internal/chat/disk_*`（空间预检）、`internal/sharemark/attrs_*`
+  （Explorer 属性位）。
+- UI 文件用 `ui_<窗格>.go` 前缀：`ui_main.go` / `ui_chat.go` / `ui_modals.go`
+  是窗格视图，`ui_kit.go` 是调色板与通用组件。
+- 实现接口的包挂零成本哨兵断言 `var _ Iface = (*T)(nil)`——先例
+  `internal/chat/share.go`（`var _ sharemark.Journal = (*Store)(nil)`）。
+
+### 测试纪律
+
+照 mygo-music 的「测试纪律」执行（规则一已声明其适用），本仓落地为：
+
+- **只测真的会坏的行为**：输入驱动的行为、不依赖视图的逻辑、刚修的回归——
+  回归测试的注释写明当初坏在哪（先例 `TestRestartReconnectAfterRename`）。
+- **不测**：文案列表、默认值、框架本身（mygo 的动画/弹簧这类）、依赖墙钟的相位。
+- 核心层用真实 TLS 回环（`internal/chat/hub_test.go` 先例），不引 mock 框架；
+  视图层用 `ui.NewTester` headless（`internal/app/main_test.go` 先例）。
+- 新 UI 测试提交前先 `-count=5` 跑过防抖；flaky 测试修或删，不 retry。
+
+---
+
 ## 交付自检清单
 
 每次功能改动交付前逐项确认：
--- a/CLAUDE.md
+++ b/CLAUDE.md
@@ -6,31 +6,46 @@
 
 ## 项目结构
 
-- 根目录 `*.go` —— main 包（界面层）：`app.go` 状态容器、`actions.go` 用户动作、
-  `ui_main.go` / `ui_chat.go` / `ui_modals.go` 视图、`ui_kit.go` 调色板与通用组件、
-  `icons.go` 图标集、`data_dir.go` 数据目录、`instance*.go` 单实例锁。测试
-  `main_test.go` 等（ui.NewTester headless）。
-- `internal/chat` —— 核心层：`hub.go`（Hub：监听/拨号/同意/会话/收发）、`store.go`
-  （Store：SQLite 单库 birdnet.db，modernc.org/sqlite 纯 Go 无 cgo）、`xfer.go`
-  （断点续传）、`legacy.go`（旧 JSON 一次性导入）。
+- 仓根 `main.go` —— 薄入口，只调 `internal/app.Run()`，错误统一 `log.Fatal`；
+  main 包只 import `internal/app`，不碰任何领域包。
+- `internal/app` —— 界面层单包（全部 UI 职责，包内平铺，不开 UI 子包）：
+  `app.go` 状态容器、`actions.go` 用户动作、`ui_main.go` / `ui_chat.go` /
+  `ui_modals.go` 视图、`ui_kit.go` 调色板与通用组件、`icons.go` 图标集、
+  `data_dir.go` 数据目录（Windows exe 同级硬规则）、`instance*.go` 单实例锁。
+  测试 `main_test.go` 等（ui.NewTester headless）。
+- `internal/chat` —— 核心层（业务核心，不依赖 UI）：`hub.go`（Hub：监听/拨号/
+  同意/会话/收发）、`store.go`（Store：SQLite 单库 birdnet.db，
+  modernc.org/sqlite 纯 Go 无 cgo）、`group.go` 群聊、`share.go` 按需分享、
+  `relay.go` 中继接线、`xfer.go`（断点续传）、`migrate.go`（schema 迁移）、
+  `legacy.go`（旧 JSON 一次性导入）。
 - `internal/proto` —— 传输帧定义与编解码（TLS 上的一行 JSON）。
-- `internal/identity` —— ed25519 密钥、自签证书、指纹、设备名。
-- `internal/cryptoenvelope` —— 密文中继（WIP，计划见 `plans/`）。
+- `internal/identity` —— ed25519 密钥、自签证书、指纹、设备名，及应用层加密的
+  X25519 长期密钥与签名预密钥（identity.json）。
+- `internal/cryptoenvelope` —— 应用层密文信封（TLS 之上第二层加密：X25519
+  协商 + AES-256-GCM 信封 + Ed25519 签名握手；离线 ECIES 与群密钥信封同包）。
+- `internal/relay` —— 中继服务端：TLS 服务、邮箱/能力认证、密文队列
+  （TTL/配额/限流）。
+- `internal/relayclient` —— 中继客户端：SPKI pin 钉扎、注册/认证、提交/轮询/
+  ACK、断线退避（chat 的依赖）。
+- `internal/sharemark` —— 「原地链接」分享的文件夹标记：Windows 补 desktop.ini
+  图标与属性位，非 Windows 只维护账本；不依赖任何本仓上层包。
+- `cmd/birdnet-relay` —— 独立中继进程（控制台程序，不在 GUI 进程内）。
 - `docs/` —— MkDocs 手册（唯一文档层，兼用户手册与 agent 手册，AGENTS.md 规则一
   必读；导航 `mkdocs.yml`）。`README.md` 是快速摘要。
 - `tools/mkicon` —— 一次性图标裁剪工具；`icon/` 应用图标。
 - `plans/` —— 实施计划归档；`build/` —— mygo 构建产物（重建清空，不入库）。
 - `mygo.json` —— 应用配置（名称/标识/图标/Android minSdk 与权限）。
 
-动手前按 AGENTS.md 规则一读 `docs/` 对应分册（任务类型→必读分册的对照表在
+新代码归位、建包判据、命名与测试纪律见 AGENTS.md「仓库结构与开发规范」节。动手前
+按 AGENTS.md 规则一读 `docs/` 对应分册（任务类型→必读分册的对照表在
 AGENTS.md）；架构总览与线程模型见 `docs/architecture.md`。
 
 **UI 参照项目**：本应用的 UI 就是参照官方示例 **mygo-music**（调色板系统、
 SVG 网格图标、组件动画、隐藏标题栏自绘顶栏、布局结构；README「UI 标准遵循
 官方 mygo-music 示例实践」即指此）。流水线任务容器里它经编排器
 `reference_repos` 自动落在 **`/work/refs/mygo-music/`**（只读、不进提交）——
-写 UI/动画/组件前先看它怎么做的，照它的形状写；结构问题参照它的仓库布局
-（薄 main.go + internal/app 单包 + 领域包）。详见 AGENTS.md 规则一的
+写 UI/动画/组件前先看它怎么做的，照它的形状写；它的仓库布局（薄 main.go +
+internal/app 单包 + 领域包）即本仓现行布局。详见 AGENTS.md 规则一的
 「UI 参照项目」节。
 
 ## 怎么编译和测试
@@ -58,7 +73,7 @@
   （.gitignore 已防御性排除）——不要把 syso 提交进来。
 - `icon/icon.png` 由 `go run ./tools/mkicon <输入.png>` 一次性裁剪生成；换应用
   图标才需要，平时 `icon/` 不动。
-- `icons.go` 是手绘的 24 点网格 SVG 图标集，直接手改，没有生成器。
+- `internal/app/icons.go` 是手绘的 24 点网格 SVG 图标集，直接手改，没有生成器。
 
 ## 依赖
 
@@ -73,14 +88,14 @@
 - **AGENTS.md 四条规则全部适用**，其中两条是硬红线：规则一（动手前读 docs/ 手册
   分册，不凭通用经验猜 immediate-mode UI / 线程模型 / 传输协议行为）与规则四
   （Windows 数据必须围绕 exe 同级：`BirdNetData/` + `downloads/` 布局，
-  **禁止 `%APPDATA%`**，`data_dir.go` 相关改动不得违背）。
+  **禁止 `%APPDATA%`**，`internal/app/data_dir.go` 相关改动不得违背）。
 - 视图层纪律（docs/conventions.md 六条）：视图代码里禁止系统调用（本机 IP 走缓存
-  + 后台刷新，不逐帧执行）；输入框用稳定 key；拖放事件防重；动画照 `ui_kit.go`
-  先例（AnimateColor / AnimatePose+Snappy / reveal）；Hub 回调在 goroutine 上，
-  界面一律 `a.update(fn)` 切回主线程。
+  + 后台刷新，不逐帧执行）；输入框用稳定 key；拖放事件防重；动画照
+  `internal/app/ui_kit.go` 先例（AnimateColor / AnimatePose+Snappy / reveal）；
+  Hub 回调在 goroutine 上，界面一律 `a.update(fn)` 切回主线程。
 - 测试风格：标准库 testing、表驱动，不引 mock/testify。核心层用真实 TLS 回环
   （internal/chat/hub_test.go 先例）；视图层用 ui.NewTester headless
-  （main_test.go 先例）。
+  （internal/app/main_test.go 先例）。
 - 提交信息：首行 `type: 中文简述`（feat / fix / refactor / docs / test / chore）。
   编排器流水线下提交、推送、PR 都归编排器管——agent 只做改动本身，不要自己
   `git commit`（AGENTS.md 规则三的「写完自动提交」是交互会话场景，流水线里不适用）。
```
