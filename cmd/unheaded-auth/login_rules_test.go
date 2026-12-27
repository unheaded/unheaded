// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// Rules of the login steps that nothing held: each of these passed over when
// its check was taken out of the code.

func TestOneIPv6HostIsOneSource(t *testing.T) {
	for a, b := range map[string]string{
		"2001:db8:0:1::1":  "2001:db8:0:1:ffff:1:2:3",
		"192.0.2.1":        "::ffff:192.0.2.1",
		"not an address/x": "not an address/x",
	} {
		if sourceUnit(a) != sourceUnit(b) {
			t.Errorf("%s and %s are two sources: %s, %s", a, b, sourceUnit(a), sourceUnit(b))
		}
	}
	for a, b := range map[string]string{"2001:db8:0:1::1": "2001:db8:0:2::1", "192.0.2.1": "192.0.2.2"} {
		if sourceUnit(a) == sourceUnit(b) {
			t.Errorf("%s and %s are one source: %s", a, b, sourceUnit(a))
		}
	}
}

// A sign-in nobody finished gives its place back when it has expired.
func TestAnExpiredSignInHoldsNoPlace(t *testing.T) {
	a, now := newAuthRequests(), time.Unix(1_800_000_000, 0)
	for range maxAuthReqsPerSource {
		if _, _, err := a.open(authReq{src: "192.0.2.1"}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := a.open(authReq{src: "192.0.2.1"}, now); err == nil {
		t.Fatal("one more than the bound was opened")
	}
	if _, _, err := a.open(authReq{src: "192.0.2.1"}, now.Add(authReqTTL+time.Second)); err != nil {
		t.Fatalf("after the others expired: %v", err)
	}
	if len(a.m) != 1 {
		t.Errorf("%d requests kept, want the open one", len(a.m))
	}
}

// Codes, tickets and key checks are kept in tables of a fixed size: what has
// expired goes first, and past the size the oldest code or ticket does. A key
// check for a service is refused instead.
func TestTheLoginTablesAreBounded(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	at := func(i int) time.Time { return now.Add(time.Second + time.Duration(i)*time.Microsecond) }

	c := newCodes()
	for i := range maxCodes {
		c.m[fmt.Sprint(i)] = &codeGrant{expires: at(i)}
	}
	if _, err := c.issue(codeGrant{}, now); err != nil {
		t.Fatal(err)
	}
	if len(c.m) != maxCodes || c.m["0"] != nil || c.m["1"] == nil {
		t.Errorf("codes: %d held (bound %d), the oldest there: %v, the next: %v", len(c.m), maxCodes, c.m["0"] != nil, c.m["1"] != nil)
	}
	if _, err := c.issue(codeGrant{}, now.Add(time.Minute-time.Second)); err != nil || len(c.m) != 2 {
		t.Errorf("codes after the rest expired: %d, %v; want 2", len(c.m), err)
	}

	ts := newTickets()
	for i := range maxTickets {
		ts.m[fmt.Sprint(i)] = &ticket{expires: at(i)}
	}
	if _, _, err := ts.issue("u", "", "", now); err != nil {
		t.Fatal(err)
	}
	if len(ts.m) != maxTickets || ts.m["0"] != nil || ts.m["1"] == nil {
		t.Errorf("tickets: %d held (bound %d), the oldest there: %v, the next: %v", len(ts.m), maxTickets, ts.m["0"] != nil, ts.m["1"] != nil)
	}
	if _, _, err := ts.issue("u", "", "", now.Add(3*time.Second)); err != nil || len(ts.m) != 2 {
		t.Errorf("tickets after the rest expired: %d, %v; want 2", len(ts.m), err)
	}

	o := newOpenAsserts()
	for i := range maxAsserts {
		o.m[fmt.Sprint(i)] = assertOpen{expires: at(i)}
	}
	if err := o.open([]byte("one more"), assertOpen{}, now); err != errAssertsFull {
		t.Errorf("a key check past the bound: %v", err)
	}
	if err := o.open([]byte("later"), assertOpen{expires: now.Add(time.Hour)}, now.Add(3*time.Second)); err != nil || len(o.m) != 1 {
		t.Errorf("key checks after the rest expired: %d, %v; want 1", len(o.m), err)
	}
}

func TestAFullKeyCheckTableAnswers503(t *testing.T) {
	r, f := newAssertRig(t, "zhen-agentd")
	for i := range maxAsserts {
		r.iss.asserts.m[fmt.Sprint(i)] = assertOpen{expires: r.clock.Now().Add(time.Minute)}
	}
	_, c := newChallenge(t)
	if code, _ := r.postAuth(t, "/mfa/assert/begin", f.Bearer("zhen-agentd", serviceName), map[string]any{"user": "boss", "challenge": c, "auth_time": r.clock.Now().Unix()}); code != http.StatusServiceUnavailable {
		t.Errorf("%d, want 503", code)
	}
}

// A key check belongs to the caller and the user it was begun for, though
// another caller may ask too and another user has a key of their own.
func TestAKeyCheckIsItsCallersAndItsUsers(t *testing.T) {
	r, f := newAssertRig(t, "zhen-agentd", "dashboard-backend")
	uf, err := readUsersFile(r.f.usersFile)
	if err != nil {
		t.Fatal(err)
	}
	for i := range uf.Users { // dev holds k2, boss k1
		switch uf.Users[i].Username {
		case "boss":
			uf.Users[i].WebAuthn = []keyRecord{keyRecordFor(r.k1, "k1")}
		case "dev":
			uf.Users[i].WebAuthn = []keyRecord{keyRecordFor(r.k2, "k2")}
		}
	}
	if err := writeUsersFile(r.f.usersFile, uf); err != nil {
		t.Fatal(err)
	}
	if err := r.iss.ReloadUsers(); err != nil {
		t.Fatal(err)
	}
	setChangedBack(t, r.iss)
	for name, tc := range map[string]struct {
		caller, user string
		want         int
	}{
		"its own":        {"zhen-agentd", "boss", 200},
		"another caller": {"dashboard-backend", "boss", 401},
		"another user":   {"zhen-agentd", "dev", 401},
	} {
		chal, c := newChallenge(t)
		if code, out := r.postAuth(t, "/mfa/assert/begin", f.Bearer("zhen-agentd", serviceName), map[string]any{"user": "boss", "challenge": c, "auth_time": r.clock.Now().Unix()}); code != 200 {
			t.Fatalf("%s: begin %d %v", name, code, out)
		}
		key := r.k1
		if tc.user == "dev" {
			key = r.k2
		}
		if code, _ := r.postAuth(t, "/mfa/assert/verify", f.Bearer(tc.caller, serviceName), map[string]any{"user": tc.user, "challenge": c, "assertion": assertionOf(key, chal)}); code != tc.want {
			t.Errorf("%s: %d, want %d", name, code, tc.want)
		}
	}
}

// Tickets collected before a lockout do not buy tries during it.
func TestALockedPairsOpenTicketIsRefused(t *testing.T) {
	r := newMFARig(t, func(c *issuerConfig) { c.Lockout = lockoutLimits{PerPair: 3, PerSource: 100, Window: time.Hour} })
	var outs []map[string]any
	for range 4 {
		code, out := r.first(t, "boss")
		if code != 200 {
			t.Fatalf("first step: %d %v", code, out)
		}
		outs = append(outs, out)
	}
	for _, out := range outs[:3] {
		if code, _ := r.second(t, out["ticket"].(string), assertionOf(r.k1, []byte("wrong challenge"))); code != 401 {
			t.Fatalf("a wrong key step: %d", code)
		}
	}
	if code, out := r.second(t, outs[3]["ticket"].(string), assertionOf(r.k1, challengeOf(t, outs[3]))); code != http.StatusTooManyRequests {
		t.Errorf("a fourth try while locked: %d %v, want 429", code, out)
	}
}

// A user who lost the roles that ask for a key between the two steps does
// not finish the login that was begun with them.
func TestAKeyStepForAUserWhoNeedsNoneIsRefused(t *testing.T) {
	r := newMFARig(t, nil)
	_, out := r.first(t, "boss")
	uf, err := readUsersFile(r.f.usersFile)
	if err != nil {
		t.Fatal(err)
	}
	for i := range uf.Users {
		if uf.Users[i].Username == "boss" {
			uf.Users[i].Roles = []string{"viewer"}
		}
	}
	if err := writeUsersFile(r.f.usersFile, uf); err != nil {
		t.Fatal(err)
	}
	if err := r.iss.ReloadUsers(); err != nil {
		t.Fatal(err)
	}
	if code, got := r.second(t, out["ticket"].(string), assertionOf(r.k1, challengeOf(t, out))); code != 401 {
		t.Errorf("%d %v, want 401", code, got)
	}
}

// Two posts of one sign-in form at the same moment give one code: the
// request is looked up before the password is checked and spent after.
func TestARequestSpentMeanwhileGivesNoCode(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	id, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "st", newPKCE(t)))
	ar, ok := r.iss.authReqs.check(id, csrf, r.clock.Now())
	if !ok {
		t.Fatal("the open request is not found")
	}
	for i, want := range []bool{true, false} {
		to, err := r.iss.finishAuthorize(id, ar, user{name: "dev"}, []string{"operator"}, []string{"pwd"}, nil, r.clock.Now(), "192.0.2.1")
		if (err == nil) != want {
			t.Errorf("finish %d: %q, %v", i+1, to, err)
		}
	}
	if n := len(r.iss.codes.m); n != 1 {
		t.Errorf("%d codes for one request", n)
	}
}

func TestTooManyOpenSignInsAnswers429(t *testing.T) {
	r := newCodeRig(t, nil)
	c, u := codeBrowser(t), r.ts.URL+"/authorize?"+authzQuery("dashboard-backend", dashCB, "st", newPKCE(t)).Encode()
	for range maxAuthReqsPerSource {
		if p := get(t, c, u); p.status != 200 {
			t.Fatalf("%d: %s", p.status, p.body)
		}
	}
	if p := get(t, c, u); p.status != http.StatusTooManyRequests || p.header.Get("Retry-After") == "" {
		t.Errorf("%d, Retry-After %q; want 429 and a time", p.status, p.header.Get("Retry-After"))
	}
}

// The state goes back to the client as it came: only what a client makes one
// of, visible ASCII, is taken.
func TestAStateWithControlCharactersIsRefused(t *testing.T) {
	r := newCodeRig(t, nil)
	for _, state := range []string{"a b", "a\r\nb", "a\x00", "é", "a\x7f"} {
		if p := get(t, codeBrowser(t), r.ts.URL+"/authorize?"+authzQuery("dashboard-backend", dashCB, state, newPKCE(t)).Encode()); p.status != http.StatusBadRequest {
			t.Errorf("state %q: %d, want 400", state, p.status)
		}
	}
}

// A verifier of the wrong length is refused even where it matches the
// challenge: RFC 7636's 43 is what makes one unguessable.
func TestAVerifierOfTheWrongLengthIsRefused(t *testing.T) {
	r := newCodeRig(t, nil)
	front := r.fx.Bearer("dashboard-backend", serviceName)
	for n, want := range map[int]int{42: 400, 43: 200, 128: 200, 129: 400} {
		v := strings.Repeat("v", n)
		sum := sha256.Sum256([]byte(v))
		c := codeBrowser(t)
		id, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "st", pkce{v, base64.RawURLEncoding.EncodeToString(sum[:])}))
		code := codeFrom(t, r.password(t, c, id, csrf, "dev", mfaPassword), dashCB, "st")
		if got, out := r.token(t, front, code, dashCB, v); got != want {
			t.Errorf("a verifier of %d: %d %v, want %d", n, got, out, want)
		}
	}
}

// A parameter given twice is refused at /token (RFC 6749 section 3.2): which
// of the two was checked is nobody's guess.
func TestATokenParameterGivenTwiceIsRefused(t *testing.T) {
	r := newCodeRig(t, nil)
	front := r.fx.Bearer("dashboard-backend", serviceName)
	for _, k := range []string{"grant_type", "code", "redirect_uri", "code_verifier"} {
		code, p := r.loginCode(t)
		f := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {dashCB}, "code_verifier": {p.verifier}}
		f[k] = append(f[k], "other")
		if got := postForm(t, r.ts.URL+"/token", front, f); got.StatusCode != http.StatusBadRequest {
			t.Errorf("%s twice: %d, want 400", k, got.StatusCode)
		}
	}
	if got := postForm(t, r.ts.URL+"/token", "", url.Values{}); got.StatusCode != 401 || got.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("no caller: %d, WWW-Authenticate %q", got.StatusCode, got.Header.Get("WWW-Authenticate"))
	}
}

// The key steps take one JSON object sent as JSON, which another site's form
// cannot send, with at most maxAssertions signatures to check.
func TestTheKeyStepsTakeOneJSONObject(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	id, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "st", newPKCE(t)))
	pg := r.password(t, c, id, csrf, "boss", mfaPassword)
	if pg.status != 200 {
		t.Fatalf("password: %d", pg.status)
	}
	many := slices.Repeat([]assertionJSON{{}}, maxAssertions+1)
	body := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	for path, good := range map[string]func(as []assertionJSON) string{
		"/login/mfa": func(as []assertionJSON) string { return body(mfaRequest{Ticket: "t", Assertions: as}) },
		"/authorize/mfa": func(as []assertionJSON) string {
			return body(pageMFARequest{Req: id, CSRF: csrf, Ticket: "t", Assertions: as})
		},
	} {
		one := good([]assertionJSON{{}})
		for name, tc := range map[string]struct {
			ctype, body string
			want        int
		}{
			"as it is sent":       {"application/json", one, 401}, // no such ticket
			"as a form":           {"text/plain", one, 400},
			"two objects":         {"application/json", one + one, 400},
			"too many signatures": {"application/json", good(many), 400},
			"no signature":        {"application/json", good([]assertionJSON{}), 400},
		} {
			resp, err := c.Post(r.ts.URL+path, tc.ctype, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Errorf("%s, %s: %d, want %d", path, name, resp.StatusCode, tc.want)
			}
		}
	}
}

// The page holds a name and a password to the lengths POST /login does.
func TestThePageHoldsTheLengths(t *testing.T) {
	r := newCodeRig(t, nil)
	c := codeBrowser(t)
	id, csrf := r.start(t, c, authzQuery("dashboard-backend", dashCB, "st", newPKCE(t)))
	for name, up := range map[string][2]string{
		"a long name": {strings.Repeat("u", maxUsernameLen+1), "x"}, "a long password": {"dev", strings.Repeat("p", maxPasswordLen+1)},
		"no name": {"", "x"}, "no password": {"dev", ""},
	} {
		if p := r.password(t, c, id, csrf, up[0], up[1]); p.status != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, p.status)
		}
	}
}

// A stranger's verify is refused before the check is looked for, so it
// cannot spend one.
func TestAStrangerCannotSpendAKeyCheck(t *testing.T) {
	r, f := newAssertRig(t, "zhen-agentd")
	agentd := f.Bearer("zhen-agentd", serviceName)
	chal, c := newChallenge(t)
	if code, out := r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "boss", "challenge": c, "auth_time": r.clock.Now().Unix()}); code != 200 {
		t.Fatalf("begin: %d %v", code, out)
	}
	verify := map[string]any{"user": "boss", "challenge": c, "assertion": assertionOf(r.k1, chal)}
	for name, tc := range map[string]struct {
		authz string
		want  int
	}{
		"no token": {"", 401}, "a stranger's": {f.StrangerBearer("zhen-agentd", serviceName), 401},
		"not a verifier": {f.Bearer("dashboard-backend", serviceName), 403},
	} {
		if code, _ := r.postAuth(t, "/mfa/assert/verify", tc.authz, verify); code != tc.want {
			t.Errorf("%s: %d, want %d", name, code, tc.want)
		}
	}
	if code, out := r.postAuth(t, "/mfa/assert/verify", agentd, verify); code != 200 {
		t.Errorf("its own verify afterwards: %d %v", code, out)
	}
}

// Wrong touches for a service count as wrong logins do.
func TestKeyChecksLockOut(t *testing.T) {
	r, f := newAssertRig(t, "zhen-agentd")
	r.iss.lock.limits = lockoutLimits{PerPair: 3, PerSource: 100, Window: time.Hour}
	agentd := f.Bearer("zhen-agentd", serviceName)
	touch := func(right bool) int {
		chal, c := newChallenge(t)
		if code, out := r.postAuth(t, "/mfa/assert/begin", agentd, map[string]any{"user": "boss", "challenge": c, "auth_time": r.clock.Now().Unix()}); code != 200 {
			t.Fatalf("begin: %d %v", code, out)
		}
		if !right {
			chal = []byte("another challenge")
		}
		code, _ := r.postAuth(t, "/mfa/assert/verify", agentd, map[string]any{"user": "boss", "challenge": c, "assertion": assertionOf(r.k1, chal)})
		return code
	}
	for i := range 3 {
		if code := touch(false); code != 401 {
			t.Fatalf("wrong touch %d: %d", i+1, code)
		}
	}
	if code := touch(true); code != http.StatusTooManyRequests {
		t.Errorf("a fourth: %d, want 429", code)
	}
}

// Who holds a user's token cannot use the enrolment to guess the password.
func TestEnrolmentTriesLockOut(t *testing.T) {
	r := newMFARig(t, func(c *issuerConfig) { c.Lockout = lockoutLimits{PerPair: 3, PerSource: 100, Window: time.Hour} })
	tok := "Bearer " + r.tokenOf(t, "dev")
	for i := range 3 {
		if code, _ := r.postAuth(t, "/mfa/enrol/begin", tok, map[string]any{"password": "wrong"}); code != 401 {
			t.Fatalf("wrong password %d: %d", i+1, code)
		}
	}
	if code, _ := r.postAuth(t, "/mfa/enrol/begin", tok, map[string]any{"password": mfaPassword}); code != http.StatusTooManyRequests {
		t.Errorf("a fourth: %d, want 429", code)
	}
	if code, _ := r.first(t, "dev"); code != http.StatusTooManyRequests {
		t.Errorf("the login after it: %d, want 429: both count on one pair", code)
	}
}

func TestOpenEnrolmentsAndSeenLogoutsAreBounded(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	e := newEnrolments()
	for i := range maxEnrolOpen {
		e.m[fmt.Sprint(i)] = enrolOpen{user: fmt.Sprint(i), expires: now.Add(time.Second)}
	}
	if _, _, err := e.open("one more", "", now); err == nil {
		t.Error("an enrolment past the bound was opened")
	}
	if _, _, err := e.open("later", "", now.Add(2*time.Second)); err != nil || len(e.m) != 1 {
		t.Errorf("enrolments after the rest expired: %d, %v; want 1", len(e.m), err)
	}

	s := &seenJTIs{m: map[string]time.Time{}}
	for i := range maxLogoutJTIs {
		s.m[fmt.Sprint(i)] = now.Add(time.Duration(i) * time.Microsecond)
	}
	if !s.first("one more", now.Add(time.Second)) || len(s.m) != maxLogoutJTIs || !s.m["0"].IsZero() || s.m["1"].IsZero() {
		t.Errorf("%d logouts remembered (bound %d); the oldest must be the one to go", len(s.m), maxLogoutJTIs)
	}
	if !s.first("later", now.Add(logoutJTIWindow+2*time.Second)) || len(s.m) != 1 {
		t.Errorf("%d logouts remembered after the window, want 1", len(s.m))
	}
}

// What the start refuses in the key settings: an origin that is not a plain
// https one would let another page's touch in.
func TestStartRefusesBadKeySettings(t *testing.T) {
	f := newFixture(t)
	for name, mod := range map[string]func(*issuerConfig){
		"an http origin":        func(c *issuerConfig) { c.RP.Origins = []string{"http://" + mfaRPID} },
		"an origin with a path": func(c *issuerConfig) { c.RP.Origins = []string{mfaOrigin + "/x"} },
		"a user in the origin":  func(c *issuerConfig) { c.RP.Origins = []string{"https://a@" + mfaRPID} },
		"another site's origin": func(c *issuerConfig) { c.RP.Origins = []string{"https://evil" + mfaRPID} },
		"no key asked for":      func(c *issuerConfig) { c.MFAMinKeys = -1 },
		"more keys than can be": func(c *issuerConfig) { c.MFAMinKeys = maxKeysPerUser + 1 },
	} {
		cfg := issuerConfig{IssuerURL: "https://auth.example", KeyFile: f.keyFile, UsersFile: f.usersFile, StateDir: t.TempDir()}
		cfg.RP.ID, cfg.RP.Origins = mfaRPID, []string{mfaOrigin}
		if _, err := newIssuer(cfg); err != nil {
			t.Fatalf("the settings before the change: %v", err)
		}
		mod(&cfg)
		if _, err := newIssuer(cfg); err == nil {
			t.Errorf("%s: started", name)
		}
	}
}
