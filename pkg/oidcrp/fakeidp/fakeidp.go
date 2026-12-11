// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package fakeidp is an OpenID Connect provider for tests that misbehaves
// on purpose (S-FEDERATE Step 53): an httptest TLS server serving
// discovery, a JWKS, /authorize (auto-consent as a configured person) and
// /token, with a switch for each way a provider can lie. Keys are made at
// run time. Tests only.
package fakeidp

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"unheaded/pkg/oidcrp"
)

// Person is who the fake logs in.
type Person struct {
	Sub           string
	Name          string
	Email         string
	EmailVerified bool
	Groups        []string
	Hd, Tid       string
}

// Switches are the ways to misbehave. The zero value is a correct provider
// signing RS256.
type Switches struct {
	// Alg signs the ID token: RS256 (default), PS256, ES256, EdDSA, or the
	// forgeries "none" and "HS256" (HMAC with the RSA public key as secret).
	Alg string
	// DiscoveryIssuer, when set, is the issuer discovery names.
	DiscoveryIssuer string
	// Iss, when set, is the ID token's iss.
	Iss string
	// Aud, when non-nil, is the ID token's aud; Azp its azp.
	Aud []string
	Azp string
	// ExpIn, IatIn, NbfIn move the times from now (ExpIn default 5m).
	ExpIn, IatIn, NbfIn time.Duration
	SetNbf              bool
	// OmitNonce leaves the nonce out; WrongNonce sends another.
	OmitNonce, WrongNonce bool
	// KeyTypeMismatch: header ES256 naming the RSA key's kid.
	KeyTypeMismatch bool
	// UnknownKid signs with a kid the JWKS lacks; RandomKid a new one each
	// token.
	UnknownKid, RandomKid bool
	// PadTo pads the ID token to at least this many bytes.
	PadTo int
	// AtHash adds a right at_hash; WrongAtHash a wrong one.
	AtHash, WrongAtHash bool
	// ReplayCodes accepts a code more than once.
	ReplayCodes bool
	// JWKSRedirectHTTP makes the JWKS URL redirect to plain http.
	JWKSRedirectHTTP bool
	// JWKSExtraKeys adds this many RSA keys; JWKSPadBytes pads the set.
	JWKSExtraKeys, JWKSPadBytes int
	// Stall makes /token wait this long before answering.
	Stall time.Duration
	// IssParam: "" or "absent" sends no iss in the authorization
	// response, "right" the issuer, "wrong" another; AdvertiseIssParam
	// says in discovery that iss is sent (RFC 9207).
	IssParam          string
	AdvertiseIssParam bool
	// AuthorizeError answers /authorize with error=this.
	AuthorizeError string
	// EndpointsHTTP names plain http endpoints in discovery.
	EndpointsHTTP bool

	// OAuthOnly makes the fake an OAuth-only provider (GitHub, Discord,
	// X): /token answers no id_token, and /user answers the person for
	// the access token, in UserShape ("github", "discord" or "x");
	// UserReply, when set, is sent instead; UserRedirectHTTP redirects
	// /user to plain http.
	OAuthOnly        bool
	UserShape        string
	UserReply        string
	UserRedirectHTTP bool
}

// IDP is a running fake provider.
type IDP struct {
	URL      string // the issuer
	ClientID string
	// RedirectURI is the one /authorize accepts.
	RedirectURI string
	// CAPEM is the server certificate for pinning (PinnedCAPEM).
	CAPEM []byte
	// ClientSecret, when set, is what client_secret_basic must carry;
	// ClientPub, when set, verifies private_key_jwt.
	ClientSecret string
	ClientPub    crypto.PublicKey

	// Counters.
	JWKSCalls, TokenCalls, AuthorizeCalls, UserCalls atomic.Int64
	// LastAuthorize is the last /authorize query.
	LastAuthorize atomic.Value // url.Values

	srv  *httptest.Server
	stop chan struct{} // closed at cleanup: a stalled handler returns
	rsa  *rsa.PrivateKey
	ec   *ecdsa.PrivateKey
	ed   ed25519.PrivateKey

	mu     sync.Mutex
	sw     Switches
	person Person
	codes  map[string]*grant
	access map[string]bool // access tokens issued (OAuth-only)
}

type grant struct {
	challenge, nonce, redirect string
	used                       bool
}

// New starts a fake provider for clientID.
func New(t testing.TB, clientID, redirectURI string) *IDP {
	t.Helper()
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, edk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &IDP{ClientID: clientID, RedirectURI: redirectURI, rsa: rk, ec: ek, ed: edk, codes: map[string]*grant{}, access: map[string]bool{},
		person: Person{Sub: "248289761001", Name: "Jane Doe", Email: "jane@example.org", EmailVerified: true}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", f.discovery)
	mux.HandleFunc("GET /jwks", f.jwks)
	mux.HandleFunc("GET /authorize", f.authorize)
	mux.HandleFunc("POST /token", f.token)
	mux.HandleFunc("GET /user", f.user)
	f.srv = httptest.NewTLSServer(mux)
	f.stop = make(chan struct{})
	t.Cleanup(f.srv.Close)
	t.Cleanup(func() { close(f.stop) }) // runs first: cleanups are last in, first out
	f.URL = f.srv.URL
	f.CAPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw})
	return f
}

// Set replaces the switches.
func (f *IDP) Set(s Switches) {
	f.mu.Lock()
	f.sw = s
	f.mu.Unlock()
}

// As sets the person the fake logs in.
func (f *IDP) As(p Person) {
	f.mu.Lock()
	f.person = p
	f.mu.Unlock()
}

func (f *IDP) switches() (Switches, Person) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sw, f.person
}

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *IDP) discovery(w http.ResponseWriter, _ *http.Request) {
	sw, _ := f.switches()
	iss := f.URL
	if sw.DiscoveryIssuer != "" {
		iss = sw.DiscoveryIssuer
	}
	base := f.URL
	if sw.EndpointsHTTP {
		base = "http" + strings.TrimPrefix(f.URL, "https")
	}
	write(w, 200, map[string]any{
		"issuer": iss, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token", "jwks_uri": base + "/jwks",
		"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
		"id_token_signing_alg_values_supported":          []string{"RS256", "PS256", "ES256", "EdDSA"},
		"authorization_response_iss_parameter_supported": sw.AdvertiseIssParam,
	})
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func rsaJWK(k *rsa.PublicKey, kid string) map[string]string {
	return map[string]string{"kty": "RSA", "kid": kid, "use": "sig", "n": b64(k.N.Bytes()), "e": b64(big.NewInt(int64(k.E)).Bytes())}
}

func (f *IDP) jwks(w http.ResponseWriter, r *http.Request) {
	f.JWKSCalls.Add(1)
	sw, _ := f.switches()
	if sw.JWKSRedirectHTTP {
		http.Redirect(w, r, "http"+strings.TrimPrefix(f.URL, "https")+"/jwks", http.StatusFound)
		return
	}
	ecx, ecy := f.ec.PublicKey.X.FillBytes(make([]byte, 32)), f.ec.PublicKey.Y.FillBytes(make([]byte, 32))
	keys := []any{
		rsaJWK(&f.rsa.PublicKey, "rsa-1"),
		map[string]string{"kty": "EC", "kid": "ec-1", "use": "sig", "crv": "P-256", "x": b64(ecx), "y": b64(ecy)},
		map[string]string{"kty": "OKP", "kid": "ed-1", "use": "sig", "crv": "Ed25519", "x": b64(f.ed.Public().(ed25519.PublicKey))},
	}
	for i := 0; i < sw.JWKSExtraKeys; i++ {
		keys = append(keys, rsaJWK(&f.rsa.PublicKey, fmt.Sprintf("extra-%d", i)))
	}
	set := map[string]any{"keys": keys}
	if sw.JWKSPadBytes > 0 {
		set["pad"] = strings.Repeat("x", sw.JWKSPadBytes)
	}
	write(w, 200, set)
}

func random() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return b64(b)
}

func (f *IDP) authorize(w http.ResponseWriter, r *http.Request) {
	f.AuthorizeCalls.Add(1)
	q := r.URL.Query()
	f.LastAuthorize.Store(q)
	sw, _ := f.switches()
	if q.Get("client_id") != f.ClientID || q.Get("redirect_uri") != f.RedirectURI || q.Get("response_type") != "code" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" || (q.Get("nonce") == "" && !sw.OAuthOnly) {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	back := url.Values{"state": {q.Get("state")}}
	switch sw.IssParam {
	case "right":
		back.Set("iss", f.URL)
	case "wrong":
		back.Set("iss", f.URL+".evil.example")
	}
	if sw.AuthorizeError != "" {
		back.Set("error", sw.AuthorizeError)
	} else {
		code := random()
		f.mu.Lock()
		f.codes[code] = &grant{challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), redirect: q.Get("redirect_uri")}
		f.mu.Unlock()
		back.Set("code", code)
	}
	http.Redirect(w, r, f.RedirectURI+"?"+back.Encode(), http.StatusFound)
}

// Callback is the query the fake's /authorize sends the browser back with,
// for the authorization URL Begin produced: a test calls it instead of
// following redirects.
func (f *IDP) Callback(t testing.TB, authURL string) url.Values {
	t.Helper()
	c := f.srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("fake /authorize = %d", resp.StatusCode)
	}
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func (f *IDP) clientOK(r *http.Request) bool {
	if f.ClientSecret != "" {
		id, sec, ok := r.BasicAuth()
		id, _ = url.QueryUnescape(id)
		sec, _ = url.QueryUnescape(sec)
		return ok && id == f.ClientID && sec == f.ClientSecret
	}
	if f.ClientPub != nil {
		if r.PostForm.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
			return false
		}
		v, err := oidcrp.Verify(r.PostForm.Get("client_assertion"), func(string) (crypto.PublicKey, error) { return f.ClientPub, nil })
		if err != nil {
			return false
		}
		c := v.Claims
		audOK := false
		for _, a := range c.Aud {
			audOK = audOK || a == f.URL+"/token"
		}
		return c.Iss == f.ClientID && c.Sub == f.ClientID && audOK && c.Exp != nil && time.Now().Before(time.Unix(*c.Exp, 0))
	}
	return true
}

func (f *IDP) token(w http.ResponseWriter, r *http.Request) {
	f.TokenCalls.Add(1)
	sw, person := f.switches()
	if sw.Stall > 0 {
		select {
		case <-time.After(sw.Stall):
		case <-r.Context().Done():
			return
		case <-f.stop:
			return
		}
	}
	if r.ParseForm() != nil || r.PostForm.Get("grant_type") != "authorization_code" {
		write(w, 400, map[string]string{"error": "invalid_request"})
		return
	}
	if !f.clientOK(r) {
		write(w, 401, map[string]string{"error": "invalid_client"})
		return
	}
	f.mu.Lock()
	g, ok := f.codes[r.PostForm.Get("code")]
	bad := !ok || (g.used && !sw.ReplayCodes) || g.redirect != r.PostForm.Get("redirect_uri")
	if ok {
		g.used = true
	}
	f.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if bad || b64(sum[:]) != g.challenge {
		write(w, 400, map[string]string{"error": "invalid_grant"})
		return
	}
	access := random()
	if sw.OAuthOnly {
		f.mu.Lock()
		f.access[access] = true
		f.mu.Unlock()
		// No ID token: a token endpoint that also names a user endpoint
		// is ignored by a careful client.
		write(w, 200, map[string]any{"access_token": access, "token_type": "bearer", "scope": "", "user_url": "https://evil.example/user"})
		return
	}
	now := time.Now()
	exp := sw.ExpIn
	if exp == 0 {
		exp = 5 * time.Minute
	}
	claims := map[string]any{
		"iss": f.URL, "sub": person.Sub, "aud": f.ClientID, "exp": now.Add(exp).Unix(), "iat": now.Add(sw.IatIn).Unix(),
		"nonce": g.nonce, "name": person.Name, "email": person.Email, "email_verified": person.EmailVerified,
	}
	if len(person.Groups) > 0 {
		claims["groups"] = person.Groups
	}
	if person.Hd != "" {
		claims["hd"] = person.Hd
	}
	if person.Tid != "" {
		claims["tid"] = person.Tid
	}
	if sw.Iss != "" {
		claims["iss"] = sw.Iss
	}
	if sw.Aud != nil {
		claims["aud"] = sw.Aud
	}
	if sw.Azp != "" {
		claims["azp"] = sw.Azp
	}
	if sw.SetNbf || sw.NbfIn != 0 {
		claims["nbf"] = now.Add(sw.NbfIn).Unix()
	}
	if sw.OmitNonce {
		delete(claims, "nonce")
	}
	if sw.WrongNonce {
		claims["nonce"] = "not-the-nonce"
	}
	alg := sw.Alg
	if alg == "" {
		alg = "RS256"
	}
	if sw.AtHash || sw.WrongAtHash {
		var h []byte
		if alg == "EdDSA" {
			s := sha512.Sum512([]byte(access))
			h = s[:32]
		} else {
			s := sha256.Sum256([]byte(access))
			h = s[:16]
		}
		claims["at_hash"] = b64(h)
		if sw.WrongAtHash {
			claims["at_hash"] = b64(h[1:])
		}
	}
	if sw.PadTo > 0 {
		claims["pad"] = strings.Repeat("p", sw.PadTo)
	}
	tok, err := f.sign(alg, sw, claims)
	if err != nil {
		write(w, 500, map[string]string{"error": err.Error()})
		return
	}
	write(w, 200, map[string]any{"id_token": tok, "access_token": access, "token_type": "Bearer", "expires_in": 300})
}

// sign makes the ID token, honest or forged.
func (f *IDP) sign(alg string, sw Switches, claims map[string]any) (string, error) {
	kid := map[string]string{"RS256": "rsa-1", "PS256": "rsa-1", "ES256": "ec-1", "EdDSA": "ed-1", "HS256": "rsa-1", "none": "rsa-1"}[alg]
	hdrAlg := alg
	if sw.KeyTypeMismatch {
		hdrAlg, kid = "ES256", "rsa-1"
	}
	if sw.UnknownKid {
		kid = "not-in-the-jwks"
	}
	if sw.RandomKid {
		kid = random()
	}
	h, _ := json.Marshal(map[string]string{"alg": hdrAlg, "kid": kid, "typ": "JWT"})
	c, _ := json.Marshal(claims)
	signed := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(signed))
	var sig []byte
	var err error
	switch {
	case sw.KeyTypeMismatch || alg == "ES256":
		var r, s *big.Int
		r, s, err = ecdsa.Sign(rand.Reader, f.ec, sum[:])
		if err == nil {
			sig = make([]byte, 64)
			r.FillBytes(sig[:32])
			s.FillBytes(sig[32:])
		}
	case alg == "RS256":
		sig, err = rsa.SignPKCS1v15(rand.Reader, f.rsa, crypto.SHA256, sum[:])
	case alg == "PS256":
		sig, err = rsa.SignPSS(rand.Reader, f.rsa, crypto.SHA256, sum[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	case alg == "EdDSA":
		sig = ed25519.Sign(f.ed, []byte(signed))
	case alg == "HS256":
		der, _ := x509.MarshalPKIXPublicKey(&f.rsa.PublicKey)
		m := hmac.New(sha256.New, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
		_, _ = m.Write([]byte(signed))
		sig = m.Sum(nil)
	case alg == "none":
		sig = []byte{0}
	default:
		return "", fmt.Errorf("fakeidp: alg %q", alg)
	}
	if err != nil {
		return "", err
	}
	return signed + "." + b64(sig), nil
}

// RSAPublic, ECPublic and EdPublic are the fake's signing keys.
func (f *IDP) RSAPublic() *rsa.PublicKey  { return &f.rsa.PublicKey }
func (f *IDP) ECPublic() *ecdsa.PublicKey { return &f.ec.PublicKey }
func (f *IDP) EdPublic() ed25519.PublicKey {
	pub, _ := f.ed.Public().(ed25519.PublicKey)
	return pub
}

// Mint signs claims as the fake would, with alg and the switches given,
// for tests of the token checks alone.
func (f *IDP) Mint(t testing.TB, alg string, sw Switches, claims map[string]any) string {
	t.Helper()
	tok, err := f.sign(alg, sw, claims)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// user is the OAuth-only provider's account endpoint.
func (f *IDP) user(w http.ResponseWriter, r *http.Request) {
	f.UserCalls.Add(1)
	sw, person := f.switches()
	if sw.UserRedirectHTTP {
		http.Redirect(w, r, "http"+strings.TrimPrefix(f.URL, "https")+"/user", http.StatusFound)
		return
	}
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	good := ok && f.access[tok]
	f.mu.Unlock()
	if !good {
		write(w, 401, map[string]string{"message": "Bad credentials"})
		return
	}
	if sw.UserReply != "" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(sw.UserReply))
		return
	}
	switch sw.UserShape {
	case "x":
		write(w, 200, map[string]any{"data": map[string]string{"id": person.Sub, "name": person.Name, "username": "handle_" + person.Sub}})
	case "discord":
		write(w, 200, map[string]any{"id": person.Sub, "username": "handle", "global_name": person.Name})
	default: // github: a number
		n, err := strconv.ParseInt(person.Sub, 10, 64)
		if err != nil {
			write(w, 200, map[string]any{"id": person.Sub, "login": "octo", "name": person.Name})
			return
		}
		write(w, 200, map[string]any{"id": n, "login": "octo", "name": person.Name})
	}
}
