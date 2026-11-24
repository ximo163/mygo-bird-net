# internal/identity（身份与加密）

每台设备的长期身份：一对 **ed25519** 密钥 + 自签 TLS 证书 + 设备名，持久化在 `identity.json`。本包无外部依赖，被 internal/chat 与 main 包共同使用。

## identity.json

```json
{
  "privateKey": "-----BEGIN PRIVATE KEY-----\n...PKCS#8 PEM...\n-----END PRIVATE KEY-----",
  "deviceName": "Swift-Falcon-37"
}
```

- 私钥 PKCS#8 PEM 编码，文件权限 `0600`
- `deviceName` 缺失时由 `RandomName()` 生成并补写回文件（兼容旧版本文件）

## 随机设备名（LocalSend 风格）

`RandomName()` 生成 `形容词-名词-编号` 三段名（如 `Swift-Falcon-37`）：

- 形容词/名词各取自内置词表（几十个常用英文词），编号为 1–99 随机数
- 目标：**大部分用户不会改名**，随机名保证多台设备开箱即可互相区分
- 组合空间 = 词表大小乘积 × 99，实践中几乎不会撞名

## API

| 函数 | 说明 |
|---|---|
| `Load(dir)` | 读取/生成 `dir/identity.json`：文件存在则解析私钥重建身份；否则生成新密钥 + 随机设备名并落盘 |
| `newIdentity(priv)` | 由私钥构造身份：派生指纹、生成自签证书（TLS 1.2+ 可用的证书对） |
| `(id) TLSConfig(expectFP, isServer)` | 构造 TLS 配置（见下） |
| `(id) SetDeviceName(name)` | 改设备名并立即持久化（改名会经 Hub 的 rename 帧同步给好友） |
| `(id) save()` | 重写 identity.json |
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
3. 与 `expectFP` 比对；**`expectFP` 为空时跳过指纹钉扎**（IP 直连场景，信任首次连接），非空且不符 → 握手失败（提示「可能遭遇中间人」）
4. 服务端始终要求客户端证书；握手后 `hello.FP` 还必须等于已验证叶证书的指纹，不接受未绑定的自报身份

| 场景 | expectFP |
|---|---|
| 扫码连接 | 二维码内携带的指纹（**必校验**，中间人防护在此生效） |
| 手动 IP 直连 | 空（首次信任，之后靠通讯录已有指纹） |
| 入站 accept | 空（由同意流程 + 通讯录把关） |

## 安全边界说明

- 所有帧（text/file/rename/ping/bye/hello）都走 `tls.Conn` 写出——**没有明文通道**
- 身份文件是设备唯一凭证：泄露 = 冒充。Windows 下必须放在正在运行的 exe 同级 `BirdNetData/identity.json`（用户硬性规则，见[数据存储](../storage.md)）；Android 放在应用专属目录。构建会清空输出目录，需保留身份时先把 exe 复制到长期使用目录再运行
- 指纹变化（重装/身份文件丢失重建）会让对端视为新设备，需重新同意或扫码配对——这是**特性不是缺陷**
