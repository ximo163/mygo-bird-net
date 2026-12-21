package relay_test

// 端到端测试：真实 TLS 回环上的中继服务与客户端。覆盖计划验收项——
// 密文存储验证（数据库与日志无明文哨兵）、配额/TTL、认证失败、错误 pin 全失败路径。

import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"birdnet/internal/relay"
	"birdnet/internal/relayclient"
)

// newE2EServer 在临时目录起一个真实监听的中继（限流放宽，测试不想被令牌桶干扰）。
func newE2EServer(t *testing.T, opts relay.Options) (*relay.Server, string) {
	t.Helper()
	dir := t.TempDir()
	if opts.Rate == 0 {
		opts.Rate = 100000
	}
	if opts.Burst == 0 {
		opts.Burst = 100000
	}
	srv, err := relay.NewServer(dir, opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Listen("127.0.0.1:0"); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(srv.Close)
	return srv, dir
}

func e2eClient(t *testing.T, srv *relay.Server) *relayclient.Client {
	t.Helper()
	c, err := relayclient.New(srv.Addr(), srv.Pin())
	if err != nil {
		t.Fatalf("relayclient.New: %v", err)
	}
	return c
}

func mustCreds(t *testing.T) relayclient.Credentials {
	t.Helper()
	creds, err := relayclient.GenerateCredentials()
	if err != nil {
		t.Fatal(err)
	}
	return creds
}

func mustRegister(t *testing.T, c *relayclient.Client, creds relayclient.Credentials) {
	t.Helper()
	if err := c.Register(creds, 5*time.Second); err != nil {
		t.Fatalf("Register: %v", err)
	}
}

// validEnvelope 结构合法的密封信封（随机字节当密文——中继只验结构不验内容）。
func validEnvelope(t *testing.T, payload []byte) []byte {
	t.Helper()
	if len(payload) == 0 {
		payload = make([]byte, 64)
		if _, err := rand.Read(payload); err != nil {
			t.Fatal(err)
		}
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	env := map[string]any{
		"version":   1,
		"mode":      "prekey",
		"sid":       "e2e",
		"seq":       3,
		"nonce":     base64.StdEncoding.EncodeToString(nonce),
		"data":      base64.StdEncoding.EncodeToString(payload),
		"ephemeral": base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"signature": base64.StdEncoding.EncodeToString(make([]byte, 64)),
	}
	blob, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

// TestE2EHappyPath 注册→认证→投递→拉取→确认 全链路。
func TestE2EHappyPath(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{})
	c := e2eClient(t, srv)
	creds := mustCreds(t)
	mustRegister(t, c, creds)
	// 幂等：重复注册不报错
	mustRegister(t, c, creds)

	env := validEnvelope(t, nil)
	if err := c.Submit(creds.Handle, creds.Capability, "msg-1", env, 5*time.Second); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// 重复提交同一 msgID：幂等成功
	if err := c.Submit(creds.Handle, creds.Capability, "msg-1", env, 5*time.Second); err != nil {
		t.Fatalf("重复 Submit 应幂等成功: %v", err)
	}

	conn, err := c.Connect(creds, 5*time.Second)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer conn.Close()
	msgs, err := conn.Poll(10)
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	if len(msgs) != 1 || msgs[0].ID != "msg-1" {
		t.Fatalf("poll 应取到唯一一条 msg-1（重复提交不产生第二条）: %+v", msgs)
	}
	if string(msgs[0].Envelope) != string(env) {
		t.Fatal("取回信封与提交不一致")
	}
	// 未 ack 再取仍在（at-least-once）
	if msgs2, _ := conn.Poll(10); len(msgs2) != 1 {
		t.Fatal("未 ack 的消息应再次取出")
	}
	if err := conn.Ack([]string{"msg-1"}); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	// ack 幂等
	if err := conn.Ack([]string{"msg-1"}); err != nil {
		t.Fatalf("重复 Ack 应无效果: %v", err)
	}
	if msgs3, _ := conn.Poll(10); len(msgs3) != 0 {
		t.Fatal("ack 后队列应为空")
	}
	// 保活
	if err := c.Ping(5 * time.Second); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

// TestE2ERejectsPlaintextBusinessFrames 中继显式拒绝明文业务帧——
// 这是「只接受已密封信封」的协议防线，按验收要求独立成测。
func TestE2ERejectsPlaintextBusinessFrames(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{})
	c := e2eClient(t, srv)
	creds := mustCreds(t)
	mustRegister(t, c, creds)

	plaintexts := map[string]string{
		"text 明文":       `{"type":"text","id":"m1","text":"绝不该出现的明文正文"}`,
		"file-offer 明文": `{"type":"file-offer","fileName":"机密报表.xlsx","fileSize":1024}`,
		"folder 明文":     `{"type":"folder","folderAction":"begin","folderName":"内部资料"}`,
		"带文件路径的帧":       `{"type":"folder","folderAction":"dir","relPath":"秘密/路径/文件.txt"}`,
	}
	for name, blob := range plaintexts {
		err := c.Submit(creds.Handle, creds.Capability, "p-"+name, []byte(blob), 5*time.Second)
		if err == nil {
			t.Fatalf("%s 竟被中继接受", name)
		}
		if !strings.Contains(err.Error(), "拒绝非密文") {
			t.Fatalf("%s：错误应指明拒绝非密文，得到 %v", name, err)
		}
	}
	// 明文全被拒后，队列应是空的
	conn, err := c.Connect(creds, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if msgs, _ := conn.Poll(10); len(msgs) != 0 {
		t.Fatal("被拒的明文不应进入队列")
	}
}

// TestE2ECiphertextOnlyStorage 密文存储验证（验收项）：投递密文、尝试投递明文后，
// 扫描 relay.db 与 WAL 文件——secret、capability、明文正文、文件名、路径
// 全部不得出现。
func TestE2ECiphertextOnlyStorage(t *testing.T) {
	srv, dir := newE2EServer(t, relay.Options{})
	c := e2eClient(t, srv)
	creds := relayclient.Credentials{
		Handle:     "", // 由生成器填
		Secret:     "哨兵secret绝不该入库-7f3a9b2c1d",
		Capability: "哨兵capability绝不该入库-9e4c8a1f",
	}
	gen := mustCreds(t)
	creds.Handle = gen.Handle
	mustRegister(t, c, creds)

	// 合法密文投递（内容是随机字节，不含哨兵）
	env := validEnvelope(t, nil)
	if err := c.Submit(creds.Handle, creds.Capability, "cipher-1", env, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	// 明文业务帧携带哨兵，应被拒——它们绝不该落进数据库
	plaintexts := []string{
		`{"type":"text","text":"明文哨兵-Mq5xT9wZ 这是正文"}`,
		`{"type":"file-offer","fileName":"哨兵文件名-机密报表Q7.xlsx"}`,
		`{"type":"folder","relPath":"哨兵路径/内部/secret.txt","folderName":"哨兵群名-董事会"}`,
	}
	for i, blob := range plaintexts {
		if err := c.Submit(creds.Handle, creds.Capability, fmt.Sprintf("plain-%d", i), []byte(blob), 5*time.Second); err == nil {
			t.Fatal("明文帧应被拒绝")
		}
	}

	// 停服让 WAL checkpoint，然后扫描全部数据库文件
	srv.Close()
	sentinels := []string{
		"哨兵secret绝不该入库", "哨兵capability绝不该入库",
		creds.Secret, creds.Capability,
		"明文哨兵-Mq5xT9wZ", "哨兵文件名-机密报表Q7", "哨兵路径", "哨兵群名",
	}
	matches, err := filepath.Glob(filepath.Join(dir, "relay.db*"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("找不到中继数据库文件: %v", err)
	}
	scanned := 0
	for _, f := range matches {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("读取 %s: %v", f, err)
		}
		scanned += len(data)
		for _, s := range sentinels {
			if strings.Contains(string(data), s) {
				t.Fatalf("数据库文件 %s 含哨兵 %q —— 中继存了不该存的东西", filepath.Base(f), s)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("数据库文件为空，扫描无效")
	}
	// 反向佐证：密文信封确实存过（digest 应可在库里找到——投递成功过）。
	// 注意投递未被 ack，消息应仍在库里：用 digest 的字节存在性佐证扫描有意义。
	digest := relay.DigestOf(env)
	found := false
	for _, f := range matches {
		data, _ := os.ReadFile(f)
		if strings.Contains(string(data), digest) {
			found = true
		}
	}
	if !found {
		t.Fatal("密文摘要应存在于数据库（说明扫描确实覆盖了存储内容）")
	}
}

// TestE2EAuthFailure 认证失败路径：错误 secret、不存在的邮箱、未认证先 poll。
func TestE2EAuthFailure(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{})
	c := e2eClient(t, srv)
	creds := mustCreds(t)
	mustRegister(t, c, creds)

	// 错误 secret：HMAC 对不上
	wrong := creds
	wrong.Secret = "错误的secret"
	if _, err := c.Connect(wrong, 5*time.Second); err == nil {
		t.Fatal("错误 secret 应认证失败")
	} else if !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("错误应指明认证失败，得到 %v", err)
	}

	// 不存在的邮箱
	ghost := mustCreds(t)
	if _, err := c.Connect(ghost, 5*time.Second); err == nil {
		t.Fatal("未注册的邮箱应认证失败")
	}

	// 未认证直接 poll：协议层拒绝。客户端库没有这条路（Connect 必先认证），
	// 用原始连接验证服务端防线。
	raw := rawConn(t, srv.Addr())
	defer raw.close()
	raw.send(&relay.Frame{Type: relay.TypePoll, Handle: creds.Handle, Limit: 10, ID: "x1"})
	resp := raw.recv(t)
	if resp.OK || !strings.Contains(resp.Err, "认证") {
		t.Fatalf("未认证 poll 应被拒，得到 %+v", resp)
	}
	// 未认证 ack / revoke 同样被拒
	raw.send(&relay.Frame{Type: relay.TypeAck, Handle: creds.Handle, MsgIDs: []string{"m"}, ID: "x2"})
	if resp := raw.recv(t); resp.OK {
		t.Fatal("未认证 ack 应被拒")
	}
	raw.send(&relay.Frame{Type: relay.TypeRevoke, Handle: creds.Handle, Action: "delete-inbox", ID: "x3"})
	if resp := raw.recv(t); resp.OK {
		t.Fatal("未认证 revoke 应被拒")
	}
}

// TestE2EWrongPin 错误 pin 全失败路径：证书 pin 不符时，注册/认证/提交/保活
// 全部在建连阶段失败——绝不静默信任新身份。
func TestE2EWrongPin(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{})
	goodPin := srv.Pin()
	// 造一个合法格式但错误的 pin
	badPin := strings.Repeat("ab", 32)
	if badPin == goodPin {
		t.Fatal("测试 pin 撞车（不可能）")
	}
	bad, err := relayclient.New(srv.Addr(), badPin)
	if err != nil {
		t.Fatalf("构造客户端不该失败（pin 格式合法）: %v", err)
	}
	creds := mustCreds(t)
	for name, fn := range map[string]func() error{
		"Ping":     func() error { return bad.Ping(3 * time.Second) },
		"Register": func() error { return bad.Register(creds, 3*time.Second) },
		"Connect": func() error {
			_, err := bad.Connect(creds, 3*time.Second)
			return err
		},
		"Submit": func() error {
			return bad.Submit(creds.Handle, creds.Capability, "m", validEnvelope(t, nil), 3*time.Second)
		},
	} {
		err := fn()
		if err == nil {
			t.Fatalf("%s：错误 pin 下竟成功", name)
		}
		if !errors.Is(err, relayclient.ErrPinMismatch) && !strings.Contains(err.Error(), "pin") {
			t.Fatalf("%s：失败原因应指向 pin 不匹配，得到 %v", name, err)
		}
	}
	// 正确 pin 对照组：能通
	good := e2eClient(t, srv)
	if err := good.Ping(3 * time.Second); err != nil {
		t.Fatalf("正确 pin 应能连通: %v", err)
	}
}

// TestE2EWrongCapability 投递能力无效：capability 不符时 submit 被拒。
func TestE2EWrongCapability(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{})
	c := e2eClient(t, srv)
	creds := mustCreds(t)
	mustRegister(t, c, creds)
	err := c.Submit(creds.Handle, "错误capability", "m1", validEnvelope(t, nil), 5*time.Second)
	if err == nil {
		t.Fatal("错误 capability 应被拒")
	}
	if !strings.Contains(err.Error(), "能力") {
		t.Fatalf("错误应指明能力无效，得到 %v", err)
	}
	// 不存在的邮箱同样不行
	ghost := mustCreds(t)
	if err := c.Submit(ghost.Handle, ghost.Capability, "m1", validEnvelope(t, nil), 5*time.Second); err == nil {
		t.Fatal("向不存在的邮箱投递应失败")
	}
}

// TestE2EQuota 服务端配额生效（用小配额起服务）。
func TestE2EQuota(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{MaxMessages: 2})
	c := e2eClient(t, srv)
	creds := mustCreds(t)
	mustRegister(t, c, creds)
	env := validEnvelope(t, nil)
	for i, id := range []string{"a", "b"} {
		if err := c.Submit(creds.Handle, creds.Capability, id, env, 5*time.Second); err != nil {
			t.Fatalf("第 %d 条应成功: %v", i, err)
		}
	}
	err := c.Submit(creds.Handle, creds.Capability, "c", env, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "配额") {
		t.Fatalf("第 3 条应触发配额，得到 %v", err)
	}
}

// TestE2ETTL 短 TTL 的服务：过期消息不再取出。
func TestE2ETTL(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{TTL: 300 * time.Millisecond})
	c := e2eClient(t, srv)
	creds := mustCreds(t)
	mustRegister(t, c, creds)
	if err := c.Submit(creds.Handle, creds.Capability, "m1", validEnvelope(t, nil), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	conn, err := c.Connect(creds, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if msgs, _ := conn.Poll(10); len(msgs) != 1 {
		t.Fatal("TTL 内应能取出消息")
	}
	time.Sleep(600 * time.Millisecond)
	if msgs, _ := conn.Poll(10); len(msgs) != 0 {
		t.Fatal("过期后消息不应再取出")
	}
}

// TestE2ECancelAndRevoke 撤回与吊销：未投递可撤、投递过不可撤；
// 轮换 capability 后旧令牌失效；删除邮箱后一切失效。
func TestE2ECancelAndRevoke(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{})
	c := e2eClient(t, srv)
	creds := mustCreds(t)
	mustRegister(t, c, creds)
	env := validEnvelope(t, nil)

	// 未投递：可撤
	if err := c.Submit(creds.Handle, creds.Capability, "cancel-me", env, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := c.Cancel(creds.Handle, creds.Capability, "cancel-me", 5*time.Second); err != nil {
		t.Fatalf("撤回未投递消息应成功: %v", err)
	}
	// 已投递（poll 过）：不可撤
	if err := c.Submit(creds.Handle, creds.Capability, "delivered", env, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	conn, err := c.Connect(creds, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if msgs, _ := conn.Poll(10); len(msgs) != 1 {
		t.Fatal("应取到一条")
	}
	if err := c.Cancel(creds.Handle, creds.Capability, "delivered", 5*time.Second); err == nil {
		t.Fatal("已投递的消息不应可撤")
	}

	// 轮换 capability：旧令牌失效、新令牌可用
	gen := mustCreds(t)
	newCap := gen.Capability
	if err := conn.RotateCapability(newCap); err != nil {
		t.Fatalf("RotateCapability: %v", err)
	}
	if err := c.Submit(creds.Handle, creds.Capability, "old-cap", env, 5*time.Second); err == nil {
		t.Fatal("旧 capability 应已失效")
	}
	if err := c.Submit(creds.Handle, newCap, "new-cap", env, 5*time.Second); err != nil {
		t.Fatalf("新 capability 应可用: %v", err)
	}

	// 删除邮箱：投递与认证都失败
	if err := conn.DeleteInbox(); err != nil {
		t.Fatalf("DeleteInbox: %v", err)
	}
	conn.Close()
	if err := c.Submit(creds.Handle, newCap, "after-delete", env, 5*time.Second); err == nil {
		t.Fatal("删除邮箱后投递应失败")
	}
	if _, err := c.Connect(creds, 5*time.Second); err == nil {
		t.Fatal("删除邮箱后认证应失败")
	}
}

// TestE2EGroupAdminUnimplemented 群管理显式返回未实现（阶段 4 启用）。
func TestE2EGroupAdminUnimplemented(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{})
	raw := rawConn(t, srv.Addr())
	defer raw.close()
	raw.send(&relay.Frame{Type: relay.TypeGroupAdmin, ID: "g1"})
	resp := raw.recv(t)
	if resp.OK {
		t.Fatal("group-admin 不应成功")
	}
	if !strings.Contains(resp.Err, "尚未启用") {
		t.Fatalf("应明确返回未启用，得到 %q", resp.Err)
	}
}

// TestE2ERateLimit 基础限流：小令牌桶下突发注册/提交被拒。
func TestE2ERateLimit(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{Rate: 1, Burst: 2})
	c := e2eClient(t, srv)
	creds := mustCreds(t)
	mustRegister(t, c, creds) // 1 token
	env := validEnvelope(t, nil)
	if err := c.Submit(creds.Handle, creds.Capability, "r1", env, 5*time.Second); err != nil {
		t.Fatal(err) // 1 token（桶空）
	}
	// 接下来的 submit 应被限流（桶补得太慢）
	err := c.Submit(creds.Handle, creds.Capability, "r2", env, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "频繁") {
		t.Fatalf("突发请求应被限流，得到 %v", err)
	}
}

// TestE2ECancelRateLimit cancel 同样耗限流令牌：连续 cancel 抽干小令牌桶后，
// 下一次被限流拒绝（修复前 cancel 不过闸，持 capability 者可高频撤回制造
// SQLite 写路径 churn）。对照组：限流余量耗尽时 poll/ack 不受影响——它们
// 本来就不耗令牌，维持现状。
func TestE2ECancelRateLimit(t *testing.T) {
	srv, _ := newE2EServer(t, relay.Options{Rate: 1, Burst: 2})
	c := e2eClient(t, srv)
	creds := mustCreds(t)
	mustRegister(t, c, creds) // 1 token（桶 2→1）

	// 连续 cancel 第 1 次：拿到最后一个令牌、过闸进到业务层——目标消息不存在，
	// 按撤回语义报「无法撤回」而不是限流错。
	err := c.Cancel(creds.Handle, creds.Capability, "never-submitted", 5*time.Second) // 1 token（桶空）
	if err == nil || !strings.Contains(err.Error(), "无法撤回") {
		t.Fatalf("第 1 次 cancel 应过闸后按撤回语义报错，得到 %v", err)
	}
	// 连续 cancel 第 2 次：桶空，被限流拒绝——修复前这里仍会报「无法撤回」。
	err = c.Cancel(creds.Handle, creds.Capability, "never-submitted", 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "频繁") {
		t.Fatalf("桶空后的连续 cancel 应被限流拒绝，得到 %v", err)
	}

	// 对照组：poll/ack 不耗令牌，限流下照常工作。等桶补回一个令牌完成邮箱认证
	//（auth-response 耗令牌），随后在限流余量重新见底时 poll/ack 不受影响。
	time.Sleep(1100 * time.Millisecond)
	conn, err := c.Connect(creds, 5*time.Second)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer conn.Close()
	if msgs, err := conn.Poll(10); err != nil {
		t.Fatalf("限流下 poll 不应受影响: %v", err)
	} else if len(msgs) != 0 {
		t.Fatalf("未被投递过的邮箱 poll 应为空，得到 %d 条", len(msgs))
	}
	if err := conn.Ack([]string{"never-submitted"}); err != nil {
		t.Fatalf("限流下 ack 不应受影响: %v", err)
	}
}

// TestE2EPinStableAcrossRestart 同一数据目录重启：pin 不变（身份密钥持久化）。
func TestE2EPinStableAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	srv1, err := relay.NewServer(dir, relay.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv1.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	pin1 := srv1.Pin()
	srv1.Close()

	srv2, err := relay.NewServer(dir, relay.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if srv2.Pin() != pin1 {
		t.Fatal("同数据目录重启后 pin 应不变")
	}
	srv2.Close()
}

// ---- 原始连接助手（验证服务端协议防线，不走客户端库的封装）----

type rawTestConn struct {
	conn *tls.Conn
	r    *bufio.Reader
}

func rawConn(t *testing.T, addr string) *rawTestConn {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("裸连失败: %v", err)
	}
	rc := &rawTestConn{conn: conn, r: bufio.NewReaderSize(conn, 1<<16)}
	// 服务端先下发 auth-challenge，读掉
	f := rc.recv(t)
	if f.Type != relay.TypeAuthChallenge {
		t.Fatalf("首帧应为 auth-challenge，得到 %q", f.Type)
	}
	return rc
}

func (rc *rawTestConn) close() { _ = rc.conn.Close() }

func (rc *rawTestConn) send(f *relay.Frame) {
	data, err := json.Marshal(f)
	if err != nil {
		panic(err)
	}
	data = append(data, '\n')
	if _, err := rc.conn.Write(data); err != nil {
		panic(err)
	}
}

func (rc *rawTestConn) recv(t *testing.T) *relay.Frame {
	t.Helper()
	_ = rc.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var out []byte
	for {
		chunk, err := rc.r.ReadSlice('\n')
		out = append(out, chunk...)
		if err == nil {
			break
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		t.Fatalf("读帧失败: %v", err)
	}
	var f relay.Frame
	if err := json.Unmarshal(out, &f); err != nil {
		t.Fatalf("帧解析失败: %v", err)
	}
	return &f
}
