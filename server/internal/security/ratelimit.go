package security

import (
	"sync"
	"time"
)

// Limiter 是按 key（IP / 用户）计数的令牌桶限流器。
//
// 目的不是“精确计费”，而是把压测与暴力尝试挡在业务逻辑之外：
//   - 登录接口单独一个更小的桶；
//   - 每个来源 IP 一个桶；
//   - 登录后的每个用户再一个桶（防止一个 IP 后面挂大量设备）。
//
// 桶的数量有上限，超过时做一次过期清理；仍然超限就拒绝新 key，
// 避免攻击者用海量伪造 IP 把内存打爆。
type Limiter struct {
	mu      sync.Mutex
	rate    float64 // 每秒补充
	burst   float64 // 桶容量
	maxKeys int
	buckets map[string]*bucket

	lastSweep time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewLimiter 创建限流器。rate <= 0 时构造固定窗口的“拒绝所有”桶。
func NewLimiter(rate, burst float64, maxKeys int) *Limiter {
	if burst <= 0 {
		burst = 1
	}
	if maxKeys <= 0 {
		maxKeys = 10000
	}
	return &Limiter{
		rate:    rate,
		burst:   burst,
		maxKeys: maxKeys,
		buckets: make(map[string]*bucket),
		lastSweep: time.Now(),
	}
}

// Allow 消耗一个令牌。返回 false 表示应拒绝该请求。
func (l *Limiter) Allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	l.sweepLocked(now)

	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= l.maxKeys {
			// 满了也不放新 key 进来：宁可拒绝新来源，也不让内存无限增长。
			return false
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}

	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens -= 1
	return true
}

func (l *Limiter) sweepLocked(now time.Time) {
	if now.Sub(l.lastSweep) < 5*time.Minute {
		return
	}
	l.lastSweep = now
	// 一个桶在令牌回满后再闲置 burst/rate 秒，就可以安全丢弃。
	idle := time.Duration(float64(time.Second) * l.burst / max(l.rate, 0.0001))
	if idle < time.Minute {
		idle = time.Minute
	}
	for k, b := range l.buckets {
		if now.Sub(b.last) > idle*2 {
			delete(l.buckets, k)
		}
	}
}

// Size 供运维观察（/healthz 不暴露，仅日志用）。
func (l *Limiter) Size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

func max(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
