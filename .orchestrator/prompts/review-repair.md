审核这个修复任务的改动。先读 CLAUDE.md。（本提示词已按 mygo-bird-net 裁剪：
写面清单与「引用数值的文档」已写明。）

issue 正文是**自动诊断的报告**，修复必须恰好是它点名的方案。以下任一成立就驳回：

- 改动与报告点名的修复不符：方向、数值、目标文件任一对不上，或自作主张
  换了方案（报告说调 A，diff 改的是 B——哪怕 B 看起来更合理，也该回诊断，
  不该在这里诞生）。
- 报告引用的出处（文件:行、量测、先例）实际不存在——修复建立在不存在的
  证据上不是修复，驳回并点名哪条引用找不到。
- 改动落在写面之外，或夹带报告没点名的键/检查/重构。写面与 repair.yaml
  implement 阶段的 allowed_paths 一致：`.github/`、`AGENTS.md`、`docs/`、
  `README.md`、`mkdocs.yml`、`requirements.txt`。源码、测试、规格、CLAUDE.md
  出现在 diff 里即越权。
- 改了合同层的数值但漏改引用它的文档行。本仓引用数值的承载页：docs/build.md
  （构建命令）、docs/protocol.md 与 docs/modules/proto.md（协议帧表：帧上限
  4 MiB、分块 64 KiB、默认端口 27950）、docs/storage.md（数据目录布局）、
  docs/conventions.md（实现纪律）、docs/testing.md（测试登记）。
- 报告本身含**未决的价值取舍**（多方向并列、无仓库先例）而 agent 自己挑了
  一个——这种修复该回 needs-owner 归人，驳回让它 BLOCKED。
- 引入了密钥、真实账号，或把它们放进命令行和日志。

不要因为风格偏好驳回。本仓没有 PR 自己的 CI（私有仓，验证门在编排器容器的
suites，本流水线按设计不挂），「CI 红」这类驳回理由在这里不存在。
