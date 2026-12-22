审核 implement 的改动。（本段已按 mygo-bird-net 细化。）

- 对照 issue 审：要求的事做了吗？做对了吗？有没有要求之外的改动？
- 明显的 bug、漏掉的边界情况、关键路径没有测试覆盖：驳回，理由写清楚
  指到文件和行，让下一次尝试不用猜。
- 本仓必须驳回的情况（对照 AGENTS.md 与 docs/conventions.md）：
  - 违反 AGENTS.md 四条规则之一：明显没读手册分册就写的错形；功能变了
    文档没同步（docs/index.md 特性列表、docs/testing.md 测试登记、协议帧
    变了 docs/protocol.md + docs/modules/proto.md 没动、新模块没登记
    mkdocs.yml nav 与 docs/index.md 导航表）；碰了 Windows 数据目录硬规则
    （internal/app/data_dir.go 与 cmd/birdnet-relay/data_dir.go 的 exe 同级
    BirdNetData/ + downloads/ 布局被偏离）。
  - 视图代码里出现系统调用（conventions 第一条：net.Interfaces 类调用必须
    走缓存，不许逐帧执行）。
  - Hub 回调里直接改 UI 状态而没走 a.update / win.Update 切回主线程
    （线程模型，见 docs/conventions.md）。
  - 越权改动：.github/、go.mod、go.sum、CLAUDE.md、AGENTS.md（受保护面）
    或新依赖出现在 diff 里。
  - 测试判定：改动包新增了失败（在库既有红不算，改动引入的红算——
    对照 issue 正文与 CLAUDE.md 的「不新增红」口径）。
- 用户可见行为改了，手册页没有在同一改动里同步：驳回——缺这一步等于把
  「文档和代码对不上」留给用户去撞。
- 命名、注释这类小问题不值得驳回一次尝试：通过，意见留在评论里。
