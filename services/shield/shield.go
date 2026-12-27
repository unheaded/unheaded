// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

// Package shield is the Kingdom's zero-trust gateway: it evaluates requests
// against its own rule set, with rate limiting and request validation. It is
// not a WAF (ADR-121).
package shield

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"unheaded/pkg/httputil"
	"unheaded/pkg/logger"
	wotanClient "unheaded/pkg/wotan-client"
)

// Rule represents a Shield rule.
type Rule struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Type        RuleType    `json:"type"`
	Action      RuleAction  `json:"action"`
	Conditions  []Condition `json:"conditions"`
	Priority    int         `json:"priority"`
	Enabled     bool        `json:"enabled"`
	CreatedAt   time.Time   `json:"created_at"`
}

// RuleType categorizes rules.
type RuleType string

const (
	RuleTypeRateLimit    RuleType = "rate_limit"
	RuleTypeIPBlock      RuleType = "ip_block"
	RuleTypeGeoBlock     RuleType = "geo_block"
	RuleTypeSQLInjection RuleType = "sql_injection"
	RuleTypeXSS          RuleType = "xss"
	RuleTypeBot          RuleType = "bot_detection"
	RuleTypeCustom       RuleType = "custom"
)

// RuleAction defines what happens when rule matches.
type RuleAction string

const (
	ActionAllow     RuleAction = "allow"
	ActionBlock     RuleAction = "block"
	ActionChallenge RuleAction = "challenge"
	ActionLog       RuleAction = "log"
	ActionThrottle  RuleAction = "throttle"
)

// Condition represents a rule condition.
type Condition struct {
	Field    string      `json:"field"`
	Operator string      `json:"operator"`
	Value    interface{} `json:"value"`
}

// Request represents an incoming request to be evaluated.
type Request struct {
	ID        string              `json:"id"`
	SourceIP  string              `json:"source_ip"`
	Method    string              `json:"method"`
	Path      string              `json:"path"`
	Headers   map[string][]string `json:"headers"`
	Body      []byte              `json:"body,omitempty"`
	Timestamp time.Time           `json:"timestamp"`
}

// Decision represents the shield's decision on a request.
type Decision struct {
	RequestID   string     `json:"request_id"`
	Action      RuleAction `json:"action"`
	RuleID      string     `json:"rule_id,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	RiskScore   float64    `json:"risk_score"`
	ProcessedAt time.Time  `json:"processed_at"`
}

// ThreatEvent represents a detected threat.
type ThreatEvent struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	SourceIP    string    `json:"source_ip"`
	Severity    string    `json:"severity"`
	Description string    `json:"description"`
	DetectedAt  time.Time `json:"detected_at"`
	Mitigated   bool      `json:"mitigated"`
}

// RateLimiter tracks request rates, a bucket for each key, at most max
// buckets (DefaultMaxRateBuckets when 0).
type RateLimiter struct {
	mu        sync.RWMutex
	buckets   map[string]*bucket
	max       int
	lastSweep time.Time
	sweeps    int // sweeps done, for tests
}

// DefaultMaxRateBuckets is Config.MaxRateBuckets when it is not set.
const DefaultMaxRateBuckets = 65536

type bucket struct {
	tokens    int
	lastFill  time.Time
	rateLimit int
	window    time.Duration
}

// Service is the main Shield service.
type Service struct {
	log    *logger.Logger
	wotan  *wotanClient.Client
	config *Config

	mu          sync.RWMutex
	rules       map[string]*Rule
	threats     []*ThreatEvent
	rateLimiter *RateLimiter

	// Counters
	requestsProcessed int64
	requestsBlocked   int64
	rateTableFull     int64 // throttled because the rate table was full
}

// Config holds Shield service configuration.
type Config struct {
	DefaultRateLimit    int           `json:"default_rate_limit"`
	RateLimitWindow     time.Duration `json:"rate_limit_window"`
	MaxRequestBodySize  int64         `json:"max_request_body_size"`
	EnableThreatLogging bool          `json:"enable_threat_logging"`
	WotanTopic          string        `json:"wotan_topic"`
	// MaxRateBuckets caps the rate limiter's buckets, one for each source
	// address (an IPv6 one by its /64). At the cap, a new source sweeps out
	// the buckets idle for a whole window, at most once a window; if none
	// was idle, or the window's sweep has run, it is throttled with the
	// reason "rate table full" (Stats: rate_table_full) until the next one.
	// Sources the table already holds are not affected.
	MaxRateBuckets int `json:"max_rate_buckets"`
}

// DefaultConfig returns sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		DefaultRateLimit:    1000, // requests per window
		RateLimitWindow:     time.Minute,
		MaxRequestBodySize:  10 * 1024 * 1024, // 10MB
		EnableThreatLogging: true,
		WotanTopic:          "shield.events",
		MaxRateBuckets:      DefaultMaxRateBuckets,
	}
}

// NewService creates a new Shield service.
func NewService(log *logger.Logger, wotan *wotanClient.Client, cfg *Config) *Service {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	// A limit or window of 0 or less cannot rate anything (a window of 0
	// divided by zero), nor a cap of 0: take the defaults, on a copy of the
	// caller's.
	if cfg.DefaultRateLimit <= 0 || cfg.RateLimitWindow <= 0 || cfg.MaxRateBuckets <= 0 {
		c := *cfg
		d := DefaultConfig()
		if c.DefaultRateLimit <= 0 {
			c.DefaultRateLimit = d.DefaultRateLimit
		}
		if c.RateLimitWindow <= 0 {
			c.RateLimitWindow = d.RateLimitWindow
		}
		if c.MaxRateBuckets <= 0 {
			c.MaxRateBuckets = d.MaxRateBuckets
		}
		cfg = &c
	}

	return &Service{
		log:     log,
		wotan:   wotan,
		config:  cfg,
		rules:   make(map[string]*Rule),
		threats: make([]*ThreatEvent, 0),
		rateLimiter: &RateLimiter{
			buckets: make(map[string]*bucket),
			max:     cfg.MaxRateBuckets,
		},
	}
}

// Start initializes the Shield service.
func (s *Service) Start(ctx context.Context) error {
	s.log.Info().Msg("Shield raised - the edge is defended")
	s.registerDefaultRules()
	return nil
}

// Stop gracefully shuts down the service.
func (s *Service) Stop() error {
	s.log.Info().Msg("Shield lowered - edge defense suspended")
	return nil
}

// Evaluate processes a request through the rule set.
func (s *Service) Evaluate(ctx context.Context, req *Request) *Decision {
	s.mu.Lock()
	s.requestsProcessed++
	s.mu.Unlock()

	decision := &Decision{
		RequestID:   req.ID,
		Action:      ActionAllow,
		RiskScore:   0.0,
		ProcessedAt: time.Now(),
	}

	// Check rate limit
	switch res := s.rateLimiter.allow(rateKey(req.SourceIP), s.config.DefaultRateLimit, s.config.RateLimitWindow); res {
	case rateAllowed:
	case rateTableFull, rateTableFullSwept:
		if res == rateTableFullSwept {
			// Once a window at most: the sweep runs that often.
			s.log.Warn().Int("max_rate_buckets", s.rateLimiter.max).
				Msg("Rate table full, nothing idle: new sources throttled for a window")
		}
		decision.Action = ActionThrottle
		decision.Reason = "rate table full"
		decision.RiskScore = 0.7
		s.recordBlock()
		s.mu.Lock()
		s.rateTableFull++
		s.mu.Unlock()
		return decision
	default:
		decision.Action = ActionThrottle
		decision.Reason = "rate limit exceeded"
		decision.RiskScore = 0.7
		s.recordBlock()
		return decision
	}

	// Evaluate rules by priority
	s.mu.RLock()
	rules := s.getSortedRules()
	s.mu.RUnlock()

	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}

		if s.matchesRule(req, rule) {
			decision.Action = rule.Action
			decision.RuleID = rule.ID
			decision.Reason = rule.Name

			if rule.Action == ActionBlock {
				decision.RiskScore = 1.0
				s.recordBlock()
			}
			break
		}
	}

	return decision
}

// checkRule refuses a rule that would not do what it says: a condition on a
// field or with an operator matchesRule does not know was passed over, so the
// rule matched every request, and an action Middleware does not know lets the
// request through ahead of the rules after it.
func checkRule(rule *Rule) error {
	for i, c := range rule.Conditions {
		switch c.Field {
		case "source_ip", "path", "method":
		default:
			return fmt.Errorf("condition %d: field %q: want source_ip, path or method", i, c.Field)
		}
		if c.Operator != "" && c.Operator != "equals" {
			return fmt.Errorf("condition %d: operator %q: only equals is known", i, c.Operator)
		}
		if _, ok := c.Value.(string); !ok {
			return fmt.Errorf("condition %d: value of %s: want a string", i, c.Field)
		}
	}
	if len(rule.Conditions) == 0 {
		return nil // matches nothing
	}
	switch rule.Action {
	case ActionAllow, ActionBlock, ActionChallenge, ActionLog, ActionThrottle:
		return nil
	}
	return fmt.Errorf("action %q: want allow, block, challenge, log or throttle", rule.Action)
}

// AddRule adds a new rule, or replaces the one with its ID.
func (s *Service) AddRule(rule *Rule) error {
	if err := checkRule(rule); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if rule.ID == "" {
		rule.ID = fmt.Sprintf("rule-%d", time.Now().UnixNano())
	}
	rule.CreatedAt = time.Now()

	s.rules[rule.ID] = rule
	s.log.Info().Str("id", rule.ID).Str("name", rule.Name).Msg("rule added")
	return nil
}

// RemoveRule removes a rule.
func (s *Service) RemoveRule(ruleID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.rules[ruleID]; !ok {
		return fmt.Errorf("rule not found: %s", ruleID)
	}

	delete(s.rules, ruleID)
	return nil
}

// GetRule retrieves a rule by ID.
func (s *Service) GetRule(ruleID string) (*Rule, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rule, ok := s.rules[ruleID]
	return rule, ok
}

// ListRules returns all rules.
func (s *Service) ListRules() []*Rule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.getSortedRules()
}

// RecordThreat records a detected threat.
func (s *Service) RecordThreat(threat *ThreatEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if threat.ID == "" {
		threat.ID = fmt.Sprintf("threat-%d", time.Now().UnixNano())
	}
	threat.DetectedAt = time.Now()

	s.threats = append(s.threats, threat)
	s.log.Warn().
		Str("id", threat.ID).
		Str("type", threat.Type).
		Str("source_ip", threat.SourceIP).
		Msg("Threat detected")
}

// Middleware returns an HTTP middleware that evaluates each request.
func (s *Service) Middleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			req := &Request{
				ID:        r.Header.Get("X-Request-ID"),
				SourceIP:  r.RemoteAddr,
				Method:    r.Method,
				Path:      r.URL.Path,
				Headers:   r.Header,
				Timestamp: time.Now(),
			}

			decision := s.Evaluate(r.Context(), req)

			switch decision.Action {
			case ActionBlock:
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			case ActionThrottle:
				http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
				return
			case ActionChallenge:
				// Would implement CAPTCHA or JS challenge
				w.Header().Set("X-Shield-Challenge", "required")
			}

			next.ServeHTTP(w, r)
		})
	}
}

func (s *Service) getSortedRules() []*Rule {
	rules := make([]*Rule, 0, len(s.rules))
	for _, r := range s.rules {
		rules = append(rules, r)
	}
	// Sort by priority (lower number = higher priority), then by ID: the map's
	// order would let two rules of one priority take turns at winning.
	for i := 0; i < len(rules)-1; i++ {
		for j := i + 1; j < len(rules); j++ {
			if rules[i].Priority > rules[j].Priority ||
				(rules[i].Priority == rules[j].Priority && rules[i].ID > rules[j].ID) {
				rules[i], rules[j] = rules[j], rules[i]
			}
		}
	}
	return rules
}

func (s *Service) matchesRule(req *Request, rule *Rule) bool {
	// Simplified matching - real implementation would be more complex
	for _, cond := range rule.Conditions {
		switch cond.Field {
		case "source_ip":
			want, ok := cond.Value.(string)
			if !ok || !sameSource(req.SourceIP, want) {
				return false
			}
		case "path":
			if req.Path != cond.Value {
				return false
			}
		case "method":
			if req.Method != cond.Value {
				return false
			}
		}
	}
	return len(rule.Conditions) > 0
}

// sameSource compares a request's source with a rule's: as text, or as
// addresses. Middleware passes RemoteAddr ("ip:port"), and an IPv4 client of
// a dual-stack listener arrives as ::ffff:a.b.c.d.
func sameSource(got, want string) bool {
	if got == want {
		return true
	}
	a, aok := sourceAddr(got)
	b, bok := sourceAddr(want)
	return aok && bok && a == b
}

// sourceAddr is the address in "ip" or "ip:port", unmapped and with no zone.
func sourceAddr(s string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(s)
	if err != nil {
		ap, perr := netip.ParseAddrPort(s)
		if perr != nil {
			return netip.Addr{}, false
		}
		addr = ap.Addr()
	}
	return addr.Unmap().WithZone(""), true
}

func (s *Service) registerDefaultRules() {
	// SQL injection detection
	_ = s.AddRule(&Rule{
		ID:       "sqli-detection",
		Name:     "SQL Injection Detection",
		Type:     RuleTypeSQLInjection,
		Action:   ActionBlock,
		Priority: 10,
		Enabled:  true,
	})

	// XSS detection
	_ = s.AddRule(&Rule{
		ID:       "xss-detection",
		Name:     "XSS Detection",
		Type:     RuleTypeXSS,
		Action:   ActionBlock,
		Priority: 10,
		Enabled:  true,
	})
}

func (s *Service) recordBlock() {
	s.mu.Lock()
	s.requestsBlocked++
	s.mu.Unlock()
}

// rateKey is the rate limiter's key for a source_ip: the address, an IPv6
// one by its /64 and without a zone, or "invalid" for anything that is not an
// address. The field is the caller's, up to the whole body: a key of the
// string itself made a bucket for each string, kept for ever (review X-04).
func rateKey(source string) string {
	addr, ok := sourceAddr(source)
	if !ok {
		return "invalid"
	}
	if addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}

// Allow checks if a request should be allowed based on rate limit. A new key
// at the cap drops the buckets due a refill (a fresh bucket is the same as
// one of those), and is refused if none was. That sweep scans the map under
// the lock, so it runs at most once a window: in between, a new key at the
// cap is refused at once. A limit or window of 0 or less is refused.
func (rl *RateLimiter) Allow(key string, limit int, window time.Duration) bool {
	return rl.allow(key, limit, window) == rateAllowed
}

// rateResult is what allow decided.
type rateResult int

const (
	rateAllowed rateResult = iota
	rateLimited
	rateTableFull      // a new key at the cap, between sweeps
	rateTableFullSwept // a new key at the cap; this call's sweep found nothing idle
)

func (rl *RateLimiter) allow(key string, limit int, window time.Duration) rateResult {
	if limit <= 0 || window <= 0 {
		return rateLimited
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()

	b, ok := rl.buckets[key]
	if !ok {
		max := rl.max
		if max <= 0 {
			max = DefaultMaxRateBuckets
		}
		if len(rl.buckets) >= max {
			now := time.Now()
			if !rl.lastSweep.IsZero() && now.Sub(rl.lastSweep) < window {
				return rateTableFull
			}
			rl.lastSweep = now
			rl.sweeps++
			for k, old := range rl.buckets {
				if now.Sub(old.lastFill) >= old.window {
					delete(rl.buckets, k)
				}
			}
			if len(rl.buckets) >= max {
				return rateTableFullSwept
			}
		}
		b = &bucket{
			tokens:    limit,
			lastFill:  time.Now(),
			rateLimit: limit,
			window:    window,
		}
		rl.buckets[key] = b
	}

	// Refill tokens based on time passed
	elapsed := time.Since(b.lastFill)
	refill := int(elapsed/window) * limit
	if refill > 0 {
		b.tokens = min(limit, b.tokens+refill)
		b.lastFill = time.Now()
	}

	if b.tokens > 0 {
		b.tokens--
		return rateAllowed
	}
	return rateLimited
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Stats returns service statistics.
func (s *Service) Stats() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return map[string]interface{}{
		"requests_processed": s.requestsProcessed,
		"requests_blocked":   s.requestsBlocked,
		"rate_table_full":    s.rateTableFull,
		"active_rules":       len(s.rules),
		"threats_detected":   len(s.threats),
	}
}

// RegisterRoutes registers /health, /ready, and /metrics endpoints on the provided mux.
// Required by CLAUDE.md: every component must expose these endpoints.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
			"status":  "healthy",
			"service": "shield",
		})
	})

	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		httputil.WriteJSON(w, http.StatusOK, map[string]interface{}{
			"ready":   true,
			"service": "shield",
		})
	})

	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		stats := s.Stats()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprintf(w, "# HELP shield_requests_processed_total Total requests processed\n")
		fmt.Fprintf(w, "# TYPE shield_requests_processed_total counter\n")
		fmt.Fprintf(w, "shield_requests_processed_total %v\n", stats["requests_processed"])
		fmt.Fprintf(w, "# HELP shield_requests_blocked_total Total requests blocked\n")
		fmt.Fprintf(w, "# TYPE shield_requests_blocked_total counter\n")
		fmt.Fprintf(w, "shield_requests_blocked_total %v\n", stats["requests_blocked"])
		fmt.Fprintf(w, "# HELP shield_active_rules Active Shield rules\n")
		fmt.Fprintf(w, "# TYPE shield_active_rules gauge\n")
		fmt.Fprintf(w, "shield_active_rules %v\n", stats["active_rules"])
		fmt.Fprintf(w, "# HELP shield_threats_detected Total threats detected\n")
		fmt.Fprintf(w, "# TYPE shield_threats_detected counter\n")
		fmt.Fprintf(w, "shield_threats_detected %v\n", stats["threats_detected"])
	})
}
