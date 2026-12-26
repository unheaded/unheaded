// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"unheaded/pkg/bff"
	"unheaded/pkg/webauthn"
	wt "unheaded/pkg/webauthn/webauthntest"
)

// Stevie's test case (ADR-157 "Test case"; S-KEY-GATE Phase 7), end to
// end: the real issuer over TLS on loopback, a real front built on pkg/bff,
// and every move made through the front's routes as a browser would. Key A
// stands in for the YubiKey 5 (user verification), key B for the YubiKey 4
// (touch only).
//
// [DECIDE] Step 125 put this in tests/e2e; the issuer is package main and
// the plan calls the enrol-code function directly, so it lives here.

const (
	kgRPID   = "demo.unheaded.test"
	kgOrigin = "https://demo.unheaded.test"
	kgFront  = "dashboard-backend"
)

type keyGate struct {
	t     *testing.T
	ts    *httptest.Server
	iss   *issuer
	front http.Handler
	f     *fixture
	state string
	a, b  *wt.Authenticator
	n     int // browsers made, for their addresses
}

func newKeyGate(t *testing.T, minKeys int) *keyGate {
	t.Helper()
	f := newFixture(t)
	h, err := hashPassword(mfaPassword, testParams)
	if err != nil {
		t.Fatal(err)
	}
	uf := usersFile{Users: []userRecord{
		{Username: "stevie", Hash: h, Roles: []string{"admin"}},
		{Username: "watcher", Hash: h, Roles: []string{"observer"}},
	}}
	raw, _ := json.Marshal(uf)
	if err := os.WriteFile(f.usersFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var handler http.Handler
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	ts.StartTLS()
	t.Cleanup(ts.Close)
	state := t.TempDir()
	iss, err := newIssuer(issuerConfig{
		IssuerURL: ts.URL, KeyFile: f.keyFile, UsersFile: f.usersFile,
		Audiences:  []string{"unheaded", kgFront},
		MFAMinKeys: minKeys,
		RP:         webauthn.RelyingParty{ID: kgRPID, Origins: []string{kgOrigin}},
		StateDir:   state,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler = iss.Handler()
	fr, err := bff.New(bff.Config{ServiceName: kgFront, IssuerURL: ts.URL, HTTPClient: ts.Client()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fr.Close)
	mux := http.NewServeMux()
	mux.Handle("/auth/", fr.Handler())
	a := wt.New(wt.ES256, kgRPID, kgOrigin)
	a.UV = true
	b := wt.New(wt.EdDSA, kgRPID, kgOrigin)
	setChangedBack(t, iss)
	return &keyGate{t: t, ts: ts, iss: iss, front: mux, f: f, state: state, a: a, b: b}
}

// browser is one browser: its cookies and its address. Each row of the
// table is its own browser at its own address, so the front's per-client
// failure budget (two per user in ten minutes) does not decide a row.
type browser struct {
	kg      *keyGate
	addr    string
	cookies map[string]*http.Cookie
}

func (kg *keyGate) browser() *browser {
	kg.n++
	return &browser{kg: kg, addr: fmt.Sprintf("198.51.100.%d:40000", kg.n), cookies: map[string]*http.Cookie{}}
}

func (br *browser) post(path string, body any) (int, map[string]any) {
	br.kg.t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(bff.HeaderRequestedWith, bff.RequestedWithValue)
	return br.send(req)
}

func (br *browser) get(path string) (int, map[string]any) {
	return br.send(httptest.NewRequest(http.MethodGet, path, nil))
}

func (br *browser) send(req *http.Request) (int, map[string]any) {
	req.RemoteAddr = br.addr
	for _, c := range br.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	br.kg.front.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 || c.Value == "" {
			delete(br.cookies, c.Name)
		} else {
			br.cookies[c.Name] = c
		}
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// touch is what navigator.credentials.get gives for key k over the
// options' challenge.
func touch(t *testing.T, k *wt.Authenticator, out map[string]any) map[string]string {
	t.Helper()
	cd, ad, sig := k.Assert(challengeOf(t, out))
	e := base64.RawURLEncoding.EncodeToString
	return map[string]string{"id": e(k.CredID), "client_data_json": e(cd), "authenticator_data": e(ad), "signature": e(sig)}
}

// login logs user in with the password and then the given keys' touches
// (none: the password alone). It returns the last status and body.
func (br *browser) login(user string, keys ...*wt.Authenticator) (int, map[string]any) {
	t := br.kg.t
	t.Helper()
	code, out := br.post("/auth/login", map[string]string{"username": user, "password": mfaPassword})
	if code != 200 || out["mfa_required"] != true || len(keys) == 0 {
		return code, out
	}
	var as []map[string]string
	for _, k := range keys {
		as = append(as, touch(t, k, out))
	}
	return br.post("/auth/mfa", map[string]any{"assertions": as})
}

// enrolKey enrols k through the front: begin (with code when not ""),
// the touch when asked, then finish.
func (br *browser) enrolKey(k *wt.Authenticator, name, code string, with *wt.Authenticator) (int, map[string]any) {
	t := br.kg.t
	t.Helper()
	begin := map[string]string{"password": mfaPassword}
	if code != "" {
		begin["code"] = code
	}
	st, out := br.post("/auth/keys/begin", begin)
	if st != 200 {
		return st, out
	}
	if out["touch_required"] == true {
		if with == nil {
			t.Fatalf("enrolling %s: a touch is asked and no key was given", name)
		}
		st, out = br.post("/auth/keys/touch", map[string]any{"password": mfaPassword, "assertions": []map[string]string{touch(t, with, out)}})
		if st != 200 {
			return st, out
		}
	}
	pk, _ := out["public_key"].(map[string]any)
	chal, _ := base64.RawURLEncoding.DecodeString(pk["challenge"].(string))
	cd, att := k.Register(chal)
	e := base64.RawURLEncoding.EncodeToString
	return br.post("/auth/keys/finish", map[string]string{"name": name, "client_data_json": e(cd), "attestation_object": e(att)})
}

func (kg *keyGate) hostCode(user string) string {
	kg.t.Helper()
	r := &mfaRig{f: kg.f, state: kg.state}
	return r.hostCode(kg.t, user)
}

func (kg *keyGate) reload() {
	kg.t.Helper()
	if err := kg.iss.ReloadUsers(); err != nil {
		kg.t.Fatal(err)
	}
	setChangedBack(kg.t, kg.iss) // a minute passes: this rig runs on the real clock
}

// enrolBoth enrols A with a host code, then B: with a touch of A when one
// key is enough, with a second host code while the account is below the
// floor (Step 128 [DECIDE]).
func (kg *keyGate) enrolBoth(minKeys int) {
	t := kg.t
	t.Helper()
	br := kg.browser()
	if st, out := br.login("stevie"); st != 200 || out["sub"] != "stevie" {
		t.Fatalf("enrol-only login: %d %v", st, out)
	}
	if roles, _ := br.me()["roles"].([]any); len(roles) != 0 {
		t.Fatalf("the enrol-only session holds roles %v", roles)
	}
	if st, out := br.enrolKey(kg.a, "yubikey-5", kg.hostCode("stevie"), nil); st != 200 {
		t.Fatalf("key A: %d %v", st, out)
	}
	kg.reload()
	var st int
	var out map[string]any
	if minKeys == 1 {
		br = kg.browser()
		if st, out = br.login("stevie", kg.a); st != 200 {
			t.Fatalf("login with A: %d %v", st, out)
		}
		st, out = br.enrolKey(kg.b, "yubikey-4", "", kg.a)
	} else {
		br = kg.browser()
		if st, out = br.login("stevie"); st != 200 {
			t.Fatalf("enrol-only login with one key of two: %d %v", st, out)
		}
		st, out = br.enrolKey(kg.b, "yubikey-4", kg.hostCode("stevie"), nil)
	}
	if st != 200 {
		t.Fatalf("key B: %d %v", st, out)
	}
	kg.reload()
}

func (br *browser) me() map[string]any {
	br.kg.t.Helper()
	_, out := br.get("/auth/me")
	return out
}

func amrOf(me map[string]any) string {
	var s []string
	l, _ := me["amr"].([]any)
	for _, v := range l {
		s = append(s, v.(string))
	}
	return strings.Join(s, ",")
}

func rolesOf(me map[string]any) string {
	var s []string
	l, _ := me["roles"].([]any)
	for _, v := range l {
		s = append(s, v.(string))
	}
	return strings.Join(s, ",")
}

func TestKeyGate(t *testing.T) {
	for _, minKeys := range []int{1, 2} {
		t.Run(map[int]string{1: "min_keys_1", 2: "min_keys_2"}[minKeys], func(t *testing.T) {
			kg := newKeyGate(t, minKeys)
			kg.enrolBoth(minKeys)

			loggedIn := func(name string, keys ...*wt.Authenticator) {
				t.Helper()
				br := kg.browser()
				if st, out := br.login("stevie", keys...); st != 200 {
					t.Fatalf("%s: %d %v", name, st, out)
				}
				me := br.me()
				if rolesOf(me) != "admin" || amrOf(me) != "pwd,hwk" {
					t.Fatalf("%s: session %v", name, me)
				}
			}
			refused := func(name string, keys ...*wt.Authenticator) {
				t.Helper()
				br := kg.browser()
				st, out := br.login("stevie", keys...)
				if len(keys) == 0 {
					// The password alone: no session, a key step asked.
					if st != 200 || out["mfa_required"] != true {
						t.Fatalf("%s: %d %v", name, st, out)
					}
				} else if st != 401 {
					t.Fatalf("%s: %d %v", name, st, out)
				}
				if me := br.me(); me["sub"] != nil {
					t.Fatalf("%s: a session %v", name, me)
				}
			}
			stranger := wt.New(wt.ES256, kgRPID, kgOrigin)

			refused("password alone")
			refused("password + an unenrolled key", stranger)
			if minKeys == 1 {
				loggedIn("password + A", kg.a)
				loggedIn("password + B", kg.b)
			} else {
				loggedIn("password + A + B", kg.a, kg.b)
				refused("password + A", kg.a)
				refused("password + A twice", kg.a, kg.a)
			}

			// A replayed assertion: the second login's challenge differs.
			br := kg.browser()
			_, out := br.post("/auth/login", map[string]string{"username": "stevie", "password": mfaPassword})
			first := []map[string]string{touch(t, kg.a, out)}
			if minKeys == 2 {
				first = append(first, touch(t, kg.b, out))
			}
			if st, _ := br.post("/auth/mfa", map[string]any{"assertions": first}); st != 200 {
				t.Fatalf("the replay's original: %d", st)
			}
			br = kg.browser()
			br.post("/auth/login", map[string]string{"username": "stevie", "password": mfaPassword})
			if st, _ := br.post("/auth/mfa", map[string]any{"assertions": first}); st != 401 {
				t.Fatalf("a replayed assertion: %d", st)
			}

			// A counter that went back.
			regressed := counterValue(t, "unheaded_auth_mfa_counter_regressed_total")
			kg.a.Count = 1
			keys := []*wt.Authenticator{kg.a}
			if minKeys == 2 {
				keys = append(keys, kg.b)
			}
			if st, _ := kg.browser().login("stevie", keys...); st != 401 {
				t.Fatalf("a counter that went back: %d", st)
			}
			if counterValue(t, "unheaded_auth_mfa_counter_regressed_total") != regressed+1 {
				t.Fatal("the regressed counter was not counted")
			}

			// An observer with no key logs in as before.
			br = kg.browser()
			if st, out := br.login("watcher"); st != 200 || out["mfa_required"] != nil {
				t.Fatalf("observer: %d %v", st, out)
			}
			if me := br.me(); rolesOf(me) != "observer" || amrOf(me) != "pwd" {
				t.Fatalf("observer session %v", me)
			}

			// mfa reset, then a login gives the enrol-only session.
			resets := mfaResets.Value()
			prev := readConfirmWord
			readConfirmWord = func() (string, error) { return "reset", nil }
			t.Cleanup(func() { readConfirmWord = prev })
			if code, _, errs := runKey(t, "mfa", "reset", "stevie", "--users-file", kg.f.usersFile, "--state-dir", kg.state); code != 0 {
				t.Fatal(errs)
			}
			kg.reload()
			if mfaResets.Value() != resets+1 {
				t.Fatal("the reset was not counted once")
			}
			br = kg.browser()
			if st, out := br.login("stevie"); st != 200 || out["mfa_required"] != nil {
				t.Fatalf("after the reset: %d %v", st, out)
			}
			if me := br.me(); rolesOf(me) != "" || amrOf(me) != "pwd" {
				t.Fatalf("after the reset the session is %v", me)
			}
		})
	}
}
