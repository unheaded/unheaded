// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ops

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/agentd"
	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/listen"
)

// daemon holds one call for each person, as zhen-agentd does: the token is
// good once, and only for the person whose call it was. It knows a person by
// the token the front made for them.
type daemon struct {
	people map[string]string // the bearer: the person
	held   map[string]string // the pending token: the person
	calls  int
}

func (d *daemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.calls++
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	who := d.people[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if r.URL.Path != "/api/v1/agent/confirm" || len(body) != 1 || who == "" || d.held[body["token"]] != who {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"status":"denied","reason":"confirmation refused"}`)
		return
	}
	delete(d.held, body["token"])
	_, _ = io.WriteString(w, `{"status":"ok","result":{"ran":true}}`)
}

// redeem sends body to the route as the page would, through the gate, with
// user logged in at the front.
func redeem(t *testing.T, base, user, roles, body string, log io.Writer) *httptest.ResponseRecorder {
	t.Helper()
	c, err := agentd.New(agentd.Config{BaseURL: base, Transport: &http.Transport{}, MaxCalls: 4, MaxCallsPerPerson: 1,
		Limits: agentd.Limits{Runbook: 10 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	return redeemWith(t, c, user, roles, body, log)
}

func redeemWith(t *testing.T, c *agentd.Client, user, roles, body string, log io.Writer) *httptest.ResponseRecorder {
	t.Helper()
	h, err := gate.New(gate.Config{Identify: front.Person, Handlers: map[string]http.Handler{
		"POST /api/v1/agent/confirm": Confirm(c, zerolog.New(log)),
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/agent/confirm", strings.NewReader(body))
	for k, v := range map[string]string{
		"Origin": "https://localhost", "Sec-Fetch-Site": "same-origin", "Cookie": "zhen_csrf=t", "X-Zhen-CSRF": "t", "Content-Type": "application/json",
	} {
		r.Header.Set(k, v)
	}
	if user != "" {
		r.Header.Set(front.HeaderUser, user)
		r.Header.Set(front.HeaderRoles, roles)
		r.Header.Set(front.HeaderAct, "act."+user)
	}
	r = r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func world(t *testing.T) (*daemon, string) {
	t.Helper()
	d := &daemon{
		people: map[string]string{"act.stevie": "stevie", "act.olga": "olga"},
		held:   map[string]string{"pend-1": "stevie"},
	}
	srv := httptest.NewServer(d)
	t.Cleanup(srv.Close)
	return d, srv.URL
}

func answer(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("%d %q: %v", w.Code, w.Body, err)
	}
	return got
}

func TestAHeldCallIsRedeemedByThePersonItIsBoundTo(t *testing.T) {
	d, base := world(t)
	const body = `{"token":" pend-1 "}`
	// Another operator is refused, and the daemon's word reaches the page.
	w := redeem(t, base, "olga", "admin,operator", body, io.Discard)
	if w.Code != http.StatusForbidden || answer(t, w)["status"] != "denied" {
		t.Errorf("another person: %d %s", w.Code, w.Body)
	}
	w = redeem(t, base, "stevie", "operator", body, io.Discard)
	if w.Code != http.StatusOK || answer(t, w)["status"] != "ok" || !strings.Contains(w.Body.String(), `"result":{"ran":true}`) {
		t.Errorf("the person: %d %s", w.Code, w.Body)
	}
	if w = redeem(t, base, "stevie", "operator", body, io.Discard); w.Code != http.StatusForbidden {
		t.Errorf("a second time: %d", w.Code)
	}
	if d.calls != 3 {
		t.Errorf("%d calls", d.calls)
	}
}

func TestWhoMayNotRedeem(t *testing.T) {
	d, base := world(t)
	for name, c := range map[string]struct {
		user, roles string
		code        int
	}{
		"a stranger": {"", "", http.StatusUnauthorized},
		"a viewer":   {"stevie", "viewer", http.StatusForbidden},
		"no role":    {"stevie", "", http.StatusForbidden},
	} {
		if w := redeem(t, base, c.user, c.roles, `{"token":"pend-1"}`, io.Discard); w.Code != c.code {
			t.Errorf("%s: %d, want %d", name, w.Code, c.code)
		}
	}
	if d.calls != 0 {
		t.Errorf("the daemon was called %d times", d.calls)
	}
}

func TestARedeemNeedsAToken(t *testing.T) {
	d, base := world(t)
	for _, body := range []string{``, `{}`, `{"token":""}`, `{"token":"  "}`, `{"token":7}`, `{"token":null}`, `{"token":["pend-1"]}`, `["pend-1"]`, `null`, `{"token":"pend-1"`} {
		w := redeem(t, base, "stevie", "operator", body, io.Discard)
		if w.Code != http.StatusBadRequest || answer(t, w)["error"] != "missing required field: token" || answer(t, w)["status"] != "error" {
			t.Errorf("%q: %d %s", body, w.Code, w.Body)
		}
	}
	if w := redeem(t, base, "stevie", "operator", `{"token":"`+strings.Repeat("a", maxConfirmBody)+`"}`, io.Discard); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over the cap: %d", w.Code)
	}
	if d.calls != 0 {
		t.Errorf("the daemon was called %d times", d.calls)
	}
}

func TestADaemonThatIsAwayIsSaidInAFixedWord(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>secret detail") }))
	defer bad.Close()
	noHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_, _ = io.WriteString(c, "HTTP/1.1 canary-garbage\r\n\r\n")
			_ = c.Close()
		}
	}))
	defer noHTTP.Close()
	for base, want := range map[string]struct {
		code int
		word string
	}{
		// The setting's path can hold a secret, and so can what is no HTTP.
		"http://127.0.0.1:1/canary-path": {http.StatusServiceUnavailable, "zhen-agentd unreachable"},
		noHTTP.URL:                       {http.StatusServiceUnavailable, "zhen-agentd unreachable"},
		"http://10.0.0.9:1":              {http.StatusServiceUnavailable, "zhen-agentd unreachable"}, // refused: the token would cross in the clear
		bad.URL:                          {http.StatusBadGateway, "zhen-agentd gave no usable answer"},
	} {
		var log bytes.Buffer
		w := redeem(t, base, "stevie", "operator", `{"token":"canary-31"}`, &log)
		got := answer(t, w)
		if w.Code != want.code || len(got) != 2 || got["status"] != "error" || got["error"] != want.word {
			t.Errorf("%s: %d %s", base, w.Code, w.Body)
		}
		// The journal has the reason, the person and no token of either kind.
		line := log.String()
		if strings.Count(line, "\n") != 1 || !strings.Contains(line, `"subject":"stevie"`) || strings.Contains(line, "canary") || strings.Contains(line, "act.stevie") || strings.Contains(line, "secret detail") {
			t.Errorf("%s: log %q", base, line)
		}
	}
}

// TestTheDaemonsAnswerIsJSONAndNothingElse: its bytes reach a browser with no
// tag in them, and none of its headers do.
func TestTheDaemonsAnswerIsJSONAndNothingElse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Set-Cookie", "__Host-x=1; Secure; Path=/")
		w.Header().Set("Location", "https://evil.test/")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"status":"denied","reason":"<script>alert(1)</script>"}`)
	}))
	defer srv.Close()
	w := redeem(t, srv.URL, "stevie", "operator", `{"token":"pend-1"}`, io.Discard)
	if w.Code != http.StatusForbidden || answer(t, w)["reason"] != "<script>alert(1)</script>" || strings.Contains(w.Body.String(), "<") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if got := w.Header(); got.Get("Content-Type") != "application/json" || got.Get("Set-Cookie") != "" || got.Get("Location") != "" {
		t.Errorf("headers %v", got)
	}
}

// TestConfirmsAreBounded: a daemon that hangs holds a person's calls and not
// the app's descriptors.
func TestConfirmsAreBounded(t *testing.T) {
	entered, hold := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-hold
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	defer srv.Close()
	c, err := agentd.New(agentd.Config{BaseURL: srv.URL, Transport: &http.Transport{}, MaxCalls: 2, MaxCallsPerPerson: 1,
		Limits: agentd.Limits{Runbook: 10 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	var ended sync.WaitGroup
	for _, who := range []string{"stevie", "olga"} {
		ended.Go(func() {
			if w := redeemWith(t, c, who, "operator", `{"token":"x"}`, io.Discard); w.Code != http.StatusOK {
				t.Errorf("%s: %d", who, w.Code)
			}
		})
		<-entered
	}
	for who, want := range map[string]int{"olga": http.StatusTooManyRequests, "ann": http.StatusServiceUnavailable} {
		w := redeemWith(t, c, who, "operator", `{"token":"x"}`, io.Discard)
		if got := answer(t, w); w.Code != want || !strings.Contains(got["error"].(string), "too many calls") {
			t.Errorf("%s: %d %v", who, w.Code, got)
		}
	}
	close(hold)
	ended.Wait()
}
