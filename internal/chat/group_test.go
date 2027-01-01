package chat

// 群聊端到端测试：三个真实 Hub（TLS 回环直连）+ 真实 loopback 中继。
// 覆盖计划验收项：邀请、移除、退出、创建者退出与 ownerless、重复/离线
// 消息、部分已读、新成员无历史。

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"birdnet/internal/cryptoenvelope"
	"birdnet/internal/proto"
)

// connectPair 让 x 拨号连 y 并等双方会话都建立。
func connectPair(t *testing.T, x, y *Hub) {
	t.Helper()
	port, err := y.Listen(0)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	if _, err := x.Connect(addr(port), y.Fingerprint()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { return y.IsOnline(x.Fingerprint()) }, "对端未见上线")
}

// trioHubs 建三个两两直连的 hub（群消息在线分发依赖直连会话）。
func trioHubs(t *testing.T) (alice, bob, carol *Hub) {
	t.Helper()
	alice, _ = newTestHub(t)
	bob, _ = newTestHub(t)
	carol, _ = newTestHub(t)
	connectPair(t, alice, bob)
	connectPair(t, alice, carol)
	connectPair(t, bob, carol)
	return alice, bob, carol
}

func waitGroupOn(t *testing.T, h *Hub, what string) GroupInfo {
	t.Helper()
	var g GroupInfo
	waitFor(t, 8*time.Second, func() bool {
		for _, it := range h.Groups() {
			g = it
			return true
		}
		return false
	}, what)
	return g
}

func groupHasText(h *Hub, groupID, text string) bool {
	for _, m := range h.Store().History(groupID, 100) {
		if m.Text == text {
			return true
		}
	}
	return false
}

func memberState(h *Hub, groupID, fp string) string {
	m, ok := h.Store().GroupMember(groupID, fp)
	if !ok {
		return ""
	}
	return m.State
}

// TestGroupCreateChatAndPartialRead 主流程：建群（含邀请分发）→ 群文本 →
// 部分已读（一名成员读、另一名不读，已读 x 如实记账）→ 逐收件人投递状态。
func TestGroupCreateChatAndPartialRead(t *testing.T) {
	alice, bob, carol := trioHubs(t)

	g, err := alice.CreateGroup("周末爬山", []string{bob.Fingerprint(), carol.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if !IsGroupID(g.ID) {
		t.Fatalf("群 ID 应在 g: 命名空间，实际 %q", g.ID)
	}

	// 两名成员都经直连收到入群状态
	bg := waitGroupOn(t, bob, "Bob 未收到入群状态")
	cg := waitGroupOn(t, carol, "Carol 未收到入群状态")
	if bg.ID != g.ID || cg.ID != g.ID {
		t.Fatalf("成员群 ID 不一致：%q / %q / %q", g.ID, bg.ID, cg.ID)
	}
	if bg.Title != "周末爬山" {
		t.Fatalf("群名称未同步: %q", bg.Title)
	}
	// 成员快照完整：创建者 + 两名成员
	if n := len(bob.Store().GroupMembers(g.ID)); n != 3 {
		t.Fatalf("Bob 的群成员快照应有 3 人，实际 %d", n)
	}

	// Alice 发群文本：两名成员都应收到，发送者归属正确
	sent, err := alice.SendGroupText(g.ID, "周六早上七点山门见")
	if err != nil {
		t.Fatalf("SendGroupText: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool { return groupHasText(bob, g.ID, "周六早上七点山门见") }, "Bob 未收到群消息")
	waitFor(t, 8*time.Second, func() bool { return groupHasText(carol, g.ID, "周六早上七点山门见") }, "Carol 未收到群消息")
	for _, m := range bob.Store().History(g.ID, 10) {
		if m.Text == "周六早上七点山门见" {
			if m.SenderFP != alice.Fingerprint() {
				t.Fatalf("群消息发送者归属错误: %q", m.SenderFP)
			}
			if m.Dir != "in" {
				t.Fatalf("收到的群消息方向应为 in: %q", m.Dir)
			}
		}
	}

	// 逐收件人投递状态：两人在线直连，应都是 delivered
	st := alice.GroupDelivery(sent.ID)
	if st[bob.Fingerprint()] != "delivered" || st[carol.Fingerprint()] != "delivered" {
		t.Fatalf("在线成员的投递状态应为 delivered: %v", st)
	}

	// 部分已读：只有 Bob 读，Alice 记账 1（Carol 未读不计）
	if err := bob.SendGroupRead(g.ID, []string{sent.ID}); err != nil {
		t.Fatalf("SendGroupRead: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool {
		return alice.GroupReadCounts(g.ID, []string{sent.ID})[sent.ID] == 1
	}, "Alice 未收到 Bob 的群已读回执")
	if n := alice.GroupReadCounts(g.ID, []string{sent.ID})[sent.ID]; n != 1 {
		t.Fatalf("部分已读应为 1 人，实际 %d", n)
	}

	// Carol 读后变成 2——按人记账而不是按回执次数
	if err := carol.SendGroupRead(g.ID, []string{sent.ID}); err != nil {
		t.Fatalf("SendGroupRead: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool {
		return alice.GroupReadCounts(g.ID, []string{sent.ID})[sent.ID] == 2
	}, "Alice 未收到 Carol 的群已读回执")
}

// TestGroupNewMemberNoHistory 新成员只收到入群后的消息，不补历史。
func TestGroupNewMemberNoHistory(t *testing.T) {
	alice, bob, carol := trioHubs(t)

	g, err := alice.CreateGroup("项目周报", []string{bob.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	waitGroupOn(t, bob, "Bob 未收到入群状态")

	if _, err := alice.SendGroupText(g.ID, "入群前的消息"); err != nil {
		t.Fatalf("SendGroupText: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool { return groupHasText(bob, g.ID, "入群前的消息") }, "Bob 未收到第一条")

	// 邀请 Carol：轮换世代、全量重发状态
	if err := alice.InviteGroupMember(g.ID, carol.Fingerprint()); err != nil {
		t.Fatalf("InviteGroupMember: %v", err)
	}
	waitGroupOn(t, carol, "Carol 未收到入群状态")

	if _, err := alice.SendGroupText(g.ID, "入群后的消息"); err != nil {
		t.Fatalf("SendGroupText: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool { return groupHasText(carol, g.ID, "入群后的消息") }, "Carol 未收到入群后的消息")
	if groupHasText(carol, g.ID, "入群前的消息") {
		t.Fatal("新成员不应收到入群前的历史消息")
	}
	waitFor(t, 8*time.Second, func() bool { return groupHasText(bob, g.ID, "入群后的消息") }, "老成员应照常收到新消息")
}

// TestGroupRemoveMember 创建者移除成员：世代轮换；被移除者此后发的消息因
// 「不再是在册成员」被其他成员拒收，其他成员的新消息它也解不开。
func TestGroupRemoveMember(t *testing.T) {
	alice, bob, carol := trioHubs(t)

	g, err := alice.CreateGroup("值日表", []string{bob.Fingerprint(), carol.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	waitGroupOn(t, bob, "Bob 未入群")
	waitGroupOn(t, carol, "Carol 未入群")

	metaBefore, _ := alice.Store().GroupMeta(g.ID)
	if err := alice.RemoveGroupMember(g.ID, bob.Fingerprint()); err != nil {
		t.Fatalf("RemoveGroupMember: %v", err)
	}
	metaAfter, _ := alice.Store().GroupMeta(g.ID)
	if metaAfter.Epoch <= metaBefore.Epoch {
		t.Fatalf("移除成员应轮换世代：%d → %d", metaBefore.Epoch, metaAfter.Epoch)
	}

	// 留下的成员收到新快照：Bob 不在其中
	waitFor(t, 8*time.Second, func() bool {
		return !carol.Store().IsGroupMember(g.ID, bob.Fingerprint())
	}, "Carol 未收到移除后的成员快照")

	// Alice 发新消息：Carol 收到，Bob 收不到（没有新世代密钥）
	if _, err := alice.SendGroupText(g.ID, "移除后的消息"); err != nil {
		t.Fatalf("SendGroupText: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool { return groupHasText(carol, g.ID, "移除后的消息") }, "Carol 未收到移除后的消息")
	time.Sleep(300 * time.Millisecond)
	if groupHasText(bob, g.ID, "移除后的消息") {
		t.Fatal("被移除的成员不应再解开新消息")
	}

	// 被移除者用旧世代密钥伪造/重发消息：在册成员按「发送者已不在册」拒收。
	// 白盒构造：Bob 手里还有旧密钥，直接以 Bob 身份签名一封群信封喂给 Carol。
	key, epoch, err := bob.Store().CurrentGroupKey(g.ID)
	if err != nil {
		t.Fatalf("Bob 本地应有旧世代密钥: %v", err)
	}
	payload := proto.GroupPayload{
		Type: "text", ID: "forged-1",
		SenderFP: bob.Fingerprint(), SenderPub: ed25519.PublicKey(bob.id.PublicKey()),
		SenderDev: bob.id.DeviceID, Text: "被移除后伪造的消息",
	}
	plain, _ := json.Marshal(payload)
	seq, err := bob.Store().NextGroupSeq(g.ID, bob.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	env, err := cryptoenvelope.SealGroup(key, g.ID, epoch, seq, plain, bob.id.Sign)
	if err != nil {
		t.Fatal(err)
	}
	envJSON, _ := json.Marshal(env)
	before := len(carol.Store().History(g.ID, 100))
	carol.recvGroupEnvelope(envJSON, env)
	if after := len(carol.Store().History(g.ID, 100)); after != before {
		t.Fatal("被移除成员的消息应被成员资格验签拒收")
	}
}

// TestGroupLeaveRotatesKey 普通成员退出：公告发到各成员，创建者轮换世代，
// 退出者不能收发，留下的人照常。
func TestGroupLeaveRotatesKey(t *testing.T) {
	alice, bob, carol := trioHubs(t)

	g, err := alice.CreateGroup("羽毛球群", []string{bob.Fingerprint(), carol.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	waitGroupOn(t, bob, "Bob 未入群")
	waitGroupOn(t, carol, "Carol 未入群")

	metaBefore, _ := alice.Store().GroupMeta(g.ID)
	if err := bob.LeaveGroup(g.ID); err != nil {
		t.Fatalf("LeaveGroup: %v", err)
	}
	// Bob 本地立即标注退出
	if st := memberState(bob, g.ID, bob.Fingerprint()); st != "left" {
		t.Fatalf("退出者本地状态应为 left: %q", st)
	}
	// 退出后不能再发
	if _, err := bob.SendGroupText(g.ID, "退出后不该能发"); err == nil {
		t.Fatal("退出后发送应报错")
	}
	// Alice 收到退出公告并轮换世代
	waitFor(t, 8*time.Second, func() bool {
		if memberState(alice, g.ID, bob.Fingerprint()) != "left" {
			return false
		}
		meta, _ := alice.Store().GroupMeta(g.ID)
		return meta.Epoch > metaBefore.Epoch
	}, "Alice 未受理退出公告/未轮换世代")
	// Carol 也从轮换后的状态帧拿到新世代密钥，群聊照常
	if _, err := alice.SendGroupText(g.ID, "Bob 退出后的第一场"); err != nil {
		t.Fatalf("SendGroupText: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool { return groupHasText(carol, g.ID, "Bob 退出后的第一场") }, "Carol 未收到退出后的消息")
}

// TestGroupCreatorLeavesOwnerless 创建者退出：群不解散、标记 ownerless、
// 管理暂停（无人能邀请/移除/改名）、普通聊天继续、成员仍可退出。
func TestGroupCreatorLeavesOwnerless(t *testing.T) {
	alice, bob, carol := trioHubs(t)
	dave, _ := newTestHub(t)
	connectPair(t, bob, dave)

	g, err := alice.CreateGroup("旧友群", []string{bob.Fingerprint(), carol.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	waitGroupOn(t, bob, "Bob 未入群")
	waitGroupOn(t, carol, "Carol 未入群")

	if err := alice.LeaveGroup(g.ID); err != nil {
		t.Fatalf("creator LeaveGroup: %v", err)
	}
	// 群还在 Alice 本地列表（不解散），但 ownerless
	if meta, ok := alice.Store().GroupMeta(g.ID); !ok || !meta.Ownerless {
		t.Fatalf("创建者退出后本地应标记 ownerless: %+v ok=%v", meta, ok)
	}
	// 成员收到 ownerless 公告
	waitFor(t, 8*time.Second, func() bool {
		meta, ok := bob.Store().GroupMeta(g.ID)
		return ok && meta.Ownerless
	}, "Bob 未收到 ownerless 公告")
	waitFor(t, 8*time.Second, func() bool {
		meta, ok := carol.Store().GroupMeta(g.ID)
		return ok && meta.Ownerless
	}, "Carol 未收到 ownerless 公告")

	// 管理暂停：普通成员邀请/移除/改名全部拒绝
	if err := bob.InviteGroupMember(g.ID, dave.Fingerprint()); err == nil {
		t.Fatal("ownerless 群普通成员不应能邀请")
	}
	if err := bob.RenameGroup(g.ID, "新名字"); err == nil {
		t.Fatal("ownerless 群普通成员不应能改名")
	}
	if err := bob.RemoveGroupMember(g.ID, carol.Fingerprint()); err == nil {
		t.Fatal("ownerless 群普通成员不应能移除成员")
	}
	// 已退出的创建者本人也不能再管理
	if err := alice.RenameGroup(g.ID, "新名字"); err == nil {
		t.Fatal("已退出的创建者不应能改名")
	}

	// 普通聊天继续：Bob 发、Carol 收（世代不变、密钥不变）
	if _, err := bob.SendGroupText(g.ID, "创建者走了群还在"); err != nil {
		t.Fatalf("ownerless 群发消息失败: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool { return groupHasText(carol, g.ID, "创建者走了群还在") }, "ownerless 群消息未送达")

	// 成员仍可退出
	if err := carol.LeaveGroup(g.ID); err != nil {
		t.Fatalf("ownerless 群成员退出失败: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool {
		return memberState(bob, g.ID, carol.Fingerprint()) == "left"
	}, "ownerless 群的退出公告未送达")
}

// TestGroupOfflineViaRelay 离线群消息：创建时成员离线 → 群状态经 ECIES 投
// 中继邮箱；群文本（mode=group 信封）逐成员提交，离线成员经中继收信；
// 中继库里只有密文。
func TestGroupOfflineViaRelay(t *testing.T) {
	srv, relayDir := newTestRelay(t)
	alice, bob, carol := trioHubs(t)
	for _, h := range []*Hub{alice, bob, carol} {
		if err := h.ConfigureRelay(relayURL(srv)); err != nil {
			t.Fatalf("ConfigureRelay: %v", err)
		}
	}
	// 等中继收件地址在直连会话里交换完（relay-info 帧）
	waitFor(t, 8*time.Second, func() bool {
		_, okA := alice.Store().RelayPeer(bob.Fingerprint())
		_, okB := bob.Store().RelayPeer(alice.Fingerprint())
		_, okC := alice.Store().RelayPeer(carol.Fingerprint())
		return okA && okB && okC
	}, "中继收件地址未交换齐")

	// Bob 离线：断开与所有人的直连
	bob.Disconnect(alice.Fingerprint())
	bob.Disconnect(carol.Fingerprint())
	waitFor(t, 5*time.Second, func() bool {
		return !alice.IsOnline(bob.Fingerprint()) && !carol.IsOnline(bob.Fingerprint())
	}, "Bob 未离线")

	// Alice 建群拉 Bob+Carol：Bob 的入群状态只能走中继
	g, err := alice.CreateGroup("离线测试群", []string{bob.Fingerprint(), carol.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	// Bob 的中继轮询取回 ECIES 密封的群状态并入群
	waitFor(t, 20*time.Second, func() bool {
		for _, it := range bob.Groups() {
			if it.ID == g.ID {
				return true
			}
		}
		return false
	}, "Bob 未离线收到入群状态")

	// Alice 发群文本：Carol 直连（delivered），Bob 中继（queued→stored）
	sentinel := "离线群消息X9-明文绝不该进中继库"
	sent, err := alice.SendGroupText(g.ID, sentinel)
	if err != nil {
		t.Fatalf("SendGroupText: %v", err)
	}
	st := alice.GroupDelivery(sent.ID)
	if st[carol.Fingerprint()] != "delivered" {
		t.Fatalf("在线成员应直连送达: %v", st)
	}
	if st[bob.Fingerprint()] != "queued" && st[bob.Fingerprint()] != "stored" {
		t.Fatalf("离线成员应入中继发件队列: %v", st)
	}
	// 中继收下后状态转 stored
	waitFor(t, 10*time.Second, func() bool {
		return alice.GroupDelivery(sent.ID)[bob.Fingerprint()] == "stored"
	}, "中继未收下 Bob 的群消息")

	// Bob 轮询取回 mode=group 信封并落库
	waitFor(t, 20*time.Second, func() bool { return groupHasText(bob, g.ID, sentinel) }, "Bob 未离线收到群消息")

	// 中继库里只有密文：哨兵明文扫描
	srv.Close()
	matches, _ := filepath.Glob(relayDir + "/relay.db*")
	if len(matches) == 0 {
		t.Fatal("找不到中继数据库")
	}
	for _, f := range matches {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(sentinel)) {
			t.Fatalf("中继库 %s 含明文群消息", f)
		}
	}
}

// TestGroupDuplicateDelivery 重复投递幂等：同一信封原文两次受理（中继
// at-least-once）只落一条；同 ID 重密封的副本也被唯一索引挡下。
func TestGroupDuplicateDelivery(t *testing.T) {
	alice, bob, _ := trioHubs(t)

	g, err := alice.CreateGroup("去重测试群", []string{bob.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	waitGroupOn(t, bob, "Bob 未入群")

	// 白盒构造 Alice 的群信封，直接喂 Bob 的受理管线两次
	key, epoch, err := alice.Store().CurrentGroupKey(g.ID)
	if err != nil {
		t.Fatal(err)
	}
	seal := func() ([]byte, *cryptoenvelope.Envelope) {
		seq, err := alice.Store().NextGroupSeq(g.ID, alice.Fingerprint())
		if err != nil {
			t.Fatal(err)
		}
		payload := proto.GroupPayload{
			Type: "text", ID: "dup-msg-1",
			SenderFP: alice.Fingerprint(), SenderPub: ed25519.PublicKey(alice.id.PublicKey()),
			SenderDev: alice.id.DeviceID, Text: "重复投递幂等测试",
		}
		plain, _ := json.Marshal(payload)
		env, err := cryptoenvelope.SealGroup(key, g.ID, epoch, seq, plain, alice.id.Sign)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(env)
		return raw, env
	}

	raw1, env1 := seal()
	bob.recvGroupEnvelope(raw1, env1)
	bob.recvGroupEnvelope(raw1, env1) // 同原文重复投递
	count := 0
	for _, m := range bob.Store().History(g.ID, 20) {
		if m.ID == "dup-msg-1" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("同一信封重复投递应只落一条，实际 %d 条", count)
	}

	// 同消息 ID 重新密封（nonce/序号不同、摘要不同）：唯一索引兜底
	raw2, env2 := seal()
	bob.recvGroupEnvelope(raw2, env2)
	count = 0
	for _, m := range bob.Store().History(g.ID, 20) {
		if m.ID == "dup-msg-1" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("同 ID 重密封投递应被唯一索引挡下，实际 %d 条", count)
	}
}

// TestGroupSeqMonotonic 群序号单调递增（同发送者持久计数器）。
func TestGroupSeqMonotonic(t *testing.T) {
	alice, bob, _ := trioHubs(t)
	g, err := alice.CreateGroup("序号测试群", []string{bob.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	var last uint64
	for i := 0; i < 5; i++ {
		seq, err := alice.Store().NextGroupSeq(g.ID, alice.Fingerprint())
		if err != nil {
			t.Fatal(err)
		}
		if seq <= last {
			t.Fatalf("群序号应严格递增：%d → %d", last, seq)
		}
		last = seq
	}
}

// TestGroupNonMemberCannotSend 非成员/未受邀者不能发群消息，未知群信封丢弃。
func TestGroupNonMemberCannotSend(t *testing.T) {
	alice, bob, carol := trioHubs(t)
	g, err := alice.CreateGroup("封闭群", []string{bob.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	waitGroupOn(t, bob, "Bob 未入群")

	// Carol 不在群里：群不存在于她的库
	if _, err := carol.SendGroupText(g.ID, "我不在群里"); err == nil {
		t.Fatal("非成员发送应报错")
	}

	// 未知群的信封直接丢弃（不解、不炸）
	key, epoch, err := alice.Store().CurrentGroupKey(g.ID)
	if err != nil {
		t.Fatal(err)
	}
	payload := proto.GroupPayload{
		Type: "text", ID: "x1",
		SenderFP: alice.Fingerprint(), SenderPub: ed25519.PublicKey(alice.id.PublicKey()),
		SenderDev: alice.id.DeviceID, Text: "群外投来的信封",
	}
	plain, _ := json.Marshal(payload)
	env, err := cryptoenvelope.SealGroup(key, g.ID, epoch, 1, plain, alice.id.Sign)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(env)
	before := len(carol.Store().History(g.ID, 20))
	carol.recvGroupEnvelope(raw, env)
	if len(carol.Store().History(g.ID, 20)) != before {
		t.Fatal("未受邀者不应受理群信封")
	}
}

// TestGroupCreatorOfflineInvite 创建者离线的边界（验收项「创建者离线」）：
// 创建者不在线时群照常运转——成员间互发不受影响（分发是发送者逐成员提交，
// 不经过创建者中转）。
func TestGroupCreatorOfflineInvite(t *testing.T) {
	alice, bob, carol := trioHubs(t)
	g, err := alice.CreateGroup("创建者离线群", []string{bob.Fingerprint(), carol.Fingerprint()})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	waitGroupOn(t, bob, "Bob 未入群")
	waitGroupOn(t, carol, "Carol 未入群")

	// 创建者离线：断开与所有人的直连
	alice.Disconnect(bob.Fingerprint())
	alice.Disconnect(carol.Fingerprint())
	waitFor(t, 5*time.Second, func() bool {
		return !bob.IsOnline(alice.Fingerprint()) && !carol.IsOnline(alice.Fingerprint())
	}, "创建者未离线")

	// Bob 发群消息：Carol 直连收到；Alice 离线收不到但不影响其余成员
	if _, err := bob.SendGroupText(g.ID, "创建者不在我们也聊"); err != nil {
		t.Fatalf("创建者离线时成员发送失败: %v", err)
	}
	waitFor(t, 8*time.Second, func() bool { return groupHasText(carol, g.ID, "创建者不在我们也聊") }, "创建者离线时成员间消息未送达")
	// 逐人状态如实：Alice 无中继路由 → failed，不虚报送达
	sent := bob.Store().History(g.ID, 5)
	var sentID string
	for _, m := range sent {
		if m.Text == "创建者不在我们也聊" {
			sentID = m.ID
		}
	}
	if st := bob.GroupDelivery(sentID); st[alice.Fingerprint()] == "delivered" {
		t.Fatalf("离线创建者的投递状态不应谎报 delivered: %v", st)
	}
}
