// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/bff/sessions"
	"unheaded/pkg/httputil"
)

// The tables a stranger can add to are bounded, refuse when full, and free
// their places when the time of what they hold is over.

type ticking struct{ t time.Time }

func (c *ticking) now() time.Time { return c.t }

func tableBFF(c *ticking) *BFF {
	return &BFF{
		cfg:      Config{ServiceName: "tyrin"},
		now:      c.now,
		limits:   map[string]*window{},
		failures: newLoginFailures(c.now, 2, 6),
		store:    NewMemStore(0, c.now),
	}
}

func TestLoginRate_Bounds(t *testing.T) {
	c := &ticking{time.Unix(1_800_000_000, 0)}
	b := tableBFF(c)
	for range LoginAttemptsPerMinute {
		if !b.allowLogin("a", "u") {
			t.Fatal("refused inside the rate")
		}
	}
	c.t = c.t.Add(time.Minute - time.Second)
	if b.allowLogin("a", "u") {
		t.Error("the rate was given back before the minute was over")
	}
	c.t = c.t.Add(time.Second)
	if !b.allowLogin("a", "u") {
		t.Error("the rate was not given back after the minute")
	}

	b.limits = map[string]*window{}
	for i := range maxLimiterKeys {
		b.limits[fmt.Sprint("x", i)] = &window{start: c.t}
	}
	if b.allowLogin("new", "u") || len(b.limits) != maxLimiterKeys {
		t.Errorf("a full table: a new client let in, %d keys", len(b.limits))
	}
	if b.sess = (&serverSessions{missBudget: 1}); !b.missBudgetSpent("new") {
		t.Error("a full table: a miss that cannot be counted is let through")
	}
	b.sess = nil
	b.failures.charge("a", "u")
	c.t = c.t.Add(LoginFailureWindow)
	b.Evict(context.Background())
	if len(b.limits) != 0 || len(b.failures.fail) != 0 {
		t.Errorf("Evict left %d stale windows and %d stale charges", len(b.limits), len(b.failures.fail))
	}
}

func TestLoginFailures_BoundAndWait(t *testing.T) {
	c := &ticking{time.Unix(1_800_000_000, 0)}
	l := newLoginFailures(c.now, 2, 6)
	l.charge("a", "u")
	c.t = c.t.Add(time.Minute)
	l.charge("a", "u")
	wait, ok := l.charge("a", "u")
	if ok || wait != LoginFailureWindow-time.Minute {
		t.Fatalf("a spent budget: %v, %v; want the first charge's end", wait, ok)
	}
	c.t = c.t.Add(wait - time.Second)
	if _, ok := l.charge("a", "u"); ok {
		t.Error("let in a second before the wait it named")
	}
	c.t = c.t.Add(time.Second)
	if _, ok := l.charge("a", "u"); !ok {
		t.Error("refused after the wait it named")
	}

	l = newLoginFailures(c.now, 2, 6)
	for i := range maxLimiterKeys {
		l.fail[fmt.Sprint("x", i)] = []time.Time{c.t}
	}
	if _, ok := l.charge("new", "u"); ok || len(l.fail) != maxLimiterKeys {
		t.Errorf("a full table: a new client let in, %d keys", len(l.fail))
	}
	c.t = c.t.Add(LoginFailureWindow)
	l.evict()
	if len(l.fail) != 0 {
		t.Errorf("%d charges left past their window", len(l.fail))
	}
}

func TestPendingAndLoginStates_Bound(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	p := newPendingTable()
	for range maxPending {
		if _, err := p.put(pending{kind: pendingLogin, expires: now}, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.put(pending{}, now); err == nil {
		t.Errorf("more than %d half-done logins", maxPending)
	}
	if _, err := p.put(pending{expires: now.Add(time.Hour)}, now.Add(time.Second)); err != nil || len(p.m) != 1 {
		t.Errorf("after they ran out: %v, %d held", err, len(p.m))
	}

	ls := newLoginStates()
	for i := range maxLoginStates {
		if !ls.put(fmt.Sprint(i), loginState{client: fmt.Sprint(i), expires: now}, now) {
			t.Fatalf("login state %d refused", i)
		}
		if i == 99 { // every put walks the table: fill the rest by hand
			for j := i + 1; j < maxLoginStates; j++ {
				ls.m[handleKey(fmt.Sprint(j))] = loginState{client: fmt.Sprint(j), expires: now}
			}
			break
		}
	}
	if ls.put("new", loginState{client: "new", expires: now}, now) {
		t.Errorf("more than %d logins in progress", maxLoginStates)
	}
	// A client's own expired logins do not count against it.
	later := now.Add(time.Second)
	for i := range maxLoginStatesPerClient {
		ls.m[fmt.Sprint("mine", i)] = loginState{client: "a", expires: now}
	}
	if !ls.put("new", loginState{client: "a", expires: later}, later) || len(ls.m) != 1 {
		t.Errorf("after they ran out: refused, or %d held", len(ls.m))
	}
}

// Dropping a live session's factors turns a key login into a password one, so
// at its bound the table lets go of ended sessions first, then of the oldest.
func TestFactorTable_AtItsBoundTheEndedGoFirstThenTheOldest(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var f factorTable
	add := func(k string, since, ends time.Time) {
		f.set(k, sessionFactors{amr: []string{"pwd", "hwk"}, since: since, ends: ends})
	}
	held := func(k string) bool { return f.get(k, time.Time{}).amr != nil }
	for i := range maxLimiterKeys - 2 {
		add(fmt.Sprint(i), now.Add(time.Duration(i)*time.Millisecond), now.Add(time.Hour))
	}
	add("ended", now.Add(time.Minute), now.Add(2*time.Minute))
	add("used", now.Add(time.Minute), now.Add(2*time.Minute))
	f.get("used", now.Add(time.Hour)) // used since: it ends later
	now = now.Add(2 * time.Minute)
	add("new", now, now.Add(time.Hour))
	if held("ended") || !held("0") || !held("used") || !held("new") || len(f.m) != maxLimiterKeys {
		t.Fatalf("a full table with one ended session: ended %v, oldest %v, used %v, new %v, %d held", held("ended"), held("0"), held("used"), held("new"), len(f.m))
	}
	add("new", now, now.Add(time.Hour)) // held already: nobody has to go
	if !held("0") {
		t.Fatal("the oldest went for a session that has its place")
	}
	add("newer", now, now.Add(time.Hour))
	if held("0") || !held("1") || !held("newer") || len(f.m) != maxLimiterKeys {
		t.Fatalf("a full table of live sessions: oldest %v, next %v, new %v, %d held", held("0"), held("1"), held("newer"), len(f.m))
	}
}

type closing struct {
	sessions.Store
	closed int
}

func (c *closing) Close() error { c.closed++; return nil }

func (c *closing) Sweep(context.Context, time.Time, int) (int, error) { return 0, nil }

func TestServerSessions_EvictForgetsAndCloseClosesWhatItOpened(t *testing.T) {
	c := &ticking{time.Unix(1_800_000_000, 0)}
	b := tableBFF(c)
	st := &closing{}
	b.sess = &serverSessions{store: st, known: &knownSessions{m: map[string]time.Time{"k": c.t}, ttl: time.Minute}}
	b.factors.set("ended", sessionFactors{ends: c.t.Add(time.Minute)})
	b.factors.set("live", sessionFactors{ends: c.t.Add(time.Hour)})
	c.t = c.t.Add(time.Minute)
	b.Evict(context.Background())
	if len(b.sess.known.m) != 0 {
		t.Error("Evict kept a session id past its time")
	}
	if _, live := b.factors.m["live"]; !live || len(b.factors.m) != 1 {
		t.Errorf("Evict: live session's factors held %v, %d held", live, len(b.factors.m))
	}
	b.sess.close()
	if st.closed != 0 {
		t.Error("a store it was given was closed")
	}
	b.sess.owned = true
	if b.sess.close(); st.closed != 1 {
		t.Error("a store it opened was not closed")
	}
}

// A session that ends leaves no factors behind, however it ended.
func TestServerSessions_AnEndedSessionsFactorsGo(t *testing.T) {
	for _, end := range []string{"logout", "revoked", "swept", "idle", "login again"} {
		c := &ticking{time.Unix(1_800_000_000, 0)}
		b := tableBFF(c)
		mem := sessions.NewMem()
		b.sess = &serverSessions{store: mem.Front("tyrin"), known: &knownSessions{m: map[string]time.Time{}, ttl: time.Minute},
			idle: time.Hour, maxAge: 2 * time.Hour, touchEvery: time.Minute, maxLive: 10, maxPerUser: 10, missBudget: 10}
		b.cfg.CookieName = "s"
		login := func(ck *http.Cookie) *http.Cookie {
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			if ck != nil {
				r.AddCookie(ck)
			}
			rec := httptest.NewRecorder()
			b.loginServerSide(rec, r, &auth.Identity{Subject: "u", Extra: map[string]string{"amr": "pwd,hwk"}}, httputil.Addr{Peer: "a", Client: "a", Unit: "a"}, false)
			if rec.Code != http.StatusOK || len(rec.Result().Cookies()) != 1 {
				t.Fatalf("login: %d %s", rec.Code, rec.Body)
			}
			return rec.Result().Cookies()[0]
		}
		ck := login(nil)
		key := storeKey(ck.Value)
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(ck)
		if id, _, err := b.authenticateServerSide(r); err != nil || id.Extra["amr"] != "pwd,hwk" {
			t.Fatalf("the live session: %v, %v", id, err)
		}
		switch end {
		case "logout":
			if err := b.logoutServerSide(r); err != nil {
				t.Fatal(err)
			}
		case "login again":
			login(ck)
		case "revoked":
			if _, err := mem.Revoke(t.Context(), key, c.t, sessions.CLIActor("t")); err != nil {
				t.Fatal(err)
			}
		case "swept":
			b.sess.store = sessions.NewMem().Front("tyrin")
		case "idle":
			c.t = c.t.Add(time.Hour)
		}
		if end != "logout" && end != "login again" {
			if _, _, err := b.authenticateServerSide(r); err == nil {
				t.Fatalf("%s: still a session", end)
			}
		}
		if _, held := b.factors.m[key]; held {
			t.Errorf("%s: the ended session's factors are held", end)
		}
	}
}
