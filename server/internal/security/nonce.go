package security

import (
	"strings"
	"sync"
	"time"
)

// NonceCache 防止同一签名请求被重放。
//
// 只存内存：进程重启后最长 MaxClockSkew 的时间窗内理论上有重放空间，
// 这是可用性与复杂度之间的取舍，已在 docs/SECURITY.md 中记录。
// 内存有硬上限，攻击者不能靠海量 nonce 把进程撑爆。
type NonceCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	maxKeys int
	items   map[string]time.Time

	lastSweep time.Time
}

func NewNonceCache(ttl time.Duration, maxKeys int) *NonceCache {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	if maxKeys <= 0 {
		maxKeys = 100000
	}
	return &NonceCache{
		ttl:       ttl,
		maxKeys:   maxKeys,
		items:     make(map[string]time.Time),
		lastSweep: time.Now(),
	}
}

// CheckAndMark 先检查后登记：返回 false 表示该 nonce 已经用过（重放）。
// key 建议为 "userID:nonce"。
func (c *NonceCache) CheckAndMark(key string) bool {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()

	c.sweepLocked(now)

	if exp, ok := c.items[key]; ok && exp.After(now) {
		return false
	}
	if len(c.items) >= c.maxKeys {
		// 满了就拒绝新请求，而不是丢掉旧记录让重放窗口重新打开。
		return false
	}
	c.items[key] = now.Add(c.ttl)
	return true
}

func (c *NonceCache) sweepLocked(now time.Time) {
	if now.Sub(c.lastSweep) < time.Minute {
		return
	}
	c.lastSweep = now
	for k, exp := range c.items {
		if !exp.After(now) {
			delete(c.items, k)
		}
	}
}

// ValidateNonceShape 限制 nonce 的形状，避免用超长字符串放大内存与哈希开销。
func ValidateNonceShape(nonce string) bool {
	if len(nonce) < 16 || len(nonce) > 64 {
		return false
	}
	for _, r := range nonce {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_':
		default:
			return false
		}
	}
	return !strings.Contains(nonce, " ")
}
