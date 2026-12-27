// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tyrin

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
)

const stateBody = `{"snapshot":"2026-10-29","items":[
 {"id":"Go_zerolog","name":"zerolog","ver":"1.34","where":"go.mod","sec":"Go modules","date":"2026-01-02","note":"logging","cn":"one author"},
 {"id":"Python_torch","name":"torch","where":"raft","sec":"Python"},
 {"id":"Tool_x","name":"x","where":"scripts","sec":"Tools"}],
 "recs":{"Go_zerolog":{"verdict":"keep","tier":"T3","reason":"wide use"},"Python_torch":{"verdict":"cut","tier":"T4","reason":"moved out"}},
 "verdicts":{"Go_zerolog":{"v":"keep","note":"fine","by":"stevie","at":"2026-11-20T10:00:00Z"},"Tool_x":{"v":"shelve","note":"","by":"stevie","at":"2026-11-21T10:00:00Z"},"Python_torch":{"v":"","note":"","by":"stevie","at":"2026-11-22T10:00:00Z"}}}`

const advisoriesBody = `{"scanned_at":"2026-12-15T07:20:31Z","findings":[
 {"item":"Python_torch","id":"GHSA-1","kev":false},{"item":"Python_torch","id":"GHSA-2","kev":true},{"item":"Python_torch","id":"GHSA-1"},{"id":"GHSA-nobodys"}]}`

type fakeTyrin struct {
	state, advisories  string
	stateCode, advCode int
	slow               time.Duration
	auth               []string
}

// client has time enough for any machine; a test of the time sets its own.
func (f *fakeTyrin) client(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.auth = append(f.auth, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		time.Sleep(f.slow)
		code, body := f.stateCode, f.state
		if r.URL.Path == "/api/v1/advisories" {
			code, body = f.advCode, f.advisories
		}
		if code == http.StatusFound && r.URL.Query().Get("again") == "" {
			w.Header().Set("Location", r.URL.Path+"?again=1") // which would answer
		} else if code == http.StatusFound {
			code = 0
		}
		if code != 0 {
			w.WriteHeader(code)
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return newClient(srv.URL, srv.Client(), 20*time.Second, func() (string, error) { return "Bearer token-for-tyrin", nil })
}

func TestTableJoins(t *testing.T) {
	f := &fakeTyrin{state: stateBody, advisories: advisoriesBody}
	tb, err := f.client(t).Table(t.Context())
	if err != nil || len(tb.Rows) != 3 || tb.Inventory != "2026-10-29" || tb.PagePort != 20003 || tb.AdvisoriesAt == nil || time.Since(tb.GeneratedAt) > time.Minute {
		t.Fatalf("%+v %v", tb, err)
	}
	z, torch, x := tb.Rows[0], tb.Rows[1], tb.Rows[2]
	if z.Name != "zerolog" || z.Version != "1.34" || z.Section != "Go modules" || z.Recommendation != "keep" || z.Tier != "T3" || z.Verdict != "keep" ||
		z.Note != "fine" || z.By != "stevie" || z.At == nil || z.At.Day() != 20 || z.About != "logging one author" || z.Added != "2026-01-02" || z.Advisories == nil || len(z.Advisories) != 0 || z.Exploited {
		t.Errorf("%+v", z)
	}
	if torch.Verdict != Undecided || strings.Join(torch.Advisories, ",") != "GHSA-1,GHSA-2" || !torch.Exploited || torch.Recommendation != "cut" {
		t.Errorf("%+v", torch)
	}
	if x.Verdict != "shelve" || x.Recommendation != "" {
		t.Errorf("an unknown verdict is shown as it is written: %+v", x)
	}
	for _, a := range f.auth {
		if !strings.HasPrefix(a, "GET ") || !strings.HasSuffix(a, "Bearer token-for-tyrin") {
			t.Errorf("asked %q", a)
		}
	}
	if len(f.auth) != 2 || !strings.Contains(f.auth[0], "/api/v1/state?history=none ") {
		t.Errorf("asked %q", f.auth)
	}
}

func TestNoReportYet(t *testing.T) {
	f := &fakeTyrin{state: stateBody, advCode: 404, advisories: `{"error":"none"}`}
	tb, err := f.client(t).Table(t.Context())
	if err != nil || tb.AdvisoriesAt != nil || len(tb.Rows) != 3 {
		t.Errorf("%+v %v", tb, err)
	}
	f = &fakeTyrin{state: stateBody, advisories: `{}`} // nor is one without a date
	if tb, err := f.client(t).Table(t.Context()); err != nil || tb.AdvisoriesAt != nil {
		t.Errorf("%+v %v", tb, err)
	}
}

// What is built from an answer is bounded too, not its size alone.
func TestALyingTyrinIsBounded(t *testing.T) {
	many := func(n int, one string) string { return strings.TrimSuffix(strings.Repeat(one+",", n), ",") }
	items := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, `{"id":"c%d"},`, i)
		}
		return strings.TrimSuffix(b.String(), ",")
	}
	names := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, `"%d":{},`, i)
		}
		return strings.TrimSuffix(b.String(), ",")
	}
	for name, tc := range map[string]struct {
		f    fakeTyrin
		want error
	}{
		"a million empty rows":      {fakeTyrin{state: `{"snapshot":"x","items":[` + many(1_300_000, "{}") + `]}`}, ErrTooLarge},
		"one row too many":          {fakeTyrin{state: `{"snapshot":"x","items":[` + items(maxRows+1) + `]}`, advisories: `{}`}, ErrTooLarge},
		"one finding too many":      {fakeTyrin{state: stateBody, advisories: `{"scanned_at":"2026-12-15T07:20:31Z","findings":[` + many(maxFindings+1, `{}`) + `]}`}, ErrTooLarge},
		"an id twice":               {fakeTyrin{state: `{"snapshot":"x","items":[{"id":"a"},{"id":"a"}]}`, advisories: `{}`}, ErrDown},
		"no id":                     {fakeTyrin{state: `{"snapshot":"x","items":[{"name":"a"}]}`, advisories: `{}`}, ErrDown},
		"any JSON object":           {fakeTyrin{state: `{}`, advisories: `{}`}, ErrDown},
		"null":                      {fakeTyrin{state: `null`, advisories: `{}`}, ErrDown},
		"findings that are no list": {fakeTyrin{state: stateBody, advisories: `{"scanned_at":"2026-12-15T07:20:31Z","findings":{"item":"a"}}`}, ErrDown},
		"verdicts that are a list":  {fakeTyrin{state: `{"snapshot":"x","items":[{"id":"a"}],"verdicts":[]}`, advisories: `{}`}, ErrDown},
		"names without end":         {fakeTyrin{state: `{"snapshot":"x","items":[{"id":"a"}],"recs":{` + names(300_000) + `}}`, advisories: `{}`}, ErrTooLarge},
		"items that are no list":    {fakeTyrin{state: `{"snapshot":"x","items":{"id":"a"}}`, advisories: `{}`}, ErrDown},
	} {
		t.Run(name, func(t *testing.T) {
			c := tc.f.client(t)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			if tb, err := c.Table(t.Context()); !errors.Is(err, tc.want) || tb != nil {
				t.Errorf("%v", err)
			}
			runtime.ReadMemStats(&after)
			if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 64 {
				t.Errorf("%d MiB allocated for it", mb)
			}
		})
	}
	// No findings is null in Go's JSON: checked, and nothing found.
	none := &fakeTyrin{state: stateBody, advisories: `{"scanned_at":"2026-12-15T07:20:31Z","findings":null}`}
	if tb, err := none.client(t).Table(t.Context()); err != nil || tb.AdvisoriesAt == nil || tb.Rows[1].Exploited {
		t.Errorf("no findings: %+v %v", tb, err)
	}
	// The most that is read is read, and fast: one component with every finding.
	var b strings.Builder
	for i := range maxFindings {
		fmt.Fprintf(&b, `{"item":"c0","id":"G-%d"},`, i)
	}
	f := &fakeTyrin{state: `{"snapshot":"x","items":[` + items(maxRows) + `]}`, advisories: `{"scanned_at":"2026-12-15T07:20:31Z","findings":[` + strings.TrimSuffix(b.String(), ",") + `]}`}
	c, began := f.client(t), cpuTime(t)
	c.timeout = time.Minute
	if tb, err := c.Table(t.Context()); err != nil || len(tb.Rows) != maxRows || len(tb.Rows[0].Advisories) != maxFindings || cpuTime(t)-began > 5*time.Second {
		t.Errorf("%v after %s of computing", err, cpuTime(t)-began)
	}
}

// cpuTime is what this process has computed so far. A limit on it holds on a
// machine that is busy with something else.
func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// The time is for both questions together.
func TestOneTimeoutForBothCalls(t *testing.T) {
	f := &fakeTyrin{state: stateBody, advisories: advisoriesBody, slow: time.Second}
	c := f.client(t)
	c.timeout = 1500 * time.Millisecond
	start := time.Now()
	if _, err := c.Table(t.Context()); !errors.Is(err, ErrDown) || time.Since(start) > 1950*time.Millisecond { // two answers take 2 s
		t.Errorf("%v after %s", err, time.Since(start))
	}
}

// Nothing is ever shown in Tyrin's place.
func TestTyrinDoesNotAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		f    fakeTyrin
		want error
	}{
		"an error":                     {fakeTyrin{stateCode: 500, state: stateBody}, ErrDown},
		"refused":                      {fakeTyrin{stateCode: 403, state: stateBody}, ErrRefused},
		"a redirect":                   {fakeTyrin{stateCode: 302, state: stateBody, advisories: advisoriesBody}, ErrDown},
		"no register":                  {fakeTyrin{stateCode: 404}, ErrDown},
		"not JSON":                     {fakeTyrin{state: "<html>"}, ErrDown},
		"slow":                         {fakeTyrin{state: stateBody, slow: time.Second}, ErrDown},
		"too large":                    {fakeTyrin{state: `{"snapshot":"` + strings.Repeat("x", maxAnswer) + `"}`}, ErrTooLarge},
		"the advisories do not answer": {fakeTyrin{state: stateBody, advCode: 500}, ErrDown},
	} {
		t.Run(name, func(t *testing.T) {
			c := tc.f.client(t)
			if tc.f.slow > 0 {
				c.timeout = tc.f.slow * 3 / 10
			}
			if tb, err := c.Table(t.Context()); !errors.Is(err, tc.want) || tb != nil {
				t.Errorf("%+v %v", tb, err)
			}
		})
	}
	f := &fakeTyrin{state: stateBody}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.client(t).Table(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a reader that left: %v", err)
	}
	c := f.client(t)
	c.authorize = func() (string, error) { return "", errors.New("no key") }
	if _, err := c.Table(t.Context()); err == nil || len(f.auth) != 0 {
		t.Errorf("without a token: %v, asked %v", err, f.auth)
	}
}

func TestPageURL(t *testing.T) {
	for raw, want := range map[string]string{"": "", "https://tyrin.example/": "https://tyrin.example", "https://host.example:20003/x": "https://host.example:20003/x"} {
		if got, err := pageURL(raw); err != nil || got != want {
			t.Errorf("%q: %q %v", raw, got, err)
		}
	}
	for _, raw := range []string{"javascript:alert(1)", "http://tyrin.example", "https://u@tyrin.example", "https://tyrin.example/?x=1", "//tyrin"} {
		if got, err := pageURL(raw); err == nil {
			t.Errorf("%q accepted as %q", raw, got)
		}
	}
}

func TestFromEnv(t *testing.T) {
	cfg := authtest.New(t, "dashboard-backend").Config("dashboard-backend")
	if _, err := FromEnv(auth.ServiceAuthConfig{}); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("%v", err)
	}
	for _, u := range []string{"http://tyrin:20003", "https://tyrin:20003/x", "https://u:hunter2@tyrin", "tyrin:20003", "https://tyrin:20003#x", "https://tyrin:20003?", "https://tyrin:20003?x=1", "https://:20003", "https://"} {
		t.Setenv(EnvURL, u)
		if _, err := FromEnv(cfg); err == nil || !strings.Contains(err.Error(), "nothing else") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", u, err)
		}
	}
	t.Setenv(EnvURL, "https://tyrin:20003")
	if _, err := FromEnv(auth.ServiceAuthConfig{ServiceName: "dashboard-backend"}); err == nil {
		t.Error("without a key")
	}
	for _, v := range []string{"5", "1ms", "30s"} {
		t.Setenv(EnvTimeout, v)
		if _, err := FromEnv(cfg); err == nil || !strings.Contains(err.Error(), EnvTimeout) {
			t.Errorf("%s: %v", v, err)
		}
	}
}

// The client that FromEnv makes: its time, its page, and a token that is
// Tyrin's alone.
func TestWhatFromEnvMakes(t *testing.T) {
	f := authtest.New(t, "dashboard-backend")
	t.Setenv(EnvURL, "https://tyrin:20003/")
	t.Setenv(EnvTimeout, "2s")
	t.Setenv(EnvPageURL, "https://page.example/")
	c, err := FromEnv(f.Config("dashboard-backend"))
	if err != nil || c.base != "https://tyrin:20003" || c.timeout != 2*time.Second || c.page != "https://page.example" {
		t.Fatalf("%+v %v", c, err)
	}
	authz, err := c.authorize()
	if err != nil {
		t.Fatal(err)
	}
	part := strings.Split(strings.TrimPrefix(authz, "Bearer "), ".")
	claims, err := base64.RawURLEncoding.DecodeString(part[1])
	if err != nil || !strings.Contains(string(claims), `"aud":["tyrin"]`) && !strings.Contains(string(claims), `"aud":"tyrin"`) {
		t.Errorf("claims %s %v", claims, err)
	}
	t.Setenv(EnvPageURL, "javascript:alert(1)")
	if _, err := FromEnv(f.Config("dashboard-backend")); err == nil {
		t.Error("a page that is no address")
	}
}
