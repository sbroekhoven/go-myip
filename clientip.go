package main

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// clientIP returns the visitor's address.
//
// Without trusted proxies that is the address of the connection. Headers like
// X-Forwarded-For can be sent by anyone, so they are only used when the
// settings say a proxy sets them:
//
//   - TRUST_CLOUDFLARE: CF-Connecting-IP, set by Cloudflare
//   - TRUST_PROXY: the last address in X-Forwarded-For, which the proxy adds
//     itself, or else X-Real-IP
func (c *config) clientIP(r *http.Request) netip.Addr {
	if c.TrustCloudflare {
		if addr, ok := parseIP(r.Header.Get("CF-Connecting-IP")); ok {
			return addr
		}
	}
	if c.TrustProxy {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			if addr, ok := parseIP(parts[len(parts)-1]); ok {
				return addr
			}
		}
		if addr, ok := parseIP(r.Header.Get("X-Real-IP")); ok {
			return addr
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, _ := parseIP(host)
	return addr
}

func parseIP(s string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// reservedPrefixes are non-public ranges that netip's IsPrivate and
// IsGlobalUnicast don't cover
var reservedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
}

// isPublic reports whether addr is a public internet address, so a location
// lookup makes sense
func isPublic(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, p := range reservedPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}
