package chat

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"birdnet/internal/proto"
)

// ---- 端到端（真实 TLS 回环）----

// recvShareCard 等 Bob 收到分享卡，返回分享 ID。
func waitShareCard(t *testing.T, bob *Hub, aliceFP string) string {
	t.Helper()
	var shareID string
	waitFor(t, waitQuick, func() bool {
		for _, m := range bob.Store().History(aliceFP, 50) {
			if m.Dir == "in" && m.Kind == "share" {
				shareID = m.ShareID
				return true
			}
		}
		return false
	}, "Bob 未收到分享卡")
	if shareID == "" {
		t.Fatal("分享卡消息缺少 ShareID")
	}
	return shareID
}

// TestShareCardArrivesEmpty 分享卡到达时接收方的磁盘上**没有任何文件与分块**：
// 按需分享的硬性要求——点「下载」之前线上只有一张卡。
func TestShareCardArrivesEmpty(t *testing.T) {
	alice, bob := connectedHubs(t)

	payload := bytes.Repeat([]byte("card-only-"), 1000)
	src := filepath.Join(t.TempDir(), "报表.txt")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.CreateShare(bob.Fingerprint(), src, ShareModeCopy, false); err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	shareID := waitShareCard(t, bob, alice.Fingerprint())

	// 下载目录里不应出现分享内容（复制分享的快照在发送方自己的下载目录，
	// 与接收方无关；接收方这边连 .part 都不该有）。
	entries, err := os.ReadDir(bob.Store().DownloadsDir())
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Fatalf("点下载前接收方磁盘应空无一物，发现 %s", e.Name())
	}
	// 下载状态机也未启动（无记录即 未下载）。
	if dl, ok := bob.Store().ShareDownloadState(shareID, alice.Fingerprint()); ok && dl.State != "" {
		t.Fatalf("点下载前状态应为未下载，实际 %q", dl.State)
	}
}

// TestShareFileCopyEndToEnd 复制分享的单文件全链路：快照独立（分享后改源
// 不影响下载内容）、验收置 done、落盘内容字节一致。
func TestShareFileCopyEndToEnd(t *testing.T) {
	alice, bob := connectedHubs(t)

	payload := make([]byte, 150*1024+7) // 跨多个分块
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "大数据.bin")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.CreateShare(bob.Fingerprint(), src, ShareModeCopy, false); err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	shareID := waitShareCard(t, bob, alice.Fingerprint())

	// 复制分享的卖点：分享建立后源被改/删都不影响——快照已独立。
	if err := os.WriteFile(src, []byte("篡改后的内容"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := bob.RequestShare(alice.Fingerprint(), shareID); err != nil {
		t.Fatalf("RequestShare: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		dl, ok := bob.Store().ShareDownloadState(shareID, alice.Fingerprint())
		return ok && dl.State == ShareStateDone
	}, "复制分享单文件下载未完成")

	got, err := os.ReadFile(filepath.Join(bob.Store().DownloadsDir(), "大数据.bin"))
	if err != nil {
		t.Fatalf("成品文件不存在: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("下载内容应是分享时的快照（%d 字节），不是篡改后的内容", len(payload))
	}
	// 验收通过后不留 .part 半成品。
	if _, err := os.Stat(filepath.Join(bob.Store().DownloadsDir(), "大数据.bin.part")); !os.IsNotExist(err) {
		t.Fatal("完成后不应留下 .part 半成品")
	}
}

// TestShareFolderCopyEndToEnd 复制分享的文件夹全链路（含子目录与多个文件）：
// 文件夹内每个文件的传输 ID 是发送方随机生成的，接收端必须靠批次校验放行
// 而不是要求它们等于派生传输 ID——这是 issue #8 评审抓出的致命回归的
// 守护测试（修复前：每个文件都被「没有这个分享的下载请求」拒绝，一个字节
// 都传不过去）。
func TestShareFolderCopyEndToEnd(t *testing.T) {
	alice, bob := connectedHubs(t)

	root := filepath.Join(t.TempDir(), "项目资料")
	sub := filepath.Join(root, "子目录")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "空目录"), 0o755); err != nil {
		t.Fatal(err)
	}
	fileA := bytes.Repeat([]byte("a-file-"), 5000)
	fileB := bytes.Repeat([]byte("b-file-"), 3000)
	if err := os.WriteFile(filepath.Join(root, "说明.txt"), fileA, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "数据.bin"), fileB, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := alice.CreateShare(bob.Fingerprint(), root, ShareModeCopy, false); err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	shareID := waitShareCard(t, bob, alice.Fingerprint())
	if err := bob.RequestShare(alice.Fingerprint(), shareID); err != nil {
		t.Fatalf("RequestShare: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		dl, ok := bob.Store().ShareDownloadState(shareID, alice.Fingerprint())
		return ok && dl.State == ShareStateDone
	}, "复制分享文件夹下载未完成")

	base := filepath.Join(bob.Store().DownloadsDir(), "项目资料")
	for rel, want := range map[string][]byte{
		"说明.txt":     fileA,
		"子目录/数据.bin": fileB,
	} {
		got, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("文件夹内的 %s 未落盘: %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s 内容不符", rel)
		}
	}
	// 空目录也应还原。
	if st, err := os.Stat(filepath.Join(base, "空目录")); err != nil || !st.IsDir() {
		t.Error("空目录未还原")
	}
	// 不留半成品，任务清理。
	if _, err := os.Stat(filepath.Join(base, "说明.txt.part")); !os.IsNotExist(err) {
		t.Error("完成后不应留下 .part 半成品")
	}
}

// TestShareLinkModeEndToEnd 原地链接不做快照：发送方下载目录里没有
// BirdNetShares 副本，但下载照常完成、内容一致。
func TestShareLinkModeEndToEnd(t *testing.T) {
	alice, bob := connectedHubs(t)

	payload := bytes.Repeat([]byte("link-mode-"), 2000)
	src := filepath.Join(t.TempDir(), "原地.txt")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.CreateShare(bob.Fingerprint(), src, ShareModeLink, false); err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	shareID := waitShareCard(t, bob, alice.Fingerprint())

	// 原地链接不做任何复制。
	if _, err := os.Stat(filepath.Join(alice.Store().DownloadsDir(), shareRootName)); !os.IsNotExist(err) {
		t.Fatal("原地链接不应创建快照目录")
	}

	if err := bob.RequestShare(alice.Fingerprint(), shareID); err != nil {
		t.Fatalf("RequestShare: %v", err)
	}
	waitFor(t, waitXfer, func() bool {
		dl, ok := bob.Store().ShareDownloadState(shareID, alice.Fingerprint())
		return ok && dl.State == ShareStateDone
	}, "原地链接下载未完成")
	got, err := os.ReadFile(filepath.Join(bob.Store().DownloadsDir(), "原地.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("原地链接下载内容不符")
	}
}

// TestShareLinkSourceGoneRejects 原地链接的源被删除后分享失效：下载请求被
// 拒绝，接收端状态退回 未下载（可重新显示下载按钮），不落任何文件。
func TestShareLinkSourceGoneRejects(t *testing.T) {
	alice, bob := connectedHubs(t)

	src := filepath.Join(t.TempDir(), "会消失.txt")
	if err := os.WriteFile(src, []byte("short-lived"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.CreateShare(bob.Fingerprint(), src, ShareModeLink, false); err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	shareID := waitShareCard(t, bob, alice.Fingerprint())
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}

	if err := bob.RequestShare(alice.Fingerprint(), shareID); err != nil {
		t.Fatalf("RequestShare: %v", err)
	}
	// 拒绝到达后状态回到 未下载（空串），绝不是 done。
	waitFor(t, waitQuick, func() bool {
		dl, ok := bob.Store().ShareDownloadState(shareID, alice.Fingerprint())
		return ok && dl.State == ""
	}, "源失效的下载请求应被拒绝并退回未下载")
	if st, _ := os.Stat(filepath.Join(bob.Store().DownloadsDir(), "会消失.txt")); st != nil {
		t.Fatal("被拒绝的下载不应落盘")
	}
}

// TestShareCancelPropagates 发送方取消分享：接收端卡片状态变为 已取消，
// 再点下载直接被本地拒绝。
func TestShareCancelPropagates(t *testing.T) {
	alice, bob := connectedHubs(t)

	src := filepath.Join(t.TempDir(), "将取消.txt")
	if err := os.WriteFile(src, []byte("cancel-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	sh, err := alice.CreateShare(bob.Fingerprint(), src, ShareModeCopy, false)
	if err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	shareID := waitShareCard(t, bob, alice.Fingerprint())
	if shareID != sh.ID {
		t.Fatalf("卡上的分享 ID %q 与创建返回值 %q 不一致", shareID, sh.ID)
	}

	if err := alice.CancelShare(sh.ID); err != nil {
		t.Fatalf("CancelShare: %v", err)
	}
	waitFor(t, waitQuick, func() bool {
		dl, ok := bob.Store().ShareDownloadState(shareID, alice.Fingerprint())
		return ok && dl.State == ShareStateCanceled
	}, "取消未传播到接收端")
	if err := bob.RequestShare(alice.Fingerprint(), shareID); err == nil {
		t.Fatal("已取消的分享不应再允许下载请求")
	}
	// 复制快照也应随取消清掉。
	if _, err := os.Stat(filepath.Join(alice.Store().DownloadsDir(), shareRootName, sh.ID)); !os.IsNotExist(err) {
		t.Fatal("取消后复制快照应被清理")
	}
}

// TestShareNotAutoResumed 分享驱动的传输不参与握手后的自动续传交换：
// 接收侧任务表里的 route=share 任务不会出现在对账 ID 列表里（重启后只
// 显示「继续下载」，绝不自动开始用户没启动过的下载）。
func TestShareNotAutoResumed(t *testing.T) {
	alice, bob := connectedHubs(t)

	xid := shareXferID("share-x", bob.Fingerprint())
	bob.Store().SaveXfer(Xfer{ID: xid, Dir: "in", Kind: "file", Peer: alice.Fingerprint(),
		Name: "半成品.bin", Path: filepath.Join(bob.Store().DownloadsDir(), "半成品.bin"),
		Size: 100, Route: RouteShare, ShareID: "share-x"})
	bob.Store().SaveXfer(Xfer{ID: "normal-xfer", Dir: "in", Kind: "file", Peer: alice.Fingerprint(),
		Name: "普通.bin", Path: filepath.Join(bob.Store().DownloadsDir(), "普通.bin"), Size: 100})

	ids := bob.Store().XferIDs("in", alice.Fingerprint())
	for _, id := range ids {
		if id == xid {
			t.Fatalf("分享驱动的任务 %s 不应出现在自动续传对账列表里", xid)
		}
	}
	found := false
	for _, id := range ids {
		if id == "normal-xfer" {
			found = true
		}
	}
	if !found {
		t.Fatal("普通传输任务应照常出现在对账列表里")
	}
}

// TestShareRequestGuard 未下载完成/已取消的状态机门槛：未请求过的分享帧
// 会被拒收（对端不能凭空把文件推送成「分享下载」）。
func TestShareRequestGuard(t *testing.T) {
	alice, bob := connectedHubs(t)

	sess := bob.sessionOf(alice.Fingerprint())
	if sess == nil {
		t.Fatal("Bob 侧应有到 Alice 的会话")
	}
	// 不发任何请求，直接注入分享驱动的 file-offer：必须被拒，不落盘。
	shareID := "never-requested"
	xid := shareXferID(shareID, bob.Fingerprint())
	sess.beginRecv(&proto.Frame{Type: proto.TypeFileOffer, ID: xid, FileName: "强推.txt",
		FileSize: 10, ShareID: shareID})
	sess.recvMu.Lock()
	_, registered := sess.recvFiles[xid]
	sess.recvMu.Unlock()
	if registered {
		t.Fatal("未请求过的分享文件不应登记接收")
	}
	if st, _ := os.Stat(filepath.Join(bob.Store().DownloadsDir(), "强推.txt")); st != nil {
		t.Fatal("未请求过的分享文件不应落盘")
	}
	// 独立文件分享还要求传输 ID 等于派生值：状态 active 但 ID 不符也拒收。
	bob.Store().SetShareDownload("share-y", alice.Fingerprint(), ShareStateActive, "")
	sess.beginRecv(&proto.Frame{Type: proto.TypeFileOffer, ID: "wrong-xfer-id", FileName: "错号.txt",
		FileSize: 10, ShareID: "share-y"})
	sess.recvMu.Lock()
	_, registered = sess.recvFiles["wrong-xfer-id"]
	sess.recvMu.Unlock()
	if registered {
		t.Fatal("传输 ID 与派生值不符的分享文件不应登记接收")
	}
}

// ---- 白盒负例：损坏的分享数据绝不产生成功文件 ----

// TestShareRecvCorruption 分享下载的验收负例表：错序号、超声明大小、截断、
// 错哈希、缺哈希——任何一种都必须：删半成品、不落成品、状态机不置 done。
func TestShareRecvCorruption(t *testing.T) {
	alice, bob := connectedHubs(t)
	sess := bob.sessionOf(alice.Fingerprint())
	if sess == nil {
		t.Fatal("Bob 侧应有到 Alice 的会话")
	}

	content := []byte("0123456789") // 10 字节
	goodHash := hashHex(content)

	cases := []struct {
		name     string
		chunks   [][]byte // 依次注入的分块（序号按 1..n 正确编号，除非 wrongSeq）
		endHash  string
		wrongSeq bool // 第一个分块用错误序号（接收在 recvChunk 阶段即被丢弃）
	}{
		{name: "序号错乱", chunks: [][]byte{content}, endHash: goodHash, wrongSeq: true},
		{name: "超声明大小", chunks: [][]byte{[]byte("0123456789ABC")}, endHash: goodHash}, // 13 > 声明的 10，recvChunk 阶段即丢弃
		{name: "截断", chunks: [][]byte{content[:5]}, endHash: goodHash},
		{name: "错哈希", chunks: [][]byte{content}, endHash: hashHex([]byte("别的内容"))},
		{name: "缺哈希", chunks: [][]byte{content}, endHash: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shareID := newID()
			bob.Store().SetShareDownload(shareID, alice.Fingerprint(), ShareStateActive, "")
			xid := shareXferID(shareID, bob.Fingerprint())
			name := "corrupt.bin"
			sess.beginRecv(&proto.Frame{Type: proto.TypeFileOffer, ID: xid, FileName: name,
				FileSize: int64(len(content)), ShareID: shareID})
			sess.recvMu.Lock()
			_, registered := sess.recvFiles[xid]
			sess.recvMu.Unlock()
			if !registered {
				t.Fatal("合法的分享预告应登记接收")
			}
			for i, data := range tc.chunks {
				seq := i + 1
				if tc.wrongSeq {
					seq = i + 2 // 从 2 开始：期望 1 收到 2
				}
				sess.recvChunk(&proto.Frame{Type: proto.TypeFileChunk, ID: xid, Data: data, Seq: seq})
			}
			// 序号错乱/超声明大小在 recvChunk 阶段就被丢弃，endRecv 找不到记录，
			// 无害；其它场景由 endRecv 的验收兜底。统一注入，路径都走到。
			sess.endRecv(&proto.Frame{Type: proto.TypeFileEnd, ID: xid, FileName: name,
				ShareID: shareID, Hash: tc.endHash})
			// 无论是接收中被丢弃还是验收失败：成品与半成品都不应存在。
			target := filepath.Join(bob.Store().DownloadsDir(), name)
			if st, _ := os.Stat(target); st != nil {
				t.Errorf("破坏场景不应产生成品文件 %s", target)
				_ = os.Remove(target)
			}
			if st, _ := os.Stat(target + partSuffix); st != nil {
				t.Errorf("破坏场景不应留下半成品 %s", target+partSuffix)
				_ = os.Remove(target + partSuffix)
			}
			if dl, ok := bob.Store().ShareDownloadState(shareID, alice.Fingerprint()); ok && dl.State == ShareStateDone {
				t.Error("破坏场景绝不置 done")
			}
		})
	}
}

// TestSharePathEscape 分享（与普通传输共用的）路径清洗负例：文件夹内文件的
// RelPath 尝试逃逸落盘根目录时必须被丢弃，根目录之外一个字节都不写。
func TestSharePathEscape(t *testing.T) {
	alice, bob := connectedHubs(t)
	sess := bob.sessionOf(alice.Fingerprint())
	if sess == nil {
		t.Fatal("Bob 侧应有到 Alice 的会话")
	}

	shareID := newID()
	bob.Store().SetShareDownload(shareID, alice.Fingerprint(), ShareStateActive, "")
	xid := shareXferID(shareID, bob.Fingerprint())

	// 合法的文件夹 begin（传输 ID=派生值，通过 begin 帧校验）。
	sess.handleFolder(&proto.Frame{Type: proto.TypeFolder, ID: xid, FolderName: "分享夹",
		FolderAction: "begin", TotalSize: 100, ShareID: shareID})
	sess.recvMu.Lock()
	_, hasDir := sess.recvDirs[xid]
	sess.recvMu.Unlock()
	if !hasDir {
		t.Fatal("合法的分享文件夹 begin 应建立接收记录")
	}

	outside := filepath.Join(bob.Store().DownloadsDir(), "escaped.txt")
	evilOutside := filepath.Join(filepath.Dir(bob.Store().DownloadsDir()), "evil-escape.txt")
	for _, rel := range []string{
		"../escaped.txt",
		"../../evil-escape.txt",
		"sub/../../../evil-escape.txt",
		`..\escaped.txt`,
		"/abs/evil-escape.txt",
		"CON.txt",
		"aux",
		"sub/evil:stream.txt",
		"结尾点.",
		"结尾空格 ",
	} {
		sess.beginRecv(&proto.Frame{Type: proto.TypeFileOffer, ID: newID(), FileName: filepath.Base(rel),
			FileSize: 4, FolderID: xid, RelPath: rel, ShareID: shareID})
	}
	for _, p := range []string{outside, evilOutside} {
		if st, _ := os.Stat(p); st != nil {
			t.Errorf("路径逃逸文件不应存在: %s", p)
			_ = os.Remove(p)
		}
	}
	// 分享夹里也不应出现任何逃逸/保留名文件。
	root := filepath.Join(bob.Store().DownloadsDir(), "分享夹")
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			t.Errorf("逃逸/保留名文件不应落盘: %s", p)
		}
		return nil
	})
}

// TestSafePathUnits 路径清洗原语的单元负例表。
func TestSafePathUnits(t *testing.T) {
	badRel := []string{"", ".", "..", "../x", "a/../../x", "/etc/passwd", "C:/x", `..\x`, "a/bad:name", "a/CON", "a/结尾."}
	for _, rel := range badRel {
		if _, ok := safeRelPath(rel); ok {
			t.Errorf("safeRelPath(%q) 应拒绝", rel)
		}
	}
	for _, rel := range []string{"a/b.txt", "说明/数据.bin", ".gitignore", "a/.hidden/f.txt"} {
		if _, ok := safeRelPath(rel); !ok {
			t.Errorf("safeRelPath(%q) 应接受", rel)
		}
	}
	for _, name := range []string{"CON", "con.txt", "NUL", "COM1", "LPT9.log", "a:b", `a\b`, "a/b", "x?", "y*", "结尾.", "结尾 ", "", ".", ".."} {
		if safeNameComponent(name) {
			t.Errorf("safeNameComponent(%q) 应拒绝", name)
		}
	}
	for _, name := range []string{"正常.txt", ".gitignore", "数据 2024.xlsx", "companion"} {
		if !safeNameComponent(name) {
			t.Errorf("safeNameComponent(%q) 应接受", name)
		}
	}
}

// hashHex 计算内容的 sha256 hex（测试辅助，与 hashFile 同口径）。
func hashHex(b []byte) string {
	tmp := filepath.Join(os.TempDir(), "birdnet-hash-test-"+newID())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return ""
	}
	defer os.Remove(tmp)
	return hashFile(tmp)
}

// TestShareXferIDDerivation 派生传输 ID 的稳定性与区分性：同一分享同一接收者
// 跨调用稳定（续传的关键），不同接收者/不同分享互不相同。
func TestShareXferIDDerivation(t *testing.T) {
	a := shareXferID("s1", "fp-alice")
	if a != shareXferID("s1", "fp-alice") {
		t.Fatal("同一输入应派生同一传输 ID")
	}
	if a == shareXferID("s1", "fp-bob") {
		t.Fatal("不同接收者的传输 ID 应不同")
	}
	if a == shareXferID("s2", "fp-alice") {
		t.Fatal("不同分享的传输 ID 应不同")
	}
	if len(a) != 24 {
		t.Fatalf("传输 ID 应为 12 字节 hex（24 字符），实际 %d", len(a))
	}
}

// TestShareStoreRoundTrip 分享 manifest 与下载状态的持久化往返。
func TestShareStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir, "owner-fp")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	sh := Share{ID: "sh1", Peer: "peer-a", Kind: "folder", Name: "资料", Path: "/tmp/x", Mode: ShareModeLink, Size: 42}
	s.SaveShare(sh)
	got, ok := s.ShareByID("sh1")
	if !ok || got.Name != "资料" || got.Mode != ShareModeLink || got.Size != 42 {
		t.Fatalf("ShareByID 往返不符: %+v ok=%v", got, ok)
	}
	list := s.SharesByPeer("peer-a")
	if len(list) != 1 || list[0].ID != "sh1" {
		t.Fatalf("SharesByPeer 不符: %+v", list)
	}
	s.SetShareDownload("sh1", "peer-a", ShareStateActive, "")
	dl, ok := s.ShareDownloadState("sh1", "peer-a")
	if !ok || dl.State != ShareStateActive {
		t.Fatalf("ShareDownloadState 不符: %+v ok=%v", dl, ok)
	}
	s.SetShareDone("sh1", "peer-a", "/tmp/out")
	dl, _ = s.ShareDownloadState("sh1", "peer-a")
	if dl.State != ShareStateDone || dl.Path != "/tmp/out" {
		t.Fatalf("SetShareDone 不符: %+v", dl)
	}
	m := s.ShareDownloadsByPeer("peer-a")
	if len(m) != 1 || m["sh1"].State != ShareStateDone {
		t.Fatalf("ShareDownloadsByPeer 不符: %+v", m)
	}
	s.DeleteShare("sh1")
	if _, ok := s.ShareByID("sh1"); ok {
		t.Fatal("DeleteShare 后不应再查到")
	}
}

// TestShareDoubleRequestRejected 重复点击下载被防抖：同一派生传输已在接收中
// 时第二次请求报「正在下载中」。直接注入 in-flight 记录（白盒），不靠传输
// 速度窗口——回环传输太快时靠竞速的写法在快机器上永远失败。
func TestShareDoubleRequestRejected(t *testing.T) {
	alice, bob := connectedHubs(t)

	src := filepath.Join(t.TempDir(), "双击.bin")
	if err := os.WriteFile(src, []byte("double-click"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.CreateShare(bob.Fingerprint(), src, ShareModeCopy, false); err != nil {
		t.Fatalf("CreateShare: %v", err)
	}
	shareID := waitShareCard(t, bob, alice.Fingerprint())

	// 模拟「第一次点击后传输已在接收中」：在派生传输 ID 上放一条接收记录。
	xid := shareXferID(shareID, bob.Fingerprint())
	sess := bob.sessionOf(alice.Fingerprint())
	if sess == nil {
		t.Fatal("Bob 侧应有到 Alice 的会话")
	}
	sess.recvMu.Lock()
	sess.recvFiles[xid] = &recvFile{}
	sess.recvMu.Unlock()
	t.Cleanup(func() {
		sess.recvMu.Lock()
		delete(sess.recvFiles, xid)
		sess.recvMu.Unlock()
	})

	if err := bob.RequestShare(alice.Fingerprint(), shareID); err == nil ||
		!strings.Contains(err.Error(), "正在下载中") {
		t.Fatalf("传输进行中的重复请求应报『正在下载中』，实际 %v", err)
	}
}
