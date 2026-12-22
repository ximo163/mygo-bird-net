# internal/identity（身份与加密）

每台设备的长期身份：一对 **ed25519** 密钥 + 自签 TLS 证书 + 设备名，外加应用层加密（在线直连密文信封与离线 ECIES 信封，均已启用——后者承载密文中继的离线私聊，见[协议与流程](../protocol.md)）用的 **长期 X25519 私钥**、**轮换签名预密钥**与持久 `deviceId`，全部持久化在 `identity.json`。本包无外部依赖，被 internal/chat、internal/relay（中继服务身份）与 internal/app（界面层）共同使用。

## identity.json

```json
{
  "privateKey": "-----BEGIN PRIVATE KEY-----\n...PKCS#8 PEM...\n-----END PRIVATE KEY-----",
  "deviceName": "Swift-Falcon-37",
  "deviceId": "9f2c…（32 位十六进制随机串）",
  "x25519PrivateKey": "…（base64 的 PKCS#8）",
  "prekeyId": 305419896,
  "prekeyPrivateKey": "…（base64 的 PKCS#8）",
  "prekeyUntil": "2026-12-27T10:00:00Z",
  "prevPrekeyId": 252645135,
  "prevPrekeyPrivateKey": "…（base64 的 PKCS#8，轮换后保留）",
  "prevPrekeyUntil": "2026-12-24T10:00:00Z"
}
```

- ed25519 私钥 PKCS#8 PEM 编码，文件权限 `0600`；X25519 私钥与预密钥 PKCS#8 后 base64
- `deviceName` 缺失时由 `RandomName()` 生成并补写回文件（兼容旧版本文件）
- `deviceId` 是持久随机串（16 字节 hex），区分同一身份文件的不同实例，随首次加载生成补写
- `x25519PrivateKey` 是应用层加密的**长期**身份私钥，与 ed25519 身份一样不轮换
- 签名预密钥（X25519）**定期轮换**：寿命 7 天，剩余不足 24 小时时换新；换下的上一把作为 `prevPrekey*` 保留至其过期时间为止，让对端在它过期前仍能用旧 prekey 完成协商。过期后落盘时清空 prev 字段
- 缺失的字段在 `Load` 时自动补齐并写回（向后兼容旧格式文件）

## 随机设备名（LocalSend 风格）

`RandomName()` 生成 `形容词-名词-编号` 三段名（如 `Swift-Falcon-37`）：

- 形容词/名词各取自内置词表（几十个常用英文词），编号为 1–99 随机数
- 目标：**大部分用户不会改名**，随机名保证多台设备开箱即可互相区分
- 组合空间 = 词表大小乘积 × 99，实践中几乎不会撞名

## API

| 函数 | 说明 |
|---|---|
| `Load(dir)` | 读取/生成 `dir/identity.json`：文件存在则解析私钥重建身份；否则生成新密钥 + 随机设备名并落盘。缺失的 deviceId / X25519 / prekey 字段补齐写回，预密钥到期轮换（上一把保留至过期） |
| `newIdentity(priv)` | 由私钥构造身份：派生指纹、生成自签证书（TLS 1.2+ 可用的证书对） |
| `(id) TLSConfig(expectFP, isServer)` | 构造 TLS 配置（见下） |
| `(id) SetDeviceName(name)` | 改设备名并立即持久化（改名会经 Hub 的 rename 帧同步给好友） |
| `(id) SignedBundle()` | 打包公开密钥材料：指纹、deviceId、长期 X25519 公钥、当前签名预密钥及过期时间，并用 ed25519 身份签名 |
| `(id) SessionHello()` / `VerifySessionHello(h, cert)` | 生成 / 验证一次连接的握手材料：bundle + 32 字节随机 nonce，签名覆盖「bundle + nonce」整体，防重放 |
| `(id) SessionSecrets()` | 长期 X25519 私钥（会话 ECDH 用） |
| `(id) PrekeySecrets(keyID)` | 按 ID 取当前或上一把（未过期）签名预密钥；已过期则拒绝 |
| `(id) CertificateDER()` | 本机自签证书（叶证书）的 DER 编码——中继服务用它计算客户端钉扎的 SPKI SHA-256 pin（见 [internal/relay](relay.md)） |
| `(id) Sign/Verify/VerifyPeer` | ed25519 签名与验签（VerifyPeer 用对端证书内公钥） |
| `FingerprintOfCert/FingerprintOfTLS(cert)` | 从已验证证书派生设备指纹（公钥 SHA-256 hex），是会话/联系人身份的唯一来源 |
| `ErrFingerprintMismatch` | 指纹不匹配哨兵错误：`TLSConfig` 钉扎失败时用 `%w` 包装，上层 `errors.Is` 识别后停止自动重连 |
| `(id) save()` | 原子重写 identity.json（写 tmp 再 rename） |
| `Short(fp)` | 指纹前 12 位，UI 展示用 |
| `Fingerprint`（字段） | 公钥 SHA-256 的 64 位小写十六进制 |

## TLS 配置

`TLSConfig(expectFP, isServer)` 是整个安全模型的落点：

```go
tls.Config{
    Certificates: []tls.Certificate{id.cert},   // 自签证书
    MinVersion:   tls.VersionTLS12,             // 强制 TLS 1.2+
    ClientAuth:   tls.RequireAnyClientCert,     // 双向证书（服务端模式）
    InsecureSkipVerify: true,                   // 跳过系统 CA 校验——
    VerifyPeerCertificate: verify,              // 改用指纹钉扎校验对端
}
```

**指纹钉扎**（`VerifyPeerCertificate` 回调）：

1. 从对端证书解析出 ed25519 公钥
2. 校验证书有效期，重算公钥 SHA-256 → 十六进制
3. 与 `expectFP` 比对；**`expectFP` 为空时跳过指纹钉扎**（IP 直连场景，信任首次连接），非空且不符 → 握手失败，错误经 `%w` 包装哨兵 `ErrFingerprintMismatch`（提示「可能遭遇中间人」；Hub 的自动重连用 `errors.Is` 识别它并**停止反复拨号**，提示用户重新确认）
4. 服务端始终要求客户端证书；握手后 `hello.FP` 还必须等于已验证叶证书的指纹——**入站与出站两个方向都强制**，会话 key、联系人身份、PairRequest 只用证书派生的 FP，不接受未绑定的自报字符串

| 场景 | expectFP |
|---|---|
| 扫码连接 | 二维码内携带的指纹（**必校验**，中间人防护在此生效） |
| 手动 IP 直连 | 空（首次信任，之后靠通讯录已有指纹） |
| 入站 accept | 空（由同意流程 + 通讯录把关） |

## 安全边界说明

- 所有帧（text/file/rename/ping/bye/hello）都走 `tls.Conn` 写出——**没有明文通道**
- 身份文件是设备唯一凭证：泄露 = 冒充。Windows 下必须放在正在运行的 exe 同级 `BirdNetData/identity.json`（用户硬性规则，见[数据存储](../storage.md)）；Android 放在应用专属目录。构建会清空输出目录，需保留身份时先把 exe 复制到长期使用目录再运行
- 指纹变化（重装/身份文件丢失重建）会让对端视为新设备，需重新同意或扫码配对——这是**特性不是缺陷**
