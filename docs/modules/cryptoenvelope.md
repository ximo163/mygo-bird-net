# internal/cryptoenvelope（应用层密文信封）

TLS 之上的**第二层应用层加密**：X25519 密钥协商 + HKDF-SHA256 派生双向会话密钥 + AES-256-GCM 信封 + Ed25519 签名握手。在线直连的业务帧经它密封后线上只剩 nonce/计数器/密文（接线与流程见[协议与流程](../protocol.md)「应用层密文信封」节）；离线 ECIES 信封（`SealECIES`/`OpenECIES`）承载密文中继的离线私聊与群状态分发（见[协议与流程](../protocol.md)「密文中继协议」节）；群 epoch 密钥信封（`SealGroup`/`OpenGroup`，`group.go`）承载群消息（见同页「去中心化群聊」节）。本包纯算法、无网络、无状态持久化，密钥材料来自 [internal/identity](identity.md)。

## 密钥协商（在线会话）

```
双方 hello 各携带签名材料：Bundle（指纹/deviceId/长期 X25519 公钥/签名预密钥/过期时间）+ 32B 随机 nonce
签名 = Ed25519(域分隔符 + 去签名域 bundle + nonce)，验签公钥取自 TLS 证书

发起方：ephemeral = fresh X25519（每连接一把）
DH1 = ephemeral × 响应方长期身份公钥
DH2 = ephemeral × 响应方签名预密钥公钥
DH3 = 发起方长期身份私钥 × 响应方签名预密钥公钥
（响应方按对称角色重算同一组值）

transcript = SHA256("BirdNet transcript v1\x00" + 版本 + 套件 + 双方 nonce + 双方 bundle + ephemeral + 双方 prekeyID)
base = HKDF-SHA256(DH1‖DH2‖DH3, salt=transcript, "BirdNet base v1")
sid  = SHA256("BirdNet session v1\x00" ‖ transcript)（十六进制，AAD 与信封都绑定它）
A>B 方向密钥 = HKDF(base, sid, "BirdNet A>B v1")；B>A 同理（发起方发=A>B，响应方发=B>A）
```

- 双方 nonce 进 transcript ⇒ **每次连接 sid/密钥全新**，跨会话重放必然失败
- hello 签名覆盖 bundle 全字段 ⇒ 长期密钥、预密钥、deviceId 均被证书身份背书
- 预密钥在响应方一侧按 ID 取（当前或上一把未过期的），轮换不破坏在途握手

## SessionKey 与信封

```go
type SessionKey struct { SendKey, RecvKey []byte; SendSeq, RecvSeq uint64 } // 双向独立密钥 + 严格连续计数器
type Envelope struct { Version, Mode, SID, Seq, Nonce, Data, MAC, Ephemeral, Signature }
```

| 函数 | 说明 |
|---|---|
| `SealSession(key, sid, sender, recipient, frame)` | 内层帧 canonical JSON → AES-256-GCM 密封；nonce = `"BNv"‖BE64(seq)`；AAD 绑定 sender/recipient/sid/seq；`SendSeq` 递增 |
| `OpenSession(key, sid, sender, recipient, env)` | 校验版本/mode/sid → **seq 必须严格等于 RecvSeq**（重复、跳跃即拒绝）→ AEAD 解开 |
| `KeyConfirm` / `CheckConfirm` | 密钥确认：常量消息经 seq 0 密封/校验；nonce 用**独立域 `"BNc"`**——与业务帧 nonce 域分离，杜绝同 key 同 nonce 的 GCM 复用（见下） |
| `NewInitiator` / `EstablishInitiator` / `EstablishResponder` | 协商两侧入口：生成 ephemeral、验证签名 hello、算 DH、派生双向密钥与 sid |
| `VerifyHello` / `HelloSigningBytes` / `VerifyBundle` / `BundleSigningBytes` | 签名握手/离线 bundle 的规范化签名输入与验签 |
| `SealECIES` / `OpenECIES` | 离线单条消息信封（fresh ephemeral + 发送者 Ed25519 签名 + MAC），密文中继的离线私聊与 group-state 分发载体：`Seq` 字段携带目标预密钥 ID，接收方按它取预密钥试解密；AEAD 认证失败即拒绝（不进入验签） |
| `SealGroup` / `OpenGroup`（`group.go`） | 群 epoch 密钥信封（`mode=group`）：群负载用共享 AES-256 群密钥密封，AAD 绑定「`"BirdNet group v1"` + 群 ID + epoch + 序号」（跨群、跨世代、跨序号互不通用），并附发送者 Ed25519 签名（`GroupSigningBytes` = AAD 拼接明文——共享群密钥无法归属发送者，签名是第二重证明）。nonce 为随机 12 字节（共享密钥没有单写者计数器）；`sid` 为群 ID，`seq` 为发送者持久群序号。`OpenGroup` 逐参数校验后经调用方传入的 verify 回调验签 |

## 安全纪律

- **AES-GCM nonce 每 key 唯一**：业务信封 nonce 由严格递增计数器派生（`"BNv"` 域）；key-confirm 落在独立的 `"BNc"` 域。两者若共用 seq 0 nonce，同 key 同 nonce 加密不同明文是灾难性复用（明文异或泄露 + 认证密钥可恢复）——`TestKeyConfirmDoesNotReuseTrafficNonce` 钉死这条边界
- **计数器严格连续**：TCP 保序 + 单会话单写者使正常路径天然连续；重复/乱序/空洞不是「纠错重排」，而是攻击信号，接收方拒绝并断开（重放/乱序绝不重复落库）
- **AAD 绑定面**：版本（信封结构）、模式、发送者/接收者指纹、sid、计数器全部进认证数据；改任何一项解密即失败，跨会话/跨接收者解不开
- **握手无时限不行**：密钥协商交换限时（Hub 侧 15 秒），对端沉默不挂死会话建立
- **不是 Signal 级 E2EE**：没有 Double Ratchet、不提供前向保密；长期 X25519 私钥与本地数据仍是明文。定位是「传输路径每跳只见密文」
