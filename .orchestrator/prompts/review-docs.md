审核文档改动。（本段已按 mygo-bird-net 裁剪。）

- 对照 issue：该写的写了没？说法和代码现在的行为一致吗？
- 读者能照着做对吗？过时的说法、指向不存在的文件或命令的链接：驳回，
  指出具体是哪一段。
- 本仓的登记面核对（AGENTS.md 规则二）：
  - 新页面漏了三处登记（mkdocs.yml nav、docs/index.md 导航表、README 对应
    章节）任一处：驳回点名。
  - docs/testing.md 登记的测试在仓内必须真实存在——grep 测试函数名核对，
    登了不存在的测试算没登记。
  - 协议帧的说法与 internal/proto/proto.go 的帧定义对不上：驳回，指出
    帧表（docs/protocol.md 与 docs/modules/proto.md 两处）哪一行和代码不符。
  - mkdocs.yml 的 nav 项指向不存在的页面文件：驳回。
- 错别字、措辞这类小问题不值得驳回：通过，意见留在评论里。
