package main

import (
	"strings"
	"testing"
)

func TestParseQRMultiIP(t *testing.T) {
	p := parseQR("birdnet://192.168.1.8,10.0.0.5,172.20.10.3:27950/" + fp96() + "/Alice")
	if p == nil {
		t.Fatal("nil")
	}
	if len(p.addrs) != 3 {
		t.Fatalf("addrs = %v", p.addrs)
	}
	want := []string{"192.168.1.8:27950", "10.0.0.5:27950", "172.20.10.3:27950"}
	for i, a := range want {
		if p.addrs[i] != a {
			t.Errorf("addrs[%d] = %s, want %s", i, p.addrs[i], a)
		}
	}
	if p.name != "Alice" {
		t.Errorf("name = %q", p.name)
	}
}

func TestParseQRSingleIPStillWorks(t *testing.T) {
	p := parseQR("birdnet://192.168.1.8:27950/" + fp96() + "")
	if p == nil || len(p.addrs) != 1 || p.addrs[0] != "192.168.1.8:27950" {
		t.Fatalf("got %+v", p)
	}
}

func fp96() string { return "ab2f8ed9c8b7156d1a4e1c34ef50f7e59f1de1a6b0cd3eef2a5f7b0d1c2e3f4a" }

func TestFirewallCommand(t *testing.T) {
	cmd := firewallCommand("27950")
	if !strings.Contains(cmd, "localport=27950") || !strings.Contains(cmd, "-Verb RunAs") {
		t.Fatalf("bad cmd: %s", cmd)
	}
	if p := portOf("192.168.1.8:27950"); p != "27950" {
		t.Fatalf("portOf = %q", p)
	}
}
