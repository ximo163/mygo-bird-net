按 issue 修改文档。（本段已按 mygo-bird-net 裁剪。）

- 文档在哪：`docs/` 是 MkDocs 手册（site_name「BirdNet 手册」，导航在
  `mkdocs.yml`），是本仓唯一文档层——兼用户手册与 agent 手册（AGENTS.md 规则一
  指定它为动手前必读，入口 docs/index.md）。README.md 是快速摘要，细节以手册
  为准；同一事实两处表述必须一致。
- 手册是扁平分册形（总览 / 架构 / modules/ 模块分册 / 协议与流程 / 数据存储 /
  构建与部署 / 实现约定 / 测试 / 已知限制与路线），按既有结构一页一主题维护，
  不引入 index/getting-started/features 骨架。
- 需要同步的导航与索引（AGENTS.md 规则二的登记面）：新增页面必须三处登记——
  `mkdocs.yml` 的 nav、`docs/index.md` 的手册导航表、`README.md` 对应章节；
  新模块分册放 `docs/modules/<模块>.md`。
- 写给「会用命令行但不读代码」的人：做什么、为什么、出错怎么办；描述代码
  现在的行为——不确定的去代码里查证，不写计划中的行为。
- 收尾前真跑一遍 `python3 -m mkdocs build --strict`（容器里已有 mkdocs 装配
  ——2026-12-21/22 多个 docs 任务实测成功：2.8s/3.5s 零 ERROR；requirements.txt
  无需安装，直接跑）；零 ERROR 零 nav 警告才算做完。仅当构建真的失败于环境
  缺件时，才退回逐条核对 nav 项与页面文件存在、链接指向的路径真实存在。
- 只改文档，不改代码和配置（mkdocs.yml 与 requirements.txt 属文档层可改；
  mygo.json、go.mod 等不是文档）。
