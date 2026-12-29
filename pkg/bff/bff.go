// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

// Package bff is the backend-for-frontend login a browser-facing service
// (dashboard-backend, kanban-app) puts in front of its API (ADR-103 §4,
// S-IRON-GATE Phase 6).
//
// The browser never holds a bearer token. POST /auth/login sends the
// username and password to the OIDC issuer (unheaded-auth, AUTH_ISSUER_URL)
// asking for a token whose audience is this service, verifies that token
// against the issuer's JWKS, keeps it server-side, and gives the browser
// only a random session id in a cookie: HttpOnly; Secure; SameSite=Strict;
// Path=/. An XSS bug can then use the session while the page is open but
// cannot carry a token away.
//
// Every request presenting the cookie is authenticated by re-verifying the
// stored token (cached JWKS), so a session ends with its token, and when
// the issuer stops publishing the key that signed it.
//
// CSRF: SameSite=Strict keeps the cookie off cross-site requests in current
// browsers; as a second, independent guard every state-changing request
// authenticated by the cookie, and login and logout themselves, must carry
// X-Requested-With: unheaded. A cross-site form cannot set a custom header,
// and a cross-site fetch that sets one needs a CORS preflight these
// services never grant.
package bff

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/bff/sessions"
	"unheaded/pkg/httputil"
	pqtls "unheaded/pkg/tls"
)

const (
	// cookieNameBase prefixes every session cookie name; CookieNameFor adds
	// the service, so two apps on one host never read each other's session
	// (cookies ignore ports; dashboard-backend and kanban-app share a host).
	cookieNameBase = "unheaded_session_"
	// HeaderRequestedWith must be RequestedWithValue on login, logout and
	// every state-changing request a session cookie authenticates.
	HeaderRequestedWith = "X-Requested-With"
	// RequestedWithValue is the value auth.js sends.
	RequestedWithValue = "unheaded"
	// HeaderOnBehalfOf names the user on an outgoing service call
	// (AuthorizeOutgoing); the signed "act" claim is what counts.
	HeaderOnBehalfOf = "X-Unheaded-On-Behalf-Of"

	// LoginAttemptsPerMinute bounds logins per client address and
	// username, in front of the issuer's own lockout (which sees only this
	// backend's address).
	LoginAttemptsPerMinute = 10
	// ClientLoginAttemptsPerMinute bounds logins per client address.
	ClientLoginAttemptsPerMinute = 60

	maxLoginBody     = 4 << 10
	maxIssuerReply   = 16 << 10
	issuerTimeout    = 15 * time.Second // argon2id is slow on purpose
	evictionInterval = time.Minute
	sessionIDBytes   = 32
	maxLimiterKeys   = 10000
)

//go:embed static/auth.js
var staticFS embed.FS

// Config configures a BFF.
type Config struct {
	// ServiceName is this service's identity: the audience it asks the
	// issuer for and verifies (unheaded-auth -audiences must list it).
	ServiceName string
	// IssuerURL is the OIDC issuer (AUTH_ISSUER_URL). Empty: no BFF.
	IssuerURL string
	// CookieName defaults to CookieNameFor(ServiceName, DevPlaintext).
	CookieName string
	// DevPlaintext (AUTH_BFF_DEV_PLAINTEXT=true) is for the compose stack
	// before internal TLS: the cookie drops Secure, and the issuer may be
	// plain http on any host. Nothing else changes.
	DevPlaintext bool
	// MaxSessions caps the default in-memory store (<= 0: 10000).
	MaxSessions int
	// Store defaults to an in-memory store.
	Store Store
	// HTTPClient talks to the issuer (default: 15 s timeout).
	HTTPClient *http.Client
	// Now defaults to time.Now.
	Now func() time.Time
	// ClientUserLoginFailures and ClientLoginFailures are this front's login
	// failure budgets (failures.go); zero means the default.
	ClientUserLoginFailures int
	ClientLoginFailures     int

	// SessionStore (AUTH_SESSION_STORE) chooses where a session lives and
	// what ends it (server_sessions.go): "" keeps it in memory, ending with
	// the issuer's token; SessionStoreWell keeps a record in the Well;
	// SessionStoreDevMemory is the Well's behaviour in memory, for a
	// development stack without one.
	SessionStore string
	// SessionIdle (AUTH_SESSION_IDLE) and SessionMaxAge
	// (AUTH_SESSION_MAX_AGE) are a server-side session's two limits: it ends
	// when unused for the first and, used or not, at the second. Zero means
	// DefaultSessionIdle and DefaultSessionMaxAge.
	SessionIdle   time.Duration
	SessionMaxAge time.Duration
	// SessionRetention (AUTH_SESSION_RETENTION) is how long an ended
	// server-side session stays on record before the sweep deletes it.
	// Zero means DefaultSessionRetention.
	SessionRetention time.Duration
	// SessionMaxPerUser (AUTH_SESSION_MAX_PER_USER) caps one user's live
	// server-side sessions on this front. A login past it ends that user's
	// oldest session; nobody is refused. Zero means
	// DefaultSessionMaxPerUser.
	SessionMaxPerUser int
	// SessionMaxClockSkew (AUTH_SESSION_MAX_CLOCK_SKEW) is how far this
	// host's clock may be from the session store's when a session starts;
	// past it no login is accepted. Zero means DefaultSessionMaxClockSkew.
	SessionMaxClockSkew time.Duration
	// SessionMissBudget (AUTH_SESSION_MISS_BUDGET) is how many unknown or
	// ended session ids one client address may present in a minute before
	// further unknown ones are refused without asking the store. Zero
	// means DefaultSessionMissBudget.
	SessionMissBudget int
	// Sessions replaces the store SessionStore would open (tests).
	Sessions sessions.Store

	// Proxies (HTTP_TRUSTED_PROXIES and its neighbours) is whom this front
	// believes about who a request is from. Nobody signs in through a proxy
	// that is not among them (ADR-168 D4).
	Proxies httputil.Proxies

	// Flow (AUTH_BFF_FLOW) is FlowPassword ("" too) or FlowCode
	// (codeflow.go): the browser logs in at the issuer's page.
	Flow string
	// RedirectURI (AUTH_BFF_REDIRECT_URI) is this front's /auth/callback
	// as registered at the issuer; FlowCode only.
	RedirectURI string
	// Minter mints this front's service token for the issuer's /token;
	// FlowCode only. Nil: loaded from KeyFile.
	Minter *auth.ServiceTokenMinter
	// KeyFile is this front's service key (AUTH_KEY_FILE), read for
	// Minter in FlowCode.
	KeyFile string

	// envErr is what ConfigFromEnv could not read; New returns it.
	envErr error
}

// CookieNameFor is the session cookie name for a service: one per app, and
// with the __Host- prefix outside DevPlaintext, so a browser accepts it only
// as Secure, Path=/ and without a Domain (RFC 6265bis). Under DevPlaintext
// the cookie is not Secure, and a __Host- name would be rejected, so the
// prefix is dropped there.
func CookieNameFor(serviceName string, devPlaintext bool) string {
	n := cookieNameBase + strings.ReplaceAll(serviceName, "-", "_")
	if devPlaintext {
		return n
	}
	return "__Host-" + n
}

// CookieName is the session cookie name this BFF sets and reads.
func (b *BFF) CookieName() string { return b.cfg.CookieName }

// LoginFailureBudgets are the budgets in force: failures per client address
// and username, and per client address across usernames.
func (b *BFF) LoginFailureBudgets() (perUser, perClient int) {
	return b.cfg.ClientUserLoginFailures, b.cfg.ClientLoginFailures
}

// ConfigFromEnv reads AUTH_ISSUER_URL, AUTH_BFF_DEV_PLAINTEXT, the two login
// failure budgets (EnvClientUserLoginFailures, EnvClientLoginFailures) and
// the session keys (EnvSessionStore, EnvSessionIdle, EnvSessionMaxAge,
// EnvSessionRetention, EnvSessionMaxPerUser, EnvSessionMaxClockSkew,
// EnvSessionMissBudget), and whom to believe about the client
// (httputil.ProxiesFromEnv). A value it cannot read is not replaced by a
// default: New refuses the Config.
func ConfigFromEnv(serviceName string) Config {
	c := Config{
		ServiceName:  serviceName,
		IssuerURL:    strings.TrimSpace(os.Getenv("AUTH_ISSUER_URL")),
		DevPlaintext: os.Getenv("AUTH_BFF_DEV_PLAINTEXT") == "true",
	}
	var uerr, cerr error
	c.ClientUserLoginFailures, uerr = envBudget(EnvClientUserLoginFailures)
	c.ClientLoginFailures, cerr = envBudget(EnvClientLoginFailures)
	c.SessionStore = strings.TrimSpace(os.Getenv(EnvSessionStore))
	var ierr, merr, rerr error
	c.SessionIdle, ierr = envDuration(EnvSessionIdle)
	c.SessionMaxAge, merr = envDuration(EnvSessionMaxAge)
	c.SessionRetention, rerr = envDuration(EnvSessionRetention)
	var perr, serr, berr error
	c.SessionMaxPerUser, perr = envCount(EnvSessionMaxPerUser)
	c.SessionMaxClockSkew, serr = envDuration(EnvSessionMaxClockSkew)
	c.SessionMissBudget, berr = envCount(EnvSessionMissBudget)
	c.Flow = strings.TrimSpace(os.Getenv(EnvFlow))
	c.RedirectURI = strings.TrimSpace(os.Getenv(EnvRedirectURI))
	if c.Flow == FlowCode {
		c.KeyFile = auth.LoadServiceAuthConfig(serviceName).KeyFile
	}
	var xerr error
	c.Proxies, xerr = httputil.ProxiesFromEnv()
	c.envErr = errors.Join(xerr, uerr, cerr, ierr, merr, rerr, perr, serr, berr)
	return c
}

// Enabled reports whether an issuer is configured.
func (c Config) Enabled() bool { return c.IssuerURL != "" }

// BFF holds the login routes, the session store and the cookie
// authenticator. Safe for concurrent use.
type BFF struct {
	cfg      Config
	issuer   string
	verifier *auth.JWKSVerifier
	client   *http.Client
	store    Store           // token-bound sessions; unused when sess is set
	sess     *serverSessions // server-side sessions, nil in the token-bound mode
	pending  *pendingTable   // half-done security key steps (mfa.go)
	factors  factorTable     // server-side sessions' amr (mfa.go)
	now      func() time.Time

	limitMu sync.Mutex
	limits  map[string]*window

	failures *loginFailures

	lastRoadLog atomic.Int64 // unix second of the last logged unknown proxy

	states       *loginStates // the code flow's open logins (codeflow.go)
	authorizeURL string
	tokenURL     string

	stop     chan struct{}
	stopOnce sync.Once
}

type window struct {
	start time.Time
	n     int
}

// New builds a BFF and starts its eviction loop (Close stops it).
func New(cfg Config) (*BFF, error) {
	if !auth.ValidKeyName(cfg.ServiceName) {
		return nil, fmt.Errorf("bff: service name %q is not an identity name", cfg.ServiceName)
	}
	if cfg.IssuerURL == "" {
		return nil, errors.New("bff: no issuer URL (AUTH_ISSUER_URL)")
	}
	if cfg.envErr != nil {
		return nil, cfg.envErr
	}
	// The development switch drops Secure and the __Host- prefix from the
	// session cookie. Beside TLS it is a contradiction, and it used to be
	// only a warning: a deployment could keep it by accident and serve its
	// logins a cookie any plaintext hop could read.
	if cfg.DevPlaintext && pqtls.Enabled() {
		return nil, fmt.Errorf("bff: AUTH_BFF_DEV_PLAINTEXT (or -dev-plaintext) with %s=true: the plaintext switch is for a stack without TLS; remove it", pqtls.EnvEnabled)
	}
	switch cfg.Flow {
	case "", FlowPassword:
		cfg.Flow = FlowPassword
	case FlowCode:
		if err := checkFrontRedirect(cfg.RedirectURI, cfg.DevPlaintext); err != nil {
			return nil, err
		}
		if cfg.Minter == nil && cfg.KeyFile != "" {
			m, err := auth.LoadServiceTokenMinter(cfg.ServiceName, cfg.KeyFile)
			if err != nil {
				return nil, fmt.Errorf("bff: %s=code needs this front's service key: %w", EnvFlow, err)
			}
			cfg.Minter = m
		}
		if cfg.Minter == nil {
			return nil, fmt.Errorf("bff: %s=code needs this front's service key (AUTH_KEY_FILE)", EnvFlow)
		}
	default:
		return nil, fmt.Errorf("bff: %s=%q: want %q or %q", EnvFlow, cfg.Flow, FlowPassword, FlowCode)
	}
	perUser, perClient, err := loginBudgets(cfg.ClientUserLoginFailures, cfg.ClientLoginFailures)
	if err != nil {
		return nil, err
	}
	cfg.ClientUserLoginFailures, cfg.ClientLoginFailures = perUser, perClient
	if cfg.CookieName == "" {
		cfg.CookieName = CookieNameFor(cfg.ServiceName, cfg.DevPlaintext)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.HTTPClient == nil {
		// The issuer may be internal (unheaded-auth, signed by the
		// deployment CA under UNHEADED_TLS_ENABLED) or a public provider:
		// trust both (S-IRON-GATE Phase 8).
		tr, err := pqtls.TransportTrustingDeploymentCA()
		if err != nil {
			return nil, fmt.Errorf("bff: %w", err)
		}
		cfg.HTTPClient = &http.Client{Timeout: issuerTimeout, Transport: tr}
	}
	var opts []auth.JWKSOption
	if cfg.DevPlaintext {
		opts = append(opts, auth.WithPlainHTTPIssuer())
	}
	v, err := auth.NewJWKSVerifier(cfg.IssuerURL, cfg.ServiceName, cfg.HTTPClient, 0, opts...)
	if err != nil {
		return nil, fmt.Errorf("bff: %w", err)
	}
	client := &http.Client{Timeout: issuerTimeout}
	if cfg.HTTPClient != nil {
		cp := *cfg.HTTPClient
		client = &cp
	}
	// The login carries a password: never follow a redirect with it.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	sess, err := newServerSessions(cfg)
	if err != nil {
		return nil, err
	}
	store := cfg.Store
	if store == nil && sess == nil {
		store = NewMemStore(cfg.MaxSessions, cfg.Now)
	}
	if cfg.DevPlaintext {
		log.Warn().Str("service", cfg.ServiceName).Str("issuer", cfg.IssuerURL).
			Msg("bff: AUTH_BFF_DEV_PLAINTEXT: session cookie without Secure, issuer over plain http (compose before TLS only)")
	}
	b := &BFF{
		cfg:      cfg,
		pending:  newPendingTable(),
		issuer:   strings.TrimRight(cfg.IssuerURL, "/"),
		verifier: v,
		client:   client,
		store:    store,
		sess:     sess,
		now:      cfg.Now,
		limits:   make(map[string]*window),
		failures: newLoginFailures(cfg.Now, cfg.ClientUserLoginFailures, cfg.ClientLoginFailures),
		stop:     make(chan struct{}),
		states:   newLoginStates(),
	}
	if b.codeFlow() {
		if err := b.discoverEndpoints(); err != nil {
			if sess != nil {
				sess.close()
			}
			return nil, err
		}
	}
	go b.evictLoop()
	return b, nil
}

// Close stops the eviction loop and closes a session store New opened.
func (b *BFF) Close() {
	b.stopOnce.Do(func() {
		close(b.stop)
		if b.sess != nil {
			b.sess.close()
		}
	})
}

// Store is the token-bound session store in use; nil with server-side
// sessions.
func (b *BFF) Store() Store { return b.store }

func (b *BFF) evictLoop() {
	t := time.NewTicker(evictionInterval)
	defer t.Stop()
	for {
		select {
		case <-b.stop:
			return
		case <-t.C:
			b.Evict(context.Background())
		}
	}
}

// Evict drops expired sessions and stale rate-limit windows now, returning
// how many sessions went.
func (b *BFF) Evict(ctx context.Context) int {
	var n int
	if b.sess != nil {
		n = b.sweepServerSide(ctx)
	} else {
		var err error
		if n, err = b.store.Evict(ctx, b.now()); err != nil {
			log.Warn().Err(err).Str("service", b.cfg.ServiceName).Msg("bff: session eviction failed")
		}
	}
	b.limitMu.Lock()
	now := b.now()
	for k, w := range b.limits {
		if now.Sub(w.start) >= time.Minute {
			delete(b.limits, k)
		}
	}
	b.limitMu.Unlock()
	b.failures.evict()
	return n
}

// Handler serves /auth/login (POST), /auth/me (GET), /auth/logout (POST)
// and /auth/auth.js. Mount it at "/auth/" outside the auth chain: each
// route checks what it needs itself.
func (b *BFF) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/login", b.passwordOnly(b.knownRoad(b.login)))
	mux.HandleFunc("/auth/mfa", b.passwordOnly(b.knownRoad(b.loginMFA)))
	mux.HandleFunc("/auth/start", b.start)
	mux.HandleFunc("/auth/callback", b.callback)
	mux.HandleFunc("/auth/keys/begin", b.knownRoad(b.keysBegin))
	mux.HandleFunc("/auth/keys/touch", b.knownRoad(b.keysTouch))
	mux.HandleFunc("/auth/keys/finish", b.knownRoad(b.keysFinish))
	mux.HandleFunc("/auth/me", b.me)
	mux.HandleFunc("/auth/logout", b.logout)
	mux.HandleFunc("/auth/auth.js", ServeAuthJS)
	mux.HandleFunc("/auth/nav.js", ServeNavJS)
	return mux
}

// passwordOnly answers 404 in the code flow: the password goes to the
// issuer's page, never through the front.
func (b *BFF) passwordOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if b.codeFlow() {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}
}

// unknownRoad reports whether r came through a proxy this host does not know.
func (b *BFF) unknownRoad(r *http.Request) bool {
	return b.clientAddr(r).ThroughUnknownProxy()
}

// logUnknownRoad logs a refusal, at most one in quietLogEvery: nobody has to
// sign in to cause one. unheaded_http_unknown_proxy_requests_total has them all.
func (b *BFF) logUnknownRoad(r *http.Request) {
	if !b.quietly(&b.lastRoadLog) {
		return
	}
	b.answerLine(b.clientAddr(r), http.StatusForbidden).
		Msg("bff: sign-in refused: it came through a proxy that is not in " + httputil.EnvTrustedProxies)
}

// knownRoad refuses a step of a sign-in, or of a new key, that came through a
// proxy this host does not know (ADR-168 D4): it could not tell whose
// attempts it counts. A session that exists goes on working there, and can be
// ended there.
func (b *BFF) knownRoad(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if b.unknownRoad(r) {
			b.logUnknownRoad(r)
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "unknown_proxy", "message": httputil.UnknownProxyMessage})
			return
		}
		h(w, r)
	}
}

// noSession is /auth/me's 401 body. In the code flow it tells auth.js to send
// the browser to /auth/start; on a road where a sign-in would be refused it
// says why, before a password is typed.
func (b *BFF) noSession(r *http.Request) map[string]string {
	body := map[string]string{"error": "no_session"}
	if b.codeFlow() {
		body["login"] = FlowCode
	}
	if b.unknownRoad(r) {
		body["message"] = httputil.UnknownProxyMessage
	}
	return body
}

// ServeAuthJS serves auth.js, the login panel and fetch wrapper. A
// service mounts it at /auth/auth.js even with auth off, so its pages can
// load it unconditionally.
func ServeAuthJS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	js, err := staticFS.ReadFile("static/auth.js")
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(js) // #nosec G104 -- status committed; a failed write means the client left
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	httputil.WriteJSON(w, status, v)
}

func requestedWith(r *http.Request) bool {
	return r.Header.Get(HeaderRequestedWith) == RequestedWithValue
}

// clientAddr is whom r came from. Every limit here counts its Unit; a header
// is believed only from a declared proxy, so a client cannot write itself a
// new budget.
func (b *BFF) clientAddr(r *http.Request) httputil.Addr {
	return httputil.ClientAddr(r, b.cfg.Proxies)
}

// line puts on e the service and where a request came from: source is the
// connection's peer, client and via who that was and how they came.
func (b *BFF) line(e *zerolog.Event, a httputil.Addr) *zerolog.Event {
	return e.Str("service", b.cfg.ServiceName).Str("source", a.Peer).EmbedObject(a)
}

// answerLine begins the line about a request answered with status, at the
// level that status has.
func (b *BFF) answerLine(a httputil.Addr, status int) *zerolog.Event {
	return b.line(log.WithLevel(httputil.Answer(status).Level()), a).EmbedObject(httputil.Answer(status))
}

// allowLogin counts one attempt for the client and for client+username.
func (b *BFF) allowLogin(client, user string) bool {
	b.limitMu.Lock()
	defer b.limitMu.Unlock()
	now := b.now()
	if len(b.limits) >= maxLimiterKeys {
		for k, w := range b.limits {
			if now.Sub(w.start) >= time.Minute {
				delete(b.limits, k)
			}
		}
		if len(b.limits) >= maxLimiterKeys {
			return false
		}
	}
	hit := func(key string, max int) bool {
		w, ok := b.limits[key]
		if !ok || now.Sub(w.start) >= time.Minute {
			w = &window{start: now}
			b.limits[key] = w
		}
		w.n++
		return w.n <= max
	}
	// A client past its own budget gets no place in the table for one more
	// name: with a new name each time it would fill it, and then nobody could
	// log in, from any address.
	return hit("c|"+client, ClientLoginAttemptsPerMinute) && hit("u|"+client+"|"+user, LoginAttemptsPerMinute)
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"` // #nosec G117 -- request field, forwarded to the issuer, never logged or stored
}

func decodeLogin(w http.ResponseWriter, r *http.Request) (loginRequest, int) {
	var req loginRequest
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return req, http.StatusUnsupportedMediaType
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLoginBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return req, http.StatusRequestEntityTooLarge
		}
		return req, http.StatusBadRequest
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return req, http.StatusBadRequest
	}
	if req.Username == "" || req.Password == "" {
		return req, http.StatusBadRequest
	}
	return req, 0
}

func (b *BFF) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	if !requestedWith(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing " + HeaderRequestedWith + ": " + RequestedWithValue})
		return
	}
	req, status := decodeLogin(w, r)
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": "invalid_request"})
		return
	}
	from := b.clientAddr(r)
	if !b.allowLogin(from.Unit, req.Username) {
		b.answerLine(from, http.StatusTooManyRequests).Msg("bff: too many login attempts")
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too_many_attempts"})
		return
	}

	if wait, ok := b.failures.charge(from.Unit, req.Username); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds()+0.999)))
		b.answerLine(from, http.StatusTooManyRequests).Msg("bff: login failure budget spent")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "temporarily_locked"})
		return
	}

	// Not bound to the client's connection: the issuer counts an attempt
	// once it has it, so hanging up must not win the charge back.
	reply, status, retry := b.issuerPost(context.WithoutCancel(r.Context()), "/login", "",
		map[string]string{"username": req.Username, "password": req.Password, "audience": b.cfg.ServiceName})
	if status == http.StatusOK && reply.MFARequired {
		// The password was right and a security key decides. The issuer's
		// ticket stays here; the browser gets the options. The charge stays
		// until the key step succeeds (ADR-157; S-KEY-GATE Step 110).
		if !b.startPending(w, pending{kind: pendingLogin, from: from, user: req.Username, ticket: reply.Ticket}, pendingLoginTTL) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"mfa_required": true, "public_key": reply.PublicKey, "keys_needed": reply.KeysNeeded})
		return
	}
	if status == http.StatusOK && reply.AccessToken == "" {
		status = http.StatusBadGateway
	}
	switch status {
	case http.StatusOK:
		b.failures.success(from.Unit, req.Username)
	case http.StatusUnauthorized:
	default:
		b.failures.refund(from.Unit, req.Username)
	}
	if status != http.StatusOK {
		if retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		msg := map[int]string{
			http.StatusUnauthorized:    "invalid_credentials",
			http.StatusTooManyRequests: "temporarily_locked",
			http.StatusBadRequest:      "invalid_request",
		}[status]
		if msg == "" {
			msg = "issuer_unavailable"
		}
		b.answerLine(from, status).Msg("bff: login refused")
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	b.finishLogin(w, r, reply, from)
}

// finishLogin turns the issuer's token into a session: after a password, or
// after the security key step.
func (b *BFF) finishLogin(w http.ResponseWriter, r *http.Request, reply issuerReply, from httputil.Addr) {
	tok := reply.AccessToken
	id, err := b.verify(r.Context(), tok)
	if err != nil {
		b.answerLine(from, http.StatusBadGateway).Err(err).Msg("bff: the issuer's token did not verify")
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "issuer_token_invalid"})
		return
	}
	if b.sess != nil {
		// The token has done its work: it proved who logged in. It is not
		// kept, and the session does not end with it.
		b.loginServerSide(w, r, id, from, reply.BelowFloor)
		return
	}
	life, err := tokenLife(tok, b.now())
	if err != nil || life <= 0 {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "issuer_token_invalid"})
		return
	}

	// A login always gets a fresh id; a presented one is dropped, so a
	// planted cookie cannot become someone's session (fixation).
	if c, err := r.Cookie(b.cfg.CookieName); err == nil && c.Value != "" {
		_ = b.store.Delete(r.Context(), storeKey(c.Value))
	}
	sid, err := newSessionID()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	expires := b.now().Add(life)
	if err := b.store.Put(r.Context(), storeKey(sid), Session{Token: tok, Subject: id.Subject, Roles: id.Roles, Expires: expires}); err != nil {
		b.answerLine(from, http.StatusServiceUnavailable).Err(err).Msg("bff: cannot store session")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "sessions_unavailable"})
		return
	}
	b.setSessionCookie(w, sid, int(life/time.Second))
	b.answerLine(from, http.StatusOK).Str("user", id.Subject).Strs("roles", id.Roles).Str("amr", id.Extra["amr"]).Msg("bff: login")
	writeJSON(w, http.StatusOK, withFloorNotice(meBodyAMR(id.Subject, id.Roles, expires, splitAMR(id.Extra["amr"])), reply.BelowFloor))
}

// withFloorNotice adds the issuer's "this password is shorter than what is
// asked for now" to the answer of a login, and only of a login: it is known
// only with the password in hand.
func withFloorNotice(answer map[string]any, below bool) map[string]any {
	if below {
		answer["password_below_floor"] = true
	}
	return answer
}

// setSessionCookie is the one place the session cookie is written: at a
// login in either mode, and to clear it at logout (value "", maxAge -1).
// maxAge 0 leaves Max-Age out, so the browser keeps the cookie for its own
// session only. Every attribute but Secure is fixed.
func (b *BFF) setSessionCookie(w http.ResponseWriter, value string, maxAge int) {
	b.setCookie(w, b.cfg.CookieName, value, maxAge)
}

// setCookie writes one of this front's cookies (the session's, and the
// pending security key step's): HttpOnly, SameSite=Strict and Path=/ always.
func (b *BFF) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	b.writeCookie(w, name, value, maxAge, http.SameSiteStrictMode)
}

// writeCookie is the one place a cookie is built: HttpOnly and Path=/
// always, SameSite as asked (Strict, or Lax for the code flow's login
// cookie, which must come back with the issuer's redirect).
func (b *BFF) writeCookie(w http.ResponseWriter, name, value string, maxAge int, same http.SameSite) {
	// #nosec G124 -- HttpOnly and SameSite always; Secure unless AUTH_BFF_DEV_PLAINTEXT, the documented mode for a stack without TLS (ADR-103)
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   !b.cfg.DevPlaintext,
		SameSite: same,
	})
}

func meBody(sub string, roles []string, exp time.Time) map[string]any {
	if roles == nil {
		roles = []string{}
	}
	return map[string]any{"sub": sub, "roles": roles, "expires_at": exp.UTC().Format(time.RFC3339)}
}

// meBodyAMR is meBody with the session's factors (pwd; hwk after a key).
func meBodyAMR(sub string, roles []string, exp time.Time, amr []string) map[string]any {
	body := meBody(sub, roles, exp)
	if amr == nil {
		amr = []string{}
	}
	body["amr"] = amr
	return body
}

func splitAMR(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// itoaCeil is a Retry-After value in whole seconds, rounded up.
func itoaCeil(d time.Duration) string { return strconv.Itoa(int(d.Seconds() + 0.999)) }

// verify checks tok against the issuer's JWKS for this service's audience.
func (b *BFF) verify(ctx context.Context, tok string) (*auth.Identity, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	return b.verifier.Authenticate(ctx, req)
}

// tokenLife is exp - iat of an already verified token (exp - now without
// iat): the session's life on this host's clock, whatever the issuer's.
func tokenLife(tok string, now time.Time) (time.Duration, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return 0, errors.New("not a compact JWS")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return 0, err
	}
	var c struct {
		Exp int64 `json:"exp"`
		Iat int64 `json:"iat"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return 0, err
	}
	if c.Iat > 0 && c.Exp > c.Iat {
		return time.Duration(c.Exp-c.Iat) * time.Second, nil
	}
	return time.Unix(c.Exp, 0).Sub(now), nil
}

func newSessionID() (string, error) {
	b := make([]byte, sessionIDBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// validSessionID is the shape newSessionID makes; anything else is not
// looked up.
func validSessionID(s string) bool {
	if len(s) != base64.RawURLEncoding.EncodedLen(sessionIDBytes) {
		return false
	}
	_, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return err == nil
}

// session returns the live session the request's cookie names.
func (b *BFF) session(r *http.Request) (string, Session, bool) {
	c, err := r.Cookie(b.cfg.CookieName)
	if err != nil || !validSessionID(c.Value) {
		return "", Session{}, false
	}
	key := storeKey(c.Value)
	s, ok, err := b.store.Get(r.Context(), key)
	if err != nil || !ok {
		return "", Session{}, false
	}
	if !b.now().Before(s.Expires) {
		_ = b.store.Delete(r.Context(), key)
		return "", Session{}, false
	}
	return key, s, true
}

func (b *BFF) me(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	if b.sess != nil {
		s, err := b.serverSession(r)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, b.noSession(r))
			return
		}
		writeJSON(w, http.StatusOK, b.serverMeBody(s))
		return
	}
	id, s, err := b.authenticate(r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, b.noSession(r))
		return
	}
	writeJSON(w, http.StatusOK, meBodyAMR(id.Subject, id.Roles, s.Expires, splitAMR(id.Extra["amr"])))
}

func (b *BFF) logout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	if !requestedWith(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing " + HeaderRequestedWith + ": " + RequestedWithValue})
		return
	}
	var revokeErr error
	if b.sess != nil {
		revokeErr = b.logoutServerSide(r)
	} else if key, s, ok := b.session(r); ok {
		_ = b.store.Delete(r.Context(), key)
		log.Info().Str("service", b.cfg.ServiceName).Str("user", s.Subject).Msg("bff: logout")
	}
	// The browser's cookie is cleared whatever the store said: the person
	// asked this browser to forget the session, and it can. Whether the
	// session itself has ended is the status.
	b.setSessionCookie(w, "", -1)
	if revokeErr != nil {
		// The record could not be revoked. It is still live until it runs
		// out idle, for anyone who holds the id: say so, not 204.
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error":  "logout_incomplete",
			"detail": "this browser forgot the session, but the session store could not be told; the session ends by itself when idle, or an operator can revoke it",
		})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// authenticate resolves the cookie to a session and re-verifies its token.
// A token that no longer verifies ends the session.
func (b *BFF) authenticate(r *http.Request) (*auth.Identity, Session, error) {
	key, s, ok := b.session(r)
	if !ok {
		return nil, Session{}, fmt.Errorf("%w: no session", auth.ErrUnauthenticated)
	}
	id, err := b.verify(r.Context(), s.Token)
	if err != nil {
		_ = b.store.Delete(r.Context(), key)
		return nil, Session{}, fmt.Errorf("%w: session token: %v", auth.ErrUnauthenticated, err)
	}
	if id.Extra == nil {
		id.Extra = map[string]string{}
	}
	id.Extra["auth_method"] = "session"
	return id, s, nil
}

// Authenticator is the session cookie as an auth.Authenticator, for
// auth.ServiceRoutes.Authenticators. Without the cookie it answers
// ErrUnauthenticated so other credentials are tried; a state-changing
// request authenticated by the cookie without X-Requested-With is
// ErrForbidden (CSRF).
func (b *BFF) Authenticator() auth.Authenticator { return sessionAuthenticator{b} }

type sessionAuthenticator struct{ b *BFF }

func (a sessionAuthenticator) Authenticate(_ context.Context, r *http.Request) (*auth.Identity, error) {
	var (
		id  *auth.Identity
		err error
	)
	if a.b.sess != nil {
		id, _, err = a.b.authenticateServerSide(r)
	} else {
		id, _, err = a.b.authenticate(r)
	}
	if err != nil {
		return nil, err
	}
	if !safeMethod(r.Method) && !requestedWith(r) {
		return nil, fmt.Errorf("%w: a session-authenticated %s needs %s: %s", auth.ErrForbidden, r.Method, HeaderRequestedWith, RequestedWithValue)
	}
	return id, nil
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// AuthorizeOutgoing sets out's Authorization to the minter's service token
// for target. When in was authenticated by a session (a logged-in user),
// the token carries that user as its signed "act" claim and out gets
// X-Unheaded-On-Behalf-Of: the receiver records who asked without ever
// seeing the user's token (ADR-103 §4).
func AuthorizeOutgoing(out, in *http.Request, m *auth.ServiceTokenMinter, target string) error {
	var opts []auth.MintOption
	user := ""
	if id := auth.IdentityFromContext(in.Context()); id != nil && id.Extra["auth_method"] == "session" {
		user = id.Subject
		opts = append(opts, auth.WithActor(user), auth.WithActorFactors(id.Roles, splitAMR(id.Extra["amr"])), auth.WithActorAuthTime(authTimeOf(id)))
	}
	h, err := m.AuthorizationHeader(target, opts...)
	if err != nil {
		return err
	}
	out.Header.Set("Authorization", h)
	if user != "" {
		out.Header.Set(HeaderOnBehalfOf, url.PathEscape(user))
	} else {
		out.Header.Del(HeaderOnBehalfOf)
	}
	return nil
}
