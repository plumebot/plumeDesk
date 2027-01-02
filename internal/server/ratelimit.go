package server

import (
	"net/netip"
	"sort"
	"sync"
	"time"
)

const (
	defaultFailureWindow = 10 * time.Minute
	defaultMaxEntries    = 10000
	pruneEveryOps        = 256
)

func normalizeRateLimitKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap()
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}

type rateEntry struct {
	failures    int
	lastFailure time.Time
	bannedUntil time.Time
}

// LoginRateLimiter tracks failed authentication attempts per IP with temporary bans.
type LoginRateLimiter struct {
	mu            sync.Mutex
	maxFailures   int
	banDuration   time.Duration
	failureWindow time.Duration
	maxEntries    int
	ops           uint64
	entries       map[string]*rateEntry
}

// NewLoginRateLimiter creates a rate limiter. Defaults: 5 failures, 5-minute ban.
func NewLoginRateLimiter(maxFailures int, banDuration time.Duration) *LoginRateLimiter {
	if maxFailures <= 0 {
		maxFailures = 5
	}
	if banDuration <= 0 {
		banDuration = 5 * time.Minute
	}
	return &LoginRateLimiter{
		maxFailures:   maxFailures,
		banDuration:   banDuration,
		failureWindow: defaultFailureWindow,
		maxEntries:    defaultMaxEntries,
		entries:       make(map[string]*rateEntry),
	}
}

func (l *LoginRateLimiter) isExpiredLocked(e *rateEntry, now time.Time) bool {
	if !e.bannedUntil.IsZero() {
		return !now.Before(e.bannedUntil)
	}
	return !e.lastFailure.IsZero() && now.Sub(e.lastFailure) > l.failureWindow
}

func (l *LoginRateLimiter) pruneLocked(now time.Time) {
	for ip, e := range l.entries {
		if l.isExpiredLocked(e, now) {
			delete(l.entries, ip)
		}
	}
	if len(l.entries) < l.maxEntries {
		return
	}
	// Batch-evict oldest 10% (preferring non-banned entries) to avoid O(N) churn per insert.
	evictCount := l.maxEntries / 10
	if evictCount < 1 {
		evictCount = 1
	}
	type candidate struct {
		key      string
		isBanned bool
		ts       time.Time
	}
	cands := make([]candidate, 0, len(l.entries))
	for ip, e := range l.entries {
		isBanned := !e.bannedUntil.IsZero() && now.Before(e.bannedUntil)
		ts := e.lastFailure
		if isBanned {
			ts = e.bannedUntil
		}
		cands = append(cands, candidate{key: ip, isBanned: isBanned, ts: ts})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].isBanned != cands[j].isBanned {
			return !cands[i].isBanned
		}
		return cands[i].ts.Before(cands[j].ts)
	})
	if evictCount > len(cands) {
		evictCount = len(cands)
	}
	for i := 0; i < evictCount; i++ {
		delete(l.entries, cands[i].key)
	}
}

// Allow reports whether ip is permitted to attempt authentication at now.
func (l *LoginRateLimiter) Allow(ip string, now time.Time) (bool, time.Duration) {
	if l == nil || ip == "" {
		return true, 0
	}
	key := normalizeRateLimitKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok {
		return true, 0
	}
	if !e.bannedUntil.IsZero() {
		if now.Before(e.bannedUntil) {
			return false, e.bannedUntil.Sub(now)
		}
		// Ban expired; reset counter cleanly.
		delete(l.entries, key)
		return true, 0
	}
	if !e.lastFailure.IsZero() && now.Sub(e.lastFailure) > l.failureWindow {
		delete(l.entries, key)
	}
	return true, 0
}

// RecordFailure increments failure count for ip and bans it if maxFailures is reached.
func (l *LoginRateLimiter) RecordFailure(ip string, now time.Time) (bool, time.Duration) {
	if l == nil || ip == "" {
		return false, 0
	}
	key := normalizeRateLimitKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ops++
	if l.ops%pruneEveryOps == 0 || len(l.entries) >= l.maxEntries {
		l.pruneLocked(now)
	}
	e, ok := l.entries[key]
	if !ok {
		if len(l.entries) >= l.maxEntries {
			l.pruneLocked(now)
		}
		e = &rateEntry{}
		l.entries[key] = e
	}
	if l.isExpiredLocked(e, now) {
		e.failures = 0
		e.bannedUntil = time.Time{}
	}
	e.failures++
	e.lastFailure = now
	if e.failures >= l.maxFailures {
		e.bannedUntil = now.Add(l.banDuration)
		return true, l.banDuration
	}
	return false, 0
}

// RecordSuccess clears failure history for ip.
func (l *LoginRateLimiter) RecordSuccess(ip string) {
	if l == nil || ip == "" {
		return
	}
	key := normalizeRateLimitKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}
