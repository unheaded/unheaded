// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/auth"
	"unheaded/pkg/httputil"
	"unheaded/pkg/identity"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/webauthn"
)

const (
	serviceName = "unheaded-auth"
	// tokenLifetime is the access-token lifetime (ADR-103 §3).
	tokenLifetime = 15 * time.Minute
	// defaultAudience is a token's "aud" unless the login asks for another
	// listed audience.
	defaultAudience = "unheaded"
	// maxLoginBody caps a login request body.
	maxLoginBody = 4096
	// maxConcurrentHashes bounds argon2id work in flight (64 MiB each).
	maxConcurrentHashes = 2
)

var (
	loginsTotal = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_auth_logins_total",
		Help: "Login attempts at the built-in issuer by result (ok, invalid, locked, bad_request, busy)",
	}, []string{"result"})
	tokensIssued = auto.NewCounter(prom.CounterOpts{
		Name: "unheaded_auth_tokens_issued_total",
		Help: "Access tokens minted by the built-in issuer",
	})
	loginsBelowFloor = auto.NewCounter(prom.CounterOpts{
		Name: "unheaded_auth_logins_below_floor_total",
		Help: "Good logins whose password is under the floor user add now asks; each such account needs a new one",
	})
)

// issuerConfig configures the issuer.
type issuerConfig struct {
	// IssuerURL is the external URL: the token's "iss" and the base of
	// the discovery document. https, or http to loopback (any host with
	// DevPlaintext).
	IssuerURL string
	// KeyFile is the issuer's Ed25519 key (unheaded-keygen), 0400.
	KeyFile string
	// UsersFile is the users file, 0600.
	UsersFile string
	// DevPlaintext serves login, JWKS and discovery over plain HTTP.
	DevPlaintext bool
	// Audiences a login may ask for; default ["unheaded"]. The first is
	// the default audience.
	Audiences []string
	// Lockout is the login lockout's limits; zero is the defaults (12, 30,
	// 10m). main reads them from the host's lockout file.
	Lockout lockoutLimits
	// Clock is the time source (tests); nil means time.Now.
	Clock func() time.Time
	// MFARoles: a user holding one of these needs a security key after the
	// password (AUTH_MFA_ROLES; default admin, ADR-157 Q1). Empty is the
	// default; "none" (mfaRolesOff) switches the key step off.
	MFARoles []string
	// MFAMinKeys: how many different enrolled keys must sign
	// (AUTH_MFA_MIN_KEYS, 1 to 8; default 1, ask 36b).
	MFAMinKeys int
	// RP is the WebAuthn relying party: AUTH_WEBAUTHN_RP_ID (default
	// demo.unheaded.org, ADR-157 Q5) and AUTH_WEBAUTHN_ORIGINS, the exact
	// origins accepted (default https://<rp id>).
	RP webauthn.RelyingParty
	// StateDir is AUTH_STATE_DIR: the keys' counters and the enrolment
	// codes (default /var/lib/unheaded/auth).
	StateDir string
	// MFAVerifiers names the services that may ask for a user's key touch
	// for one action (AUTH_MFA_VERIFIERS; mfa_assert.go). Empty: none.
	MFAVerifiers []string
	// TrustDir holds those services' public keys (AUTH_TRUST_DIR, default
	// /etc/unheaded/trust.d); read only when MFAVerifiers is set.
	TrustDir string
	// ClientsFile is AUTH_CLIENTS_FILE (clients.go): the fronts served by
	// /authorize and /token. Empty or absent: none, and both answer 404.
	ClientsFile string
	// ProvidersFile is AUTH_PROVIDERS_FILE (providers.go): the adopter's
	// identity providers. Empty or absent: none.
	ProvidersFile string
	// Identity is where federated users live (pkg/identity): main opens
	// the Well as identity_svc when the providers file names any.
	Identity identity.Store
	// FedStateTTL is AUTH_FED_STATE_TTL (default 10m).
	FedStateTTL time.Duration
	// Revoker ends a federated person's browser sessions (SCIM removal,
	// back-channel logout): migration 070's function, as identity_svc on
	// unheaded_app. Nil: nothing to end (no sessions in the Well).
	Revoker sessionRevoker
	// Proxies are the proxies this host declares (httputil.ProxiesFromEnv).
	// They decide whether a sign-in is taken (knownRoad) and nothing else:
	// the limits count the TCP peer (sourceAddr).
	Proxies httputil.Proxies
	// Gate says to whom /metrics is open (programRead).
	Gate auth.ServiceAuthConfig
}

// mfaRolesOff, as the whole of AUTH_MFA_ROLES, means no role needs a key:
// the lockout recovery of wiki/Security-Keys.md. It is not a role name.
const mfaRolesOff = "none"

// defaultRPID is the relying party ID unless AUTH_WEBAUTHN_RP_ID says
// otherwise; changing it means enrolling every key again.
const defaultRPID = "demo.unheaded.org"

// defaultTrustDir holds the service keys the issuer trusts (AUTH_TRUST_DIR).
const defaultTrustDir = "/etc/unheaded/trust.d"

// issuer is the built-in OIDC-shaped issuer (ADR-103 §3): password login,
// EdDSA access tokens, JWKS and discovery.
type issuer struct {
	cfg       issuerConfig
	priv      ed25519.PrivateKey
	kid       string
	now       func() time.Time
	lock      *lockout
	hashSlots chan struct{}
	tickets   *tickets
	enrols    *enrolments
	mfa       *mfaState
	asserts   *openAsserts
	svc       *auth.EdDSAVerifier // service callers of mfa_assert.go; nil: none
	clients   map[string]client   // the fronts of /authorize (clients.go)
	fronts    *auth.EdDSAVerifier // the fronts' service tokens at /token; nil without clients
	authReqs  *authRequests       // open /authorize requests (authorize.go)
	codes     *codes              // issued authorization codes (token.go)
	fed       *federation         // the adopter's providers (federation.go); nil without

	roadLog zerolog.Sampler // the lines of knownRoad

	resetMu sync.Mutex
	resets  *resetLedger // the mfa_reset_at counted per user (usersync.go)
	seen    *seenLedger  // the password and keys last seen per user (usersseen.go)

	changedMu sync.RWMutex
	changedAt map[string]time.Time // when each local user's factors last changed (usersseen.go)

	reloadMu     sync.Mutex // one load of the users file at a time
	usersStamp   fileStamp  // the users file as last loaded
	usersRefused bool       // the last load was refused: the next look reads the file again
	refusedStamp fileStamp  // the file that was refused, so its refusal is logged once

	userCount atomic.Int64 // len(users), for /ready: it takes no lock of a login

	mu    sync.RWMutex
	users map[string]user
	dummy parsedHash // verified for unknown users, so they cost the same
}

// checkOrigin refuses an origin that is not https://host[:port] on or under
// the RP ID (WebAuthn: the RP ID is the origin's host or a suffix of it).
func checkOrigin(o, rpID string) error {
	u, err := url.Parse(o)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("AUTH_WEBAUTHN_ORIGINS: %q is not https://host[:port]", o)
	}
	h := u.Hostname()
	if h != rpID && !strings.HasSuffix(h, "."+rpID) {
		return fmt.Errorf("AUTH_WEBAUTHN_ORIGINS: %q is not on or under the RP ID %q", o, rpID)
	}
	return nil
}

func validateIssuerURL(raw string, dev bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return "", fmt.Errorf("issuer URL %q: not a URL", raw)
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("issuer URL %q: want scheme://host[:port][/path], no credentials, query or fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		ip := net.ParseIP(h)
		if !dev && h != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("issuer URL %q: plain http only to loopback (or with -dev-plaintext)", raw)
		}
	default:
		return "", fmt.Errorf("issuer URL %q: scheme must be https", raw)
	}
	return strings.TrimRight(raw, "/"), nil
}

func newIssuer(cfg issuerConfig) (*issuer, error) {
	iu, err := validateIssuerURL(cfg.IssuerURL, cfg.DevPlaintext)
	if err != nil {
		return nil, err
	}
	cfg.IssuerURL = iu
	// Read again at each enrolment; here so that a bad value stops the start
	// and not the first person who enrols a key.
	if _, err := lockWait(); err != nil {
		return nil, err
	}
	if len(cfg.Audiences) == 0 {
		cfg.Audiences = []string{defaultAudience}
	}
	for _, a := range cfg.Audiences {
		if !auth.ValidKeyName(a) {
			return nil, fmt.Errorf("audience %q: want a service name ([a-z0-9][a-z0-9_-]*)", a)
		}
	}
	priv, kid, err := auth.LoadPrivateKey(cfg.KeyFile)
	if err != nil {
		return nil, err
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	switch {
	case len(cfg.MFARoles) == 0:
		// Unset or empty is the default, never off: an empty value passed
		// through by compose must not switch the key step off.
		cfg.MFARoles = []string{"admin"}
	case len(cfg.MFARoles) == 1 && cfg.MFARoles[0] == mfaRolesOff:
		// The off switch, said on purpose: no role needs a key.
		cfg.MFARoles = []string{}
	}
	if !slices.Contains(cfg.MFARoles, "admin") {
		// The key step is off, or admins are left out of it: said at every
		// start, so the lockout recovery (or a mistake) leaves a line (N2).
		log.Warn().Strs("mfa_roles", cfg.MFARoles).Msg("admins log in without a security key (AUTH_MFA_ROLES)")
	}
	for _, r := range cfg.MFARoles {
		if !allowedRoles[r] {
			return nil, fmt.Errorf("AUTH_MFA_ROLES: role %q is not a role", r)
		}
	}
	if cfg.MFAMinKeys == 0 {
		cfg.MFAMinKeys = 1
	}
	if cfg.MFAMinKeys < 1 || cfg.MFAMinKeys > maxKeysPerUser {
		return nil, fmt.Errorf("AUTH_MFA_MIN_KEYS %d: want 1 to %d", cfg.MFAMinKeys, maxKeysPerUser)
	}
	if cfg.RP.ID == "" {
		cfg.RP.ID = defaultRPID
	}
	if len(cfg.RP.Origins) == 0 {
		cfg.RP.Origins = []string{"https://" + cfg.RP.ID}
	}
	for _, o := range cfg.RP.Origins {
		if err := checkOrigin(o, cfg.RP.ID); err != nil {
			return nil, err
		}
	}
	if cfg.StateDir == "" {
		cfg.StateDir = defaultStateDir
	}
	st, err := loadMFAState(filepath.Join(cfg.StateDir, mfaStateFile))
	if err != nil {
		return nil, err
	}
	resets, err := loadResetLedger(filepath.Join(cfg.StateDir, mfaResetsFile))
	if err != nil {
		return nil, err
	}
	seen, err := loadSeenLedger(filepath.Join(cfg.StateDir, usersSeenFile))
	if err != nil {
		return nil, err
	}
	s := &issuer{
		cfg:       cfg,
		priv:      priv,
		kid:       kid,
		now:       cfg.Clock,
		lock:      newLockout(cfg.Clock, lockoutOrDefault(cfg.Lockout)),
		hashSlots: make(chan struct{}, maxConcurrentHashes),
		tickets:   newTickets(),
		enrols:    newEnrolments(),
		mfa:       st,
		resets:    resets,
		seen:      seen,
		asserts:   newOpenAsserts(),
		roadLog:   &zerolog.BurstSampler{Burst: 10, Period: time.Minute},
	}
	if len(cfg.MFAVerifiers) > 0 {
		dir := cfg.TrustDir
		if dir == "" {
			dir = defaultTrustDir
		}
		td, err := auth.NewTrustDir(dir)
		if err != nil {
			return nil, fmt.Errorf("AUTH_MFA_VERIFIERS needs the callers' keys: %w", err)
		}
		s.svc, err = auth.NewEdDSAVerifier(auth.EdDSAVerifierConfig{Trust: td, Issuer: auth.EdDSAServiceIssuer, Audience: serviceName, AllowCallers: cfg.MFAVerifiers})
		if err != nil {
			return nil, err
		}
	}
	if err := s.loadClientsInto(); err != nil {
		return nil, err
	}
	if err := s.loadFederation(); err != nil {
		return nil, err
	}
	if err := s.ReloadUsers(); err != nil {
		return nil, err
	}
	s.noticeLostState()
	return s, nil
}

// noticeLostState says so when keys are enrolled and the state file was
// not there: the counters start again from 0, so a cloned key's next
// assertion is accepted once (ADR-157 section 1). Alert AuthMFAStateReset.
func (s *issuer) noticeLostState() {
	if !s.mfa.missing {
		return
	}
	s.mu.RLock()
	keys := 0
	for _, u := range s.users {
		keys += len(u.keys)
	}
	s.mu.RUnlock()
	if keys == 0 {
		return
	}
	mfaStateReset.Inc()
	log.Warn().Int("keys", keys).Str("state_dir", s.cfg.StateDir).
		Msg("security key state file missing: every key's counter starts again from 0; restore it from backup if it was lost")
}

// ReloadUsers re-reads the users file. On error the users already loaded
// stay in force.
func (s *issuer) ReloadUsers() error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	return s.reloadLocked(stampOf(s.cfg.UsersFile))
}

// reloadLocked is the one load of the users file: the start, SIGHUP, an
// enrolment and syncUsers all come through it. stamp is the file as seen
// just before the read; it is kept as loaded only when the load worked, so
// a refused file is read again at the next look, and a file replaced
// between the look and the read is read again too. A refusal is logged
// here, once for each refused version, whichever caller met it first.
// Called with reloadMu.
func (s *issuer) reloadLocked(stamp fileStamp) (err error) {
	told := s.usersRefused && stamp == s.refusedStamp // this version's refusal is already in the log
	defer func() {
		if err != nil && !told {
			log.Error().Err(err).Str("file", s.cfg.UsersFile).Str("event", "auth.users_file_refused").
				Msg("users file refused; keeping the users already loaded, and reading it again at every look")
		}
		// A stamp is kept as loaded only after its load worked: a refusal
		// kept as "looked at" would never be tried again (review of
		// 2026-12-22), and the key removed in that file would stay.
		if err != nil {
			s.usersRefused, s.refusedStamp = true, stamp
			usersFileRefused.Set(1)
		} else {
			s.usersRefused, s.usersStamp = false, stamp
			usersFileRefused.Set(0)
		}
	}()
	users, err := loadUsersForIssuer(s.cfg.UsersFile)
	if err != nil {
		return err
	}
	// The file as read was written no later than this: it may have been
	// replaced between the look and the read.
	written := stamp.written(s.now())
	if after := stampOf(s.cfg.UsersFile).written(s.now()); after.After(written) {
		written = after
	}
	// The dummy costs what a real user costs: the params of any loaded
	// user, else the defaults.
	p := defaultParams
	for _, u := range users {
		p = u.hash.p
		break
	}
	dh, err := hashPassword("unheaded-auth-dummy", p)
	if err != nil {
		return err
	}
	dummy, err := parseHash(dh)
	if err != nil {
		return err
	}
	s.noticeResets(users)
	s.noticeChanges(users, written)
	s.mu.Lock()
	s.users, s.dummy = users, dummy
	s.mu.Unlock()
	s.userCount.Store(int64(len(users)))
	return nil
}

// loadUsersForIssuer is loadUsers; a test puts a failing read in its place.
var loadUsersForIssuer = loadUsers

// Handler is the issuer's HTTP surface.
func (s *issuer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": serviceName})
	})
	mux.HandleFunc("GET /ready", s.ready)
	mux.Handle("GET /metrics", s.programRead(prom.Handler()))
	mux.HandleFunc("GET /.well-known/openid-configuration", s.discovery)
	mux.HandleFunc("GET /jwks.json", s.jwks)
	mux.HandleFunc("POST /login", s.knownRoad(s.login, false))
	mux.HandleFunc("POST /login/mfa", s.knownRoad(s.loginMFA, false))
	mux.HandleFunc("POST /mfa/enrol/begin", s.knownRoad(s.enrolBegin, false))
	mux.HandleFunc("POST /mfa/enrol/finish", s.knownRoad(s.enrolFinish, false))
	mux.HandleFunc("POST /mfa/assert/begin", s.knownRoad(s.assertBegin, false))
	mux.HandleFunc("POST /mfa/assert/verify", s.knownRoad(s.assertVerify, false))
	mux.HandleFunc("GET /authorize", s.knownRoad(s.authorize, true))
	mux.HandleFunc("POST /authorize/login", s.knownRoad(s.authorizeLogin, true))
	mux.HandleFunc("POST /authorize/mfa", s.knownRoad(s.authorizeMFA, true))
	mux.HandleFunc("GET /authorize/static/{file}", s.pageStatic)
	mux.HandleFunc("POST /token", s.knownRoad(s.token, false))
	mux.HandleFunc("POST /federation/{id}/start", s.knownRoad(s.fedStartHandler, true))
	mux.HandleFunc("GET /federation/{id}/callback", s.knownRoad(s.fedCallback, true))
	mux.HandleFunc("POST /federation/{id}/backchannel-logout", s.backchannelLogout)
	mux.HandleFunc("/scim/v2/{provider}/{rest...}", s.scimHandler)

	m := httputil.NewServiceMetrics(serviceName)
	return securityHeaders(m.Instrument(mux, s.requireTLS(mux)))
}

// programRead serves a route to a program: a client certificate where one is
// required, from a network of AUTH_ANONYMOUS_FROM where that names any
// (auth.ServiceRoutes.GatesRequest). The issuer has no login of its own for it.
func (s *issuer) programRead(h http.Handler) http.Handler {
	return auth.SkipProgramReads(s.cfg.Gate, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		})
	})(h)
}

// knownRoad refuses a step of a sign-in, or of a new key, that came through a
// proxy this host does not know (ADR-168 D4), with a page where a browser asks
// (page) and JSON elsewhere. The fronts build their requests themselves and
// send no forwarding header. Logout notices and SCIM sign nobody in: they are
// judged by their own token.
func (s *issuer) knownRoad(h http.HandlerFunc, page bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		from := httputil.ClientAddr(r, s.cfg.Proxies)
		if !from.ThroughUnknownProxy() {
			h(w, r)
			return
		}
		l := log.Sample(s.roadLog)
		l.Warn().Str("source", from.Peer).EmbedObject(from).EmbedObject(httputil.Answer(http.StatusForbidden)).
			Msg("sign-in refused: it came through a proxy that is not in " + httputil.EnvTrustedProxies)
		if page {
			s.errorPage(w, http.StatusForbidden, "Sign-in refused: "+httputil.UnknownProxyMessage+".")
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "unknown_proxy", "error_description": httputil.UnknownProxyMessage})
	}
}

// requireTLS refuses everything but the probes over plain HTTP unless
// DevPlaintext: a password or a key set must not cross the network in
// clear.
func (s *issuer) requireTLS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil && !s.cfg.DevPlaintext {
			switch r.URL.Path {
			case "/health", "/ready", "/metrics":
			default:
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "tls_required"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// securityHeaders is the shared S-IRON-GATE Phase 11 header set
// (httputil.SecurityHeaders) with a CSP that allows nothing, since the
// issuer serves only JSON, plus Cache-Control: no-store on every response:
// /login answers carry tokens.
func securityHeaders(next http.Handler) http.Handler {
	noStore := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
	return httputil.SecurityHeaders(noStore, httputil.WithCSP(issuerCSP))
}

const issuerCSP = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'"

func (s *issuer) discovery(w http.ResponseWriter, _ *http.Request) {
	if len(s.clients) > 0 {
		// The provider to the fronts (S-FEDERATE Phase 1): the code flow
		// with PKCE, the front proving itself with its service token. The
		// JSON password login at /login stays for the CLI and the fronts
		// not yet switched (AUTH_BFF_FLOW), and is not advertised here.
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                                s.cfg.IssuerURL,
			"jwks_uri":                              s.cfg.IssuerURL + "/jwks.json",
			"authorization_endpoint":                s.cfg.IssuerURL + "/authorize",
			"token_endpoint":                        s.cfg.IssuerURL + "/token",
			"response_types_supported":              []string{"code"},
			"grant_types_supported":                 []string{"authorization_code"},
			"code_challenge_methods_supported":      []string{"S256"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{auth.AlgEdDSA},
			"token_endpoint_auth_methods_supported": []string{"private_key_jwt"},
			"claims_supported":                      []string{"sub", "iss", "aud", "exp", "iat", "nbf", "roles", "amr", "auth_time"},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                s.cfg.IssuerURL,
		"jwks_uri":                              s.cfg.IssuerURL + "/jwks.json",
		"token_endpoint":                        s.cfg.IssuerURL + "/login",
		"response_types_supported":              []string{"token"},
		"grant_types_supported":                 []string{"password"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{auth.AlgEdDSA},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"claims_supported":                      []string{"sub", "iss", "aud", "exp", "iat", "nbf", "roles"},
	})
}

func (s *issuer) jwks(w http.ResponseWriter, _ *http.Request) {
	pub, ok := s.priv.Public().(ed25519.PublicKey)
	if !ok { // cannot happen for an ed25519.PrivateKey; refuse rather than serve nothing
		http.Error(w, "signing key is not Ed25519", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
		"kty": "OKP",
		"crv": "Ed25519",
		"kid": s.kid,
		"x":   base64.RawURLEncoding.EncodeToString(pub),
		"use": "sig",
		"alg": auth.AlgEdDSA,
	}}})
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"` // #nosec G117 -- request field, never logged or stored
	Audience string `json:"audience,omitempty"`
}

// decodeLogin reads one strict JSON login object of at most maxLoginBody
// bytes. It returns the HTTP status to answer with on failure.
func decodeLogin(w http.ResponseWriter, r *http.Request) (loginRequest, int, string) {
	var req loginRequest
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return req, http.StatusUnsupportedMediaType, "content type must be application/json"
	}
	body := http.MaxBytesReader(w, r.Body, maxLoginBody)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return req, http.StatusRequestEntityTooLarge, "request body too large"
		}
		return req, http.StatusBadRequest, "malformed request"
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return req, http.StatusRequestEntityTooLarge, "request body too large"
		}
		return req, http.StatusBadRequest, "malformed request"
	}
	if req.Username == "" || req.Password == "" || len(req.Username) > maxUsernameLen || len(req.Password) > maxPasswordLen {
		return req, http.StatusBadRequest, "username and password required"
	}
	return req, 0, ""
}

// sourceAddr is the peer address: never a forwarded header, which any
// client could set to dodge the lockout.
func sourceAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *issuer) login(w http.ResponseWriter, r *http.Request) {
	req, status, msg := decodeLogin(w, r)
	if status != 0 {
		loginsTotal.WithLabelValues("bad_request").Inc()
		writeJSON(w, status, map[string]string{"error": "invalid_request", "error_description": msg})
		return
	}
	aud := s.cfg.Audiences[0]
	if req.Audience != "" {
		ok := false
		for _, a := range s.cfg.Audiences {
			ok = ok || a == req.Audience
		}
		if !ok {
			loginsTotal.WithLabelValues("bad_request").Inc()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request", "error_description": "audience not offered by this issuer"})
			return
		}
		aud = req.Audience
	}
	src := sourceAddr(r)
	u, outcome, wait := s.passwordStep(r, req.Username, req.Password, src)
	switch outcome {
	case pwLocked:
		loginsTotal.WithLabelValues("locked").Inc()
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds()+0.999)))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "temporarily_locked"})
		return
	case pwBusy:
		loginsTotal.WithLabelValues("busy").Inc()
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "busy"})
		return
	case pwInvalid:
		loginsTotal.WithLabelValues("invalid").Inc()
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_credentials"})
		return
	}
	now := s.now()
	roles, extra := u.roles, map[string]string(nil)
	enrolOnly := false
	if s.needsKey(u) {
		if len(u.keys) >= s.cfg.MFAMinKeys {
			// The password is right, and the key decides. This attempt's
			// charge is taken back, but the pair is cleared only when the
			// key step succeeds: a password alone must not reset the count
			// of failed key steps (S-KEY-GATE Step 77).
			s.lock.abandon(req.Username, src)
			t, chal, err := s.tickets.issue(u.name, u.factorMark(), aud, now)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
				return
			}
			loginsTotal.WithLabelValues("mfa_required").Inc()
			writeJSON(w, http.StatusOK, map[string]any{"mfa_required": true, "ticket": t, "public_key": s.mfaOptions(u, chal), "keys_needed": s.cfg.MFAMinKeys, "key_names": keyNames(u)})
			return
		}
		// Step 78 [DECIDE]: too few keys. A token with no role, good only
		// for enrolling one: no admin power without a key.
		roles, extra = nil, map[string]string{"mfa": auth.MFAEnrol}
		enrolOnly = true
		mfaEnrolOnly.Inc()
	}
	s.lock.success(req.Username, src)
	tok, err := s.signToken(u.name, aud, roles, []string{"pwd"}, extra, now)
	if err != nil {
		log.Error().Err(err).Msg("sign token")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	loginsTotal.WithLabelValues("ok").Inc()
	tokensIssued.Inc()
	log.Info().Str("user", u.name).Str("aud", aud).Str("source", src).Msg("token issued")
	answer := map[string]any{
		"access_token": tok,
		"token_type":   "Bearer",
		"expires_in":   int(tokenLifetime.Seconds()),
	}
	if enrolOnly {
		answer["key_names"] = keyNames(u)
	}
	// A raised floor locks nobody out. Only here, with the password in hand,
	// can anything know one is short: say so, and let the login stand.
	if utf8.RuneCountInString(req.Password) < minPasswordLen {
		loginsBelowFloor.Inc()
		log.Warn().Str("user", u.name).Int("floor", minPasswordLen).
			Msg("password below the floor: replace it with user passwd")
		answer["password_below_floor"] = true
	}
	writeJSON(w, http.StatusOK, answer)
}

// keyNames are the names of u's enrolled keys, never nil. /login says them
// to a user who needs a key, and only here, after a right password: with
// the key step's options (which already name each key's credential id) and
// with the enrol-only token. The "Add a security key" window shows them.
func keyNames(u user) []string {
	names := make([]string, 0, len(u.keys))
	for _, k := range u.keys {
		names = append(names, k.name)
	}
	return names
}

// pwOutcome is what the password step decided.
type pwOutcome int

const (
	pwOK pwOutcome = iota
	pwLocked
	pwBusy
	pwInvalid
)

// passwordStep checks a username and password from src under the lockout
// and the hash slots. POST /login and the provider's login page share it,
// so both charge the same pair and source windows. On pwOK the attempt's
// charge is still open: the caller settles it (success, or abandon when a
// key decides).
func (s *issuer) passwordStep(r *http.Request, username, password, src string) (user, pwOutcome, time.Duration) {
	if locked, wait := s.lock.begin(username, src); locked {
		return user{}, pwLocked, wait
	}
	select {
	case s.hashSlots <- struct{}{}:
	case <-r.Context().Done():
		s.lock.abandon(username, src)
		return user{}, pwBusy, 0
	}
	s.syncUsers()
	s.mu.RLock()
	u, known := s.users[username]
	dummy := s.dummy
	s.mu.RUnlock()
	var ok bool
	if known {
		ok = u.hash.verify(password)
	} else {
		_ = dummy.verify(password)
	}
	<-s.hashSlots
	if !ok {
		// Only a known name is logged: a password typed into the username
		// field must not land in the log.
		logged := "(unknown)"
		if known {
			logged = u.name
		}
		log.Warn().Str("user", logged).Str("source", src).Msg("login failed")
		return user{}, pwInvalid, 0
	}
	return u, pwOK, 0
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	httputil.WriteJSON(w, status, v)
}
