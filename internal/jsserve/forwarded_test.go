package jsserve

import (
	"fmt"
	"net/http"
	"testing"
)

// Some proxies write the client into X-Forwarded-For with its port, or an
// IPv6 address in brackets. The client is still the address, and an entry
// that is no address at all is never anybody's key.
func TestClientIP_ReadsEveryWayAProxyWritesAHop(t *testing.T) {
	withTrustedProxies(t, nil) // default: loopback + private

	cases := []struct {
		name, xff, want string
	}{
		{"with a port", "203.0.113.7, 198.51.100.8:443", "198.51.100.8"},
		{"IPv6 with a port", "[2001:db8::1]:443", "2001:db8::1"},
		{"IPv6 in brackets", "[2001:db8::1]", "2001:db8::1"},
		{"IPv6 with a zone", "fe80::1%eth0, 2001:db8::5", "2001:db8::5"},
		{"IPv4-mapped", "::ffff:203.0.113.9", "203.0.113.9"},
		{"an empty element", "203.0.113.7,, 198.51.100.8 ,", "198.51.100.8"},
		// Nothing trusted wrote the entry, so the answer is the last
		// address that was vouched for.
		{"not an address, from the peer", "203.0.113.7, junk-1", "10.0.0.1"},
		{"not an address, behind a trusted hop", "203.0.113.7, unknown, 10.0.0.2", "10.0.0.2"},
		{"nothing but text", "junk", "10.0.0.1"},
		{"a trusted chain", "10.0.0.3, 10.0.0.2", "10.0.0.3"},
		{"a trusted chain with a port", "10.0.0.3:5000, 10.0.0.2", "10.0.0.3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := clientIP(reqWith("10.0.0.1:5000", tc.xff)); got != tc.want {
				t.Fatalf("X-Forwarded-For %q: clientIP = %q, want %q", tc.xff, got, tc.want)
			}
		})
	}
}

// A proxy that adds its own X-Forwarded-For line, rather than appending to
// the client's, leaves the client's line first. The lines are one list.
func TestClientIP_ReadsEveryForwardedLine(t *testing.T) {
	withTrustedProxies(t, nil)

	r := reqWith("10.0.0.1:5000", "")
	r.Header.Add("X-Forwarded-For", "6.6.6.6")     // what the client sent
	r.Header.Add("X-Forwarded-For", "203.0.113.9") // what the proxy saw
	if got := clientIP(r); got != "203.0.113.9" {
		t.Fatalf("clientIP = %q, want the proxy's 203.0.113.9", got)
	}
}

// Behind a proxy that writes `ip:port`, each request below writes a new
// entry of its own before the proxy's, comes from a new port, or carries new
// text. If any of those were a limiter key, each request would start with a
// full budget; the sign-in limit holds at 20 for all of them.
func TestAClientCannotPickItsSignInKeyThroughAProxyThatWritesPorts(t *testing.T) {
	for _, tc := range []struct {
		name string
		xff  func(i int) string
	}{
		{"its own entry before the proxy's", func(i int) string { return fmt.Sprintf("203.0.113.%d, 198.51.100.9:443", i+1) }},
		{"a new port each time", func(i int) string { return fmt.Sprintf("192.0.2.77:%d", 40001+i) }},
		{"new text each time", func(i int) string { return fmt.Sprintf("junk-%d", i) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, cleanup := authTestServer(t)
			defer cleanup()
			allowed := 0
			for i := range 24 {
				if status, _ := requestCodeFrom(t, server, tc.xff(i), fmt.Sprintf("user%d@x.test", i)); status == http.StatusOK {
					allowed++
				}
			}
			if allowed != 20 {
				t.Errorf("%d of 24 requests got a code, want 20", allowed)
			}
		})
	}
}
