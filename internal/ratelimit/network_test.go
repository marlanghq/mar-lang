package ratelimit

import (
	"testing"
	"time"
)

// One client, one key: every address of an IPv6 /64 counts as one client,
// and an IPv4 address reaches the same key in either spelling.
func TestNetworkGroupsAddressesByClient(t *testing.T) {
	cases := []struct{ addr, want string }{
		{"203.0.113.7", "203.0.113.7"},
		{"::ffff:203.0.113.7", "203.0.113.7"},
		{"2001:db8:1:2::1", "2001:db8:1:2::/64"},
		{"2001:db8:1:2:ffff:ffff:ffff:ffff", "2001:db8:1:2::/64"},
		{"2001:DB8:1:2:0:0:0:abcd", "2001:db8:1:2::/64"},
		{"2001:db8:1:3::1", "2001:db8:1:3::/64"},
		{"fe80::1%en0", "fe80::/64"},
		{"::1", "::/64"},
		{"127.0.0.1", "127.0.0.1"},
		{"not-an-ip", "not-an-ip"},
		{"", ""},
	}
	for _, c := range cases {
		if got := Network(c.addr); got != c.want {
			t.Errorf("Network(%q) = %q, want %q", c.addr, got, c.want)
		}
	}
}

// A client that owns a /64 can send each request from a fresh address in it.
// Keyed by Network, those addresses share one budget instead of getting one
// each.
func TestAddressesOfOneSlash64ShareABudget(t *testing.T) {
	w := NewWindow(20, time.Hour, 100)
	allowed := 0
	for i := range 30 {
		if ok, _ := w.Allow(Network("2001:db8:aa:bb::" + hex4(i+1))); ok {
			allowed++
		}
	}
	if allowed != 20 {
		t.Errorf("%d of 30 addresses in one /64 allowed, want 20", allowed)
	}
}

func hex4(n int) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[n>>12&15], digits[n>>8&15], digits[n>>4&15], digits[n&15]})
}
