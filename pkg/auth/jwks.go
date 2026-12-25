// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package auth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// User tokens (ADR-103 §3): services verify them against the issuer's JWKS,
// found through OIDC discovery. The built-in issuer (unheaded-auth) and any
// OIDC provider configured for EdDSA plug in the same way.

const (
	// maxJWKSBytes caps the discovery document and the JWKS.
	maxJWKSBytes = 64 << 10
	// maxJWKSKeys caps the keys taken from one JWKS.
	maxJWKSKeys = 64
	// jwksFetchTimeout bounds each discovery or JWKS request.
	jwksFetchTimeout = 5 * time.Second
	// defaultJWKSTTL is how long fetched keys are used before a refetch.
	defaultJWKSTTL = 10 * time.Minute
	// jwksUnknownKidInterval is the least time between refetches caused by
	// an unknown kid at one verifier, so a flood of made-up kids cannot
	// hammer the issuer.
	jwksUnknownKidInterval = 30 * time.Second
	// jwksForcedPerInterval bounds those refetches for a process: at most
	// this many at one issuer in any jwksUnknownKidInterval, however many
	// verifiers there are. Each verifier has a budget of its own, so that
	// unknown kids sent to one road cannot hold back a new key on another;
	// without a bound a program with many verifiers would multiply the
	// requests it can be made to send. Eight: the most verifiers of one
	// issuer and client that a binary in the tree builds is two (wotan and
	// protocol-api: the HTTP chain and the gRPC path), so no road of a real
	// service ever meets the bound, and it holds a process to one forced
	// refetch every 3.75 s on average, 16 requests in 30 s.
	jwksForcedPerInterval = 8
	// jwksFailRetryInterval is the least time between refreshes after one
	// failed, so a dead issuer costs one wait, not one per request.
	jwksFailRetryInterval = 30 * time.Second
	// jwksMaxStaleTTLs bounds how long fetched keys are used with no
	// successful refresh, in TTLs: an outage shorter than this passes
	// unnoticed, a longer one stops user tokens rather than trust keys the
	// issuer may have dropped.
	jwksMaxStaleTTLs = 3
)

// JWKSVerifier authenticates user tokens signed by an OIDC issuer's EdDSA
// keys. Keys are fetched lazily (a service starts while the issuer is
// down), cached for the TTL, refetched once for an unknown kid (at most
// every 30 s), and kept when a refetch fails, for at most jwksMaxStaleTTLs
// TTLs since the last good fetch. Safe for concurrent use.
//
// The verifier is a road's own: its audience and its cap on a token's
// lifetime. The keys it checks against are the issuer's and are the
// process's (jwksSource): every verifier for one issuer shares them.
type JWKSVerifier struct {
	*jwksSource
	audience string
	skew     time.Duration
	maxLife  time.Duration

	// The verifier's own budget of refetches for an unknown kid: when it
	// last spent one. A road is not made to wait for what was sent to
	// another.
	unknownMu   sync.Mutex
	lastUnknown time.Time
}

// jwksSource is one issuer's keys as one HTTP client reads them: the cache
// and the fetches. A process has one for an issuer and a client
// (jwksSources), so a service's HTTP and gRPC roads fetch the keys once
// between them, and a key one road fetched is every road's. The refetch for
// an unknown kid is asked for by a verifier out of its own budget and made
// here, at most jwksForcedPerInterval times in an interval for all of them.
type jwksSource struct {
	issuer string
	client *http.Client
	// asked is the caller's client, by which this source is told from
	// another of the same issuer. It is held so that it cannot be collected
	// while the source lives: the table tells clients apart by where they
	// are, and a collected client's address can become another client's,
	// which would then be given keys fetched under other roots.
	asked *http.Client
	ttl   time.Duration
	now   func() time.Time
	// plainHTTP allows http to any host (WithPlainHTTPIssuer).
	plainHTTP bool

	fetchMu sync.Mutex // serialises fetches

	mu        sync.RWMutex
	keys      map[string]ed25519.PublicKey
	fetches   uint64 // good fetches so far: a refetch asked for before one landed is not made again
	fetchedAt time.Time
	forced    []time.Time // the forced refetches of the last interval
	lastFail  time.Time
	lastErr   error
}

// jwksSources is the process's issuers. The destination is the issuer's URL
// and the HTTP client the caller reads it with: the client carries the
// roots that are trusted to hand the keys over, so keys fetched by one
// client are never given to a verifier that was told to use another. (Two
// clients for one issuer are two sources, each with its own fetches; a
// service's roads all use the one client of oidcHTTPClient.) The TTL and
// whether plain http is allowed are settings: a second caller that asks for
// the same issuer and client with other settings is refused.
var jwksSources = newShared[*jwksSource]("OIDC issuer")

// NewJWKSVerifier returns a verifier for tokens from issuerURL (the token's
// "iss" and the discovery base) with aud == audience. The issuer must be
// https, or http on loopback only. A nil httpClient gets a 5 s timeout; a
// TTL of 0 means 10 minutes.
func NewJWKSVerifier(issuerURL, audience string, httpClient *http.Client, ttl time.Duration, opts ...JWKSOption) (*JWKSVerifier, error) {
	if audience == "" {
		return nil, errors.New("auth: JWKS verifier needs an audience")
	}
	v := &JWKSVerifier{jwksSource: &jwksSource{}}
	for _, o := range opts {
		o(v)
	}
	own := v.jwksSource
	if err := own.checkURL(issuerURL); err != nil {
		return nil, fmt.Errorf("auth: OIDC issuer: %w", err)
	}
	if ttl <= 0 {
		ttl = defaultJWKSTTL
	}
	own.issuer = strings.TrimRight(issuerURL, "/")
	own.ttl = ttl
	own.now = time.Now
	own.asked = httpClient
	destination := own.issuer
	if httpClient != nil {
		// The address is this client's for as long as a source is told by
		// it: the source holds the client (jwksSource.asked).
		destination += fmt.Sprintf(" (HTTP client %p)", httpClient)
	}
	settings := fmt.Sprintf("a key lifetime of %s, plain http to any host %t", ttl, own.plainHTTP)
	src, _, err := jwksSources.get(destination, settings, settings, func() (*jwksSource, error) {
		c := &http.Client{Timeout: jwksFetchTimeout}
		if httpClient != nil {
			cp := *httpClient
			c = &cp
		}
		// Redirects must meet the same rule, or https could be bounced to http.
		c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return own.checkURL(req.URL.String())
		}
		own.client = c
		return own, nil
	})
	if err != nil {
		return nil, err
	}
	v.jwksSource = src
	v.audience = audience
	v.skew = 5 * time.Second
	v.maxLife = DefaultMaxUserTokenLifetime
	return v, nil
}

// JWKSOption changes how a JWKSVerifier is built.
type JWKSOption func(*JWKSVerifier)

// WithPlainHTTPIssuer lets the verifier fetch discovery and keys over plain
// http from any host, not only loopback. It exists for one case: a
// backend-for-frontend in the compose stack, whose issuer is
// http://auth:19020 until internal TLS (S-IRON-GATE Phase 8). There the BFF
// has just sent the password to that issuer over the same plaintext
// network, so checking the returned token against keys fetched the same way
// loses nothing. Never set it where the issuer is reachable over TLS.
func WithPlainHTTPIssuer() JWKSOption {
	return func(v *JWKSVerifier) { v.plainHTTP = true }
}

// checkURL is checkFetchURL, plus plain http to any host when the verifier
// was built WithPlainHTTPIssuer.
func (v *jwksSource) checkURL(raw string) error {
	err := checkFetchURL(raw)
	if err == nil || !v.plainHTTP {
		return err
	}
	u, perr := url.Parse(raw)
	if perr != nil || u.Scheme != "http" || u.User != nil || u.Hostname() == "" {
		return err
	}
	return nil
}

// DefaultMaxUserTokenLifetime bounds exp - now for a user token unless
// SetMaxLifetime says otherwise. The built-in issuer mints 15-minute tokens
// (ADR-103 §3); an hour leaves room for other OIDC providers' defaults while
// a mis-set issuer still cannot hand out day-long tokens.
const DefaultMaxUserTokenLifetime = time.Hour

// SetMaxLifetime replaces DefaultMaxUserTokenLifetime (AUTH_OIDC_MAX_LIFETIME).
// A value <= 0 keeps the current cap. Call it before the verifier is in use.
func (v *JWKSVerifier) SetMaxLifetime(d time.Duration) {
	if d > 0 {
		v.maxLife = d
	}
}

// checkFetchURL allows https anywhere and http only to loopback, with no
// userinfo.
func checkFetchURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Host == "" || u.Hostname() == "" {
		return errors.New("no host")
	}
	if u.User != nil {
		return errors.New("credentials in the URL")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if h == "localhost" {
			return nil
		}
		if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			return nil
		}
		return errors.New("plain http is allowed to loopback only")
	default:
		return fmt.Errorf("scheme %q not allowed", u.Scheme)
	}
}

// Authenticate implements Authenticator.
func (v *JWKSVerifier) Authenticate(ctx context.Context, r *http.Request) (*Identity, error) {
	tok, err := bearerToken(r)
	if err != nil {
		return nil, err
	}
	lookup := func(kid string) (ed25519.PublicKey, string, bool) {
		pub, ok := v.keyFor(ctx, kid)
		return pub, "", ok
	}
	payload, kid, _, err := verifyEdDSA(tok, lookup)
	if err != nil {
		if errors.Is(err, ErrUnknownKey) {
			v.mu.RLock()
			lastErr := v.lastErr
			v.mu.RUnlock()
			if lastErr != nil {
				return nil, fmt.Errorf("%w (issuer keys: %v)", err, lastErr)
			}
		}
		return nil, err
	}
	var oc oidcClaims
	if err := json.Unmarshal(payload, &oc); err != nil {
		return nil, fmt.Errorf("%w: invalid payload JSON", ErrUnauthenticated)
	}
	if !oc.Aud.has(v.audience) {
		return nil, fmt.Errorf("%w: audience mismatch: want %q", ErrForbidden, v.audience)
	}
	claims := oc.JWTClaims
	claims.Aud = v.audience
	now := v.now()
	if err := claims.Validate(now, v.issuer, v.audience, v.skew); err != nil {
		return nil, err
	}
	if err := checkLifetime(&claims, now, v.maxLife, v.skew); err != nil {
		return nil, err
	}
	if err := checkAMR(claims.Amr); err != nil {
		return nil, err
	}
	extra := map[string]string{"auth_method": "jwks", "iss": claims.Iss, "kid": kid}
	if len(claims.Amr) > 0 {
		extra["amr"] = strings.Join(claims.Amr, ",")
	}
	if claims.AuthTime > 0 {
		extra["auth_time"] = strconv.FormatInt(claims.AuthTime, 10)
	}
	// The issuer's two extra claims a service must see: a token good only
	// for enrolling a security key (ADR-157; S-KEY-GATE Step 78), and how a
	// federated person signed in (ADR-158: oidc, or oauth for an OAuth-only
	// provider). Nothing else of "extra" is copied, so a token cannot set
	// the identity's own fields.
	if m := claims.Extra["mfa"]; m != "" {
		if m != MFAEnrol {
			return nil, fmt.Errorf("%w: extra.mfa %q", ErrUnauthenticated, m)
		}
		extra["mfa"] = m
	}
	if a := claims.Extra["assurance"]; a != "" {
		if a != AssuranceOIDC && a != AssuranceOAuth {
			return nil, fmt.Errorf("%w: extra.assurance %q", ErrUnauthenticated, a)
		}
		extra["assurance"] = a
	}
	return &Identity{
		Subject: claims.Sub,
		Roles:   claims.Roles,
		Extra:   extra,
	}, nil
}

// oidcClaims reads "aud" as a string or an array (RFC 7519 §4.1.3).
type oidcClaims struct {
	JWTClaims
	Aud audience `json:"aud"`
}

type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*a = audience{s}
		return nil
	}
	var l []string
	if err := json.Unmarshal(b, &l); err != nil {
		return err
	}
	*a = l
	return nil
}

func (a audience) has(want string) bool {
	for _, s := range a {
		if s == want {
			return true
		}
	}
	return false
}

// keyFor returns the key for kid, refreshing when the cache is empty or
// older than the TTL, and once (rate-limited) for an unknown kid.
//
// The refetch for an unknown kid comes out of this verifier's budget: one
// every jwksUnknownKidInterval. The keys it brings are the source's, so
// every other verifier of the issuer has them without a fetch.
func (v *JWKSVerifier) keyFor(ctx context.Context, kid string) (ed25519.PublicKey, bool) {
	src := v.jwksSource
	now := src.now()
	src.mu.RLock()
	stale := src.keys == nil || now.Sub(src.fetchedAt) >= src.ttl
	src.mu.RUnlock()
	if stale {
		src.refresh(ctx, false, 0)
	}
	pub, ok, seen := src.lookup(kid)
	if ok {
		return pub, true
	}
	v.unknownMu.Lock()
	allowed := (v.lastUnknown.IsZero() || now.Sub(v.lastUnknown) >= jwksUnknownKidInterval) && src.takeForced(now)
	if allowed {
		v.lastUnknown = now
	}
	v.unknownMu.Unlock()
	if !allowed {
		return nil, false
	}
	src.refresh(ctx, true, seen)
	pub, ok, _ = src.lookup(kid)
	return pub, ok
}

// takeForced takes one of the process's forced refetches of this interval,
// or reports that they are spent.
func (v *jwksSource) takeForced(now time.Time) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	recent := v.forced[:0]
	for _, at := range v.forced {
		if since := now.Sub(at); since >= 0 && since < jwksUnknownKidInterval {
			recent = append(recent, at)
		}
	}
	v.forced = recent
	if len(v.forced) >= jwksForcedPerInterval {
		return false
	}
	v.forced = append(v.forced, now)
	return true
}

// lookup returns the key for kid if the keys held may be trusted and hold
// it, and how many fetches had landed when it looked.
func (v *jwksSource) lookup(kid string) (ed25519.PublicKey, bool, uint64) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if !v.usableLocked() {
		return nil, false, v.fetches
	}
	pub, ok := v.keys[kid]
	return pub, ok, v.fetches
}

// usableLocked reports whether the held keys may still be trusted. v.mu held.
func (v *jwksSource) usableLocked() bool {
	return v.keys != nil && v.now().Sub(v.fetchedAt) < v.ttl*jwksMaxStaleTTLs
}

// refresh fetches the keys unless (without force) another caller already
// refreshed them within the TTL, or a fetch failed within
// jwksFailRetryInterval. A failed fetch keeps the old keys. A caller holding
// usable keys does not queue behind a fetch already in flight. The fetch
// serves every later caller, so it outlives the request that started it:
// only the issuer's answer can start the failure backoff, and getJSON's
// timeout bounds it.
//
// A forced refresh says how many fetches had landed when its caller looked
// for the key (seen). If another has landed by the time it holds the fetch
// lock, that fetch is newer than what the caller saw and is the one it
// wanted: two roads that meet a new key at one moment make one fetch.
func (v *jwksSource) refresh(ctx context.Context, force bool, seen uint64) {
	v.mu.RLock()
	usable := v.usableLocked()
	v.mu.RUnlock()
	if force || !usable {
		v.fetchMu.Lock()
	} else if !v.fetchMu.TryLock() {
		return
	}
	defer v.fetchMu.Unlock()
	now := v.now()
	v.mu.RLock()
	fresh := v.keys != nil && now.Sub(v.fetchedAt) < v.ttl
	failed := !v.lastFail.IsZero() && now.Sub(v.lastFail) < jwksFailRetryInterval
	landed := v.fetches
	v.mu.RUnlock()
	if force && landed != seen {
		return
	}
	if !force && (fresh || failed) {
		return
	}
	keys, err := v.fetch(context.WithoutCancel(ctx))
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		v.lastErr, v.lastFail = err, v.now()
		log.Warn().Err(err).Str("issuer", v.issuer).Msg("auth: JWKS fetch failed; keeping the keys already held, within the stale limit")
		return
	}
	v.keys, v.fetchedAt, v.lastErr, v.lastFail = keys, v.now(), nil, time.Time{}
	v.fetches++
}

func (v *jwksSource) fetch(ctx context.Context) (map[string]ed25519.PublicKey, error) {
	var disc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := v.getJSON(ctx, v.issuer+"/.well-known/openid-configuration", &disc); err != nil {
		return nil, fmt.Errorf("discovery: %w", err)
	}
	if strings.TrimRight(disc.Issuer, "/") != v.issuer {
		return nil, fmt.Errorf("discovery names issuer %q, configured %q", disc.Issuer, v.issuer)
	}
	if err := v.checkURL(disc.JWKSURI); err != nil {
		return nil, fmt.Errorf("jwks_uri: %w", err)
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := v.getJSON(ctx, disc.JWKSURI, &set); err != nil {
		return nil, fmt.Errorf("jwks: %w", err)
	}
	return parseJWKS(set.Keys)
}

// jwk is the subset of an RFC 7517 / RFC 8037 key we read.
type jwk struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	Kid string `json:"kid"`
	X   string `json:"x"`
	Use string `json:"use"`
	Alg string `json:"alg"`
}

// parseJWKS keeps the Ed25519 signing keys and skips the rest (an IdP may
// publish RSA keys too). It fails when no usable key remains.
func parseJWKS(raw []json.RawMessage) (map[string]ed25519.PublicKey, error) {
	if len(raw) > maxJWKSKeys {
		return nil, fmt.Errorf("more than %d keys", maxJWKSKeys)
	}
	keys := make(map[string]ed25519.PublicKey)
	for _, r := range raw {
		var k jwk
		if err := json.Unmarshal(r, &k); err != nil {
			continue
		}
		if k.Kty != "OKP" || k.Crv != "Ed25519" || k.Kid == "" {
			continue
		}
		if (k.Use != "" && k.Use != "sig") || (k.Alg != "" && k.Alg != AlgEdDSA) {
			continue
		}
		x, err := base64.RawURLEncoding.Strict().DecodeString(k.X)
		if err != nil || len(x) != ed25519.PublicKeySize {
			continue
		}
		if _, dup := keys[k.Kid]; dup {
			return nil, fmt.Errorf("duplicate kid %q", k.Kid)
		}
		keys[k.Kid] = ed25519.PublicKey(x)
	}
	if len(keys) == 0 {
		return nil, errors.New("no Ed25519 signing keys")
	}
	return keys, nil
}

func (v *jwksSource) getJSON(ctx context.Context, u string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, jwksFetchTimeout)
	defer cancel()
	// #nosec G704 -- u is the configured issuer's discovery URL or the jwks_uri it names; both pass checkURL before this is called (https; http to loopback; http to any host only under WithPlainHTTPIssuer)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.client.Do(req) // #nosec G107,G704 -- issuer URL from configuration, scheme/host checked by checkURL
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := readJSONDoc(resp.Body)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// readJSONDoc reads at most maxJWKSBytes and refuses anything larger.
func readJSONDoc(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxJWKSBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxJWKSBytes {
		return nil, fmt.Errorf("document larger than %d bytes", maxJWKSBytes)
	}
	return b, nil
}
