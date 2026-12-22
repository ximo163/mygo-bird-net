package relay_test

import (
	"encoding/json"
	"testing"

	"birdnet/internal/relay"
)

// fuzzEnvelopeFields 是 fuzz 属性里独立钉住的白名单副本：ValidateEnvelope
// 放行的信封只允许出现这些字段。故意与实现分开维护——实现若放松校验，
// 这份契约让它当场红（中继绝不充当明文业务帧的搬运工）。
var fuzzEnvelopeFields = map[string]bool{
	"version": true, "mode": true, "sid": true, "seq": true, "nonce": true,
	"data": true, "mac": true, "ephemeral": true, "signature": true,
}

// FuzzValidateEnvelope 针对信封校验的模糊测试（Go 原生 fuzzing）：submit 进
// 中继的信封原文是完全不可信的网络输入，ValidateEnvelope 必须对任意字节
// 不 panic，且放行的一定是「只含白名单字段的合法信封」——明文业务帧
// （text/file-offer/folder、带 relPath 的帧）绝不放行（阶段 6 验收项）。
//
// 语料：testdata/fuzz/FuzzValidateEnvelope/（入库种子）+ f.Add 内联种子。
// 持续 fuzz：go test -fuzz FuzzValidateEnvelope -fuzztime 60s ./internal/relay
func FuzzValidateEnvelope(f *testing.F) {
	f.Add([]byte(`{"version":1,"mode":"prekey","seq":1,"nonce":"AAAAAAAAAAAAAAAA","data":"YWJj"}`))
	f.Add([]byte(`{"type":"text","text":"明文业务帧","id":"m1"}`))
	f.Add([]byte(`{"type":"folder","fileName":"报表.xlsx","relPath":"../../etc"}`))
	f.Add([]byte(`{"version":1,"mode":"session","sid":"s","seq":0,"nonce":"AAAAAAAAAAAAAAAA","data":"YWJj","text":"明文字段混进信封"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if err := relay.ValidateEnvelope(data); err != nil {
			return // 拒收是常态：白名单/体积/版本/nonce/密文任一不过即拒
		}
		// 放行 ⇒ 顶层是只含白名单字段的 JSON 对象，且结构满足信封契约。
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatalf("ValidateEnvelope 放行了无法解析的 JSON: %q", data)
		}
		for key := range raw {
			if !fuzzEnvelopeFields[key] {
				t.Fatalf("ValidateEnvelope 放行了白名单外字段 %q（疑似明文业务帧）: %q", key, data)
			}
		}
		var env struct {
			Version int    `json:"version"`
			Mode    string `json:"mode"`
			Nonce   []byte `json:"nonce"`
			Data    []byte `json:"data"`
		}
		if err := json.Unmarshal(data, &env); err != nil {
			t.Fatalf("ValidateEnvelope 放行了解不开的信封: %q", data)
		}
		if env.Version != 1 || env.Mode == "" || len(env.Nonce) != 12 || len(env.Data) == 0 {
			t.Fatalf("ValidateEnvelope 放行了不满足信封契约的结构: %q", data)
		}
	})
}
