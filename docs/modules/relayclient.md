# internal/relayclient（中继客户端）

中继服务（[internal/relay](relay.md)）的客户端：固定 SPKI SHA-256 pin 的 TLS 连接、邮箱注册/认证、密文提交/轮询/ACK、断线退避。被 `internal/chat` 的中继接线（离线私聊）使用。

## pin 纪律（硬要求）

**首次配置必须由用户粘贴/扫码 URL+pin 并确认，禁止静默 TOFU**——这是本包不可绕过的设计：

- `relayclient.New(addr, pin)` 的 pin 是**必填**的 64 位十六进制（SPKI 的 SHA-256）：为空、长度不对、不是合法 hex，构造直接报错。**不存在无 pin 的连接路径**
- TLS 配置跳过系统 CA（`InsecureSkipVerify: true`），改由 `VerifyPeerCertificate` 钉扎叶子证书 `SubjectPublicKeyInfo` 的 SHA-256；证书有效期仍然校验。pin 不匹配返回哨兵错误 `ErrPinMismatch`
- 地址可变（中继搬家/换端口，用户重新粘贴 URL 确认），**pin 不可静默变化**：`internal/chat` 的 `ConfigureRelay` 发现新 pin 与已存配置不同时直接拒绝，必须先显式 `ClearRelay`（用户动作）再重配

钉的是 **SPKI 而不是整张证书**：同一对密钥重签证书（换有效期）后 pin 不变，避免中继换证就全员重配。

## 邮箱凭证

```go
type Credentials struct { Handle, Secret, Capability string }
```

- `GenerateCredentials()` 生成随机三元组：handle（16 字节随机 hex，路由句柄，**不含身份含义**）、secret（32 字节）、capability（32 字节）
- 凭证只存客户端本地（`internal/chat` 的 `relay_config` 表）；中继只存它们的 SHA-256 哈希
- **capability 是 scoped 投递令牌**：联系人通过密文会话拿到对端邮箱的 handle+capability 后即可投递，但它不能读邮箱、不能认证——读/写权限分离

## 协议 URL

`bnrelay://主机:端口/<pin64hex>`——中继启动时打印这个 URL（见[中继部署](../relay-deploy.md)），由运维分发给用户粘贴。

- `ParseURL(raw)` 解析并校验（pin 缺失/非法即拒绝）
- `FormatURL(addr, pin)` 拼 URL

## API

| 函数 / 方法 | 说明 |
|---|---|
| `New(addr, pin)` | 构造客户端（pin 必填校验） |
| `Ping(timeout)` | 连通性检查（同时就是 pin 校验，不改任何状态） |
| `Register(creds, timeout)` | 注册邮箱（幂等：同 handle 同凭证重试不报错）；注册本身不需要认证 |
| `Connect(creds, timeout)` → `*Conn` | 建立**已认证**长连接：服务端 `auth-challenge` 下发 nonce，应答用 `HMAC-SHA256(key=SHA256(secret), 域+handle+nonce)`——secret 本身永不上线 |
| `Conn.Poll(limit)` | 拉取排队消息（不确认——处理后需显式 Ack） |
| `Conn.Ack(ids)` | 幂等确认（重复 ack、ack 不存在的 ID 都无效果） |
| `Conn.RotateCapability(newCap)` | 轮换投递能力令牌（旧令牌立即失效） |
| `Conn.DeleteInbox()` | 删除邮箱与全部排队消息（不可恢复） |
| `Submit(handle, cap, msgID, envelope, timeout)` | 投递已密封信封。每次提交独立建连（离线投递是例外路径，不值得维护连接池）；重复提交同一 msgID 幂等成功 |
| `Cancel(handle, cap, msgID, timeout)` | 撤回还没被 poll 过的消息 |
| `NewBackoff(min, max)` | 断线退避器：`Next()` 从 min 翻倍到 max，`Reset()` 成功后归零 |

## 请求-应答纪律

同一条连接上请求串行：每帧带递增 `id`，应答的 `id` 必须与请求一致，错序视为连接损坏。单次往返限 30 秒——连接假死（对端无 RST 地消失）时轮询不能永久挂住，断线由上层循环按退避重建。

## 测试

`client_test.go`：URL 解析/拼接往返、pin 必填纪律、凭证生成唯一性、退避序列。端到端行为（注册/认证/提交/轮询/ack/错误 pin 全失败路径）在 `internal/relay` 的 e2e 测试里覆盖（真实 TLS 回环），见[测试](../testing.md)。
