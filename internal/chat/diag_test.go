package chat

// 临时诊断测试：复现 TestFolderResumeAfterInterrupt 的间歇超时并转储内部状态。
// 排查完删除，不入库。

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiagFolderResumeAfterInterrupt(t *testing.T) {
	alice, bob := connectedHubs(t)

	const nFiles = 200
	root := filepath.Join(t.TempDir(), "工程")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	want := make(map[string][]byte, nFiles)
	for i := 0; i < nFiles; i++ {
		name := fmt.Sprintf("f%03d.txt", i)
		data := bytes.Repeat([]byte{byte('a' + i%26)}, 4096)
		want[name] = data
		if err := os.WriteFile(filepath.Join(root, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	addr := fmt.Sprintf("127.0.0.1:%d", bob.Listening())
	var cuts int32
	var cutFired int32
	bob.OnProgress = func(p Progress) {
		if p.Dir == "in" && p.ID != "" && atomic.AddInt32(&cuts, 1) == 120 {
			atomic.StoreInt32(&cutFired, 1)
			go bob.Disconnect(alice.Fingerprint())
		}
	}

	err := alice.SendFolder(bob.Fingerprint(), root)
	t.Logf("first SendFolder err=%v cutFired=%d aliceXfers=%d", err, atomic.LoadInt32(&cutFired), len(alice.Store().Xfers()))
	if err == nil {
		t.Log("首次发送未被中断（链路太快）")
	} else if left := alice.Store().Xfers(); len(left) != 1 {
		t.Errorf("中断后发送方应保留恰好 1 条待续传任务，实际 %+v", left)
	}

	waitFor(t, 10*time.Second, func() bool {
		return !alice.IsOnline(bob.Fingerprint())
	}, "断线未生效")
	if _, err := alice.Connect(addr, bob.Fingerprint()); err != nil {
		t.Fatalf("重连: %v", err)
	}

	dest := filepath.Join(bob.Store().DownloadsDir(), "工程")
	last := filepath.Join(dest, fmt.Sprintf("f%03d.txt", nFiles-1))
	deadline := time.Now().Add(30 * time.Second)
	ok := false
	for time.Now().Before(deadline) {
		if st, err := os.Stat(last); err == nil && st.Size() == 4096 && len(alice.Store().Xfers()) == 0 {
			ok = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ok {
		t.Log("PASSED this iteration")
		return
	}

	// —— 失败现场转储 ——
	entries, _ := os.ReadDir(dest)
	st, statErr := os.Stat(last)
	var lastSize int64
	if statErr == nil {
		lastSize = st.Size()
	}
	var aliceSessions, bobSessions []string
	alice.mu.Lock()
	for fp := range alice.sessions {
		aliceSessions = append(aliceSessions, fp)
	}
	alice.mu.Unlock()
	bob.mu.Lock()
	for fp := range bob.sessions {
		bobSessions = append(bobSessions, fp)
	}
	bob.mu.Unlock()
	alice.resumeMu.Lock()
	resuming := len(alice.resuming)
	alice.resumeMu.Unlock()
	t.Errorf("TIMEOUT dump: err=%v cut=%d aliceXfers=%+v bobXfers=%+v destFiles=%d lastSize=%d aliceOnline=%v bobOnline=%v aliceSessions=%d bobSessions=%d aliceResuming=%d",
		err, atomic.LoadInt32(&cutFired), alice.Store().Xfers(), bob.Store().Xfers(), len(entries), lastSize,
		alice.IsOnline(bob.Fingerprint()), bob.IsOnline(alice.Fingerprint()), len(aliceSessions), len(bobSessions), resuming)
	for fp, s := range alice.sessions {
		t.Logf("alice session %s cryptoNil=%v sid=%q", fp[:8], s.crypto == nil, s.sessionID[:8])
	}
	for fp, s := range bob.sessions {
		t.Logf("bob session %s cryptoNil=%v sid=%q", fp[:8], s.crypto == nil, s.sessionID[:8])
	}
}
