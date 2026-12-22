# issue #49 成稿：.orchestrator/prompts 迁移残留更正（视图层表述、测试先例、在库红基线注）

> **这份文件是什么**：issue #49（结构重构验收审计 1/3：.orchestrator/prompts 残留
> 迁移前的 main 包引用）的交付成稿。`.orchestrator/` 在 protected 清单内，agent
> 不能直写——按 issue「改哪里」节的明示（「按 #29 先例（成稿经 PR #46 人工落库）
> 走同一流程，成稿即可，不要求自动合并」），成稿落在这里并贴进 PR 描述，
> **由人亲手落到 `.orchestrator/`**。
>
> 应用方式二选一：附录 A 补丁在仓根 `git apply`（对 master 28e8631 `--check` 通过，
> 且已在干净副本上验证逐字节复现本稿），或按下述逐条对照手改；附录 B 是**范围外
> 顺带发现**，供人裁决、可与 A 一起 apply 也可丢弃。
> **应用完成后删除本文件**——它是交接载体，不是归档。

## 成稿核对过的事实（仓内实测，2026-12-22）

- `ls internal/app/*_test.go`：main_test.go、main_focus_test.go、main_qr_test.go、
  data_dir_test.go 均在 `internal/app/`（另有 layout/relay_ui/share_ui 三个测试）；
  仓根 main 包无任何 `*_test.go`。
- `ui_chat.go` 在 `internal/app/ui_chat.go`；仓根 main.go 是薄入口（只调
  `internal/app.Run()`），不含任何视图文件。
- `go test ./...` 全绿 exit 0（cmd/birdnet-relay、internal/app、internal/chat、
  cryptoenvelope、identity、relay、relayclient、sharemark 全 ok——接线时
  2026-12-20 密文中继 WIP 的在库红已转绿）。
- data_dir.go 现存两份同名实现：`internal/app/data_dir.go`（Windows exe 同级
  BirdNetData/ + Android 应用专属目录）与 `cmd/birdnet-relay/data_dir.go`
  （中继侧同一 exe 同级 BirdNetData/ 规则，其文件头注释自承「与 Windows 客户端
  同一硬性布局规则」）——裸 `data_dir.go` 因此确有歧义，implement/review
  两处补全路径后语义与现状一致（两份实现都不得违背该规则）。

## 逐条成稿（旧文 → 新文）

### 1. characterize.md（issue 证据 1、2、3 主靶）

**1a. 视图层表述与测试先例（证据 1）**，第 9-10 行：

旧：
```
  - 视图层（main 包）用 **ui.NewTester headless** 渲染断言，先例 main_test.go、
    main_focus_test.go、main_qr_test.go、data_dir_test.go。
```
新：
```
  - 视图层（internal/app 单包）用 **ui.NewTester headless** 渲染断言，先例
    internal/app/main_test.go、internal/app/main_focus_test.go、
    internal/app/main_qr_test.go、internal/app/data_dir_test.go。
```

**1b. ui_chat.go 引用补包路径（证据 2）**，第 12 行：

旧：`「main 包 ui_chat.go 的 msgRow」`
新：`「internal/app/ui_chat.go 的 msgRow」`

**1c. 在库红基线注改写（证据 3）**，第 21-23 行：

旧：
```
- 注意在库测试现状（2026-12-20）：main 的 internal/chat、internal/cryptoenvelope、
  internal/identity 在库测试红（密文中继 WIP）。你补测试的包若在其中，先跑
  该包测试记基线——判定「你的新测试绿」即可，在库红不是你的；新增失败才是问题。
```
新：
```
- 在库测试现状（2026-12-22 实测）：`go test ./...` 全绿。动手前先跑
  该包测试记基线——判定「你的新测试绿」即可；若基线本身有在库红，
  在库红不是你的，新增失败才是问题。
```

（按 issue「基线纪律可保留但措辞不得再陈述『在库红』为事实」：基线对比纪律
原样保留，「在库红」降级为条件句，不再陈述为现状。）

### 2. implement.md（证据 4 裸文件名 + 同文件在库红注）

**2a. data_dir.go 补全路径（证据 4）**，第 11 行：

旧：`布局的位置——data_dir.go 相关改动不得违背。`
新：`布局的位置——internal/app/data_dir.go 与 cmd/birdnet-relay/data_dir.go 相关改动都不得违背。`

**2b. 在库红注改写**——「go test ./... 全绿当前不可能」与现状直接矛盾，属
issue 怎么算做完第 2 条的纠正范围（同根因：提示词不随仓况更新），第 21-25 行：

旧：
```
  污染提交。测试判定按「不新增红」：
  main 的 internal/chat、internal/cryptoenvelope、internal/identity 在库测试
  红是密文中继 WIP 的现状（go test ./... 全绿当前不可能）——动手前先跑
  `go test ./<你将改的包>/...` 记基线，收尾时同包对比：新增失败是你的问题；
  你新增的测试必须绿。
```
新：
```
  污染提交。测试判定按「不新增红」（在库测试现状 2026-12-22 实测：
  `go test ./...` 全绿）——动手前先跑 `go test ./<你将改的包>/...` 记基线，
  收尾时同包对比：新增失败是你的问题；你新增的测试必须绿。
```

### 3. review.md（证据 4 裸文件名 + 同文件在库红措辞）

**3a. data_dir.go 补全路径（证据 4）**，第 11 行：

旧：`（data_dir.go 的 exe 同级 BirdNetData/ + downloads/ 布局被偏离）。`
新：`（internal/app/data_dir.go 与 cmd/birdnet-relay/data_dir.go 的 exe 同级 BirdNetData/ + downloads/ 布局被偏离）。`

**3b.「WIP 在库红」措辞最小化同步**，第 18 行：「WIP 在库红不算」隐含「存在
WIP 在库红」，与全绿现状不符；改为「在库既有红不算」——纯引用同步，判定逻辑
（既有红不算作者的锅）一字未动。

### 4. plan.md（证据 4 裸文件名），第 4 行

旧：`UI 交互（ui_*.go + actions.go）；`
新：`UI 交互（internal/app 的 ui_*.go + actions.go）；`

### 5. review-characterize.md（怎么算做完第 1 条 grep 命中 + 在库红注）

**5a. 视图层表述**，第 7 行：「视图层（main 包）」→「视图层（internal/app 单包）」。

**5b. 在库红口径注改写**，第 17-19 行：

旧：
```
- 在库红口径（2026-12-20）：main 的 internal/chat、internal/cryptoenvelope、
  internal/identity 在库测试红是 WIP 现状——不算作者的驳回理由；作者改动/
  新增的测试自身必须绿。
```
新：
```
- 在库红口径（在库测试现状 2026-12-22 实测：`go test ./...` 全绿）：在库
  既有红不算作者的驳回理由；作者改动/新增的测试自身必须绿。
```

### 6. acceptance.md（在库红基线注，第 6 行）

此文件不在 issue「缺证证据」逐条清单内，但同一族基线注在此文件同样陈述「在库
测试红（密文中继 WIP）」；怎么算做完第 2 条（「在库红基线注不再陈述与现状矛盾
的事实」）不区分文件，故一并同步——**若评审认为越界可单独裁掉此条**（附录 A
补丁按文件分块，acceptance.md 是第一块，去掉它不影响其余五块 apply）。

旧：
```
- **在库测试现状**：截至接线时（2026-12-20）main 上 internal/chat、internal/cryptoenvelope、internal/identity 的在库测试红（密文中继 WIP）。审计先跑一遍 `go test ./...` 记录基线，再逐条对账——WIP 红不自动等于漏点，……
```
新：
```
- **在库测试现状**：2026-12-22 实测 `go test ./...` 全绿（接线时 2026-12-20 密文中继 WIP 的在库红已转绿）。审计先跑一遍 `go test ./...` 记录基线，再逐条对账——在库红不自动等于漏点，……
```

（「WIP 红不自动等于漏点」→「在库红不自动等于漏点」：去掉了 WIP 限定词，
纪律本身不变；审计本来就要先跑基线再对账，与时态无关。）

## 范围与纪律自检（对照 issue「怎么算做完」）

1. grep `main 包|(^|[^/])main_test\.go|main_focus_test|main_qr_test|data_dir_test`
   在成稿上的命中仅剩 characterize.md 第 10-11 行的四个先例路径——全部带
   `internal/app/` 前缀，命中合规；无任何句子再把 main 包陈述为视图层。
2. 在库红基线注四处（characterize/implement/review-characterize/acceptance）
   全部改写为「2026-12-22 实测全绿」+ 条件化措辞，不再陈述与现状矛盾的事实；
   implement.md 的「go test ./... 全绿当前不可能」句删除。
3. 除上述引用更正外未动提示词任何其他内容——补丁全量见附录 A，可逐行核对：
   纯同步，无提示词逻辑重写。

## 审计指令点名义务：.orchestrator 其余过时引用（范围外，供裁决）

按 #30 审计指令第 6 条「.orchestrator 过时引用必须在收尾消息中被点名」，以下
两处同族过时引用在 prompts/ 之外，**不在本 issue 文件清单内**，未并入附录 A，
附附录 B 补丁供人裁决（不修它就是冻结状态延续，风险是 tests 流水线路由永不
恢复、pipeline:tests 标签成死路由）：

1. `.orchestrator/prompts/research.md:5`：「（注意：main 三包在库红期间不提
   tests 单，见 tests.yaml 头注）」——在库红已转绿，该冻结条件不再成立。
2. `.orchestrator/pipelines/tests.yaml:28-32` 头注「使用条件」段：「三包转绿前
   不要提 pipeline:tests 的单」——同一冻结注，该段自承「转绿后本路由即恢复
   正确语义」，转绿事实已发生，注应兑现。

另有一处**代码注释**同族过时（非 .orchestrator、非提示词，本单无权处理，已按
规则登记 followups）：`cmd/birdnet-relay/data_dir.go` 头注「客户端的 data_dir.go
在 main 包不可复用」——#28 后客户端 data_dir.go 在 internal/app。

## 附录 A：主补丁（六个提示词文件，issue 范围内）

在仓根执行 `git apply`（提取方式：sed -n '/^### PATCH-MAIN$/,/^### END-PATCH-MAIN$/p' 本文件 | sed '1d;$d' > /tmp/p.diff——补丁行无任何前导缩进）：

### PATCH-MAIN
diff --git a/.orchestrator/prompts/acceptance.md b/.orchestrator/prompts/acceptance.md
index e5edee6..46f2fd2 100644
--- a/.orchestrator/prompts/acceptance.md
+++ b/.orchestrator/prompts/acceptance.md
@@ -3,7 +3,7 @@
 ## 本仓的验收面与证据形态
 
 - 产品是双端 GUI（Windows exe / Android APK）。容器里可跑的只读验证：`go build ./...`、`go vet ./...`、`go test ./...`——全部纯 Go（SQLite 用 modernc.org/sqlite 无 cgo、集成测试是 TLS 回环、视图测试 ui.NewTester headless），不需要任何外部服务。GUI 真实渲染与 Android 真机行为容器里验不了：这些面的「落地」判据降级为「代码 + 测试 + 手册」三面证据，真机验收归所有者。
-- **在库测试现状**：截至接线时（2026-12-20）main 上 internal/chat、internal/cryptoenvelope、internal/identity 的在库测试红（密文中继 WIP）。审计先跑一遍 `go test ./...` 记录基线，再逐条对账——WIP 红不自动等于漏点，但需求原句点名的能力必须有它**自己的**绿证据（file:line 或你跑过的命令输出）；拿在库红当任何一条的「落地」证据都是错判。
+- **在库测试现状**：2026-12-22 实测 `go test ./...` 全绿（接线时 2026-12-20 密文中继 WIP 的在库红已转绿）。审计先跑一遍 `go test ./...` 记录基线，再逐条对账——在库红不自动等于漏点，但需求原句点名的能力必须有它**自己的**绿证据（file:line 或你跑过的命令输出）；拿在库红当任何一条的「落地」证据都是错判。
 - **文档在册习惯**（本仓台账，AGENTS.md 规则二的全表）：新功能登记 docs/index.md 功能特性列表 + README.md 对应段 + 相关流程页 + docs/testing.md 测试登记；新模块必须有 docs/modules/<模块>.md 分册 + mkdocs.yml nav + docs/index.md 导航表三处登记；协议帧表在 docs/protocol.md 与 docs/modules/proto.md 两处；取舍与已知限制登记 docs/roadmap.md。
 - **「取舍措辞」grep 的主靶**：docs/roadmap.md（已知限制与路线）、docs/conventions.md（实现纪律）、plans/（实施计划归档）——每一处「尚未接线 / 不可兼得 / 已知限制」都要问「有 issue 号吗」。
 - 什么算仓内证据：file:line；你跑过的只读命令与输出（如 `go test ./internal/chat -run TestSendFile`、grep 手册登记）；手册页条目（AGENTS.md 规则二要求的功能/模块/测试登记）。
diff --git a/.orchestrator/prompts/characterize.md b/.orchestrator/prompts/characterize.md
index 574b427..6edb8e3 100644
--- a/.orchestrator/prompts/characterize.md
+++ b/.orchestrator/prompts/characterize.md
@@ -6,10 +6,11 @@
   - 核心层（internal/chat、internal/identity、internal/cryptoenvelope）用
     **真实 TLS 回环**——两个 Hub 经 127.0.0.1 互连跑真协议，先例
     internal/chat/hub_test.go（不需要任何外部服务）；
-  - 视图层（main 包）用 **ui.NewTester headless** 渲染断言，先例 main_test.go、
-    main_focus_test.go、main_qr_test.go、data_dir_test.go。
+  - 视图层（internal/app 单包）用 **ui.NewTester headless** 渲染断言，先例
+    internal/app/main_test.go、internal/app/main_focus_test.go、
+    internal/app/main_qr_test.go、internal/app/data_dir_test.go。
 - issue 怎么指定模块和函数：正文点名包路径 + 函数/类型（如「internal/chat 的
-  Hub.SendFile」「main 包 ui_chat.go 的 msgRow」）。动手前按 AGENTS.md 规则一
+  Hub.SendFile」「internal/app/ui_chat.go 的 msgRow」）。动手前按 AGENTS.md 规则一
   读对应手册分册（docs/modules/<模块>.md、docs/testing.md 的既有登记）。
 - 这是给已经能用的代码补保底测试，不是先写失败的测试：每条测试断言的都是
   代码今天的行为，必须在现有代码上通过。
@@ -18,9 +19,9 @@
 - 覆盖 issue 列出的函数和它们的主要分支；跑不通、和你的理解不一致的行为，
   按代码实际行为写测试（现状测试不判断对错），并在最后的消息里列出来，
   让人决定要不要开 issue，不要自己修。
-- 注意在库测试现状（2026-12-20）：main 的 internal/chat、internal/cryptoenvelope、
-  internal/identity 在库测试红（密文中继 WIP）。你补测试的包若在其中，先跑
-  该包测试记基线——判定「你的新测试绿」即可，在库红不是你的；新增失败才是问题。
+- 在库测试现状（2026-12-22 实测）：`go test ./...` 全绿。动手前先跑
+  该包测试记基线——判定「你的新测试绿」即可；若基线本身有在库红，
+  在库红不是你的，新增失败才是问题。
 - 只能新增测试文件（*_test.go）和测试数据（testdata/），不改任何其他文件。
   例外：当 issue 的需求有意改变某条旧行为时，可以从旧测试里删掉断言该旧行为的
   部分（这条测试还在，照常通过），并把新行为写进一条新测试；不要就地改写
diff --git a/.orchestrator/prompts/implement.md b/.orchestrator/prompts/implement.md
index 8d469d9..7007702 100644
--- a/.orchestrator/prompts/implement.md
+++ b/.orchestrator/prompts/implement.md
@@ -8,7 +8,8 @@
   受保护——需要依赖时 BLOCKED 说明理由，由人决定）。
 - **AGENTS.md 规则四（Windows 数据目录）是硬性要求**：身份/数据库/锁在 exe 同级
   `BirdNetData/`、下载在 exe 同级 `downloads/`，禁止改用 `%APPDATA%` 或任何偏离
-  布局的位置——data_dir.go 相关改动不得违背。
+  布局的位置——internal/app/data_dir.go 与 cmd/birdnet-relay/data_dir.go
+  相关改动都不得违背。
 - 功能变更的文档同步是交付的一部分（AGENTS.md 规则二）：新功能登记
   docs/index.md 功能特性列表 + README 对应段 + 相关流程页，新增测试登记
   docs/testing.md；新模块新增 docs/modules/<模块>.md 分册并在 mkdocs.yml nav、
@@ -18,10 +19,8 @@
   suites：build、vet、windows、android、blobs）跑一遍，全绿了才算做完。
   windows/android 是双平台打包门（go tool mygo build 交叉编译 exe / 单 ABI
   APK），跑不过＝改动把某端的打包链编坏了；产物落 build/（gitignore），不会
-  污染提交。测试判定按「不新增红」：
-  main 的 internal/chat、internal/cryptoenvelope、internal/identity 在库测试
-  红是密文中继 WIP 的现状（go test ./... 全绿当前不可能）——动手前先跑
-  `go test ./<你将改的包>/...` 记基线，收尾时同包对比：新增失败是你的问题；
-  你新增的测试必须绿。
+  污染提交。测试判定按「不新增红」（在库测试现状 2026-12-22 实测：
+  `go test ./...` 全绿）——动手前先跑 `go test ./<你将改的包>/...` 记基线，
+  收尾时同包对比：新增失败是你的问题；你新增的测试必须绿。
 - 用户可见行为变了（命令、参数、配置、输出、报错），同一改动同步手册页——
   对照 CLAUDE.md「文档」节与 AGENTS.md 规则二。
diff --git a/.orchestrator/prompts/plan.md b/.orchestrator/prompts/plan.md
index e90cd5d..e8dd003 100644
--- a/.orchestrator/prompts/plan.md
+++ b/.orchestrator/prompts/plan.md
@@ -1,7 +1,7 @@
 把 issue 拆成能独立跑的小 issue。（本段已按 mygo-bird-net 细化拆分粒度：
 自然边界是**模块/能力**——协议帧族（internal/proto + internal/chat 一条链）、
 存储面（store.go / xfer.go）、身份与加密（internal/identity、internal/cryptoenvelope）、
-UI 交互（ui_*.go + actions.go）；一个子 issue 是一个可独立验证的行为，每片的
+UI 交互（internal/app 的 ui_*.go + actions.go）；一个子 issue 是一个可独立验证的行为，每片的
 完成标准必须含 AGENTS.md 规则二的文档同步面与 docs/testing.md 测试登记。）
 
 - 每个子 issue 都要能独立验证做完：能写成「要什么、改哪里、怎么算做完」，
diff --git a/.orchestrator/prompts/review-characterize.md b/.orchestrator/prompts/review-characterize.md
index 23d1f68..2362834 100644
--- a/.orchestrator/prompts/review-characterize.md
+++ b/.orchestrator/prompts/review-characterize.md
@@ -4,7 +4,7 @@
   这条测试会失败吗？只是「跑了一遍没报错」的测试算没写。
 - 本仓的模式核对：核心层（internal/chat 等）的测试必须走真实 TLS 回环
   （hub_test.go 先例——两个 Hub 互连跑真协议，不是 mock 桩）；视图层
-  （main 包）用 ui.NewTester headless 断言渲染与交互。用了 mock 框架或
+  （internal/app 单包）用 ui.NewTester headless 断言渲染与交互。用了 mock 框架或
   testify：驳回（本仓不用）。
 - 覆盖够不够：issue 点名的包和函数都测了吗？主要分支（边界输入、错误路径）呢？
   漏了哪个，指名让它补。
@@ -14,6 +14,5 @@
   新行为；就地改写旧断言、或整条删掉旧测试而不补新测试，算没覆盖，驳回。
 - 和代码行为不一致的断言、把疑似 bug 「修」进测试的写法：驳回，说明代码
   实际做什么、断言写的是什么。
-- 在库红口径（2026-12-20）：main 的 internal/chat、internal/cryptoenvelope、
-  internal/identity 在库测试红是 WIP 现状——不算作者的驳回理由；作者改动/
-  新增的测试自身必须绿。
+- 在库红口径（在库测试现状 2026-12-22 实测：`go test ./...` 全绿）：在库
+  既有红不算作者的驳回理由；作者改动/新增的测试自身必须绿。
diff --git a/.orchestrator/prompts/review.md b/.orchestrator/prompts/review.md
index 58f0464..aff9b5b 100644
--- a/.orchestrator/prompts/review.md
+++ b/.orchestrator/prompts/review.md
@@ -8,14 +8,15 @@
     文档没同步（docs/index.md 特性列表、docs/testing.md 测试登记、协议帧
     变了 docs/protocol.md + docs/modules/proto.md 没动、新模块没登记
     mkdocs.yml nav 与 docs/index.md 导航表）；碰了 Windows 数据目录硬规则
-    （data_dir.go 的 exe 同级 BirdNetData/ + downloads/ 布局被偏离）。
+    （internal/app/data_dir.go 与 cmd/birdnet-relay/data_dir.go 的 exe 同级
+    BirdNetData/ + downloads/ 布局被偏离）。
   - 视图代码里出现系统调用（conventions 第一条：net.Interfaces 类调用必须
     走缓存，不许逐帧执行）。
   - Hub 回调里直接改 UI 状态而没走 a.update / win.Update 切回主线程
     （线程模型，见 docs/conventions.md）。
   - 越权改动：.github/、go.mod、go.sum、CLAUDE.md、AGENTS.md（受保护面）
     或新依赖出现在 diff 里。
-  - 测试判定：改动包新增了失败（WIP 在库红不算，改动引入的红算——
+  - 测试判定：改动包新增了失败（在库既有红不算，改动引入的红算——
     对照 issue 正文与 CLAUDE.md 的「不新增红」口径）。
 - 用户可见行为改了，手册页没有在同一改动里同步：驳回——缺这一步等于把
   「文档和代码对不上」留给用户去撞。
### END-PATCH-MAIN

## 附录 B：范围外补丁（research.md + tests.yaml，人裁决后可用可弃）

### PATCH-OPT
diff --git a/.orchestrator/prompts/research.md b/.orchestrator/prompts/research.md
index c0fd4f1..fce3945 100644
--- a/.orchestrator/prompts/research.md
+++ b/.orchestrator/prompts/research.md
@@ -2,7 +2,7 @@
 
 - 粒度是 spec 级：每个子 issue 写齐「要什么、改哪里、怎么算做完」，注明拆自哪个需求，有前置的用依赖串起来（依赖 #N）——agent 拿到就能直接开工。本仓按**模块/能力边界**拆：协议帧族（internal/proto + internal/chat 一条链）、存储面、身份与加密、UI 交互——一个子 issue 是一个可独立验证的行为。
 - 查重查两份材料：issue 正文【现有 open issue】一节自带的清单（立案那一刻的快照，之后新开的不在其中），加上仓内的台账：`plans/`（实施计划归档，如密文中继计划就在这里）、`docs/roadmap.md`（已知限制与路线——已裁定的取舍登记处）、`docs/` 手册（功能特性以 docs/index.md 为准）。
-- 每个子 issue 想清楚该走哪条流水线再写 LABELS: 行，不带就走默认流水线。本仓路由口径：纯文档任务 `pipeline:docs`；给无测试模块补现状测试 `pipeline:tests`（注意：main 三包在库红期间不提 tests 单，见 tests.yaml 头注）；大需求伞 `pipeline:plan`；其余默认。
+- 每个子 issue 想清楚该走哪条流水线再写 LABELS: 行，不带就走默认流水线。本仓路由口径：纯文档任务 `pipeline:docs`；给无测试模块补现状测试 `pipeline:tests`；大需求伞 `pipeline:plan`；其余默认。
 - 有些目录不要碰，拆分时绕开、也不要拆出会碰它们的子任务：`build/`（mygo 构建产物，重建即清空）、`.mygo/`、`icon/`（应用图标资产）、`tmp/`（参考源码，不入库）、`tools/`（除非需求点名）、`CLAUDE.md` / `AGENTS.md` / `.github/`（人维护的契约与模板）、`plans/` 里已归档的计划（只读参考）。
 
 ## 拆分纪律：禁止裸指派
diff --git a/.orchestrator/pipelines/tests.yaml b/.orchestrator/pipelines/tests.yaml
index eb45869..6ac4547 100644
--- a/.orchestrator/pipelines/tests.yaml
+++ b/.orchestrator/pipelines/tests.yaml
@@ -24,11 +24,10 @@ base: master
 # 一律 ci: local，required_checks 不写——本流水线的验证门就是 verify 里的
 # vet + test suites。
 #
-# 使用条件（2026-12-20 接线现状）：main 上 internal/chat、internal/cryptoenvelope、
-# internal/identity 的在库测试红（密文中继 WIP）——verify 的 `go test ./...`
-# expect: pass 会撞在这三个包的在库红上，白烧尝试。三包转绿前不要提
-# pipeline:tests 的单（现單請走默认流水线，测试验收写在 issue 正文里）；
-# 转绿后本路由即恢复正确语义。
+# 使用条件：接线时（2026-12-20）main 上 internal/chat、internal/cryptoenvelope、
+# internal/identity 的在库测试红（密文中继 WIP），期间曾冻结本路由；该冻结
+# 已随在库红转绿解除（2026-12-22 实测 `go test ./...` 全绿）——pipeline:tests
+# 标签恢复正确语义：补现状测试的单正常打这一份。
 
 # 依赖只下载一次：缓存放进按仓库分的卷，agent 和检查容器共用
 # （清空用 ./dev.sh cache-clean）。
### END-PATCH-OPT
