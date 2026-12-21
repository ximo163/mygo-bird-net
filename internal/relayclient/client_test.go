package relayclient

import (
	"strings"
	"testing"
	"time"
)

func TestParseURL(t *testing.T) {
	good := strings.Repeat("ab", 32)
	cases := []struct {
		raw      string
		wantAddr string
		wantPin  string
		wantErr  bool
	}{
		{"bnrelay://relay.example.com:27951/" + good, "relay.example.com:27951", good, false},
		{"bnrelay://127.0.0.1:27951/" + good, "127.0.0.1:27951", good, false},
		{"bnrelay://[::1]:27951/" + good, "[::1]:27951", good, false},
		// pin 大小写不敏感，统一转小写
		{"bnrelay://host:1/" + strings.ToUpper(good), "host:1", good, false},
		// 尾随斜杠容忍
		{"bnrelay://host:1/" + good + "/", "host:1", good, false},
		// 没有 pin：禁止（静默 TOFU 路径不存在）
		{"bnrelay://host:1", "", "", true},
		{"bnrelay://host:1/", "", "", true},
		// pin 长度/格式不对
		{"bnrelay://host:1/ab", "", "", true},
		{"bnrelay://host:1/" + good + "ff", "", "", true},
		{"bnrelay://host:1/" + strings.Repeat("zz", 32), "", "", true},
		// 缺端口 / 空
		{"bnrelay://host/" + good, "", "", true},
		{"", "", "", true},
	}
	for _, c := range cases {
		addr, pin, err := ParseURL(c.raw)
		if c.wantErr {
			if err == nil {
				t.Fatalf("%q 应报错，得到 addr=%q pin=%q", c.raw, addr, pin)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q 不应报错: %v", c.raw, err)
		}
		if addr != c.wantAddr || pin != c.wantPin {
			t.Fatalf("%q：得到 addr=%q pin=%q，期望 %q/%q", c.raw, addr, pin, c.wantAddr, c.wantPin)
		}
	}
}

func TestFormatURLRoundTrip(t *testing.T) {
	pin := strings.Repeat("cd", 32)
	u := FormatURL("relay.example.com:27951", pin)
	addr, p, err := ParseURL(u)
	if err != nil {
		t.Fatal(err)
	}
	if addr != "relay.example.com:27951" || p != pin {
		t.Fatalf("round trip 不一致: %q %q", addr, p)
	}
	if !strings.HasPrefix(u, "bnrelay://") {
		t.Fatalf("URL 应带 bnrelay:// 前缀: %q", u)
	}
}

// TestNewRequiresPin pin 纪律的核心断言：不存在无 pin 的连接路径。
func TestNewRequiresPin(t *testing.T) {
	if _, err := New("host:1", ""); err == nil {
		t.Fatal("空 pin 必须报错")
	}
	if _, err := New("host:1", "ab"); err == nil {
		t.Fatal("短 pin 必须报错")
	}
	if _, err := New("host:1", strings.Repeat("zz", 32)); err == nil {
		t.Fatal("非 hex pin 必须报错")
	}
	if _, err := New("host-no-port", strings.Repeat("ab", 32)); err == nil {
		t.Fatal("缺端口必须报错")
	}
	c, err := New("host:1", strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr() != "host:1" {
		t.Fatal("Addr 不符")
	}
}

func TestGenerateCredentials(t *testing.T) {
	a, err := GenerateCredentials()
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Handle) != 32 || len(a.Secret) != 64 || len(a.Capability) != 64 {
		t.Fatalf("凭证长度不对: %+v", a)
	}
	if a.Handle == b.Handle || a.Secret == b.Secret || a.Capability == b.Capability {
		t.Fatal("两次生成的凭证不应相同")
	}
}

func TestBackoff(t *testing.T) {
	b := NewBackoff(time.Second, 8*time.Second)
	want := []time.Duration{1, 2, 4, 8, 8, 8}
	for i, w := range want {
		got := b.Next()
		if got != w*time.Second {
			t.Fatalf("第 %d 次退避应 %v，得到 %v", i, w*time.Second, got)
		}
	}
	b.Reset()
	if got := b.Next(); got != time.Second {
		t.Fatalf("Reset 后应回到最小值，得到 %v", got)
	}
}
