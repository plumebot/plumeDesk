package server

import (
	"sync"
	"time"
)

const (
	defaultFailureWindow = 10 * time.Minute
	defaultMaxEntries    = 10000
	pruneEveryOps        = 256
)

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
	// Evict the oldest non-banned entry (or oldest entry if all are banned) to bound memory.
	var evictIP string
	var evictTime time.Time
	evictBanned := true
	for ip, e := range l.entries {
		isBanned := !e.bannedUntil.IsZero() && now.Before(e.bannedUntil)
		ts := e.lastFailure
		if isBanned {
			ts = e.bannedUntil
		}
		if evictIP == "" || (!isBanned && evictBanned) || (isBanned == evictBanned && ts.Before(evictTime)) {
			evictIP = ip
			evictTime = ts
			evictBanned = isBanned
		}
	}
	if evictIP != "" {
		delete(l.entries, evictIP)
	}
}

// Allow reports whether ip is permitted to attempt authentication at now.
func (l *LoginRateLimiter) Allow(ip string, now time.Time) (bool, time.Duration) {
	if l == nil || ip == "" {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[ip]
	if !ok {
		return true, 0
	}
	if !e.bannedUntil.IsZero() {
		if now.Before(e.bannedUntil) {
			return false, e.bannedUntil.Sub(now)
		}
		// Ban expired; reset counter cleanly.
		delete(l.entries, ip)
		return true, 0
	}
	if !e.lastFailure.IsZero() && now.Sub(e.lastFailure) > l.failureWindow {
		delete(l.entries, ip)
	}
	return true, 0
}

// RecordFailure increments failure count for ip and bans it if maxFailures is reached.
func (l *LoginRateLimiter) RecordFailure(ip string, now time.Time) (bool, time.Duration) {
	if l == nil || ip == "" {
		return false, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ops++
	if l.ops%pruneEveryOps == 0 || len(l.entries) >= l.maxEntries {
		l.pruneLocked(now)
	}
	e, ok := l.entries[ip]
	if !ok {
		if len(l.entries) >= l.maxEntries {
			l.pruneLocked(now)
		}
		e = &rateEntry{}
		l.entries[ip] = e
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
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, ip)
}
