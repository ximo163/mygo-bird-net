// relay.go —— 密文中继的客户端接线（阶段 3：中继与离线私聊）。
//
// 私聊中继是可选项：对端在线时永远走直连；对方不在线时，若手头有它的中继
// 收件地址（relay-info）与签名密钥 bundle，文本消息用 ECIES 信封密封后投进
// 它在中继上的邮箱——中继只见密文。本机收到自己邮箱里的信封后验签、解密、
// 落库并幂等确认（ack）。
//
// 存储是 schema v2 的正式结构：本机配置在 relay_config，待投递队列在
// relay_outbox（v1 时代的临时表 relay_peers 已由迁移并入 contacts 的正式列：
// device_id / pubkey / bundle / relay_* ——中继材料就是联系人属性的一部分）。
package chat

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"birdnet/internal/cryptoenvelope"
	"birdnet/internal/proto"
	"birdnet/internal/relay"
	"birdnet/internal/relayclient"
)

// ---- 存储结构 ----

// RelayConfig 是本机的中继配置：URL+pin 由用户粘贴/扫码确认（禁止静默 TOFU），
// 邮箱凭证本地生成、只存本机（中继只存哈希）。
type RelayConfig struct {
	URL        string
	Pin        string
	Handle     string
	Secret     string
	Capability string
}

// RelayPeer 是一个联系人的中继收件地址与离线加密材料（contacts 表的列）。
type RelayPeer struct {
	FP       string
	PubKey   []byte // 对端 ed25519 公钥（验离线消息签名）
	DeviceID string
	Bundle   []byte // 对端签名密钥 bundle（JSON），SealECIES 的目标
	RelayURL string
	RelayPin string
	Handle   string
	Cap      string
}

// relayOutboxEntry 是一条待投递的离线消息。
type relayOutboxEntry struct {
	Seq       int64
	Peer      string
	MsgID     string
	Envelope  []byte
	CreatedAt string
	NextRetry int64
	Attempts  int
}

// ---- Store ----

// SaveRelayConfig 持久化本机中继配置。
func (s *Store) SaveRelayConfig(c RelayConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO relay_config(id, url, pin, handle, secret, capability)
		VALUES(1, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET url=excluded.url, pin=excluded.pin,
			handle=excluded.handle, secret=excluded.secret, capability=excluded.capability`,
		c.URL, c.Pin, c.Handle, c.Secret, c.Capability)
	return err
}

// RelayConfig 读取本机中继配置；未配置时 ok=false。
func (s *Store) RelayConfig() (RelayConfig, bool) {
	var c RelayConfig
	err := s.db.QueryRow(`SELECT url, pin, handle, secret, capability FROM relay_config WHERE id = 1`).
		Scan(&c.URL, &c.Pin, &c.Handle, &c.Secret, &c.Capability)
	if err != nil || c.URL == "" || c.Pin == "" || c.Handle == "" {
		return RelayConfig{}, false
	}
	return c, true
}

// ClearRelayConfig 清除本机中继配置（用户主动重配前的显式动作；pin 不可静默变）。
func (s *Store) ClearRelayConfig() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM relay_config WHERE id = 1`)
	return err
}

// SaveRelayPeerCrypto 缓存对端的离线加密材料（每次直连握手后刷新：
// bundle 里的轮换预密钥会过期，在线会话是唯一的刷新渠道）。材料来自已认证
// 的 TLS 会话（证书绑定指纹、bundle 验签通过），因此同时记 bundle_verified=1
// ——群聊邀请的前置条件「已验证签名 prekey bundle」由此成立。
// 只做 UPDATE、不 INSERT：调用方（cachePeerCrypto）只在已建立的会话上触发，
// 而拨号/同意的两条路径都在会话注册前落库了联系人（见 Respond/connect）。
// 静默插出一行空资料联系人反而会掩盖「材料来自非联系人」的异常。
func (s *Store) SaveRelayPeerCrypto(fp string, pubKey []byte, deviceID string, bundle []byte) {
	if fp == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`UPDATE contacts SET pubkey = ?, device_id = ?, bundle = ?, bundle_verified = 1 WHERE fp = ?`,
		pubKey, deviceID, bundle, fp); err != nil {
		log.Printf("缓存对端加密材料失败: %v", err)
	}
}

// SaveRelayPeerRoute 保存对端公告的中继收件地址（来自密文会话里的 relay-info 帧）。
// pin 只在「同地址的新公告」里随帧更新——它来自已认证的密文会话，不是网络 TOFU；
// 本机自己的中继 pin 不受它影响（那条链路走 ConfigureRelay 的用户确认）。
func (s *Store) SaveRelayPeerRoute(fp, url, pin, handle, cap string) {
	if fp == "" || url == "" || len(pin) != 64 || handle == "" || cap == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`UPDATE contacts SET relay_url = ?, relay_pin = ?, relay_handle = ?, relay_cap = ? WHERE fp = ?`,
		url, pin, handle, cap, fp); err != nil {
		log.Printf("保存对端中继地址失败: %v", err)
	}
}

// RelayPeer 取一个联系人的中继材料；缺任一关键字段时 ok=false（不能离线投递）。
func (s *Store) RelayPeer(fp string) (RelayPeer, bool) {
	p, err := s.relayPeer(fp)
	if err != nil {
		return RelayPeer{}, false
	}
	ok := len(p.PubKey) == ed25519.PublicKeySize && len(p.Bundle) > 0 &&
		p.RelayURL != "" && len(p.RelayPin) == 64 && p.Handle != "" && p.Cap != ""
	return p, ok
}

func (s *Store) relayPeer(fp string) (RelayPeer, error) {
	var p RelayPeer
	err := s.db.QueryRow(`SELECT pubkey, device_id, bundle, relay_url, relay_pin, relay_handle, relay_cap
		FROM contacts WHERE fp = ?`, fp).
		Scan(&p.PubKey, &p.DeviceID, &p.Bundle, &p.RelayURL, &p.RelayPin, &p.Handle, &p.Cap)
	p.FP = fp
	return p, err
}

// relayPeersWithCrypto 返回全部有离线加密材料的联系人（轮询时试解密用，
// 也用于群密钥分发时找 bundle）。
func (s *Store) relayPeersWithCrypto() []RelayPeer {
	rows, err := s.db.Query(`SELECT fp, pubkey, device_id, bundle, relay_url, relay_pin, relay_handle, relay_cap
		FROM contacts WHERE length(pubkey) = 32 AND length(bundle) > 0`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []RelayPeer
	for rows.Next() {
		var p RelayPeer
		if err := rows.Scan(&p.FP, &p.PubKey, &p.DeviceID, &p.Bundle, &p.RelayURL, &p.RelayPin, &p.Handle, &p.Cap); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// EnqueueRelayOutbox 把密封好的离线信封放进待投递队列（同 peer+msgID 幂等）。
func (s *Store) EnqueueRelayOutbox(peer, msgID string, envelope []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO relay_outbox(peer, msg_id, envelope, created_at)
		VALUES(?, ?, ?, ?)
		ON CONFLICT(peer, msg_id) DO NOTHING`,
		peer, msgID, envelope, time.Now().Format(time.RFC3339))
	return err
}

// relayOutboxDue 取到期待投递的离线消息（按入队顺序）。
func (s *Store) relayOutboxDue() []relayOutboxEntry {
	rows, err := s.db.Query(`SELECT seq, peer, msg_id, envelope, created_at, next_retry, attempts
		FROM relay_outbox WHERE next_retry <= ? ORDER BY seq`, time.Now().Unix())
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []relayOutboxEntry
	for rows.Next() {
		var e relayOutboxEntry
		if err := rows.Scan(&e.Seq, &e.Peer, &e.MsgID, &e.Envelope, &e.CreatedAt, &e.NextRetry, &e.Attempts); err == nil {
			out = append(out, e)
		}
	}
	return out
}

// DropRelayOutbox 删除已投递（或放弃）的队列项。
func (s *Store) DropRelayOutbox(seq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM relay_outbox WHERE seq = ?`, seq); err != nil {
		log.Printf("删除离线投递队列项失败: %v", err)
	}
}

// DeferRelayOutbox 投递失败：按指数退避推迟下次尝试（封顶约 30 分钟）。
func (s *Store) DeferRelayOutbox(seq int64, attempts int) {
	delay := time.Duration(5*(1<<min(attempts, 10))) * time.Second
	if delay > 30*time.Minute {
		delay = 30 * time.Minute
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`UPDATE relay_outbox SET attempts = ?, next_retry = ? WHERE seq = ?`,
		attempts, time.Now().Add(delay).Unix(), seq); err != nil {
		log.Printf("推迟离线投递失败: %v", err)
	}
}

// HasMsg 判断某会话里是否已存在指定 ID 的消息（中继幂等去重：at-least-once
// 投递 + 重试可能让同一条离线消息到达多次，按消息 ID 只落一次库）。
func (s *Store) HasMsg(fp, msgID string) bool {
	if msgID == "" {
		return false
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE conv_id = ? AND msg_id = ?`, fp, msgID).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// ---- Hub ----

const relayDialTimeout = 8 * time.Second

// relayPollInterval / relayOutboxTick / relayBackoffMin / relayBackoffMax 可在
// 测试里替换缩短（同 diskFree / keyExchangeTimeout 先例）。轮询循环启动时读取，
// 测试必须在 ConfigureRelay / NewHub 触发 startRelayLoops 之前替换。
var (
	relayPollInterval = 5 * time.Second
	relayOutboxTick   = 2 * time.Second
	relayBackoffMin   = time.Second
	relayBackoffMax   = 30 * time.Second
)

// ConfigureRelay 配置本机的中继（用户已粘贴/扫码 URL+pin 并确认——客户端层
// 没有无 pin 的配置路径）。同地址重配沿用原邮箱凭证；换中继生成新邮箱。
// pin 与已存配置不同时必须先 ClearRelay（显式用户动作），防止静默换 pin。
func (h *Hub) ConfigureRelay(rawURL string) error {
	addr, pin, err := relayclient.ParseURL(rawURL)
	if err != nil {
		return err
	}
	old, hadOld := h.store.RelayConfig()
	if hadOld && old.Pin != "" && old.Pin != pin {
		return errors.New("中继 pin 与已存配置不同：请先显式清除旧配置再重配（pin 不会静默变化）")
	}
	client, err := relayclient.New(addr, pin)
	if err != nil {
		return err
	}
	// 先验证连通与 pin，再注册/复用邮箱：配置动作应该立刻反馈成不成。
	var creds relayclient.Credentials
	if hadOld && old.URL == addr && old.Pin == pin {
		creds = relayclient.Credentials{Handle: old.Handle, Secret: old.Secret, Capability: old.Capability}
	} else {
		creds, err = relayclient.GenerateCredentials()
		if err != nil {
			return err
		}
	}
	if err := client.Register(creds, relayDialTimeout); err != nil {
		return fmt.Errorf("在中继上注册邮箱失败: %w", err)
	}
	cfg := RelayConfig{URL: addr, Pin: pin, Handle: creds.Handle, Secret: creds.Secret, Capability: creds.Capability}
	if err := h.store.SaveRelayConfig(cfg); err != nil {
		return err
	}
	h.startRelayLoops()
	// 在线好友立即收到新的收件地址（离线好友等下次会话建立时的公告）。
	h.announceRelayInfoToAll()
	return nil
}

// ClearRelay 清除本机中继配置并停止收发循环。邮箱在中继上的存量消息
// 由 TTL 自然过期，不做远程删除（本机可能正离线）。
func (h *Hub) ClearRelay() error {
	h.stopRelayLoops()
	return h.store.ClearRelayConfig()
}

// RelayConfigured 返回本机是否已配置中继收件地址。
func (h *Hub) RelayConfigured() bool {
	_, ok := h.store.RelayConfig()
	return ok
}

// startRelayLoops 启动中继轮询与离线投递两个后台循环（幂等）。
func (h *Hub) startRelayLoops() {
	h.relayMu.Lock()
	if h.relayStop != nil {
		h.relayMu.Unlock()
		return
	}
	stop := make(chan struct{})
	h.relayStop = stop
	h.relayMu.Unlock()
	h.relayWG.Add(2)
	go h.relayPollLoop(stop)
	go h.relayOutboxLoop(stop)
}

// stopRelayLoops 停止并等待两个后台循环退出（幂等）。
func (h *Hub) stopRelayLoops() {
	h.relayMu.Lock()
	stop := h.relayStop
	h.relayStop = nil
	conn := h.relayConn
	h.relayConn = nil
	h.relayMu.Unlock()
	if stop != nil {
		close(stop)
		// 中断阻塞中的 Poll（中继半死时 roundTrip 要等 30s 期限）：
		// 关闭连接让轮询循环立刻走到停止分支。
		if conn != nil {
			conn.Close()
		}
		h.relayWG.Wait()
	}
}

// announceRelayInfoToAll 把本机中继收件地址发给全部在线好友。
func (h *Hub) announceRelayInfoToAll() {
	f := h.relayInfoFrame()
	if f == nil {
		return
	}
	h.mu.Lock()
	sessions := make([]*session, 0, len(h.sessions))
	for _, s := range h.sessions {
		sessions = append(sessions, s)
	}
	h.mu.Unlock()
	for _, s := range sessions {
		_ = s.write(f)
	}
}

// relayInfoFrame 构造本机的中继收件地址帧（未配置时 nil）。
func (h *Hub) relayInfoFrame() *proto.Frame {
	cfg, ok := h.store.RelayConfig()
	if !ok {
		return nil
	}
	return &proto.Frame{
		Type:            proto.TypeRelayInfo,
		RelayURL:        cfg.URL,
		RelayPin:        cfg.Pin,
		RelayHandle:     cfg.Handle,
		RelayCapability: cfg.Capability,
	}
}

// announceRelayInfo 会话建立后向对端公告本机中继收件地址（未配置是空操作）。
func (s *session) announceRelayInfo() {
	if f := s.hub.relayInfoFrame(); f != nil {
		_ = s.write(f)
	}
}

// handleRelayInfo 保存对端公告的中继收件地址。它经密文会话到达——身份已由
// 证书绑定与信封双向认证，不是静默 TOFU；它是「对端收件地址」而非本机信任根。
func (s *session) handleRelayInfo(f *proto.Frame) {
	s.hub.store.SaveRelayPeerRoute(s.fp, f.RelayURL, f.RelayPin, f.RelayHandle, f.RelayCapability)
}

// cachePeerCrypto 每次会话建立时缓存对端的离线加密材料（公钥 / deviceId /
// 签名 bundle）：离线消息的 SealECIES 目标与验签材料全从这里来。
func (h *Hub) cachePeerCrypto(s *session) {
	bundle, err := json.Marshal(s.peerHello.Bundle)
	if err != nil || len(bundle) == 0 || s.peerHello.Bundle.Fingerprint == "" {
		return
	}
	var pub []byte
	state := s.tls.ConnectionState()
	if len(state.PeerCertificates) > 0 {
		if pk, ok := state.PeerCertificates[0].PublicKey.(ed25519.PublicKey); ok {
			pub = pk
		}
	}
	if len(pub) == 0 {
		return
	}
	h.store.SaveRelayPeerCrypto(s.fp, pub, s.peerHello.Bundle.DeviceID, bundle)
}

// sealOfflineText 把一条文本帧用 ECIES 信封密封（目标：对端缓存 bundle）。
func (h *Hub) sealOfflineText(fp, msgID, text string) ([]byte, error) {
	peer, ok := h.store.RelayPeer(fp)
	if !ok {
		return nil, errors.New("没有对方的中继收件地址或加密材料")
	}
	var bundle cryptoenvelope.Bundle
	if err := json.Unmarshal(peer.Bundle, &bundle); err != nil {
		return nil, errors.New("对方密钥 bundle 无法解析")
	}
	frame := &proto.Frame{Type: proto.TypeText, ID: msgID, Text: text}
	plain, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	env, err := cryptoenvelope.SealECIES(bundle, h.id.Fingerprint, h.id.DeviceID, fp, peer.DeviceID, plain, h.id.Sign)
	if err != nil {
		return nil, err
	}
	return json.Marshal(env)
}

// sendTextOffline 对端不在线时的中继投递路径：密封后先入待投递队列
// （中继不可达也不丢消息，后台循环按退避重试），然后尽快尝试一次投递。
// 返回的 out 消息立即落盘并上屏——语义是「已投递到本机发件队列」，
// 不代表对方已收到（阶段 3 没有离线送达回执）。
func (h *Hub) sendTextOffline(fp, id, text string) (Msg, error) {
	env, err := h.sealOfflineText(fp, id, text)
	if err != nil {
		return Msg{}, err
	}
	if err := h.store.EnqueueRelayOutbox(fp, id, env); err != nil {
		return Msg{}, fmt.Errorf("离线消息入队失败: %w", err)
	}
	m := Msg{ID: id, Dir: "out", Kind: "text", Text: text, At: time.Now().Format(time.RFC3339)}
	h.store.AppendMsg(fp, m)
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: fp, Msg: m})
	}
	go h.flushOutboxFor(fp)
	return m, nil
}

// flushOutboxFor 立刻尝试投递某对端的待投队列（出错留给后台循环退避重试）。
func (h *Hub) flushOutboxFor(peer string) {
	for _, e := range h.store.relayOutboxDue() {
		if e.Peer != peer {
			continue
		}
		h.trySubmitOutbox(e)
	}
}

// trySubmitOutbox 尝试投递一条队列项：成功删项，失败按退避推迟。
func (h *Hub) trySubmitOutbox(e relayOutboxEntry) {
	peer, ok := h.store.RelayPeer(e.Peer)
	if !ok {
		// 对方的中继材料没了（删好友等）：再投递也没有意义。
		h.store.DropRelayOutbox(e.Seq)
		h.onRelayGaveUp(e.Peer, e.MsgID)
		return
	}
	client, err := relayclient.New(peer.RelayURL, peer.RelayPin)
	if err != nil {
		h.store.DropRelayOutbox(e.Seq)
		h.onRelayGaveUp(e.Peer, e.MsgID)
		return
	}
	if err := client.Submit(peer.Handle, peer.Cap, e.MsgID, e.Envelope, relayDialTimeout); err != nil {
		h.store.DeferRelayOutbox(e.Seq, e.Attempts+1)
		return
	}
	h.store.DropRelayOutbox(e.Seq)
	h.onRelayStored(e.Peer, e.MsgID)
}

// relayOutboxLoop 是离线投递的后台循环：定时扫到期队列项逐条尝试。
func (h *Hub) relayOutboxLoop(stop chan struct{}) {
	defer h.relayWG.Done()
	t := time.NewTicker(relayOutboxTick)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			for _, e := range h.store.relayOutboxDue() {
				h.trySubmitOutbox(e)
			}
		}
	}
}

// relayPollLoop 拉取本机邮箱里的离线信封：解密、落库、幂等 ack。
// 断线/错误按指数退避重连，成功一轮即归零。
func (h *Hub) relayPollLoop(stop chan struct{}) {
	defer h.relayWG.Done()
	backoff := relayclient.NewBackoff(relayBackoffMin, relayBackoffMax)
	wait := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-stop:
			return false
		case <-t.C:
			return true
		}
	}
	for {
		cfg, ok := h.store.RelayConfig()
		if !ok {
			return // 未配置中继：循环没有存在意义（重配会重启循环）
		}
		client, err := relayclient.New(cfg.URL, cfg.Pin)
		if err != nil {
			return
		}
		conn, err := client.Connect(relayclient.Credentials{
			Handle: cfg.Handle, Secret: cfg.Secret, Capability: cfg.Capability,
		}, relayDialTimeout)
		if err != nil {
			if !wait(backoff.Next()) {
				return
			}
			continue
		}
		backoff.Reset()
		h.relayMu.Lock()
		h.relayConn = conn
		h.relayMu.Unlock()
		for {
			msgs, err := conn.Poll(100)
			if err != nil {
				break
			}
			// 凡是取出来的消息都确认：解得开的已落库，解不开的（垃圾、过期
			// prekey、未知发送者）永远不会变得可解——prekey 只换不增，留着
			// 只会反复投递占配额。幂等性靠 HasMsg 去重兜底。
			ackIDs := make([]string, 0, len(msgs))
			for _, m := range msgs {
				h.processRelayMessage(m)
				ackIDs = append(ackIDs, m.ID)
			}
			if err := conn.Ack(ackIDs); err != nil {
				break
			}
			if !wait(relayPollInterval) {
				conn.Close()
				h.relayMu.Lock()
				if h.relayConn == conn {
					h.relayConn = nil
				}
				h.relayMu.Unlock()
				return
			}
		}
		conn.Close()
		h.relayMu.Lock()
		if h.relayConn == conn {
			h.relayConn = nil
		}
		h.relayMu.Unlock()
		if !wait(backoff.Next()) {
			return
		}
	}
}

// processRelayMessage 处理一封取回的离线信封：解得开且是文本就落库上屏；
// 群密文信封（mode=group）走群受理管线；离线群状态帧（ECIES 里装着
// group-state）应用成员/密钥变更。其余情况（垃圾 / 解不开 / 非文本业务帧）
// 都只记录日志语义上的丢弃——调用方对所有取回消息一律 ack（见
// relayPollLoop 注释）；群消息在「短事务落库成功」后才算受理（见 group.go）。
func (h *Hub) processRelayMessage(m relay.Message) {
	var env cryptoenvelope.Envelope
	if err := json.Unmarshal(m.Envelope, &env); err != nil {
		return // 不是信封 JSON：垃圾，确认丢弃
	}
	if env.Mode == cryptoenvelope.ModeGroup {
		// 群密文信封：验签/验密钥/验成员/去重/落库全在 recvGroupEnvelope
		// 里做，任何一步失败只丢这一条（中继 ack 走幂等去重）。
		h.recvGroupEnvelope(m.Envelope, &env)
		return
	}
	if env.Mode != "prekey" {
		return // 不是离线信封：确认丢弃
	}
	plain, senderFP, ok := h.tryOpenOffline(&env)
	if !ok {
		return // 解不开（垃圾/过期 prekey/未知发送者）：确认丢弃
	}
	var frame proto.Frame
	if err := json.Unmarshal(plain, &frame); err != nil {
		return
	}
	// 离线群状态帧（ECIES 密封的点对点群密钥/成员快照）：发送者身份已由
	// ECIES 验签绑定到联系人，recvGroupState 里再按群语义校验。
	if frame.Type == proto.TypeGroupState {
		h.recvGroupState(senderFP, &frame)
		return
	}
	// 其它业务帧（file-offer/folder 等）不在离线通道受理——但它们是合法
	// 密封内容，确认丢弃而不是占配额。
	if frame.Type != proto.TypeText || strings.TrimSpace(frame.Text) == "" {
		return
	}
	msgID := frame.ID
	if msgID == "" {
		msgID = newID()
	}
	// 幂等：同一消息 ID 只落一次库（重试/重复投递不产生重复气泡）。
	if h.store.HasMsg(senderFP, msgID) {
		return
	}
	msg := Msg{ID: msgID, Dir: "in", Kind: "text", Text: frame.Text, At: time.Now().Format(time.RFC3339)}
	h.store.AppendMsg(senderFP, msg)
	if h.OnMsg != nil {
		h.OnMsg(MsgEvent{FP: senderFP, Msg: msg})
	}
}

// tryOpenOffline 用已知的联系人材料逐个试解密离线信封。信封外层不携带
// 发送者身份（中继不可见），只能对通讯录里每个有材料的联系人试开——
// 小通讯录下成本可忽略，且这是「中继不知发送者」的必然代价。
func (h *Hub) tryOpenOffline(env *cryptoenvelope.Envelope) ([]byte, string, bool) {
	prekey, err := h.id.PrekeySecrets(uint32(env.Seq))
	if err != nil {
		return nil, "", false // 信封指向的预密钥不存在/已过期：永远解不开
	}
	xid, err := h.id.SessionSecrets()
	if err != nil {
		return nil, "", false
	}
	priv := cryptoenvelope.ECIESPrivate{Identity: xid, Prekey: prekey}
	for _, peer := range h.store.relayPeersWithCrypto() {
		pub := ed25519.PublicKey(peer.PubKey)
		verify := func(data, sig []byte) bool {
			return ed25519.Verify(pub, data, sig)
		}
		plain, err := cryptoenvelope.OpenECIES(priv, peer.FP, peer.DeviceID, h.id.Fingerprint, h.id.DeviceID, verify, env)
		if err == nil {
			return plain, peer.FP, true
		}
	}
	return nil, "", false
}
