给 issue 指定的模块补「现在的行为」的测试（现状测试）。（本段已按 mygo-bird-net
裁剪：测试位置、框架先例、issue 指定方式都写明了。）

- 测试放哪、用什么框架：与被测代码**同包**的 `*_test.go`。标准库 testing、表驱动，
  不引 mock/testify。两套既有模式照先例抄：
  - 核心层（internal/chat、internal/identity、internal/cryptoenvelope）用
    **真实 TLS 回环**——两个 Hub 经 127.0.0.1 互连跑真协议，先例
    internal/chat/hub_test.go（不需要任何外部服务）；
  - 视图层（internal/app 单包）用 **ui.NewTester headless** 渲染断言，先例
    internal/app/main_test.go、internal/app/main_focus_test.go、
    internal/app/main_qr_test.go、internal/app/data_dir_test.go。
- issue 怎么指定模块和函数：正文点名包路径 + 函数/类型（如「internal/chat 的
  Hub.SendFile」「internal/app/ui_chat.go 的 msgRow」）。动手前按 AGENTS.md 规则一
  读对应手册分册（docs/modules/<模块>.md、docs/testing.md 的既有登记）。
- 这是给已经能用的代码补保底测试，不是先写失败的测试：每条测试断言的都是
  代码今天的行为，必须在现有代码上通过。
- 断言要具体：输入是什么、输出和副作用是什么，一条条写清楚。「不报错」
  「不崩溃」不算断言——把被测函数改坏，你的测试必须失败。
- 覆盖 issue 列出的函数和它们的主要分支；跑不通、和你的理解不一致的行为，
  按代码实际行为写测试（现状测试不判断对错），并在最后的消息里列出来，
  让人决定要不要开 issue，不要自己修。
- 在库测试现状（2026-12-22 实测）：`go test ./...` 全绿。动手前先跑
  该包测试记基线——判定「你的新测试绿」即可；若基线本身有在库红，
  在库红不是你的，新增失败才是问题。
- 只能新增测试文件（*_test.go）和测试数据（testdata/），不改任何其他文件。
  例外：当 issue 的需求有意改变某条旧行为时，可以从旧测试里删掉断言该旧行为的
  部分（这条测试还在，照常通过），并把新行为写进一条新测试；不要就地改写
  旧断言，也不要整条删掉旧测试。
