package imagefetch

import (
	"context"
	"net/netip"
	"testing"
)

func TestValidateURL(t *testing.T) {
	for _, bad := range []string{"", "http://example.com/a.png", "ftp://example.com/a", "https://user:pw@example.com/a.png", "https://example.com:8443/a.png", "https:///a.png", "file:///etc/passwd", "example.com/a.png"} {
		if _, err := ValidateURL(bad); err == nil {
			t.Errorf("ValidateURL(%q) accepted", bad)
		}
	}
	if _, err := ValidateURL("https://example.com/a.png?x=1"); err != nil {
		t.Errorf("good URL rejected: %v", err)
	}
}

func TestPublicAddr(t *testing.T) {
	for _, bad := range []string{"127.0.0.1", "10.1.2.3", "192.168.0.1", "172.16.0.1", "169.254.169.254", "100.64.1.1", "0.0.0.0", "::1", "fe80::1", "fc00::1", "::ffff:127.0.0.1", "224.0.0.1"} {
		if PublicAddr(netip.MustParseAddr(bad)) {
			t.Errorf("%s treated as public", bad)
		}
	}
	for _, good := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if !PublicAddr(netip.MustParseAddr(good)) {
			t.Errorf("%s treated as non-public", good)
		}
	}
}

func TestFetchRefusesLoopback(t *testing.T) {
	if _, err := Fetch(context.Background(), "https://127.0.0.1/a.png", 1<<20); err == nil {
		t.Fatal("loopback fetch succeeded")
	}
	if _, err := Fetch(context.Background(), "http://example.com/a.png", 1<<20); err == nil {
		t.Fatal("http fetch succeeded")
	}
}
