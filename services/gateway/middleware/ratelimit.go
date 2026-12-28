// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package middleware

import (
	"container/heap"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	"unheaded/pkg/metrics"
	"unheaded/services/gateway/config"
)

// TokenBucket implements the token bucket algorithm.
type TokenBucket struct {
	tokens     float64
	maxTokens  float64
	refillRate float64 // tokens per second
	lastRefill time.Time
	mu         sync.Mutex

	// The limiter's, under its lock: whose bucket this is, and a time before
	// which it is not full. Use only moves that time on, so an old value is
	// early, never late.
	client string
	due    time.Time
}

// NewTokenBucket creates a new token bucket.
func NewTokenBucket(rate float64, burst int) *TokenBucket {
	return &TokenBucket{
		tokens:     float64(burst),
		maxTokens:  float64(burst),
		refillRate: rate,
		lastRefill: time.Now(),
	}
}

// Allow checks if a request is allowed and consumes a token.
func (b *TokenBucket) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill()

	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	return false
}

// refill adds what has come since the last call; b.mu is held.
func (b *TokenBucket) refill() {
	now := time.Now()
	elapsed := now.Sub(b.lastRefill).Seconds()
	b.tokens += elapsed * b.refillRate
	if b.tokens > b.maxTokens {
		b.tokens = b.maxTokens
	}
	b.lastRefill = now
}

// Tokens returns the current number of tokens, with what the time since the
// last request has brought.
func (b *TokenBucket) Tokens() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill()
	return b.tokens
}

// fullAt is when the bucket is full again if nobody uses it: from then on it
// says no more than a new one.
func (b *TokenBucket) fullAt() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	missing := b.maxTokens - b.tokens
	if missing <= 0 {
		return b.lastRefill
	}
	ns := math.Ceil(missing / b.refillRate * 1e9)
	if !(ns < float64(math.MaxInt64)) { // a rate of 0: never
		return b.lastRefill.Add(math.MaxInt64)
	}
	return b.lastRefill.Add(time.Duration(ns))
}

// bucketQueue is a heap of buckets, the one that can be full first on top.
type bucketQueue []*TokenBucket

func (q bucketQueue) Len() int           { return len(q) }
func (q bucketQueue) Less(i, j int) bool { return q[i].due.Before(q[j].due) }
func (q bucketQueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *bucketQueue) Push(x any)        { *q = append(*q, x.(*TokenBucket)) }
func (q *bucketQueue) Pop() any {
	old := *q
	b := old[len(old)-1]
	old[len(old)-1] = nil
	*q = old[:len(old)-1]
	return b
}

// RateLimiter manages rate limits per client. It keeps at most
// cfg.MaxClients buckets. When the table is full a new client takes the place
// of one whose bucket is full, which loses nothing by it; while there is none,
// all new clients share one bucket. So a flood of addresses costs no more
// memory, and it frees no client that is over its limit.
type RateLimiter struct {
	trustedProxies   map[string]bool
	cfg              *config.RateLimitConfig
	log              *logger.Logger
	metrics          *metrics.Registry
	rateLimitCounter *metrics.Counter
	untracked        *metrics.Counter
	buckets          map[string]*TokenBucket
	queue            bucketQueue  // every bucket of the table
	overflow         *TokenBucket // the clients without a place
	mu               sync.RWMutex
	stopCh           chan struct{}
}

// NewRateLimiter creates a new rate limiter.
func NewRateLimiter(cfg *config.RateLimitConfig, log *logger.Logger, metricsReg *metrics.Registry) *RateLimiter {
	rateLimitCounter := metrics.NewCounter(
		"gateway_rate_limit_exceeded_total",
		"Total number of rate limit exceeded responses",
		nil,
	)

	untracked := metrics.NewCounter(
		"gateway_rate_limit_untracked_total",
		"Requests of new clients that shared one bucket because the limiter's table was full",
		nil,
	)

	if metricsReg != nil {
		_ = metricsReg.Register(rateLimitCounter)
		_ = metricsReg.Register(untracked)
	}

	rl := &RateLimiter{
		cfg:              cfg,
		log:              log,
		metrics:          metricsReg,
		rateLimitCounter: rateLimitCounter,
		trustedProxies:   TrustedProxySet(cfg.TrustedProxies),
		untracked:        untracked,
		buckets:          make(map[string]*TokenBucket),
		overflow:         NewTokenBucket(cfg.RequestsPerSec, cfg.BurstSize),
		stopCh:           make(chan struct{}),
	}

	// Start cleanup goroutine
	go rl.cleanup()

	return rl
}

// Handler returns the middleware handler.
func (rl *RateLimiter) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !rl.cfg.Enabled {
			next.ServeHTTP(w, r)
			return
		}

		clientIP := rl.getClientIP(r)
		bucket := rl.getBucket(clientIP)

		if !bucket.Allow() {
			rl.log.Warn().
				Str("client_ip", clientIP).
				Str("path", r.URL.Path).
				Msg("Rate limit exceeded")

			if rl.metrics != nil {
				rl.rateLimitCounter.Inc()
			}

			rl.writeRateLimitError(w, bucket)
			return
		}

		// Add rate limit headers
		w.Header().Set("X-RateLimit-Limit", formatFloat(rl.cfg.RequestsPerSec))
		w.Header().Set("X-RateLimit-Remaining", formatFloat(bucket.Tokens()))

		next.ServeHTTP(w, r)
	})
}

// getBucket returns or creates a token bucket for a client, or the shared one
// when the table has no place.
func (rl *RateLimiter) getBucket(clientIP string) *TokenBucket {
	rl.mu.RLock()
	bucket, ok := rl.buckets[clientIP]
	rl.mu.RUnlock()

	if ok {
		return bucket
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	// Double-check after acquiring write lock
	if bucket, ok = rl.buckets[clientIP]; ok {
		return bucket
	}

	limit := rl.cfg.MaxClients
	if limit <= 0 {
		limit = config.DefaultMaxClients
	}
	if len(rl.buckets) >= limit && !rl.dropFull(time.Now()) {
		rl.untracked.Inc()
		return rl.overflow
	}
	bucket = NewTokenBucket(rl.cfg.RequestsPerSec, rl.cfg.BurstSize)
	bucket.client, bucket.due = clientIP, bucket.lastRefill
	rl.buckets[clientIP] = bucket
	heap.Push(&rl.queue, bucket)
	return bucket
}

// dropFull removes one bucket that is full at now, and says whether there was
// one. rl.mu is held. A bucket used since it was queued goes back with its new
// time, so a call costs one step for each client that came back, not a walk of
// the table.
func (rl *RateLimiter) dropFull(now time.Time) bool {
	for len(rl.queue) > 0 && !rl.queue[0].due.After(now) {
		b := rl.queue[0]
		if at := b.fullAt(); at.After(now) {
			b.due = at
			heap.Fix(&rl.queue, 0)
			continue
		}
		heap.Pop(&rl.queue)
		delete(rl.buckets, b.client)
		return true
	}
	return false
}

// getClientIP is the client address this limiter keys on.
func (rl *RateLimiter) getClientIP(r *http.Request) string {
	return ClientIP(r, rl.trustedProxies)
}

// TrustedProxySet is addrs as ClientIP takes them.
func TrustedProxySet(addrs []string) map[string]bool {
	set := make(map[string]bool, len(addrs))
	for _, a := range addrs {
		set[a] = true
	}
	return set
}

// ClientIP is the address of the client behind r. The direct peer is the
// answer unless it is a trusted proxy. Then X-Forwarded-For is read from the
// nearest hop outward: the first entry that is not itself a trusted proxy is
// the client, since each proxy appends and only entries left of that one are
// the client's own. Several header lines are one list, in order. With no
// X-Forwarded-For, X-Real-IP stands. Anything that does not parse ends the
// walk at the last address known good.
func ClientIP(r *http.Request, trusted map[string]bool) string {
	host := peerHost(r)
	if !trusted[host] {
		return host
	}
	if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); xff != "" {
		hops := strings.Split(xff, ",")
		for i := len(hops) - 1; i >= 0; i-- {
			ip := net.ParseIP(strings.TrimSpace(hops[i]))
			if ip == nil {
				return host
			}
			if !trusted[ip.String()] {
				return ip.String()
			}
			host = ip.String()
		}
		return host
	}
	if ip := net.ParseIP(r.Header.Get("X-Real-IP")); ip != nil {
		return ip.String()
	}
	return host
}

// ForwardedProto is the scheme a trusted proxy says the client used, http or
// https, or "" when there is no such word: the direct peer is not trusted, or
// the nearest entry is not one of the two. Several header lines are one list,
// and as in ClientIP only the nearest entry is the proxy's own.
func ForwardedProto(r *http.Request, trusted map[string]bool) string {
	if !trusted[peerHost(r)] {
		return ""
	}
	xfp := strings.Join(r.Header.Values("X-Forwarded-Proto"), ",")
	nearest := strings.ToLower(strings.TrimSpace(xfp[strings.LastIndexByte(xfp, ',')+1:]))
	if nearest == "http" || nearest == "https" {
		return nearest
	}
	return ""
}

// peerHost is the address of r's direct peer, without its port.
func peerHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// cleanup periodically removes stale buckets.
func (rl *RateLimiter) cleanup() {
	ticker := time.NewTicker(rl.cfg.CleanupPeriod)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			rl.cleanupBuckets()
		case <-rl.stopCh:
			return
		}
	}
}

// cleanupBuckets removes buckets that are full (idle clients).
func (rl *RateLimiter) cleanupBuckets() {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	for now := time.Now(); rl.dropFull(now); {
	}

	rl.log.Debug().
		Int("remaining_buckets", len(rl.buckets)).
		Msg("Rate limiter cleanup")
}

// Stop stops the rate limiter cleanup goroutine.
func (rl *RateLimiter) Stop() {
	close(rl.stopCh)
}

// writeRateLimitError writes a rate limit exceeded response.
func (rl *RateLimiter) writeRateLimitError(w http.ResponseWriter, bucket *TokenBucket) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "1")
	w.Header().Set("X-RateLimit-Limit", formatFloat(rl.cfg.RequestsPerSec))
	w.Header().Set("X-RateLimit-Remaining", "0")

	httputil.WriteJSON(w, http.StatusTooManyRequests, map[string]interface{}{
		"error":       "rate_limit_exceeded",
		"message":     "Too many requests. Please try again later.",
		"retry_after": 1,
	})
}

// formatFloat formats a float for headers.
func formatFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// RouteRateLimiter provides per-route rate limiting.
type RouteRateLimiter struct {
	limiters map[string]*RateLimiter
	mu       sync.RWMutex
}

// NewRouteRateLimiter creates a new route-specific rate limiter.
func NewRouteRateLimiter() *RouteRateLimiter {
	return &RouteRateLimiter{
		limiters: make(map[string]*RateLimiter),
	}
}

// AddRoute adds a rate limiter for a specific route.
func (rrl *RouteRateLimiter) AddRoute(path string, cfg *config.RateLimitConfig, log *logger.Logger, metricsReg *metrics.Registry) {
	rrl.mu.Lock()
	defer rrl.mu.Unlock()
	rrl.limiters[path] = NewRateLimiter(cfg, log, metricsReg)
}

// GetLimiter returns the rate limiter for a path.
func (rrl *RouteRateLimiter) GetLimiter(path string) *RateLimiter {
	rrl.mu.RLock()
	defer rrl.mu.RUnlock()

	for prefix, limiter := range rrl.limiters {
		if len(path) >= len(prefix) && path[:len(prefix)] == prefix {
			return limiter
		}
	}
	return nil
}

// Stop stops all rate limiters.
func (rrl *RouteRateLimiter) Stop() {
	rrl.mu.Lock()
	defer rrl.mu.Unlock()

	for _, limiter := range rrl.limiters {
		limiter.Stop()
	}
}
