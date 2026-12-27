// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

var ruleTime = time.Unix(1_800_000_000, 0)

// The clock tolerance is what each verifier says, to the second, at both ends
// of a token's life.
func TestTokenTimes_ToTheSecond(t *testing.T) {
	AllowHS256ForTests()
	f := newEdDSAFixture(t, "a")
	ed := f.verifier(t, "b", "a")
	ed.now = func() time.Time { return ruleTime }
	hs := NewJWTAuthenticator(JWTConfig{SigningKey: []byte("k"), Audience: "b"})
	hs.nowFunc = func() time.Time { return ruleTime }
	fi := newFakeIssuer(t)
	kid := fi.addKey(t, true)
	jw := newJWKS(t, fi)
	jw.now = func() time.Time { return ruleTime }

	at := func(d time.Duration) int64 { return ruleTime.Add(d).Unix() }
	for _, v := range []struct {
		name  string
		a     Authenticator
		sign  func(c *JWTClaims) (string, error)
		iat   bool // a token issued in the future is refused
		claim func() *JWTClaims
	}{
		{"service token", ed, func(c *JWTClaims) (string, error) { return SignEdDSA(f.priv["a"], f.kid["a"], c) }, true,
			func() *JWTClaims { return &JWTClaims{Sub: "a", Iss: EdDSAServiceIssuer, Aud: "b"} }},
		{"user token", jw, func(c *JWTClaims) (string, error) { return SignEdDSA(fi.keys[kid], kid, c) }, true,
			func() *JWTClaims { return &JWTClaims{Sub: "stevie", Iss: fi.srv.URL, Aud: "cuirass"} }},
		{"HS256 token", hs, func(c *JWTClaims) (string, error) { return SignToken([]byte("k"), c) }, false,
			func() *JWTClaims { return &JWTClaims{Sub: "a", Aud: "b"} }},
	} {
		for _, tc := range []struct {
			what          string
			iat, nbf, exp int64
			want          error
		}{
			{"ran out 5 s ago", at(-time.Minute), 0, at(-5 * time.Second), nil},
			{"ran out 6 s ago", at(-time.Minute), 0, at(-6 * time.Second), ErrTokenExpired},
			{"no expiry", at(0), 0, 0, ErrUnauthenticated},
			{"good in 5 s", at(0), at(5 * time.Second), at(time.Minute), nil},
			{"good in 6 s", at(0), at(6 * time.Second), at(time.Minute), ErrUnauthenticated},
			{"issued 5 s ahead", at(5 * time.Second), 0, at(time.Minute), nil},
			{"issued 6 s ahead", at(6 * time.Second), 0, at(time.Minute), ErrUnauthenticated},
		} {
			c := v.claim()
			c.Iat, c.Nbf, c.Exp = tc.iat, tc.nbf, tc.exp
			tok, err := v.sign(c)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if strings.HasPrefix(tc.what, "issued") && !v.iat {
				want = nil
			}
			if _, err := v.a.Authenticate(context.Background(), bearerReq(tok)); !errors.Is(err, want) {
				t.Errorf("%s, %s: %v, want %v", v.name, tc.what, err, want)
			}
		}
	}
}

func TestVerifyEdDSA_TokenSizeBound(t *testing.T) {
	f := newEdDSAFixture(t, "a")
	c := svcClaims("a", "b")
	c.Extra = map[string]string{"pad": strings.Repeat("x", maxTokenBytes)}
	if _, err := f.verifier(t, "b", "a").Authenticate(context.Background(), bearerReq(f.sign(t, "a", c))); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("a well-signed token over %d bytes: %v", maxTokenBytes, err)
	}
}

func TestSignEdDSA_KidOfAnotherKeyRefused(t *testing.T) {
	f := newEdDSAFixture(t, "a", "b")
	if _, err := SignEdDSA(f.priv["a"], f.kid["b"], svcClaims("a", "c")); err == nil {
		t.Fatal("a's key signed under b's kid")
	}
}

// act comes from a peer that holds a good key and may still be broken: what
// the minter would never write is not passed on as a person, a role or a
// factor. A comma in a role would read as two.
func TestVerifyEdDSA_ActorHeldToTheMintersForm(t *testing.T) {
	f := newEdDSAFixture(t, "a")
	v := f.verifier(t, "b", "a")
	many := strings.Split(strings.Repeat("r ", maxActorList+1), " ")[:maxActorList+1]
	for name, tc := range map[string]struct {
		act  Actor
		want map[string]string
	}{
		"good":              {Actor{Sub: "dev", Roles: []string{"admin"}, Amr: []string{"pwd"}}, map[string]string{"act": "dev", "act_roles": "admin", "act_amr": "pwd"}},
		"a role of two":     {Actor{Sub: "dev", Roles: []string{"viewer,admin"}}, map[string]string{"act": "dev"}},
		"a factor of two":   {Actor{Sub: "dev", Amr: []string{"pwd,hwk"}}, map[string]string{"act": "dev"}},
		"too many roles":    {Actor{Sub: "dev", Roles: many}, map[string]string{"act": "dev"}},
		"a name of 2 lines": {Actor{Sub: "dev\nadmin", Roles: []string{"admin"}}, map[string]string{}},
		"no name":           {Actor{Roles: []string{"admin"}}, map[string]string{}},
		"a long name":       {Actor{Sub: strings.Repeat("a", maxActorLen+1), Roles: []string{"admin"}}, map[string]string{}},
	} {
		c := svcClaims("a", "b")
		c.Act = &tc.act
		id, err := v.Authenticate(context.Background(), bearerReq(f.sign(t, "a", c)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, k := range []string{"act", "act_roles", "act_amr", "act_auth_time"} {
			if id.Extra[k] != tc.want[k] {
				t.Errorf("%s: %s = %q, want %q", name, k, id.Extra[k], tc.want[k])
			}
		}
	}
}

// VerifyIssued is what the issuer holds a key enrolment's bearer token to.
func TestVerifyIssued(t *testing.T) {
	const iss = "https://auth.example"
	f := newEdDSAFixture(t, "iss", "other")
	pub, _ := f.trust.Lookup(f.kid["iss"])
	good := func() *JWTClaims {
		return &JWTClaims{Sub: "dev", Iss: iss, Aud: "x", Iat: ruleTime.Unix(), Exp: ruleTime.Add(time.Minute).Unix(), Amr: []string{"pwd"}}
	}
	verify := func(tok string) (*JWTClaims, error) { return VerifyIssued(tok, pub, f.kid["iss"], iss, ruleTime) }
	if c, err := verify(f.sign(t, "iss", good())); err != nil || c.Sub != "dev" {
		t.Fatalf("its own token: %+v, %v", c, err)
	}
	for name, mod := range map[string]func(*JWTClaims){
		"another issuer":   func(c *JWTClaims) { c.Iss = "https://evil.example" },
		"expired":          func(c *JWTClaims) { c.Exp = ruleTime.Add(-31 * time.Second).Unix() },
		"no expiry":        func(c *JWTClaims) { c.Exp = 0 },
		"not yet good":     func(c *JWTClaims) { c.Nbf = ruleTime.Add(31 * time.Second).Unix() },
		"no subject":       func(c *JWTClaims) { c.Sub = "" },
		"an unreal factor": func(c *JWTClaims) { c.Amr = []string{"pwd,hwk"} },
	} {
		c := good()
		mod(c)
		if _, err := verify(f.sign(t, "iss", c)); !errors.Is(err, ErrUnauthenticated) && !errors.Is(err, ErrTokenExpired) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := verify(f.sign(t, "other", good())); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("another key's token: %v", err)
	}
	forged := craft(t, map[string]any{"alg": AlgEdDSA, "kid": f.kid["iss"]}, good(), func([]byte) []byte { return make([]byte, 64) })
	if _, err := verify(forged); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("a forged signature: %v", err)
	}
}

// extra.mfa says a session may only enrol a key: a value this code does not
// know is refused, not dropped, which would make it a full session.
func TestJWKSVerifier_ExtraMFA(t *testing.T) {
	fi := newFakeIssuer(t)
	kid := fi.addKey(t, true)
	v := newJWKS(t, fi)
	for val, ok := range map[string]bool{MFAEnrol: true, "later": false} {
		tok, err := SignEdDSA(fi.keys[kid], kid, &JWTClaims{Sub: "dev", Iss: fi.srv.URL, Aud: "cuirass",
			Exp: time.Now().Add(time.Minute).Unix(), Extra: map[string]string{"mfa": val}})
		if err != nil {
			t.Fatal(err)
		}
		id, err := v.Authenticate(context.Background(), bearerReq(tok))
		if (err == nil) != ok || ok && id.Extra["mfa"] != val {
			t.Errorf("extra.mfa %q: %+v, %v", val, id, err)
		}
	}
}

// Which keys of a JWKS are taken, and which sets are refused whole.
func TestParseJWKS(t *testing.T) {
	x := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	key := func(kid, more string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"kty":"OKP","crv":"Ed25519","kid":%q,"x":%q%s}`, kid, x, more))
	}
	good := key("good", `,"use":"sig","alg":"EdDSA"`)
	for name, k := range map[string]json.RawMessage{
		"an encryption key":     key("bad", `,"use":"enc"`),
		"another algorithm":     key("bad", `,"alg":"ES256"`),
		"no kid":                key("", ""),
		"another curve":         json.RawMessage(`{"kty":"OKP","crv":"X25519","kid":"bad","x":"` + x + `"}`),
		"a short key":           json.RawMessage(`{"kty":"OKP","crv":"Ed25519","kid":"bad","x":"AAAA"}`),
		"a key that is no JSON": json.RawMessage(`7`),
	} {
		keys, err := parseJWKS([]json.RawMessage{k, good})
		if err != nil || len(keys) != 1 || keys["good"] == nil {
			t.Errorf("%s beside a good one: %v, %v", name, keys, err)
		}
		if _, err := parseJWKS([]json.RawMessage{k}); err == nil {
			t.Errorf("%s alone: accepted", name)
		}
	}
	if _, err := parseJWKS([]json.RawMessage{good, good}); err == nil {
		t.Error("two keys under one kid accepted")
	}
	many := make([]json.RawMessage, maxJWKSKeys+1)
	for i := range many {
		many[i] = key(fmt.Sprint("k", i), "")
	}
	if _, err := parseJWKS(many[:maxJWKSKeys]); err != nil {
		t.Errorf("%d keys: %v", maxJWKSKeys, err)
	}
	if _, err := parseJWKS(many); err == nil {
		t.Errorf("%d keys accepted", len(many))
	}
}

func TestReadJSONDoc_Bound(t *testing.T) {
	if _, err := readJSONDoc(strings.NewReader(strings.Repeat(" ", maxJWKSBytes))); err != nil {
		t.Errorf("a document of the bound: %v", err)
	}
	if _, err := readJSONDoc(strings.NewReader(strings.Repeat(" ", maxJWKSBytes+1))); err == nil {
		t.Error("a document over the bound accepted")
	}
}

// roundTrip answers a request without a network.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The issuer's keys decide who is logged in, so neither its discovery
// document nor a redirect moves the fetch to plain http on another host.
func TestJWKSVerifier_KeysNeverOverPlainHTTPElsewhere(t *testing.T) {
	const evil = "http://keys.example/jwks"
	for name, tc := range map[string]struct {
		redirect bool
		uri      string
	}{
		"jwks_uri names it":      {false, evil},
		"a redirect leads there": {true, "https://auth.example/jwks"},
	} {
		plain := 0
		client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			rec := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r}
			body := fmt.Sprintf(`{"issuer":"https://auth.example","jwks_uri":%q}`, tc.uri)
			switch {
			case r.URL.Scheme == "http":
				plain++
				body = `{}`
			case r.URL.Path == "/jwks" && tc.redirect:
				rec.StatusCode = http.StatusFound
				rec.Header.Set("Location", evil)
			}
			rec.Body = readCloser{strings.NewReader(body)}
			return rec, nil
		})}
		v, err := NewJWKSVerifier("https://auth.example", "cuirass", client, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.fetch(context.Background()); err == nil || !strings.Contains(err.Error(), "plain http") {
			t.Errorf("%s: %v", name, err)
		}
		if plain != 0 {
			t.Errorf("%s: %d requests over plain http", name, plain)
		}
	}
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }

func TestJWKSVerifier_RedirectsAreBounded(t *testing.T) {
	n := 0
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if n++; n > 20 {
			return nil, errors.New("still following")
		}
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://auth.example/again"}},
			Body: readCloser{strings.NewReader("")}, Request: r}, nil
	})}
	v, err := NewJWKSVerifier("https://auth.example", "cuirass", client, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.fetch(context.Background()); err == nil || n > 3 {
		t.Fatalf("%d requests for one fetch, err %v; want at most 3", n, err)
	}
}

// /healthy is not under /health.
func TestSkipAuthPaths_StopsAtTheSegment(t *testing.T) {
	h := SkipAuthPaths(Middleware(&mockAuthenticator{err: ErrUnauthenticated}), "/health")(okHandler())
	for p, want := range map[string]int{"/health": 200, "/health/live": 200, "/healthy": 401, "/health-data": 401} {
		if got := codeOf(h, mustReq(t, p)); got != want {
			t.Errorf("GET %s = %d, want %d", p, got, want)
		}
	}
}

func mustReq(t *testing.T, p string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The limit is each key's own and lasts one minute.
func TestAPIKeyAuthenticator_RateLimitIsPerKeyAndPerMinute(t *testing.T) {
	a, err := NewAPIKeyAuthenticator(APIKeyConfig{Keys: []string{"k1", "k2"}, RateLimitPerMinute: 1})
	if err != nil {
		t.Fatal(err)
	}
	use := func(key string) error {
		r := mustReq(t, "/")
		r.Header.Set("X-API-Key", key)
		_, err := a.Authenticate(context.Background(), r)
		return err
	}
	if err := use("k1"); err != nil {
		t.Fatal(err)
	}
	if err := use("k1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("a second use: %v", err)
	}
	if err := use("k2"); err != nil {
		t.Errorf("another key pays for the first one's use: %v", err)
	}
	for _, c := range a.rateCounters {
		c.windowAt = c.windowAt.Add(-61 * time.Second)
	}
	if err := use("k1"); err != nil {
		t.Errorf("a minute later: %v", err)
	}
}

func TestAPIKeyAuthenticator_KeyFileCommentIsNoKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(p, []byte("# old\nk1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAPIKeyAuthenticator(APIKeyConfig{KeyFile: p})
	if err != nil {
		t.Fatal(err)
	}
	r := mustReq(t, "/")
	r.Header.Set("X-API-Key", "# old")
	if _, err := a.Authenticate(context.Background(), r); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("a comment of the key file is a key: %v", err)
	}
}

func TestParseAPIKeyLines_Refusals(t *testing.T) {
	rec := APIKeyRecord{ID: "a", KeyHash: APIKeyHash("k"), Prefix: "uhk_aaaaaaaa", Owner: "ci", Role: RoleService, ExpiresAt: ruleTime}
	line := func(mod func(*APIKeyRecord)) string {
		r := rec
		mod(&r)
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	good := line(func(*APIKeyRecord) {})
	if recs, err := parseAPIKeyLines([]byte(good)); err != nil || len(recs) != 1 {
		t.Fatalf("a good record: %v, %v", recs, err)
	}
	for name, text := range map[string]string{
		"the same id twice":  good + line(func(r *APIKeyRecord) { r.KeyHash = APIKeyHash("k2") }),
		"the same key twice": good + line(func(r *APIKeyRecord) { r.ID = "b" }),
		"no such role":       line(func(r *APIKeyRecord) { r.Role = "root" }),
		"no expiry":          line(func(r *APIKeyRecord) { r.ExpiresAt = time.Time{} }),
		"a misspelt field":   strings.Replace(good, `"id"`, `"revoked":true,"id"`, 1),
	} {
		if _, err := parseAPIKeyLines([]byte(text)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Deleting the key file revokes every key in it.
func TestAPIKeyStore_FileDeletedRevokesItsKeys(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "apikeys.jsonl")
	s, err := NewFileAPIKeyStore(p)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := s.Create(ctx, "ci", RoleService, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, key); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("a key of a deleted file: %v", err)
	}
}

// Two keys can show the same first characters. Revoking by them ends neither.
func TestAPIKeyStore_AmbiguousPrefixRevokesNothing(t *testing.T) {
	m := &memAPIKeys{}
	for _, id := range []string{"a", "b"} {
		m.recs = append(m.recs, APIKeyRecord{ID: id, KeyHash: APIKeyHash(id), Prefix: "uhk_aaaaaaaa"})
	}
	if _, err := newAPIKeyStore(m, nil).Revoke(context.Background(), "uhk_aaaaaaaa"); !errors.Is(err, ErrAPIKeyAmbiguous) {
		t.Fatalf("revoke by a shared prefix: %v", err)
	}
	for _, r := range m.recs {
		if r.RevokedAt != nil {
			t.Errorf("key %s was revoked", r.ID)
		}
	}
}

// A canary behind another key in the same value is still found.
func TestCanary_SecondKeyInAValue(t *testing.T) {
	p := filepath.Join(t.TempDir(), "canary.sha256")
	k, other := newKey(t), newKey(t)
	writeCanaries(t, p, k)
	set, err := loadCanaries(p)
	if err != nil {
		t.Fatal(err)
	}
	r := mustReq(t, "/")
	r.Header.Set("Cookie", "a="+other+"; b="+k)
	if !set.match(r) {
		t.Fatal("a canary after another key is not found")
	}
}

// A list longer than is read is refused: a canary past the end would be
// watched for by nobody.
func TestCanaryFile_TooLongIsRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "canary.sha256")
	line := "#" + strings.Repeat(" ", 62) + "\n"
	if err := os.WriteFile(p, []byte(strings.Repeat(line, maxCanaryBytes/len(line))+strings.Repeat("a", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if set, err := loadCanaries(p); err == nil {
		t.Fatalf("accepted with %d canaries of 1", len(set.hashes))
	}
}

func TestGenerateKeyPair_LeavesWhatIsThere(t *testing.T) {
	for _, there := range []string{"sword.key", "sword.pub"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, there), []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := GenerateKeyPair(dir, "sword"); err == nil {
			t.Errorf("%s there already: a pair was made", there)
		}
		if b, err := os.ReadFile(filepath.Join(dir, there)); err != nil || string(b) != "mine" {
			t.Errorf("%s was overwritten: %q %v", there, b, err)
		}
		if e, err := os.ReadDir(dir); err != nil || len(e) != 1 {
			t.Errorf("%s there already: half a pair was left: %v %v", there, e, err)
		}
	}
}

// What a trust directory's file may hold: one public key, no more.
func TestTrustDir_FileForm(t *testing.T) {
	keys := t.TempDir()
	if _, err := GenerateKeyPair(keys, "a"); err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(filepath.Join(keys, "a.pub"))
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"two keys":     string(pub) + string(pub),
		"a long file":  string(pub) + strings.Repeat("\n", maxKeyFileBytes),
		"a cut file":   string(pub[:len(pub)/2]),
		"text at last": string(pub) + "x\n",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a.pub"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewTrustDir(dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTrustDir_FileCountBound(t *testing.T) {
	keys, dir := t.TempDir(), t.TempDir()
	if _, err := GenerateKeyPair(keys, "a"); err != nil {
		t.Fatal(err)
	}
	for i := range maxTrustFiles + 1 {
		if i == maxTrustFiles {
			if _, err := NewTrustDir(dir); err != nil {
				t.Fatalf("%d files: %v", i, err)
			}
		}
		copyFile(t, filepath.Join(keys, "a.pub"), filepath.Join(dir, fmt.Sprintf("a.%d.pub", i)))
	}
	if _, err := NewTrustDir(dir); err == nil {
		t.Fatalf("more than %d files accepted", maxTrustFiles)
	}
}

// A token minted for one set of facts is not handed out for another: every
// part of the cache key counts.
func TestServiceTokenMinter_CacheKeepsActorsApart(t *testing.T) {
	f := newEdDSAFixture(t, "front")
	m, err := NewServiceTokenMinter("front", f.priv["front"], f.kid["front"], func() time.Time { return ruleTime })
	if err != nil {
		t.Fatal(err)
	}
	type who struct {
		target, sub string
		roles, amr  []string
		at          int64
	}
	base := who{"sword", "dev", []string{"viewer"}, []string{"pwd"}, 1}
	all := map[string]who{
		"base":           base,
		"another target": {"well", "dev", base.roles, base.amr, 1},
		"another person": {"sword", "eve", base.roles, base.amr, 1},
		"other roles":    {"sword", "dev", []string{"admin"}, base.amr, 1},
		"other factors":  {"sword", "dev", base.roles, []string{"pwd", "hwk"}, 1},
		"another login":  {"sword", "dev", base.roles, base.amr, 2},
	}
	for range 2 { // the second round is answered from the cache
		for name, w := range all {
			tok, err := m.Mint(w.target, WithActor(w.sub), WithActorFactors(w.roles, w.amr), WithActorAuthTime(w.at))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
			if err != nil {
				t.Fatal(err)
			}
			var c JWTClaims
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatal(err)
			}
			got := fmt.Sprint(c.Aud, c.Act.Sub, c.Act.Roles, c.Act.Amr, c.Act.AuthTime)
			if want := fmt.Sprint(w.target, w.sub, w.roles, w.amr, w.at); got != want {
				t.Errorf("%s: token for %s, want %s", name, got, want)
			}
		}
	}
	if m.signed != len(all) {
		t.Errorf("%d tokens signed for %d sets of facts asked for twice", m.signed, len(all))
	}
}

func TestServiceTokenMinter_Bounds(t *testing.T) {
	f := newEdDSAFixture(t, "front")
	m, err := NewServiceTokenMinter("front", f.priv["front"], f.kid["front"], func() time.Time { return ruleTime })
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 * maxMinterTargets {
		if _, err := m.Mint("sword", WithActor(fmt.Sprint("u", i))); err != nil {
			t.Fatal(err)
		}
	}
	if len(m.cache) > maxMinterTargets {
		t.Errorf("%d tokens held, bound %d", len(m.cache), maxMinterTargets)
	}
	roles := make([]string, maxActorList+1)
	for i := range roles {
		roles[i] = fmt.Sprint("r", i)
	}
	if _, err := m.Mint("sword", WithActor("dev"), WithActorFactors(roles, nil)); err == nil {
		t.Errorf("%d actor roles accepted, bound %d", len(roles), maxActorList)
	}
}

func TestGRPC_RateLimitedIsResourceExhausted(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer x"))
	_, err := GRPCUnaryInterceptor(&mockAuthenticator{err: ErrRateLimited})(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/s/m"},
		func(context.Context, any) (any, error) { t.Error("the handler ran"); return nil, nil })
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("rate limited: %v", err)
	}
}

// The role is added to a copy: another request may hold the same identity.
func TestContextWithRole_LeavesTheIdentityAlone(t *testing.T) {
	id := &Identity{Subject: "dev", Roles: append(make([]string, 0, 4), RoleViewer)}
	ctx := ContextWithRole(context.WithValue(context.Background(), identityKey, id), RoleAdmin)
	if !IdentityFromContext(ctx).HasRole(RoleAdmin) {
		t.Fatal("the role was not added")
	}
	if id.HasRole(RoleAdmin) || id.Roles[:2][1] == RoleAdmin {
		t.Fatal("the role was written into the identity it was copied from")
	}
}
