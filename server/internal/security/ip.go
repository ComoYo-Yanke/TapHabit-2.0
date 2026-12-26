package security

import (
	"net"
	"net/http"
	"strings"
)

// ClientIP 解析真实来源 IP。
//
// 内网穿透后，服务端看到的 RemoteAddr 全是 127.0.0.1；如果直接拿它做限流，
// 所有用户会共用一个桶。所以只有在来源本身属于受信代理网段时才解析
// X-Forwarded-For，并且从右往左取第一个非受信地址（最左侧可被客户端伪造）。
func ClientIP(r *http.Request, trusted []*net.IPNet) string {
	remote := hostOnly(r.RemoteAddr)
	ip := net.ParseIP(remote)
	if ip == nil || !isTrusted(ip, trusted) {
		return remote
	}

	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		candidate := net.ParseIP(strings.TrimSpace(parts[i]))
		if candidate == nil {
			continue
		}
		if isTrusted(candidate, trusted) {
			continue
		}
		return candidate.String()
	}

	// 也兼容只带单个真实地址的 X-Real-IP。
	if real := strings.TrimSpace(r.Header.Get("X-Real-IP")); real != "" {
		if candidate := net.ParseIP(real); candidate != nil && !isTrusted(candidate, trusted) {
			return candidate.String()
		}
	}
	return remote
}

func hostOnly(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

func isTrusted(ip net.IP, trusted []*net.IPNet) bool {
	for _, n := range trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
