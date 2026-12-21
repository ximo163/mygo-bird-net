package chat

// 中继离线私聊的端到端测试：真实中继服务（TLS 回环）+ 两个真实 Hub。
// 在线配对交换 relay-info → 断开 → 离线文本经密文信封投递 → 对端轮询解密落库。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"birdnet/internal/relay"
	"birdnet/internal/relayclient"
)

// newTestRelay 起一个供 chat 测试使用的中继服务。
func newTestRelay(t *testing.T) (*relay.Server, string) {
	t.Helper()
	dir := t.TempDir()
	srv, err := relay.NewServer(dir, relay.Options{Rate: 100000, Burst: 100000})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	if err := srv.Listen("127.0.0.1:0"); err != nil {
		t.Fatalf("relay.Listen: %v", err)
	}
	t.Cleanup(srv.Close)
	return srv, dir
}

func relayURL(srv *relay.Server) string {
	return relayclient.FormatURL(srv.Addr(), srv.Pin())
}

// pairAndExchangeRelayInfo 让两个 hub 直连配对，并等双方都把对方的中继
// 收件地址与离线加密材料缓存好。
func pairAndExchangeRelayInfo(t *testing.T, alice, bob *Hub) {
	t.Helper()
	port, err := bob.Listen(0)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	if _, err := alice.Connect(addr(port), bob.Fingerprint()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitFor(t, waitQuick, func() bool { return bob.IsOnline(alice.Fingerprint()) }, "Bob 未见 Alice 上线")
	waitFor(t, waitQuick, func() bool {
		_, okA := alice.Store().RelayPeer(bob.Fingerprint())
		_, okB := bob.Store().RelayPeer(alice.Fingerprint())
		return okA && okB
	}, "双方未交换齐中继收件地址/加密材料")
}

func addr(port int) string {
	return fmt.Sprintf("127.0.0.1:%d", port)
}

// TestRelayOfflineTextE2E 验收主测：离线文本经中继全链路送达，且中继库里
// 只有密文（哨兵扫描）。投递路径是真实的：密封 → outbox → submit → poll →
// 解密 → 落库 → ack。
func TestRelayOfflineTextE2E(t *testing.T) {
	fastRelayTicks(t)
	srv, relayDir := newTestRelay(t)
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)

	if err := alice.ConfigureRelay(relayURL(srv)); err != nil {
		t.Fatalf("alice ConfigureRelay: %v", err)
	}
	if err := bob.ConfigureRelay(relayURL(srv)); err != nil {
		t.Fatalf("bob ConfigureRelay: %v", err)
	}
	pairAndExchangeRelayInfo(t, alice, bob)

	// 断开：Bob 离线
	bob.Disconnect(alice.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !alice.IsOnline(bob.Fingerprint()) }, "Alice 未见 Bob 离线")

	// 离线文本：立即记入 Alice 发件（语义：已投到本机发件队列）
	sentinel := "离线哨兵X7q-明文绝不该进中继库"
	if _, err := alice.SendText(bob.Fingerprint(), sentinel); err != nil {
		t.Fatalf("离线 SendText: %v", err)
	}
	out := alice.Store().History(bob.Fingerprint(), 10)
	found := false
	for _, m := range out {
		if m.Dir == "out" && m.Text == sentinel {
			found = true
		}
	}
	if !found {
		t.Fatal("Alice 的发件记录应包含离线文本")
	}

	// Bob 的中继轮询把信取回来：解密落库
	waitFor(t, waitXfer, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 20) {
			if m.Dir == "in" && m.Text == sentinel {
				return true
			}
		}
		return false
	}, "Bob 未收到中继离线消息")

	// 密文存储验证：扫描中继数据库，哨兵明文与凭证都不得出现
	srv.Close()
	sentinels := []string{sentinel}
	if cfg, ok := alice.Store().RelayConfig(); ok {
		sentinels = append(sentinels, cfg.Secret, cfg.Capability)
	}
	if cfg, ok := bob.Store().RelayConfig(); ok {
		sentinels = append(sentinels, cfg.Secret, cfg.Capability)
	}
	matches, err := filepath.Glob(filepath.Join(relayDir, "relay.db*"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("找不到中继数据库: %v", err)
	}
	total := 0
	for _, f := range matches {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		total += len(data)
		for _, s := range sentinels {
			if strings.Contains(string(data), s) {
				t.Fatalf("中继数据库 %s 含明文哨兵——密文存储验证失败", filepath.Base(f))
			}
		}
	}
	if total == 0 {
		t.Fatal("数据库扫描无效（没有内容）")
	}
}

// TestRelayOfflineDedupe 同一离线消息处理两次：按消息 ID 去重只落一次库。
func TestRelayOfflineDedupe(t *testing.T) {
	fastRelayTicks(t)
	srv, _ := newTestRelay(t)
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	if err := alice.ConfigureRelay(relayURL(srv)); err != nil {
		t.Fatal(err)
	}
	if err := bob.ConfigureRelay(relayURL(srv)); err != nil {
		t.Fatal(err)
	}
	pairAndExchangeRelayInfo(t, alice, bob)

	env, err := alice.sealOfflineText(bob.Fingerprint(), "dedupe-msg-1", "重复投递测试")
	if err != nil {
		t.Fatalf("sealOfflineText: %v", err)
	}
	m := relay.Message{ID: "r1", Envelope: env, Digest: relay.DigestOf(env)}
	bob.processRelayMessage(m)
	bob.processRelayMessage(m) // 重试/重复投递：应被去重

	count := 0
	for _, msg := range bob.Store().History(alice.Fingerprint(), 20) {
		if msg.Text == "重复投递测试" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("同一消息应只落一次库，实际 %d 次", count)
	}
}

// TestRelayOfflineNoRoute 对方没有中继收件地址时：离线发送报清晰错误，
// 不静默丢消息。
func TestRelayOfflineNoRoute(t *testing.T) {
	alice, _ := newTestHub(t)
	eve, _ := newTestHub(t) // Eve 不配置中继

	port, err := eve.Listen(0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alice.Connect(addr(port), eve.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, waitQuick, func() bool { return eve.IsOnline(alice.Fingerprint()) }, "Eve 未见 Alice")
	eve.Disconnect(alice.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !alice.IsOnline(eve.Fingerprint()) }, "Alice 未见 Eve 离线")

	_, err = alice.SendText(eve.Fingerprint(), "你在吗")
	if err == nil {
		t.Fatal("对方无中继信息时离线发送应报错")
	}
	if !strings.Contains(err.Error(), "中继") {
		t.Fatalf("错误应说明缺中继材料，得到 %v", err)
	}
	// 失败的消息不应记入发件
	for _, m := range alice.Store().History(eve.Fingerprint(), 10) {
		if m.Text == "你在吗" {
			t.Fatal("发送失败的消息不应落库")
		}
	}
}

// TestRelayOutboxRetry 中继不可达时消息留在发件队列，中继恢复后补投成功
// （用同数据目录重启中继保持 pin 不变）。
func TestRelayOutboxRetry(t *testing.T) {
	fastRelayTicks(t)
	srv, relayDir := newTestRelay(t)
	alice, _ := newTestHub(t)
	bob, _ := newTestHub(t)
	if err := alice.ConfigureRelay(relayURL(srv)); err != nil {
		t.Fatal(err)
	}
	if err := bob.ConfigureRelay(relayURL(srv)); err != nil {
		t.Fatal(err)
	}
	pairAndExchangeRelayInfo(t, alice, bob)
	bob.Disconnect(alice.Fingerprint())
	waitFor(t, waitQuick, func() bool { return !alice.IsOnline(bob.Fingerprint()) }, "Alice 未见 Bob 离线")

	// 记住端口，杀掉中继：投递失败进退避
	addrStr := srv.Addr()
	srv.Close()
	text := "中继挂了也要送达"
	if _, err := alice.SendText(bob.Fingerprint(), text); err != nil {
		t.Fatalf("离线 SendText 本身应成功（入队）: %v", err)
	}
	// 等首次投递失败发生（退避生效）
	waitFor(t, waitQuick, func() bool {
		for _, e := range alice.Store().relayOutboxDue() {
			if e.Peer == bob.Fingerprint() {
				return false // 还在到期队列里说明没失败过或还没被推迟
			}
		}
		var rows int
		err := alice.store.db.QueryRow(`SELECT COUNT(*) FROM relay_outbox WHERE peer = ? AND attempts > 0`, bob.Fingerprint()).Scan(&rows)
		return err == nil && rows > 0
	}, "投递未按预期失败退避")

	// 同数据目录重启中继（pin 不变），重置退避让循环立刻重试
	srv2, err := relay.NewServer(relayDir, relay.Options{Rate: 100000, Burst: 100000})
	if err != nil {
		t.Fatalf("重启中继: %v", err)
	}
	if err := srv2.Listen(addrStr); err != nil {
		t.Fatalf("中继重听同端口失败: %v", err)
	}
	defer srv2.Close()
	if srv2.Pin() != srv.Pin() {
		t.Fatal("重启后 pin 应不变")
	}
	if _, err := alice.store.db.Exec(`UPDATE relay_outbox SET next_retry = 0`); err != nil {
		t.Fatal(err)
	}

	// Bob 的轮询循环还活着（它自己在退避重连），最终应收到
	waitFor(t, waitResume, func() bool {
		for _, m := range bob.Store().History(alice.Fingerprint(), 20) {
			if m.Dir == "in" && m.Text == text {
				return true
			}
		}
		return false
	}, "中继恢复后 Bob 未收到补投的消息")
}

// TestConfigureRelayPinImmutable pin 纪律：重配成不同 pin 必须显式拒绝；
// 同地址重配沿用原邮箱凭证。
func TestConfigureRelayPinImmutable(t *testing.T) {
	srv1, _ := newTestRelay(t)
	srv2, _ := newTestRelay(t)
	alice, _ := newTestHub(t)

	if err := alice.ConfigureRelay(relayURL(srv1)); err != nil {
		t.Fatal(err)
	}
	cfg1, _ := alice.Store().RelayConfig()

	// 不同 pin：拒绝，必须先显式清除
	err := alice.ConfigureRelay(relayURL(srv2))
	if err == nil || !strings.Contains(err.Error(), "pin") {
		t.Fatalf("换 pin 重配应被拒，得到 %v", err)
	}
	// 同地址同 pin 重配：成功且沿用原邮箱
	if err := alice.ConfigureRelay(relayURL(srv1)); err != nil {
		t.Fatalf("同中继重配应成功: %v", err)
	}
	cfg2, _ := alice.Store().RelayConfig()
	if cfg2.Handle != cfg1.Handle {
		t.Fatal("同中继重配应沿用原邮箱句柄")
	}
	// 显式清除后可以换中继
	if err := alice.ClearRelay(); err != nil {
		t.Fatal(err)
	}
	if alice.RelayConfigured() {
		t.Fatal("清除后应未配置")
	}
	if err := alice.ConfigureRelay(relayURL(srv2)); err != nil {
		t.Fatalf("清除后重配新中继应成功: %v", err)
	}
	cfg3, _ := alice.Store().RelayConfig()
	if cfg3.Handle == cfg1.Handle {
		t.Fatal("换中继应生成新邮箱")
	}
}

// TestRelayInfoFrameShape relay-info 帧的内容来自本机配置。
func TestRelayInfoFrameShape(t *testing.T) {
	srv, _ := newTestRelay(t)
	alice, _ := newTestHub(t)
	if f := alice.relayInfoFrame(); f != nil {
		t.Fatal("未配置中继时不应产生 relay-info 帧")
	}
	if err := alice.ConfigureRelay(relayURL(srv)); err != nil {
		t.Fatal(err)
	}
	f := alice.relayInfoFrame()
	if f == nil || f.RelayPin != srv.Pin() || f.RelayHandle == "" || f.RelayCapability == "" {
		t.Fatalf("relay-info 帧内容不对: %+v", f)
	}
}
