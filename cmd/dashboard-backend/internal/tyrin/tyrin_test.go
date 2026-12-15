// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tyrin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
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

func (f *fakeTyrin) client(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.auth = append(f.auth, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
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
	hc := srv.Client()
	hc.Timeout = 300 * time.Millisecond
	return newClient(srv.URL, hc, func() (string, error) { return "Bearer token-for-tyrin", nil })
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
}

func TestNoReportYet(t *testing.T) {
	f := &fakeTyrin{state: stateBody, advCode: 404, advisories: `{"error":"none"}`}
	tb, err := f.client(t).Table(t.Context())
	if err != nil || tb.AdvisoriesAt != nil || len(tb.Rows) != 3 {
		t.Errorf("%+v %v", tb, err)
	}
}

// Nothing is ever shown in Tyrin's place.
func TestTyrinDoesNotAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		f    fakeTyrin
		want error
	}{
		"an error":                     {fakeTyrin{stateCode: 500, state: stateBody}, ErrDown},
		"refused":                      {fakeTyrin{stateCode: 403, state: stateBody}, ErrDown},
		"a redirect":                   {fakeTyrin{stateCode: 302, state: stateBody, advisories: advisoriesBody}, ErrDown},
		"no register":                  {fakeTyrin{stateCode: 404}, ErrDown},
		"not JSON":                     {fakeTyrin{state: "<html>"}, ErrDown},
		"slow":                         {fakeTyrin{state: stateBody, slow: time.Second}, ErrDown},
		"too large":                    {fakeTyrin{state: `{"snapshot":"` + strings.Repeat("x", maxAnswer) + `"}`}, ErrTooLarge},
		"the advisories do not answer": {fakeTyrin{state: stateBody, advCode: 500}, ErrDown},
	} {
		t.Run(name, func(t *testing.T) {
			if tb, err := tc.f.client(t).Table(t.Context()); !errors.Is(err, tc.want) || tb != nil {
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
	if _, err := FromEnv(auth.ServiceAuthConfig{}); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("%v", err)
	}
	for _, u := range []string{"http://tyrin:20003", "https://tyrin:20003/x", "https://u:hunter2@tyrin", "tyrin:20003"} {
		t.Setenv(EnvURL, u)
		if _, err := FromEnv(auth.ServiceAuthConfig{}); err == nil || errors.Is(err, ErrNotConfigured) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", u, err)
		}
	}
	t.Setenv(EnvURL, "https://tyrin:20003")
	for _, v := range []string{"5", "1ms", "10m"} {
		t.Setenv(EnvTimeout, v)
		if _, err := FromEnv(auth.ServiceAuthConfig{}); err == nil || !strings.Contains(err.Error(), EnvTimeout) {
			t.Errorf("%s: %v", v, err)
		}
	}
}
