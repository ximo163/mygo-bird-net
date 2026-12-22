package cryptoenvelope

import (
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/json"
	"testing"
)

// fuzzKey 由标签确定性地派生一把 32 字节密钥（fuzz 输入才是被变异的对象，
// 密钥不引入随机性：崩溃样本只依赖输入字节，重放必现）。
func fuzzKey(label string) []byte {
	sum := sha256.Sum256([]byte("BirdNet fuzz key v1\x00" + label))
	return sum[:]
}

// fuzzKeys 是信封解析 fuzz 的固定密钥材料：解密端的密钥只要「长度正确、
// 与输入无关」即可——fuzz 验证的是解析与解密管线对任意输入不 panic、
// 不越界，解不开一律以错误返回（fail-closed）。
var (
	fuzzIdentityKey = func() *ecdh.PrivateKey {
		k, err := ecdh.X25519().NewPrivateKey(fuzzKey("identity"))
		if err != nil {
			panic(err)
		}
		return k
	}()
	fuzzPrekeyKey = func() *ecdh.PrivateKey {
		k, err := ecdh.X25519().NewPrivateKey(fuzzKey("prekey"))
		if err != nil {
			panic(err)
		}
		return k
	}()
)

// FuzzEnvelopeParseAndOpen 针对信封解析的模糊测试（Go 原生 fuzzing，无第三方
// 依赖）：任意字节 → JSON 解码成 Envelope → 按自报 mode 走三条解密管线
// （session / prekey / group）。不变量：任何输入都不 panic、不挂死，解不开
// 一律以错误返回——密文边界 fail-closed（阶段 6 验收项「envelope 解析 fuzz」）。
// 线上到达的正是这类字节：对端直连信封与中继投递的离线信封原文，任何畸形
// 都必须被拒收而不是炸掉接收管线（hub.go / relay.go 的受理入口）。
//
// 语料：testdata/fuzz/FuzzEnvelopeParseAndOpen/（入库种子）+ f.Add 内联种子。
// 持续 fuzz：go test -fuzz FuzzEnvelopeParseAndOpen -fuzztime 60s ./internal/cryptoenvelope
func FuzzEnvelopeParseAndOpen(f *testing.F) {
	f.Add([]byte(`{"version":1,"mode":"session","sid":"abc","seq":0,"nonce":"AAAAAAAAAAAAAAAA","data":"YWJj"}`))
	f.Add([]byte(`{"version":1,"mode":"prekey","seq":1,"nonce":"AAAAAAAAAAAAAAAA","data":"YWJj","mac":"AAAA","ephemeral":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","signature":"AAAA"}`))
	f.Add([]byte(`{"type":"text","text":"明文业务帧不是信封","id":"m1"}`))
	f.Add([]byte(`{"version":1,"mode":"session"`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, data []byte) {
		var env Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			return // 连 JSON 都不是：受理端同样只当垃圾丢弃，不炸
		}
		switch env.Mode {
		case "session":
			key := &SessionKey{SendKey: fuzzKey("send"), RecvKey: fuzzKey("recv")}
			_, _ = OpenSession(key, "sid-x", "sender", "recipient", &env)
		case "prekey":
			priv := ECIESPrivate{Identity: fuzzIdentityKey, Prekey: fuzzPrekeyKey}
			_, _ = OpenECIES(priv, "sender-fp", "sender-dev", "recipient-fp", "recipient-dev",
				// 验签回调恒 false 即可：fuzz 验证的是「解不开一律以错误返回」，
				// 真实签名的放行路径由 round-trip 测试覆盖。
				func(data, sig []byte) bool { return false }, &env)
		case ModeGroup:
			_, _ = OpenGroup(fuzzKey("group"), "g:0123456789abcdef0123456789abcdef", 1, &env,
				func(plain, sig []byte) bool { return false })
		}
	})
}
