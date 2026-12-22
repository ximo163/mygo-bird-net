# BirdNet Signal 级 E2EE 与 SQLCipher 整库加密计划

## Context

当前 BirdNet 的网络传输使用 TLS 1.2+，但应用层消息、文件名、文件夹结构、已读回执和续传状态仍是明文 `Frame`；SQLite 也直接保存消息正文和路径。因此它属于“P2P + TLS 直连加密”，不是 Signal 级应用层 E2EE，也不能防止直接读取数据库恢复聊天内容。

用户要求：

- 实现 Signal 级 E2EE（X3DH 类密钥协商 + Double Ratchet 前向保密/后泄露恢复）。
- 本地 SQLite 使用 **SQLCipher 整库加密**，包括数据库页、索引和 WAL。
- 仅支持新的 E2EE 协议，不静默降级到 TLS-only。
- 同一 IP、端口出现新指纹时停止自动重连并弹窗重新确认，不继承旧好友关系。
- Windows 数据仍放在 exe 同级 `BirdNetData/`，下载仍放 exe 同级 `downloads/`。
- Android 的 NDK 由用户准备好后再开发。
- 当前只草拟计划，不下载依赖、不安装工具链、不修改项目。

目标交付：新协议两端互为唯一支持版本；网络捕获看不到业务明文；数据库文件直接打开无法得到明文；重启、乱序、重放、身份变更和续传均有明确且可验证的行为。

## 重要选型结论

### E2EE

不直接照搬某个未审计的 Signal Go 示例。可用的现代候选 `github.com/usegoodkey/pqc-ratchet/go` 提供 X3DH + Double Ratchet，但它是后量子重新设计，**不与 Signal 线格式兼容，未经独立审计，v0 API/wire 不稳定**。旧 `mutecomm` 不是 Signal 库；`mutecomm/go-sqlcipher` 才是 SQLCipher 驱动。

推荐优先复用成熟 ratchet 内核，避免直接写整套 Double Ratchet：

- 首选 `status-im/doubleratchet`（MIT），固定提交并 fork/vendor 审查。它实现 Double Ratchet，但最后提交仍在 2019 年、无 `go.mod`，状态接口也未提供原子 state + skipped-keys 持久化，需要 BirdNet 做版本化序列化和事务适配。
- BirdNet 自己实现范围受控的 X3DH/prekey 管理：复用现有 Ed25519 身份作为用户可见指纹锚点，X25519 身份密钥、签名预密钥和一次性预密钥。
- 内核算法保持 X25519 DH ratchet + HMAC-SHA256/HKDF-SHA256 链推进；AEAD 使用 ChaCha20-Poly1305（或 AES-256-GCM，固定版本不允许协商降级）。
- 预密钥消息、普通消息、乱序/重复消息处理、skipped message keys 有上限；状态版本化并事务持久化；不声称与 Signal 客户端互通，也不把“自研/适配”描述成已经审计。
- `github.com/usegoodkey/pqc-ratchet/go` 是活跃的 X3DH + Double Ratchet 候选，但属于后量子重新设计，**不与 Signal 线格式兼容，未经独立审计，v0 API/wire 不稳定**；不作为首选，除非用户明确要 PQ 协议。

必须参考 Signal 官方 X3DH、Double Ratchet、PQXDH 规范，并补独立测试向量。若用户要求“与 Signal App 互通”，此计划不适用，需要完整 libsignal 线格式、身份/预密钥服务器和海量兼容工作。

### SQLCipher

采用 `github.com/mutecomm/go-sqlcipher/v4 v4.4.2` 作为首个验证候选：

- 基于 `mattn/go-sqlite3` 和 SQLCipher 4.4.2，整库页面加密、支持 WAL。
- 需要 cgo，因此 Windows 与 Android 都必须使用 C 工具链。
- **维护风险高**：驱动最后代码提交在 2020 年，内置 SQLCipher 4.4.2、LibTomCrypt 也较旧；正式采用前必须完成漏洞审查、交叉编译和独立加密数据库验证，必要时固定 fork。
- 不再使用 `modernc.org/sqlite` 作为运行驱动；可暂时保留用于迁移明文旧库，迁移完成后从生产依赖移除。
- 使用原始 32 字节随机 DEK，经 `_pragma_key=x'<64 hex>'` 传入，避免用户口令 KDF 成为数据库密钥。DEK 由 Windows Credential Manager/DPAPI 包装；Android 等 NDK 就绪后用 Keystore 包装。
- 应用已依赖 mygo 的 `mygo.Secrets`，Windows 后端是 Credential Manager（DPAPI），可直接封装，不需要重复实现 DPAPI。

不要用 `modernc.org/sqlite` 自定义 VFS 冒充 SQLCipher：VFS 层 codec 难以正确处理 WAL frame/checksum，页面 codec 必须位于 SQLite pager 层。如果 go-sqlcipher 审查不通过，再评估 pinned `modernc` fork 接 pager codec；这属于更大的分叉维护工作，不在本次最小方案内。

## 推荐实施阶段

### 阶段 0：锁定依赖与威胁模型（未执行）

1. 固定并审查 SQLCipher 驱动版本、CVE 和 WAL 行为；确认 SQLCipher 4.4.2 是否满足安全要求，否则固定维护 fork。
2. 固定 E2EE 规范和算法版本；新增 `docs/security.md`，明确保护网络内容、数据库静态内容、不保护已解锁进程、根设备、下载明文文件和 TCP 元数据。
3. 更新 `AGENTS.md`：禁止 TLS-only 降级、禁止明文落新消息、禁止记录密钥/明文帧；SQLCipher 连接必须提供密钥。
4. 明确验收口径：Signal 级指前向保密 + 后泄露恢复 + 预密钥协商，不承诺 Signal App 互操作、抗国家级流量分析或防已失陷设备。

### 阶段 1：身份绑定与协议版本（先修当前缺口）

涉及 `internal/identity/identity.go`、`internal/chat/hub.go`、`internal/proto/proto.go`：

- 服务端从 `tls.ConnectionState().PeerCertificates[0]` 计算已验证 FP，要求 `hello.FP == verifiedFP`；出站同样显式绑定。
- 服务端 TLS 必须启用 `ClientAuth: RequireAnyClientCert`，确保没有客户端证书的连接在握手阶段就被拒绝；当前 `TLSConfig` 的 `isServer` 参数尚未实现该行为。
- 校验证书有效期、Ed25519 公钥类型和证书链外的身份绑定；`expectFP` 为空只表示“尚无可信参考”，不表示跳过客户端证书要求。
- 所有 `PairRequest.FP`、session key、联系人 FP 均来自证书公钥，不接受未绑定的 hello 字符串。
- 新增 `hello.protocolVersion`、`hello.e2eeSuite`、身份公钥/签名预密钥材料；只接受唯一受支持版本。
- 缺少 E2EE 能力、套件不符、握手/解密/认证失败一律关闭连接，不降级。
- 手动 IP 直连取消“可选指纹 = 默认信任”；显示待验证状态，用户核对安全码/指纹后才建立 E2EE 会话。
- 自动重连遇到证书 FP 与联系人不同：新增 `OnIdentityChanged`，不自动同意、不替换联系人，UI 弹“新设备/身份变更”确认。

### 阶段 2：本地密钥保护与 SQLCipher Store

涉及 `internal/app/app.go`、`internal/chat/store.go`、`internal/chat/legacy.go`、新增 `internal/securestore`：

- 首次启动生成 32 字节随机 DEK，通过 `mygo.Secrets` 按稳定数据目录/实例 ID 保存包装密钥；Android 后补 Keystore。
- `identity.json` 长期私钥改为 AEAD 信封，由 DEK 加密；仅在 `ErrNotExist` 时生成新身份，其他读取错误必须报错。
- 新库直接以 SQLCipher 打开，设置 page size、WAL、`busy_timeout`、`foreign_keys`、`synchronous`；连接池每条连接都注入 key。
- schema 版本提升：新增 `e2ee_identities`、`e2ee_prekeys`、`e2ee_sessions`、`e2ee_pending`；消息增加 `crypto_version`、`ciphertext`、`e2ee_state`、发送者/设备元数据。
- 旧明文库迁移：锁定单实例 → 用旧驱动只读打开/校验 → 在同一受保护数据目录内通过 SQLite backup 导出到临时明文库 → 立即用 SQLCipher `ATTACH` + `sqlcipher_export()` 导入新库 → 完整性校验 → 原子替换 → 安全清理临时明文文件和 WAL。临时库绝不能放系统 Temp；失败保留旧库并报错。
- `History` 继续返回可读 `Msg`；新增消息保存密文，UI 不接触密钥。`AppendMsg` 等写 API 改为返回错误，避免“已发送但静默落库失败”。

### 阶段 3：X3DH 预密钥与 Double Ratchet

新增 `internal/e2ee`，接口只暴露加密/解密和会话状态，不暴露 root key/chain key：

- 启动生成身份密钥、signed prekey、一次性 prekeys；低水位自动补充，使用后标记已消费。
- 无服务器场景通过二维码/直连握手交换 bundle；首次消息携带所需 prekey ID，接收方原子消费并建立会话。
- 每设备独立 registration/device ID 和 ratchet 状态；同一 FP 多设备不得共用会话。
- 发送链、接收链、DH ratchet、skipped keys、计数器全部版本化持久化；加密与状态提交必须一致，失败不能静默继续。
- 禁止 nonce 重用；限制 skipped keys、帧大小、预密钥数量和重放窗口。
- 重启恢复后继续同一 ratchet；身份 key 变化必须新建会话并重新确认。

### 阶段 4：统一应用层信封

在 `session.write` / `session.readLoop` 建立唯一加解密边界，Hub 继续处理明文 `proto.Frame`：

- 握手协商完成后，所有业务帧序列化为 canonical JSON → E2EE `Seal` → 外层 envelope。
- 外层只保留版本、发送方/会话路由、计数器、nonce、密文和认证标签；业务 ID、正文、文件名、相对路径、Hash、Offset、已读 IDs、Xfers 均进入密文。
- envelope 仍通过 TLS 传输；TLS 只作为第二层保护和传输完整性，不再是唯一机密性来源。
- `ping` 可使用独立的轻量认证信封；`bye` 在无法建立 E2EE 时只能关闭连接。
- 增加可注入 frame codec/记录器，验证 TLS 内没有业务明文，并覆盖并发发送、唯一读循环推进和失败关闭。

### 阶段 5：文件、文件夹和续传

涉及 `internal/chat/hub.go`、`xfer.go`、`internal/proto/proto.go`：

- 文件正文使用独立逐分块 AEAD，AAD 绑定会话、传输 ID、文件序号和偏移；文件名、大小、RelPath 等元数据在 E2EE envelope 内。
- 接收端先认证再写盘，禁止把未认证分块写入最终文件。
- 保持 `ID` / `FolderID` 作为密文内续传锚点；外层可用随机 handle 路由，任务表保存映射。
- 重算 JSON/base64/envelope 开销，必要时把 `ChunkSize` 从 64 KiB 降到 48 KiB，保持 4 MiB 上限。
- 半成品仍为下载目录中的明文文件（本次范围），但数据库中的路径、任务和哈希均受 SQLCipher 保护；续传哈希改为密文/认证状态校验，不能直接对密文套用当前明文 SHA-256 前缀逻辑。
- 覆盖文件夹空目录、隐藏名、同名策略、真实断线、重启续传和跨 peer ID 隔离。

### 阶段 6：UI 安全状态与文档

涉及 `internal/app/app.go`、`internal/app/actions.go`、`internal/app/ui_modals.go`、`internal/app/ui_main.go`：

- 会话/联系人显示“E2EE 已建立”“等待验证”“身份已变化”“解密失败”等状态。
- 新增身份变更确认弹窗：显示旧/新 FP、安全码和地址，用户明确确认后新建联系人/会话；默认拒绝，不继承备注和旧聊天。
- 二维码和手动连接 UI 显示安全码；扫码失败不静默尝试其他不受信身份。
- 同步 `docs/protocol.md`、`docs/modules/proto.md`、`docs/modules/chat.md`、`docs/storage.md`、`docs/testing.md`、`docs/roadmap.md`、README 和 `docs/security.md`。
- 移除“新旧协议静默兼容”的旧承诺，改为 E2EE fail-closed。

## 关键文件

- `internal/identity/identity.go`：身份指纹绑定、私钥信封、错误处理。
- `internal/chat/hub.go`：握手、session I/O、发送/接收、身份变更回调。
- `internal/proto/proto.go`：版本/套件/envelope 字段和帧大小。
- `internal/chat/store.go`、`legacy.go`、`xfer.go`：SQLCipher、schema、迁移、密文消息和续传状态。
- 新增 `internal/e2ee/`：X3DH、Double Ratchet、预密钥和测试向量。
- 新增 `internal/securestore/`：DEK 包装、平台密钥存储和数据库打开参数。
- `internal/app/app.go`、`internal/app/actions.go`、`internal/app/ui_modals.go`：解锁/验证/身份变更交互。
- `internal/app/data_dir.go`：目录布局保持不变。

## Windows C 工具链（用户自行准备，当前不安装）

推荐 MSYS2 UCRT64：

1. 从 `https://www.msys2.org/` 安装 MSYS2。
2. 打开 **UCRT64** 终端执行：

   ```bash
   pacman -S --needed mingw-w64-ucrt-x86_64-gcc
   ```

3. 将 `C:\msys64\ucrt64\bin` 加入 Go 构建进程 PATH，确认：

   ```bash
   gcc --version
   go env CGO_ENABLED CC
   ```

4. `CGO_ENABLED=1`；Go 1.27 下通常用 `CC=gcc`。若 Go 默认选到 MSVC，显式设置 `CC=gcc`。
5. 正式构建改用 `go tool mygo build` 前，必须验证 mygo 的 Windows 打包流程允许 cgo，并处理其临时 syso/清理行为；必要时改用 `go build -ldflags -H=windowsgui` 加资源后再用 mygo 打包。

Android：等用户安装 NDK 后，为 `arm64-v8a` 配置 `CC=<ndk>/toolchains/llvm/prebuilt/windows-x86_64/bin/aarch64-linux-android<API>-clang`，验证 Keystore 后端和 SQLCipher 交叉编译。当前不执行。

## 验证与验收

### 密码学与协议

- 官方/独立 X3DH、Double Ratchet 测试向量通过。
- 篡改密文、标签、AAD、计数器、版本、FP 均失败；重复/乱序消息不重复落库；skipped keys 有上限。
- 两端重启后 ratchet 恢复；预密钥消费/补充/耗尽正确；旧会话密钥不能解密新会话。
- 无 E2EE 能力时连接关闭；网络记录器和 TLS 上层 envelope 均不含正文、文件名、RelPath、已读 IDs 和 Xfers。
- 服务端伪造 `hello.FP`、同 IP/端口换 key、自动重连身份变化均被拒绝或进入明确确认流程。

### 数据库

- SQLCipher 文件在无 key 时无法读取；错误 key 报错，不静默返回空库。
- DB、WAL、索引、临时文件无可搜索明文标记。
- Windows Credential Manager/DPAPI 包装的 DEK 重开后可用；复制数据库到另一用户/机器无法解密。
- 旧明文库迁移成功、失败可回滚、不遗留临时明文/WAL；旧历史明确标记为 legacy，不伪装为 E2EE。
- 备份使用已解锁的 SQLite backup API 导出后重新加密，不能直接复制运行中的 WAL。

### 端到端与构建

- 两个真实 Hub 完成扫码式 E2EE：文本、文件、文件夹、空目录、隐藏名、已读、同名策略、断线/重启续传全部通过。
- 隔离目录运行 GUI，确认 `BirdNetData/birdnet.db` 为加密文件、下载仍落 exe 同级 `downloads/`，`%APPDATA%` 无数据。
- Windows cgo GUI exe 构建成功；Android NDK 就绪后完成 arm64 构建和真机验证。
- `gofmt -l .`、`go vet ./...`、`go test ./...`、`go tool mygo vet` 全绿，并按项目规则提交文档和代码。

## 主要风险

- SQLCipher Go 驱动老旧，可能需要安全修复或固定 fork。
- cgo 改变当前“纯 Go、无 C 工具链”的构建承诺，Windows 打包和 Android NDK 都需重新验证。
- 自制 Signal 风格协议必须经过独立审计；在审计前只能称“Signal 级设计”，不能称“等同 Signal 或已审计”。
- 下载文件仍是明文；已解锁进程、被植入恶意软件的设备和根权限用户不在保护范围内。
- TCP IP、端口、包大小和时间仍可能泄露；E2EE 不提供匿名网络或抗流量分析。
