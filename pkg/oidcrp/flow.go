// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package oidcrp

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The authorization code flow with one provider (ADR-158 section 1): PKCE
// S256 always, state and nonce, the code redeemed only at the provider the
// state names, the ID token checked before anything is believed.

const (
	// DefaultStateTTL is AUTH_FED_STATE_TTL's default.
	DefaultStateTTL = 10 * time.Minute
	// maxStates bounds the open logins; past it Begin refuses (ErrBusy),
	// never dropping someone else's (review F1). The issuer caps a source
	// before it gets here.
	maxStates     = 30000
	maxTokenReply = 64 << 10
	// metadataTTL is how long a discovery document is kept.
	metadataTTL = time.Hour
	// discoveryBackoff is how long a failed discovery fetch is not retried.
	discoveryBackoff = 30 * time.Second
)

// Errors of the flow.
var (
	ErrState   = errors.New("oidcrp: unknown, used, expired or mismatched state")
	ErrMixUp   = errors.New("oidcrp: the state belongs to another provider")
	ErrDenied  = errors.New("oidcrp: the provider refused the login")
	ErrIssResp = errors.New("oidcrp: the authorization response's iss is not the provider's")
	ErrToken   = errors.New("oidcrp: the provider's token endpoint refused the code")
	ErrBusy    = errors.New("oidcrp: too many logins in progress")
)

// ProviderConfig is one provider entry, as the host's providers file has
// it (cmd/unheaded-auth reads the file; nothing here takes a provider from
// a request).
type ProviderConfig struct {
	ID          string
	Issuer      string
	ClientID    string
	RedirectURI string
	// Scopes requested; "openid" is always first. Default: openid profile
	// email.
	Scopes []string
	// Client authentication, exactly one: ClientKey for private_key_jwt
	// (ECDSA P-256 for ES256, or Ed25519 for EdDSA), or ClientSecret
	// (client_secret_basic). LoadClientKey and ReadSecretFile read them.
	ClientKey    crypto.Signer
	ClientKeyID  string
	ClientSecret string
	// Fetching: an optional pinned CA (PEM) beside the system roots, and
	// whether a private address is allowed (a provider on the LAN).
	PinnedCAPEM  []byte
	AllowPrivate bool
	Timeout      time.Duration
	// OAuth, when set, makes this an OAuth-only provider (oauthonly.go):
	// no discovery, no ID token; Issuer may be empty.
	OAuth *OAuthEndpoints
}

// Identity is who the provider says logged in. The person is (Issuer,
// Subject); the rest is for display and for the admission policy.
type Identity struct {
	Provider      string
	Issuer        string
	Subject       string
	Name          string
	Email         string
	EmailVerified bool
	Groups        []string
	// Tenant is hd (Google Workspace) or tid (Entra), whichever came.
	Tenant string
}

// Options configure an RP.
type Options struct {
	// StateTTL is AUTH_FED_STATE_TTL; zero is DefaultStateTTL.
	StateTTL time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
}

type provider struct {
	cfg  ProviderConfig
	f    *Fetcher
	keys *keyCache

	mu        sync.Mutex
	meta      *Metadata
	metaAt    time.Time
	metaErr   error
	metaErrAt time.Time
}

type flowState struct {
	provider, state, nonce, verifier string
	expires                          time.Time
}

// RP is the relying party for every configured provider.
type RP struct {
	providers map[string]*provider
	ttl       time.Duration
	now       func() time.Time

	mu     sync.Mutex
	states map[string]flowState
}

// New checks the provider entries and builds an RP. Discovery is fetched
// at first use.
func New(cfgs []ProviderConfig, o Options) (*RP, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.StateTTL <= 0 {
		o.StateTTL = DefaultStateTTL
	}
	rp := &RP{providers: map[string]*provider{}, ttl: o.StateTTL, now: o.Now, states: map[string]flowState{}}
	for _, c := range cfgs {
		if c.ID == "" || strings.ContainsAny(c.ID, ":/ \t") || len(c.ID) > 32 {
			return nil, fmt.Errorf("oidcrp: provider id %q", c.ID)
		}
		if _, dup := rp.providers[c.ID]; dup {
			return nil, fmt.Errorf("oidcrp: provider %q twice", c.ID)
		}
		if c.OAuth != nil {
			if err := checkOAuth(c.OAuth); err != nil {
				return nil, fmt.Errorf("oidcrp: provider %q: %w", c.ID, err)
			}
			if c.Issuer == "" {
				u, _ := url.Parse(c.OAuth.AuthorizeURL)
				c.Issuer = u.Scheme + "://" + u.Host
			}
		} else if _, err := CheckURL(c.Issuer); err != nil {
			return nil, fmt.Errorf("oidcrp: provider %q issuer: %w", c.ID, err)
		}
		if err := checkRedirect(c.RedirectURI); err != nil {
			return nil, fmt.Errorf("oidcrp: provider %q redirect URI: %w", c.ID, err)
		}
		if c.ClientID == "" {
			return nil, fmt.Errorf("oidcrp: provider %q has no client_id", c.ID)
		}
		if (c.ClientKey == nil) == (c.ClientSecret == "") {
			return nil, fmt.Errorf("oidcrp: provider %q needs exactly one of a client key (private_key_jwt) or a client secret", c.ID)
		}
		if c.ClientKey != nil {
			if _, err := assertionAlg(c.ClientKey); err != nil {
				return nil, fmt.Errorf("oidcrp: provider %q: %w", c.ID, err)
			}
		}
		f, err := NewFetcher(FetchConfig{PinnedCAPEM: c.PinnedCAPEM, AllowPrivate: c.AllowPrivate, Timeout: c.Timeout})
		if err != nil {
			return nil, fmt.Errorf("oidcrp: provider %q: %w", c.ID, err)
		}
		p := &provider{cfg: c, f: f}
		p.keys = &keyCache{fetch: f.get, now: o.Now}
		rp.providers[c.ID] = p
	}
	return rp, nil
}

// VerifyLogout checks a back-channel logout token from provider id and
// returns its claims (sub, sid, jti); the caller keeps the jti against
// replay and ends the person's sessions.
func (rp *RP) VerifyLogout(ctx context.Context, id, token string, maxAge time.Duration) (*Claims, error) {
	p, ok := rp.providers[id]
	if !ok || p.cfg.OAuth != nil {
		return nil, fmt.Errorf("oidcrp: no OIDC provider %q", id)
	}
	if _, err := p.metadata(ctx, rp.now()); err != nil {
		return nil, err
	}
	v, err := Verify(token, func(kid string) (crypto.PublicKey, error) { return p.keys.key(ctx, kid) })
	if err != nil {
		return nil, err
	}
	if err := v.ValidateLogout(p.cfg.Issuer, p.cfg.ClientID, rp.now(), maxAge); err != nil {
		return nil, err
	}
	c := v.Claims
	return &c, nil
}

// checkRedirect accepts an https redirect URI, or http to a loopback host
// (RFC 8252 section 7.3: a development issuer on this machine).
func checkRedirect(raw string) error {
	if _, err := CheckURL(raw); err == nil {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%w: %q", ErrNotAllowed, raw)
	}
	switch u.Hostname() {
	case "127.0.0.1", "::1", "localhost":
		return nil
	}
	return fmt.Errorf("%w: %q: http only to a loopback host", ErrNotAllowed, raw)
}

// Warm fetches provider id's discovery document now: the issuer calls it
// at start, so a provider that does not answer is known before anyone
// presses its button.
func (rp *RP) Warm(ctx context.Context, id string) error {
	p, ok := rp.providers[id]
	if !ok {
		return fmt.Errorf("oidcrp: no provider %q", id)
	}
	_, err := p.metadata(ctx, rp.now())
	return err
}

// AuthorizationOrigin is the scheme and host of provider id's
// authorization endpoint, from the discovery document already held; "" if
// none is held yet.
func (rp *RP) AuthorizationOrigin(id string) string {
	p, ok := rp.providers[id]
	if !ok {
		return ""
	}
	p.mu.Lock()
	m := p.meta
	p.mu.Unlock()
	if m == nil {
		return ""
	}
	u, err := url.Parse(m.AuthorizationEndpoint)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// metadata returns the provider's discovery document, fetched once an hour.
func (p *provider) metadata(ctx context.Context, now time.Time) (*Metadata, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if o := p.cfg.OAuth; o != nil {
		// No discovery: the preset's or the providers file's endpoints.
		if p.meta == nil {
			p.meta = &Metadata{Issuer: p.cfg.Issuer, AuthorizationEndpoint: o.AuthorizeURL, TokenEndpoint: o.ExchangeURL}
		}
		return p.meta, nil
	}
	if p.meta != nil && now.Sub(p.metaAt) < metadataTTL {
		return p.meta, nil
	}
	// After a failure, wait before asking again: a slow or dead provider
	// costs one fetch each 30 seconds, not one per login (review F11).
	if p.metaErr != nil && now.Sub(p.metaErrAt) < discoveryBackoff {
		if p.meta != nil {
			return p.meta, nil
		}
		return nil, p.metaErr
	}
	m, err := p.f.Discover(ctx, p.cfg.Issuer)
	if err != nil {
		p.metaErr, p.metaErrAt = err, now
		if p.meta != nil {
			// Keep the last good document rather than lock everyone out.
			return p.meta, nil
		}
		return nil, err
	}
	p.metaErr = nil
	p.meta, p.metaAt = m, now
	p.keys.mu.Lock()
	if p.keys.url != m.JWKSURI {
		p.keys.url, p.keys.keys, p.keys.fetched = m.JWKSURI, nil, time.Time{}
	}
	p.keys.mu.Unlock()
	return m, nil
}

func random32() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func stateKey(h string) string {
	s := sha256.Sum256([]byte(h))
	return hex.EncodeToString(s[:])
}

// Begin starts a login at provider id: it returns the URL to send the
// browser to and a handle for the browser's cookie. The state, nonce and
// verifier stay here.
func (rp *RP) Begin(ctx context.Context, id string) (string, string, error) {
	p, ok := rp.providers[id]
	if !ok {
		return "", "", fmt.Errorf("oidcrp: no provider %q", id)
	}
	now := rp.now()
	m, err := p.metadata(ctx, now)
	if err != nil {
		return "", "", err
	}
	handle, e1 := random32()
	state, e2 := random32()
	nonce, e3 := random32()
	verifier, e4 := random32()
	if err := errors.Join(e1, e2, e3, e4); err != nil {
		return "", "", err
	}
	rp.mu.Lock()
	for k, v := range rp.states {
		if now.After(v.expires) {
			delete(rp.states, k)
		}
	}
	if len(rp.states) >= maxStates {
		rp.mu.Unlock()
		return "", "", ErrBusy
	}
	rp.states[stateKey(handle)] = flowState{provider: id, state: state, nonce: nonce, verifier: verifier, expires: now.Add(rp.ttl)}
	rp.mu.Unlock()

	scopes := []string{"openid"}
	if len(p.cfg.Scopes) == 0 {
		scopes = append(scopes, "profile", "email")
	}
	for _, s := range p.cfg.Scopes {
		if s != "openid" {
			scopes = append(scopes, s)
		}
	}
	if p.cfg.OAuth != nil {
		scopes = p.cfg.OAuth.Scopes
	}
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {p.cfg.ClientID},
		"redirect_uri":          {p.cfg.RedirectURI},
		"scope":                 {strings.Join(scopes, " ")},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}
	if p.cfg.OAuth == nil {
		q.Set("nonce", nonce)
	}
	sep := "?"
	if strings.Contains(m.AuthorizationEndpoint, "?") {
		sep = "&"
	}
	return m.AuthorizationEndpoint + sep + q.Encode(), handle, nil
}

// take spends the state the handle names: one use, whatever follows.
func (rp *RP) take(handle string) (flowState, bool) {
	if handle == "" || len(handle) > 64 {
		return flowState{}, false
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	k := stateKey(handle)
	st, ok := rp.states[k]
	delete(rp.states, k)
	if !ok || rp.now().After(st.expires) {
		return flowState{}, false
	}
	return st, true
}

// Finish completes a login at provider id's callback: q is the callback's
// query, handle the browser's cookie.
func (rp *RP) Finish(ctx context.Context, id string, q url.Values, handle string) (*Identity, error) {
	st, ok := rp.take(handle)
	if !ok {
		return nil, ErrState
	}
	if st.provider != id {
		return nil, ErrMixUp
	}
	// The code is redeemed only at the provider the state names.
	p := rp.providers[st.provider]
	if len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.state)) != 1 {
		return nil, ErrState
	}
	now := rp.now()
	m, err := p.metadata(ctx, now)
	if err != nil {
		return nil, err
	}
	if iss, sent := q["iss"]; sent {
		if len(iss) != 1 || iss[0] != p.cfg.Issuer {
			return nil, ErrIssResp
		}
	} else if m.IssParameter {
		return nil, ErrIssResp
	}
	if q.Get("error") != "" {
		return nil, ErrDenied
	}
	if len(q["code"]) != 1 || q.Get("code") == "" || len(q.Get("code")) > 2048 {
		return nil, ErrToken
	}
	if p.cfg.OAuth != nil {
		return rp.finishOAuth(ctx, p, m, q.Get("code"), st.verifier)
	}
	idTok, access, err := rp.redeem(ctx, p, m, q.Get("code"), st.verifier, now)
	if err != nil {
		return nil, err
	}
	v, err := Verify(idTok, func(kid string) (crypto.PublicKey, error) { return p.keys.key(ctx, kid) })
	if err != nil {
		return nil, err
	}
	if err := v.Validate(Expect{Issuer: p.cfg.Issuer, ClientID: p.cfg.ClientID, Nonce: st.nonce, AccessToken: access, Now: rp.now()}); err != nil {
		return nil, err
	}
	c := v.Claims
	id2 := &Identity{Provider: id, Issuer: c.Iss, Subject: c.Sub, Name: c.Name, Email: c.Email, Groups: c.Groups}
	id2.EmailVerified = c.EmailVerified != nil && *c.EmailVerified
	switch {
	case c.Tid != "":
		id2.Tenant = c.Tid
	case c.Hd != "":
		id2.Tenant = c.Hd
	}
	return id2, nil
}

// redeemAccess is redeem for an OAuth-only provider: an access token, no
// ID token.
func (rp *RP) redeemAccess(ctx context.Context, p *provider, m *Metadata, code, verifier string) (string, error) {
	body, err := rp.tokenCall(ctx, p, m, code, verifier, rp.now())
	if err != nil {
		return "", err
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.AccessToken == "" || len(out.AccessToken) > 4096 {
		return "", fmt.Errorf("%w: no access_token", ErrToken)
	}
	return out.AccessToken, nil
}

// redeem posts the code to the provider's token endpoint.
func (rp *RP) redeem(ctx context.Context, p *provider, m *Metadata, code, verifier string, now time.Time) (string, string, error) {
	body, err := rp.tokenCall(ctx, p, m, code, verifier, now)
	if err != nil {
		return "", "", err
	}
	var out struct {
		IDToken     string `json:"id_token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.IDToken == "" {
		return "", "", fmt.Errorf("%w: no id_token", ErrToken)
	}
	return out.IDToken, out.AccessToken, nil
}

// tokenCall posts the code to the token endpoint and returns its answer.
func (rp *RP) tokenCall(ctx context.Context, p *provider, m *Metadata, code, verifier string, now time.Time) ([]byte, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {p.cfg.RedirectURI},
		"code_verifier": {verifier},
		"client_id":     {p.cfg.ClientID},
	}
	if p.cfg.ClientKey != nil {
		a, err := clientAssertion(p.cfg, m.TokenEndpoint, now)
		if err != nil {
			return nil, err
		}
		form.Set("client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:jwt-bearer")
		form.Set("client_assertion", a)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if p.cfg.ClientSecret != "" {
		// RFC 6749 section 2.3.1: both parts form-encoded first.
		req.SetBasicAuth(url.QueryEscape(p.cfg.ClientID), url.QueryEscape(p.cfg.ClientSecret))
	}
	body, err := p.f.do(req, maxTokenReply)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrToken, err)
	}
	return body, nil
}

// assertionAlg is the JWS algorithm of a client key.
func assertionAlg(k crypto.Signer) (string, error) {
	switch pub := k.Public().(type) {
	case *ecdsa.PublicKey:
		if pub.Curve.Params().Name != "P-256" {
			return "", errors.New("oidcrp: an ECDSA client key must be P-256 (ES256)")
		}
		return AlgES256, nil
	case ed25519.PublicKey:
		return AlgEdDSA, nil
	}
	return "", errors.New("oidcrp: a client key must be ECDSA P-256 or Ed25519")
}

// clientAssertion is the private_key_jwt assertion (RFC 7523): iss and sub
// the client, aud the token endpoint, one minute, a fresh jti.
func clientAssertion(c ProviderConfig, aud string, now time.Time) (string, error) {
	alg, err := assertionAlg(c.ClientKey)
	if err != nil {
		return "", err
	}
	jti, err := random32()
	if err != nil {
		return "", err
	}
	h := map[string]string{"alg": alg, "typ": "JWT"}
	if c.ClientKeyID != "" {
		h["kid"] = c.ClientKeyID
	}
	claims := map[string]any{"iss": c.ClientID, "sub": c.ClientID, "aud": aud, "jti": jti, "iat": now.Unix(), "exp": now.Add(time.Minute).Unix()}
	return SignJWS(c.ClientKey, h, claims)
}

// SignJWS signs a compact JWS with an ES256 or EdDSA key (the client
// assertion; the fake provider in tests).
func SignJWS(k crypto.Signer, header map[string]string, claims any) (string, error) {
	hj, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	cj, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signed := base64.RawURLEncoding.EncodeToString(hj) + "." + base64.RawURLEncoding.EncodeToString(cj)
	var sig []byte
	switch key := k.(type) {
	case *ecdsa.PrivateKey:
		sum := sha256.Sum256([]byte(signed))
		r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
		if err != nil {
			return "", err
		}
		sig = make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
	case ed25519.PrivateKey:
		sig = ed25519.Sign(key, []byte(signed))
	default:
		return "", errors.New("oidcrp: SignJWS takes an ECDSA P-256 or Ed25519 key")
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// ReadSecretFile reads a client secret from a file group and others cannot
// read; the secret is never inline in the providers file.
func ReadSecretFile(path string) (string, error) {
	raw, err := readPrivate(path, 4096)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "", fmt.Errorf("oidcrp: %s is empty", path)
	}
	return s, nil
}

// LoadClientKey reads a PKCS#8 PEM key (ECDSA P-256 or Ed25519) for
// private_key_jwt from a file group and others cannot read.
func LoadClientKey(path string) (crypto.Signer, error) {
	raw, err := readPrivate(path, 16<<10)
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(raw)
	if blk == nil || blk.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("oidcrp: %s: want a PKCS#8 PEM private key", path)
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("oidcrp: %s: %w", path, err)
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("oidcrp: %s: not a signing key", path)
	}
	if _, err := assertionAlg(s); err != nil {
		return nil, fmt.Errorf("oidcrp: %s: %w", path, err)
	}
	return s, nil
}

func readPrivate(path string, limit int64) ([]byte, error) {
	// Opened inside its own directory (os.Root): a symlink cannot lead
	// out of it.
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("oidcrp: %s must be a regular file readable by its owner only (chmod 0600)", path)
	}
	if st.Size() > limit {
		return nil, fmt.Errorf("oidcrp: %s is larger than %d bytes", path, limit)
	}
	buf := make([]byte, st.Size())
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, err
	}
	return buf, nil
}
