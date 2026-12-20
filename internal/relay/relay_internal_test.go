package relay

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// fakeEnvelope 造一只结构合法的密封信封（数据是随机字节，不需要能解密——
// 中继层只关心结构，不关心内容）。
func fakeEnvelope(t *testing.T, size int) []byte {
	t.Helper()
	nonce := make([]byte, 12)
	data := make([]byte, size)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	env := map[string]any{
		"version":   1,
		"mode":      "prekey",
		"sid":       "test",
		"seq":       1,
		"nonce":     base64.StdEncoding.EncodeToString(nonce),
		"data":      base64.StdEncoding.EncodeToString(data),
		"ephemeral": base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"signature": base64.StdEncoding.EncodeToString(make([]byte, 64)),
	}
	blob, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

func newTestStore(t *testing.T, ttl time.Duration) *store {
	t.Helper()
	st, err := openStore(t.TempDir(), ttl)
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func testCreds() (handle, secret, cap string) {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	handle = fmt.Sprintf("%x", b)
	sb := make([]byte, 32)
	_, _ = rand.Read(sb)
	secret = fmt.Sprintf("%x", sb)
	cb := make([]byte, 32)
	_, _ = rand.Read(cb)
	cap = fmt.Sprintf("%x", cb)
	return
}

func register(t *testing.T, st *store, handle, secret, cap string) {
	t.Helper()
	if err := st.registerInbox(handle, HashToken(secret), HashToken(cap)); err != nil {
		t.Fatalf("registerInbox: %v", err)
	}
}

// TestValidateEnvelope 信封校验：合法信封放行；明文业务帧（text/file-offer/
// folder）与各类残缺信封全部拒绝。这是「中继不做明文搬运工」的核心防线。
func TestValidateEnvelope(t *testing.T) {
	valid := fakeEnvelope(t, 64)
	if err := ValidateEnvelope(valid); err != nil {
		t.Fatalf("合法信封被拒绝: %v", err)
	}

	plainFrames := map[string]string{
		"text 明文帧":       `{"type":"text","id":"m1","text":"明文正文绝不该进中继"}`,
		"file-offer 明文帧": `{"type":"file-offer","fileName":"机密报表.xlsx","fileSize":1024}`,
		"folder 明文帧":     `{"type":"folder","folderAction":"begin","folderName":"内部资料","totalSize":4096}`,
		"file-chunk 明文帧": `{"type":"file-chunk","id":"f1","data":"AAAA"}`,
		"hello 明文帧":      `{"type":"hello","name":"设备名","fp":"abc"}`,
		"read 回执明文帧":     `{"type":"read","ids":["m1"]}`,
	}
	for name, blob := range plainFrames {
		if err := ValidateEnvelope([]byte(blob)); err == nil {
			t.Fatalf("%s 没有被拒绝", name)
		}
	}

	bad := map[string][]byte{
		"空":             {},
		"非 JSON":        []byte("not json at all"),
		"JSON 数组":       []byte(`[1,2,3]`),
		"缺版本":           []byte(`{"mode":"prekey","nonce":"AAAAAAAAAAAAAAAA","data":"AAAA"}`),
		"版本不对":          []byte(`{"version":2,"mode":"prekey","nonce":"AAAAAAAAAAAAAAAA","data":"AAAA"}`),
		"缺模式":           []byte(`{"version":1,"nonce":"AAAAAAAAAAAAAAAA","data":"AAAA"}`),
		"nonce 长度错":     []byte(`{"version":1,"mode":"prekey","nonce":"AA==","data":"AAAA"}`),
		"密文为空":          []byte(`{"version":1,"mode":"prekey","nonce":"AAAAAAAAAAAAAAAA","data":""}`),
		"混入了明文 type 字段": []byte(`{"version":1,"mode":"prekey","nonce":"AAAAAAAAAAAAAAAA","data":"AAAA","type":"text"}`),
		"混入 text 字段":    []byte(`{"version":1,"mode":"prekey","nonce":"AAAAAAAAAAAAAAAA","data":"AAAA","text":"x"}`),
		"混入 relPath 字段": []byte(`{"version":1,"mode":"prekey","nonce":"AAAAAAAAAAAAAAAA","data":"AAAA","relPath":"a/b"}`),
	}
	for name, blob := range bad {
		if err := ValidateEnvelope(blob); err == nil {
			t.Fatalf("%s：应被拒绝却放行了", name)
		}
	}

	// 超体积
	if err := ValidateEnvelope(make([]byte, MaxEnvelopeBytes+1)); err == nil {
		t.Fatal("超体积信封应被拒绝")
	}
}

// TestStoreSubmitPollAck 存储层主流程：提交→取出（字节一致）→确认删除。
func TestStoreSubmitPollAck(t *testing.T) {
	st := newTestStore(t, time.Hour)
	handle, secret, cap := testCreds()
	register(t, st, handle, secret, cap)

	env := fakeEnvelope(t, 100)
	if err := st.submit(handle, "m1", env, DigestOf(env), 1<<20, 100); err != nil {
		t.Fatalf("submit: %v", err)
	}
	msgs, err := st.poll(handle, 10)
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if len(msgs) != 1 || msgs[0].ID != "m1" {
		t.Fatalf("poll 结果不对: %+v", msgs)
	}
	if string(msgs[0].Envelope) != string(env) {
		t.Fatal("取回的信封与提交的不一致")
	}
	if msgs[0].Digest != DigestOf(env) {
		t.Fatal("摘要不一致")
	}
	// 未 ack 的消息再次 poll 仍会出现（at-least-once）
	msgs2, _ := st.poll(handle, 10)
	if len(msgs2) != 1 {
		t.Fatal("未 ack 的消息应再次取出")
	}
	if err := st.ack(handle, []string{"m1"}); err != nil {
		t.Fatalf("ack: %v", err)
	}
	msgs3, _ := st.poll(handle, 10)
	if len(msgs3) != 0 {
		t.Fatal("ack 后消息应消失")
	}
	// 重复 ack 幂等无效果
	if err := st.ack(handle, []string{"m1", "不存在"}); err != nil {
		t.Fatalf("重复 ack 应无效果: %v", err)
	}
}

// TestStoreDuplicateSubmit 同 msgID 重复提交：报重复但队列里只有一条（幂等投递）。
func TestStoreDuplicateSubmit(t *testing.T) {
	st := newTestStore(t, time.Hour)
	handle, secret, cap := testCreds()
	register(t, st, handle, secret, cap)
	env := fakeEnvelope(t, 64)
	if err := st.submit(handle, "m1", env, "", 1<<20, 100); err != nil {
		t.Fatal(err)
	}
	if err := st.submit(handle, "m1", env, "", 1<<20, 100); err != ErrDuplicateMsg {
		t.Fatalf("重复提交应报 ErrDuplicateMsg，得到 %v", err)
	}
	if n := st.queued(handle); n != 1 {
		t.Fatalf("队列应有 1 条，实际 %d", n)
	}
}

// TestStoreQuotas 条数与字节配额。
func TestStoreQuotas(t *testing.T) {
	st := newTestStore(t, time.Hour)
	handle, secret, cap := testCreds()
	register(t, st, handle, secret, cap)
	env := fakeEnvelope(t, 32)

	// 条数配额 2
	for i, id := range []string{"a", "b"} {
		if err := st.submit(handle, id, env, "", 1<<20, 2); err != nil {
			t.Fatalf("第 %d 条应成功: %v", i, err)
		}
	}
	if err := st.submit(handle, "c", env, "", 1<<20, 2); err != ErrQuotaMessages {
		t.Fatalf("第 3 条应触发条数配额，得到 %v", err)
	}

	// 字节配额：单条 len(env)，配额 len(env) 时第二条放不下
	h2, s2, c2 := testCreds()
	register(t, st, h2, s2, c2)
	if err := st.submit(h2, "x", env, "", len(env), 100); err != nil {
		t.Fatal(err)
	}
	if err := st.submit(h2, "y", env, "", len(env), 100); err != ErrQuotaBytes {
		t.Fatalf("应触发字节配额，得到 %v", err)
	}
}

// TestStoreTTLExpiry 过期消息被清理：假时钟推进超过 TTL 后 poll 为空、配额释放。
func TestStoreTTLExpiry(t *testing.T) {
	realNow := nowFunc
	defer func() { nowFunc = realNow }()
	base := time.Now()
	nowFunc = func() time.Time { return base }

	st := newTestStore(t, time.Hour)
	handle, secret, cap := testCreds()
	register(t, st, handle, secret, cap)
	env := fakeEnvelope(t, 32)
	if err := st.submit(handle, "m1", env, "", 1<<20, 1); err != nil {
		t.Fatal(err)
	}
	//  TTL 内能取出
	if msgs, _ := st.poll(handle, 10); len(msgs) != 1 {
		t.Fatal("TTL 内消息应存在")
	}
	// 推进时钟超过 TTL：消息死亡，不再取出，条数配额也释放
	nowFunc = func() time.Time { return base.Add(2 * time.Hour) }
	if msgs, _ := st.poll(handle, 10); len(msgs) != 0 {
		t.Fatal("过期消息不应再取出")
	}
	if err := st.submit(handle, "m2", env, "", 1<<20, 1); err != nil {
		t.Fatalf("过期释放配额后应能再提交: %v", err)
	}
}

// TestStoreCancel 撤回窗口：未投递可撤，投递过（poll 过）就不能撤。
func TestStoreCancel(t *testing.T) {
	st := newTestStore(t, time.Hour)
	handle, secret, cap := testCreds()
	register(t, st, handle, secret, cap)
	env := fakeEnvelope(t, 32)

	if err := st.submit(handle, "m1", env, "", 1<<20, 100); err != nil {
		t.Fatal(err)
	}
	if err := st.cancel(handle, "m1"); err != nil {
		t.Fatalf("未投递的消息应可撤回: %v", err)
	}
	if n := st.queued(handle); n != 0 {
		t.Fatal("撤回后队列应为空")
	}

	if err := st.submit(handle, "m2", env, "", 1<<20, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.poll(handle, 10); err != nil {
		t.Fatal(err)
	}
	if err := st.cancel(handle, "m2"); err != ErrNotCancellable {
		t.Fatalf("已投递的消息不应可撤回，得到 %v", err)
	}
	if err := st.cancel(handle, "不存在"); err != ErrNotCancellable {
		t.Fatalf("不存在的消息撤回应报 ErrNotCancellable，得到 %v", err)
	}
}

// TestStoreRegisterIdempotent 注册幂等：同凭证重复注册成功，凭证不符拒绝。
func TestStoreRegisterIdempotent(t *testing.T) {
	st := newTestStore(t, time.Hour)
	handle, secret, cap := testCreds()
	register(t, st, handle, secret, cap)
	// 同凭证重试：成功
	if err := st.registerInbox(handle, HashToken(secret), HashToken(cap)); err != nil {
		t.Fatalf("同凭证重复注册应成功: %v", err)
	}
	// 凭证不符：拒绝（handle 撞了别人的）
	if err := st.registerInbox(handle, HashToken("别的secret"), HashToken(cap)); err != ErrInboxExists {
		t.Fatalf("凭证不符应报 ErrInboxExists，得到 %v", err)
	}
	// 字段长度错误
	if err := st.registerInbox("短", HashToken(secret), HashToken(cap)); err == nil {
		t.Fatal("短 handle 应被拒绝")
	}
}

// TestStoreAuth 挑战应答校验：正确应答通过，错误 secret / 错误 nonce 失败。
func TestStoreAuth(t *testing.T) {
	st := newTestStore(t, time.Hour)
	handle, secret, cap := testCreds()
	register(t, st, handle, secret, cap)

	nonce := make([]byte, 32)
	_, _ = rand.Read(nonce)
	good := AuthResponse(HashToken(secret), handle, nonce)
	if err := st.verifyAuth(handle, nonce, good); err != nil {
		t.Fatalf("正确应答应通过: %v", err)
	}
	bad := AuthResponse(HashToken("错误secret"), handle, nonce)
	if err := st.verifyAuth(handle, nonce, bad); err != ErrAuthFailed {
		t.Fatalf("错误 secret 应认证失败，得到 %v", err)
	}
	otherNonce := make([]byte, 32)
	_, _ = rand.Read(otherNonce)
	if err := st.verifyAuth(handle, otherNonce, good); err != ErrAuthFailed {
		t.Fatalf("nonce 不符（重放）应认证失败，得到 %v", err)
	}
	if err := st.verifyAuth("不存在的邮箱", nonce, good); err != ErrNoInbox {
		t.Fatalf("不存在的邮箱应报 ErrNoInbox，得到 %v", err)
	}
}

// TestStoreRotateCapability 能力轮换：旧 capability 立即失效，新的生效。
func TestStoreRotateCapability(t *testing.T) {
	st := newTestStore(t, time.Hour)
	handle, secret, cap := testCreds()
	register(t, st, handle, secret, cap)
	if !st.capValid(handle, cap) {
		t.Fatal("原 capability 应有效")
	}
	_, _, newCap := testCreds()
	if err := st.rotateCapability(handle, HashToken(newCap)); err != nil {
		t.Fatal(err)
	}
	if st.capValid(handle, cap) {
		t.Fatal("旧 capability 应已失效")
	}
	if !st.capValid(handle, newCap) {
		t.Fatal("新 capability 应生效")
	}
	if err := st.rotateCapability("不存在", HashToken(newCap)); err != ErrNoInbox {
		t.Fatalf("不存在的邮箱轮换应报 ErrNoInbox，得到 %v", err)
	}
}

// TestStoreDeleteInbox 删除邮箱连消息一起清掉。
func TestStoreDeleteInbox(t *testing.T) {
	st := newTestStore(t, time.Hour)
	handle, secret, cap := testCreds()
	register(t, st, handle, secret, cap)
	env := fakeEnvelope(t, 32)
	if err := st.submit(handle, "m1", env, "", 1<<20, 100); err != nil {
		t.Fatal(err)
	}
	if err := st.deleteInbox(handle); err != nil {
		t.Fatal(err)
	}
	if n := st.queued(handle); n != 0 {
		t.Fatal("删除邮箱后消息应清空")
	}
	if st.capValid(handle, cap) {
		t.Fatal("删除邮箱后 capability 应失效")
	}
}

// TestAuthHMACVectors 挑战应答的域分隔与句柄绑定：换 handle 后应答失效
// （防跨邮箱重放）。
func TestAuthHMACVectors(t *testing.T) {
	handle, secret, _ := testCreds()
	nonce := make([]byte, 32)
	_, _ = rand.Read(nonce)
	hash := HashToken(secret)
	resp := AuthResponse(hash, handle, nonce)
	if !VerifyAuthResponse(hash, handle, nonce, resp) {
		t.Fatal("正确应答应通过")
	}
	other, _, _ := testCreds()
	if VerifyAuthResponse(hash, other, nonce, resp) {
		t.Fatal("换 handle 的重放应答不应通过")
	}
	// 篡改一个字节的应答不应通过（注意不能只用大小写变化——hex 解码不分大小写）
	tampered := "0" + resp[1:]
	if tampered == resp {
		tampered = "1" + resp[1:]
	}
	if VerifyAuthResponse(hash, handle, nonce, tampered) {
		t.Fatal("篡改的应答不应通过")
	}
}
