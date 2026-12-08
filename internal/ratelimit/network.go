package ratelimit

import "net/netip"

// Network returns the key a per-client limit counts under for a client
// address: the network the address belongs to, grouped as far as one client
// can be told apart from another.
//
//   - An IPv4 address is its own key.
//   - An IPv4-mapped IPv6 address (::ffff:192.0.2.1) is the IPv4 address it
//     carries, so a dual-stack listener does not give one client two keys.
//   - Any other IPv6 address is keyed by its /64. A /64 is the smallest
//     network a provider hands out, to a home line or to a server, and its
//     owner can use any of its 2^64 addresses: keyed one by one, every one
//     of them would start with a full budget.
//
// A string that is not an IP address (a Unix socket peer, say) is its own
// key, unchanged; however long it is, a limiter stores it in at most 64
// bytes (storedKey).
func Network(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	a = a.WithZone("").Unmap()
	if a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}
