// group.go —— 群密钥信封：群 epoch 密钥（AES-256-GCM）加发送者 Ed25519 签名。
//
// 群密钥是全体成员共享的对称密钥，本身无法归属发送者；因此群明文里必须带
// 发送者自报的指纹与 Ed25519 公钥（自证：公钥 SHA-256 == 自报指纹），并由该
// 公钥对「域 + 群 ID + epoch + 序号 + 明文」签名。AEAD 的 AAD 只绑定外层
// 可见字段（群 ID / epoch / 序号）——发送者身份在密文里，收方解开后先验签名
// 再受理，跨群、跨 epoch、跨序号的密文互相不通用。
//
// 外层只使用中继信封白名单里的字段：mode="group"、sid=群 ID、seq=发送者
// 持久序号、nonce、data、signature；mac/ephemeral 留空（见 relay.ValidateEnvelope）。
package cryptoenvelope

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
)

// ModeGroup 是群密钥信封的外层模式标记（中继按信封白名单原样放行密文）。
const ModeGroup = "group"

// groupAAD 返回群信封的 AEAD 附加认证数据：域 + 群 ID + epoch + 序号。
// epoch 用 4 字节大端，序号 8 字节大端，与外层字段一一对应。
func groupAAD(groupID string, epoch uint32, seq uint64) []byte {
	var out bytes.Buffer
	out.WriteString("BirdNet group v1\x00")
	out.WriteString(groupID)
	out.WriteByte(0)
	var e [4]byte
	binary.BigEndian.PutUint32(e[:], epoch)
	out.Write(e[:])
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], seq)
	out.Write(b[:])
	return out.Bytes()
}

// GroupSigningBytes 返回群明文的规范化签名输入：AAD 拼接明文本体。
// 签名由明文里自报的发送者 Ed25519 公钥完成，收方先核对公钥 SHA-256 与
// 自报指纹一致，再用它验此签名——共享群密钥之外的第二重发送者归属证明。
func GroupSigningBytes(groupID string, epoch uint32, seq uint64, plaintext []byte) []byte {
	out := groupAAD(groupID, epoch, seq)
	return append(out, plaintext...)
}

// SealGroup 用群 epoch 密钥加密群负载并附发送者签名。
// sign 用发送者设备 Ed25519 私钥签名（签名输入见 GroupSigningBytes）。
func SealGroup(key []byte, groupID string, epoch uint32, seq uint64, plaintext []byte, sign func([]byte) []byte) (*Envelope, error) {
	if len(key) != 32 {
		return nil, errors.New("群密钥长度错误")
	}
	if groupID == "" || sign == nil {
		return nil, errors.New("群信封缺少群 ID 或签名函数")
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	ct := aead.Seal(nil, nonce, plaintext, groupAAD(groupID, epoch, seq))
	return &Envelope{
		Version:   Version,
		Mode:      ModeGroup,
		SID:       groupID,
		Seq:       seq,
		Nonce:     nonce,
		Data:      ct,
		Signature: sign(GroupSigningBytes(groupID, epoch, seq, plaintext)),
	}, nil
}

// OpenGroup 解密群信封并校验发送者签名。verify 收到（明文，签名），必须核对
// 明文里自报的公钥与指纹后完成验签；返回 false 时信封按「发送者无效」丢弃。
// epoch 是 key 所属的密钥世代——调用方逐个试本群留存的各世代密钥。
func OpenGroup(key []byte, groupID string, epoch uint32, env *Envelope, verify func(plain, sig []byte) bool) ([]byte, error) {
	if env == nil || env.Version != Version || env.Mode != ModeGroup || env.SID != groupID {
		return nil, errors.New("群信封版本或上下文不匹配")
	}
	if len(env.Nonce) != 12 || len(env.Data) == 0 {
		return nil, errors.New("群信封格式错误")
	}
	if len(key) != 32 {
		return nil, errors.New("群密钥长度错误")
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, env.Nonce, env.Data, groupAAD(groupID, epoch, env.Seq))
	if err != nil {
		return nil, errors.New("群密文认证失败")
	}
	if len(env.Signature) == 0 || verify == nil {
		return nil, errors.New("群信封缺少发送者签名")
	}
	if !verify(plain, env.Signature) {
		return nil, errors.New("群消息发送者签名无效")
	}
	return plain, nil
}
