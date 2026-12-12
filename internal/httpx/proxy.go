package httpx

import (
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/OneBusAway/vehicle-positions/internal/config"
)

// ClientIP extracts the caller's IP. With trustProxy (TRUST_PROXY_HEADERS=true)
// the rightmost X-Forwarded-For hop is used — the value appended by our own
// reverse proxy. Without it, only the direct connection is trusted (spec §4.10).
func ClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		// Several X-Forwarded-For lines are one list (RFC 9110 section 5.3),
		// and a proxy may append its hop as a line of its own after the
		// client's (HAProxy does), so the rightmost hop ends the last line.
		if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				// Some proxies send the hop as IP:port (Azure Application
				// Gateway does by default). The port changes with every
				// connection, so keeping it would give each one its own
				// rate-limit bucket. A bare IPv6 address has no port and
				// fails SplitHostPort, so it is kept as it is.
				if host, _, err := net.SplitHostPort(ip); err == nil {
					return host
				}
				// A bracketed IPv6 address with no port fails it too. Without
				// its brackets it is the address the bare form gives, so the
				// two share a bucket.
				if len(ip) > 2 && ip[0] == '[' && ip[len(ip)-1] == ']' {
					return ip[1 : len(ip)-1]
				}
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// RateLimitKey is the key the per-IP rate limiters count ip's attempts under.
// An IPv6 address counts by its /64, the block a phone on a mobile network or
// a single server is given, so one client can't take a fresh key for each
// address it holds and fill a limiter that fails closed when full. An IPv4
// address, also when written as IPv6, counts by itself, and anything that
// doesn't parse as an address is its own key. The audit log and the logs keep
// the whole address.
func RateLimitKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	prefix, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return prefix.String()
}

// RequestIsSecure reports whether the request arrived over HTTPS, honoring
// X-Forwarded-Proto only when proxy headers are trusted.
func RequestIsSecure(r *http.Request, trustProxy bool) bool {
	if r.TLS != nil {
		return true
	}
	return trustProxy && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// TrustProxyHeaders reports whether X-Forwarded-For/-Proto should be trusted
// for client-IP and HTTPS detection, controlled by TRUST_PROXY_HEADERS
// (default false — only set this behind a reverse proxy that overwrites
// those headers itself).
func TrustProxyHeaders() bool { return config.EnvBoolOrDefault("TRUST_PROXY_HEADERS", false) }
