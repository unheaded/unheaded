// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package middleware

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"
	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
)

// RateLimiter implements token bucket rate limiting per client
type RateLimiter struct {
	limiters map[string]*rate.Limiter
	mu       sync.RWMutex
	rate     rate.Limit
	burst    int
	cleanup  time.Duration
	// subject is the verified service identity of a request, "" for none:
	// pkg/auth's ServiceSubject (the limiter sits inside Wotan's auth
	// middleware, so the context already carries it). Tests replace it.
	subject func(*http.Request) string
}

// verifiedSubject is the service subject pkg/auth verified on r, or "".
func verifiedSubject(r *http.Request) string {
	return auth.IdentityFromContext(r.Context()).ServiceSubject()
}

// NewRateLimiter creates a new rate limiter
// rate: tokens per second
// burst: maximum burst size
func NewRateLimiter(r rate.Limit, burst int, cleanup time.Duration) *RateLimiter {
	rl := &RateLimiter{
		limiters: make(map[string]*rate.Limiter),
		rate:     r,
		burst:    burst,
		cleanup:  cleanup,
		subject:  verifiedSubject,
	}

	// Periodic cleanup of old limiters
	go rl.cleanupRoutine()

	return rl
}

// GetLimiter returns the rate limiter for a specific key
func (rl *RateLimiter) GetLimiter(key string) *rate.Limiter {
	rl.mu.RLock()
	limiter, exists := rl.limiters[key]
	rl.mu.RUnlock()

	if !exists {
		rl.mu.Lock()
		// Double-check after acquiring write lock
		limiter, exists = rl.limiters[key]
		if !exists {
			limiter = rate.NewLimiter(rl.rate, rl.burst)
			rl.limiters[key] = limiter
		}
		rl.mu.Unlock()
	}

	return limiter
}

// cleanupRoutine periodically removes inactive limiters
func (rl *RateLimiter) cleanupRoutine() {
	ticker := time.NewTicker(rl.cleanup)
	defer ticker.Stop()

	for range ticker.C {
		rl.mu.Lock()
		// Remove limiters with full token bucket (inactive)
		for key, limiter := range rl.limiters {
			if limiter.Tokens() == float64(rl.burst) {
				delete(rl.limiters, key)
			}
		}
		rl.mu.Unlock()
	}
}

// Middleware returns HTTP middleware for rate limiting. /health, /ready and
// /metrics pass it: a probe has no service identity, so it shares a bucket
// with every other caller of its address.
func (rl *RateLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if httputil.IsProbePath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		limiter := rl.GetLimiter(rl.limitKey(r))

		if !limiter.Allow() {
			http.Error(w, `{"error":"rate_limit_exceeded","message":"Too many requests"}`, http.StatusTooManyRequests)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// limitKey is the bucket a request draws from: one per verified service
// identity ("sub:<name>"), else one per source address ("ip:<addr>"). Every
// compose service reaches Wotan from the same bridge address, so a bucket
// per address made each pay for the busiest (ADR-147, BlackMage F5).
// RemoteAddr is IP:port and every new connection has a fresh port, so the
// port is dropped; X-Forwarded-For is not trusted. The prefixes keep a
// subject that looks like an address out of that address's bucket.
func (rl *RateLimiter) limitKey(r *http.Request) string {
	if rl.subject != nil {
		if sub := rl.subject(r); sub != "" {
			return "sub:" + sub
		}
	}
	return "ip:" + clientIP(r.RemoteAddr)
}

// clientIP is the host part of a RemoteAddr, or the whole string when it
// has no port.
func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

// Wait waits until rate limit allows or context is cancelled
func (rl *RateLimiter) Wait(ctx context.Context, key string) error {
	limiter := rl.GetLimiter(key)
	return limiter.Wait(ctx)
}

// Allow checks if rate limit allows request
func (rl *RateLimiter) Allow(key string) bool {
	limiter := rl.GetLimiter(key)
	return limiter.Allow()
}

// Reserve reserves a token, returning delay until available
func (rl *RateLimiter) Reserve(key string) time.Duration {
	limiter := rl.GetLimiter(key)
	reservation := limiter.Reserve()
	if !reservation.OK() {
		return 0
	}
	return reservation.Delay()
}
