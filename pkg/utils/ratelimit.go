package utils

import (
	"sync"
	"time"
)

// RateLimiter implements a simple per-key fixed-window rate limiter with
// bounded memory cleanup.
type RateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	entries map[string]*rateWindow
	now     func() time.Time
	lastGC  time.Time
}

type rateWindow struct {
	count   int
	resetAt time.Time
}

// NewRateLimiter creates a RateLimiter allowing up to limit requests per
// window for each key.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	now := time.Now()
	return &RateLimiter{
		limit:   limit,
		window:  window,
		entries: make(map[string]*rateWindow),
		now:     time.Now,
		lastGC:  now,
	}
}

// Allow reports whether key is within its rate limit and records the attempt.
func (r *RateLimiter) Allow(key string) bool {
	if r == nil || r.limit <= 0 || r.window <= 0 {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	if now.Sub(r.lastGC) >= r.window {
		for k, e := range r.entries {
			if !now.Before(e.resetAt) {
				delete(r.entries, k)
			}
		}
		r.lastGC = now
	}

	e, ok := r.entries[key]
	if !ok || !now.Before(e.resetAt) {
		r.entries[key] = &rateWindow{
			count:   1,
			resetAt: now.Add(r.window),
		}
		return true
	}
	if e.count >= r.limit {
		return false
	}
	e.count++
	return true
}
