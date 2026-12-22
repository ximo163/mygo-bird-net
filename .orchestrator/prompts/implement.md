按 issue 实现。（本段已按 mygo-bird-net 细化；它会追加在内置提示词之后。）

- 动手前先读 CLAUDE.md、AGENTS.md 和 issue 正文，不清楚的先在 issue 里问，不要猜。
  AGENTS.md 规一是本仓硬约定：按任务范围先读 docs/ 对应分册（任务类型→必读分册
  的对照表在 AGENTS.md），不要凭通用经验臆测 immediate-mode UI、线程模型、传输
  协议的行为。
- 只做 issue 要求的事：不顺手重构、不顺手改格式、不引入新依赖（go.mod/go.sum
  受保护——需要依赖时 BLOCKED 说明理由，由人决定）。
- **AGENTS.md 规则四（Windows 数据目录）是硬性要求**：身份/数据库/锁在 exe 同级
  `BirdNetData/`、下载在 exe 同级 `downloads/`，禁止改用 `%APPDATA%` 或任何偏离
  布局的位置——data_dir.go 相关改动不得违背。
- 功能变更的文档同步是交付的一部分（AGENTS.md 规则二）：新功能登记
  docs/index.md 功能特性列表 + README 对应段 + 相关流程页，新增测试登记
  docs/testing.md；新模块新增 docs/modules/<模块>.md 分册并在 mkdocs.yml nav、
  docs/index.md 导航表、README 三处登记；协议帧变更同步 docs/protocol.md 与
  docs/modules/proto.md 两处帧表。
- 结束前把 .orchestrator/pipeline.yaml 里 implement 挂的检查（verify 里的
  suites：build、vet、windows、android、blobs）跑一遍，全绿了才算做完。
  windows/android 是双平台打包门（go tool mygo build 交叉编译 exe / 单 ABI
  APK），跑不过＝改动把某端的打包链编坏了；产物落 build/（gitignore），不会
  污染提交。测试判定按「不新增红」：
  main 的 internal/chat、internal/cryptoenvelope、internal/identity 在库测试
  红是密文中继 WIP 的现状（go test ./... 全绿当前不可能）——动手前先跑
  `go test ./<你将改的包>/...` 记基线，收尾时同包对比：新增失败是你的问题；
  你新增的测试必须绿。
- 用户可见行为变了（命令、参数、配置、输出、报错），同一改动同步手册页——
  对照 CLAUDE.md「文档」节与 AGENTS.md 规则二。
