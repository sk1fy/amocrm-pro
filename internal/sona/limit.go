package sona

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Independent, process-local budgets. Full buckets can be evicted without
// resetting a caller's credit. Cap the number of entries even under churn.
type limiter struct {
	mu        sync.Mutex
	proxies   []netip.Prefix
	global    *rate.Limiter
	entries   map[string]*rate.Limiter
	nextSweep time.Time
}

func newLimiter(proxies []netip.Prefix) *limiter {
	return &limiter{proxies: proxies, global: rate.NewLimiter(100, 150), entries: make(map[string]*rate.Limiter)}
}

func (l *limiter) clientIP(r *http.Request) string {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || peer.Addr().Zone() != "" {
		return "unknown"
	}
	ip := peer.Addr().Unmap()
	for _, proxy := range l.proxies {
		if !proxy.Contains(ip) {
			continue
		}
		if len(r.Header.Values("X-Real-IP")) == 1 {
			if value, err := netip.ParseAddr(r.Header.Get("X-Real-IP")); err == nil && value.Zone() == "" {
				return value.Unmap().String()
			}
		}
		break
	}
	return ip.String()
}

func (l *limiter) allow(r *http.Request, origin string, now time.Time) bool {
	ip := l.clientIP(r)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.global.TokensAt(now) < 1 {
		return false
	}
	if !l.nextSweep.After(now) {
		l.nextSweep = now.Add(time.Minute)
		for key, bucket := range l.entries {
			if bucket.TokensAt(now) >= float64(bucket.Burst()) {
				delete(l.entries, key)
			}
		}
	}
	ipBucket, originBucket := l.entries[ip], l.entries[origin]
	if (ipBucket != nil && ipBucket.TokensAt(now) < 1) || (originBucket != nil && originBucket.TokensAt(now) < 1) {
		return false
	}
	required := len(l.entries)
	if ipBucket == nil {
		required++
	}
	if originBucket == nil {
		required++
	}
	if required > 10000 {
		return false
	}
	if ipBucket == nil {
		ipBucket = rate.NewLimiter(20, 40)
		l.entries[ip] = ipBucket
	}
	if originBucket == nil {
		originBucket = rate.NewLimiter(8, 24)
		l.entries[origin] = originBucket
	}
	return l.global.AllowN(now, 1) && ipBucket.AllowN(now, 1) && originBucket.AllowN(now, 1)
}
