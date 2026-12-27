// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package main - Security middleware

package main

import (
	"context"
	"net/http"
	"sync"
	"time"

	"unheaded/pkg/httputil"

	"github.com/google/uuid"
	// Using package-level log from main.go (Kingdom's native logger)
)

// ============================================================================
// CORS MIDDLEWARE
// ============================================================================

// allowedOrigins contains the whitelist of permitted CORS origins.
// Add production domains here when deploying.
var allowedOrigins = []string{
	"http://localhost:8080",
	"http://localhost:3000",
	"http://127.0.0.1:8080",
	"http://127.0.0.1:3000",
	"https://localhost:8080",
	"https://localhost:3000",
}

// isAllowedOrigin checks if the given origin is in the whitelist.
func isAllowedOrigin(origin string) bool {
	for _, allowed := range allowedOrigins {
		if origin == allowed {
			return true
		}
	}
	return false
}

// corsMiddleware adds CORS headers with origin whitelist
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")

		// Only set CORS headers if origin is in whitelist
		if origin != "" && isAllowedOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			w.Header().Set("Access-Control-Max-Age", "86400") // 24 hours
		}

		// Handle preflight
		if r.Method == http.MethodOptions {
			if origin == "" || !isAllowedOrigin(origin) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// ============================================================================
// RATE LIMITING MIDDLEWARE
// ============================================================================

// RateLimiter implements token bucket rate limiting per client IP
type RateLimiter struct {
	clients map[string]*clientBucket
	mu      sync.RWMutex

	requestsPerMinute int
	burstSize         int
}

type clientBucket struct {
	tokens     int
	lastRefill time.Time
	mu         sync.Mutex
}

// NewRateLimiter creates a rate limiter. The provided context controls the
// lifetime of the background cleanup goroutine — cancelling it stops the loop.
func NewRateLimiter(ctx context.Context, requestsPerMinute, burstSize int) *RateLimiter {
	rl := &RateLimiter{
		clients:           make(map[string]*clientBucket),
		requestsPerMinute: requestsPerMinute,
		burstSize:         burstSize,
	}

	// Cleanup old clients every 5 minutes
	go rl.cleanupLoop(ctx)

	return rl
}

// Allow checks if request is allowed
func (rl *RateLimiter) Allow(clientIP string) bool {
	if clientIP == "" {
		return false // No IP = deny
	}

	rl.mu.RLock()
	bucket, exists := rl.clients[clientIP]
	rl.mu.RUnlock()

	if !exists {
		// Create new bucket — double-check after acquiring write lock
		// to prevent race where two goroutines both see !exists.
		rl.mu.Lock()
		bucket, exists = rl.clients[clientIP]
		if !exists {
			bucket = &clientBucket{
				tokens:     rl.burstSize,
				lastRefill: time.Now(),
			}
			rl.clients[clientIP] = bucket
		}
		rl.mu.Unlock()
	}

	return bucket.take(rl.requestsPerMinute, rl.burstSize)
}

// take attempts to take a token from the bucket
func (cb *clientBucket) take(refillRate, burstSize int) bool {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	// Refill tokens based on time elapsed
	now := time.Now()
	elapsed := now.Sub(cb.lastRefill)
	tokensToAdd := int(elapsed.Seconds() * float64(refillRate) / 60.0)

	if tokensToAdd > 0 {
		cb.tokens += tokensToAdd
		if cb.tokens > burstSize {
			cb.tokens = burstSize
		}
		cb.lastRefill = now
	}

	// Try to take a token
	if cb.tokens > 0 {
		cb.tokens--
		return true
	}

	return false
}

// cleanupLoop removes stale client buckets. It exits when ctx is cancelled.
func (rl *RateLimiter) cleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			rl.cleanup()
		}
	}
}

func (rl *RateLimiter) cleanup() {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	for ip, bucket := range rl.clients {
		bucket.mu.Lock()
		idle := now.Sub(bucket.lastRefill)
		bucket.mu.Unlock()

		// Remove clients idle for >10 minutes
		if idle > 10*time.Minute {
			delete(rl.clients, ip)
		}
	}

	log.Debug().
		Int("active_clients", len(rl.clients)).
		Msg("rate limiter cleanup")
}

// rateLimitMiddleware wraps handler with rate limiting
func rateLimitMiddleware(limiter *RateLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Exempt long-lived streaming endpoints from rate limiting.
			// SSE and WebSocket connections are persistent — consuming a
			// token per reconnect attempt causes cascading rate limit failures.
			// Probes too: a busy client must not make the board look down.
			if r.URL.Path == "/ws" || r.URL.Path == "/api/v1/stream" || httputil.IsProbePath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}

			// Extract client IP
			clientIP := getClientIP(r)

			if !limiter.Allow(clientIP) {
				log.Warn().
					Str("client_ip", clientIP).
					Str("path", r.URL.Path).
					Msg("rate limit exceeded")

				http.Error(w, "Rate limit exceeded", http.StatusTooManyRequests)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// getClientIP is the address the rate limiter keys on: the peer, port
// stripped, and never a header a client could set.
func getClientIP(r *http.Request) string {
	return stripPort(r.RemoteAddr)
}

// stripPort removes the port suffix from an address string.
// Handles both IPv4 ("1.2.3.4:8080") and IPv6 ("[::1]:8080") forms.
func stripPort(addr string) string {
	for i := len(addr) - 1; i >= 0; i-- {
		if addr[i] == ':' {
			return addr[:i]
		}
	}
	return addr
}

// ============================================================================
// SECURITY HEADERS MIDDLEWARE
// ============================================================================

// securityHeadersMiddleware adds security headers
func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Prevent clickjacking
		w.Header().Set("X-Frame-Options", "DENY")

		// Prevent MIME sniffing
		w.Header().Set("X-Content-Type-Options", "nosniff")

		// XSS protection (legacy but still useful)
		w.Header().Set("X-XSS-Protection", "1; mode=block")

		// Referrer policy
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")

		// Content Security Policy — no unsafe-inline for either script-src or style-src.
		// Inline styles were replaced with CSSOM assignments (element.style) which CSP permits.
		// connect-src names no other host: the page asks and streams (SSE) from its own origin only.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'")

		// Force HTTPS (when behind TLS termination)
		w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")

		next.ServeHTTP(w, r)
	})
}

// ============================================================================
// REQUEST ID MIDDLEWARE
// ============================================================================

// maxRequestID bounds a caller's own ID: it is in the answer and every log line.
const maxRequestID = 128

// requestIDMiddleware injects an X-Request-ID header into every request and
// response. If the client already sent an X-Request-ID of at most
// maxRequestID bytes, it is preserved; otherwise a new UUID is generated. The
// ID is logged in the request context.
func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := r.Header.Get("X-Request-ID")
		if requestID == "" || len(requestID) > maxRequestID {
			requestID = uuid.New().String()
		}
		// Echo back on response for client correlation
		w.Header().Set("X-Request-ID", requestID)

		// Store in request context for downstream handlers and logging
		ctx := context.WithValue(r.Context(), requestIDKey, requestID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// requestIDKeyType is an unexported type for the context key, preventing collisions.
type requestIDKeyType struct{}

var requestIDKey = requestIDKeyType{}

// getRequestID extracts the X-Request-ID from a request context.
func getRequestID(ctx context.Context) string {
	if id, ok := ctx.Value(requestIDKey).(string); ok {
		return id
	}
	return ""
}

// ============================================================================
// REQUEST SIZE LIMITING MIDDLEWARE
// ============================================================================

// requestSizeLimitMiddleware limits request body size
func requestSizeLimitMiddleware(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Limit request body size
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

			next.ServeHTTP(w, r)
		})
	}
}
