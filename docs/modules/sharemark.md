# internal/sharemark —— 分享文件夹标记

「原地链接」分享（见 [internal/chat · share.go](share.md)）直接以原路径为源，用户需要在资源管理器里**一眼认出「这个文件夹正在被分享」**。本包负责这个标记：Windows 上往文件夹的 `desktop.ini` 补一行 `IconResource`（指向本程序图标），Explorer 给文件夹换自定义图标；非 Windows 平台没有 Explorer 属性位，只维护账本（应用内「直链共享中」徽章的唯一依据）。

纯算法 + 文件系统操作的小包：无网络、无 TLS、无数据库——持久化经 `Journal` 接口交给调用方（`chat.Store` 用 `share_marks` 表实现），因此依赖方向保持 chat → sharemark，不倒挂。

!!! warning "两条不可破坏的约定"
    1. **journal-first**：先记账、后动文件。原始内容与属性**先**写入 journal，然后才碰 `desktop.ini`——进程在两步之间崩溃时账一定在（Unmark 可恢复或删除）；反过来「记了账但没来得及动文件」是无害的（恢复 = 原样写回同一份内容）。
    2. **绝不碰用户自定义**：原文里已有 `IconResource`（任意小节、任意大小写）说明用户自己配过图标——文件一个字节都不动，但记账照记（取消时原样写回）。UTF-16BE 编码无法安全合并时同样不碰文件，报错交调用方。

## API（全部无状态，账在 Journal 里）

| API | 说明 |
|---|---|
| `Mark(dir, j, iconPath)` | 打一次标记。已有账（目录已在分享中）→ 只引用计数 +1，不动文件；首次 → 读现有 `desktop.ini` 的内容与属性存账 → `iconPath == ""`（非 Windows 平台）只记账即返回 → 否则补写 `IconResource` 行并设属性、通知 shell。**写标记失败即回滚**：删账 + 尽力把文件恢复原状，错误原样返回 |
| `Unmark(dir, j)` | 取消一次引用：`refs > 1` 只减一；归零时恢复——账里 `original` 非 nil 写回原内容与属性，为 nil（`desktop.ini` 是 BirdNet 创建的）删除该文件（用户后来自己删过也算恢复完成）；最后删账 + 通知 shell。**没有账时报错**——重复取消/账本丢失是状态不一致，不能静默吞掉 |
| `Journal`（接口） | `LoadMark(path) (original, attrs, refs, ok)` / `SaveMark(path, original, attrs, refs)` / `DropMark(path)`。`original == nil` 表示「BirdNet 动手前没有这个文件」；`refs` 是同一目录被几个分享同时引用的计数 |
| `chat.Store` 实现 | `share_marks` 表：`path` 主键 + `original` BLOB + `attrs` + `refs`——表由 v1→v2 迁移建出（v2 起存在），阶段 5 起真正读写 |

标记是 **cosmetic**——只帮用户识别，不参与任何访问控制（分享的授权在 [share.go](share.md) 的请求核验里）。失败也不得静默：`Mark` 的错误返回给 `CreateShare` 包成 `*ShareMarkError`，界面弹「仍要继续吗」、用户明确同意后带 `allowMarkFail=true` 重试——这是唯一允许的「失败后继续」路径。

## desktop.ini 合并规则（mergeIconLine）

| 原文情况 | 处理 |
|---|---|
| 已含 `IconResource`（任意小节） | **原文不动**（不覆盖用户自定义），但记账 |
| 已有 `[.ShellClassInfo]` 小节 | 在小节头之后插入 `IconResource=<iconPath>,0` |
| 没有小节 | 按原文的行尾风格在末尾追加小节头 + 该行 |
| UTF-16LE（`FF FE` BOM，Windows 本地化注释的常见编码） | 按原编码解码、合并、再编码写回；损坏的 UTF-16LE（奇数字节）报错 |
| UTF-16BE（`FE FF` BOM） | **报错、文件不动**：无法在本包里安全处理，交调用方提示 |

## 平台文件

- `attrs_windows.go`：`getFileAttrs` / `setFileAttrs` 走 `golang.org/x/sys/windows`（`GetFileAttributes` / `SetFileAttributes`，调用方读-改-写保留其它位）；`notifyShell` 经 shell32 的 `NewLazySystemDLL` 调 `SHChangeNotify(SHCNE_ASSOCCHANGED, SHCNF_FLUSH)` 通知 Explorer 刷新图标关联——该函数在 x/sys v0.50.0 未导出（已核对），按名字取
- `attrs_other.go`：非 Windows 全部空实现，调用方给 `Mark` 传空 `iconPath` → 只记账、`desktop.ini` 不会被碰——引用计数与恢复语义跨平台一致

Windows 属性位（数值直接写在包内，中性平台代码不引 x/sys）：`desktop.ini` 设**系统 + 隐藏**（Explorer 才会应用它）；目录设**只读位**——对目录它只表示「已自定义」，不影响内容读写。**目录的只读位不随 Unmark 撤销**：它只是自定义标志，撤掉反而可能影响用户自己的其它自定义（壁纸、模板等）。

## 测试

`internal/sharemark/sharemark_test.go`：表驱动 + `t.TempDir()`，用语义与 `share_marks` 表一致的内存账本 `memJournal`；合并/恢复逻辑全平台执行（attrs 在非 Windows 是空实现，不影响内容断言），**Linux 上全量可跑**。逐条登记见[测试](../testing.md)。
