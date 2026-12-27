// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"unheaded/pkg/bff"
	"unheaded/pkg/bff/bfftest"
)

// A key step the issuer could not answer says so, as the password step does:
// not that the key was refused. What the issuer refused stays mfa_failed.
func TestMFA_AnIssuerThatFailsIsNotAFailedKey(t *testing.T) {
	type want struct {
		code int
		word string
	}
	down, refused := want{http.StatusBadGateway, "issuer_unavailable"}, want{http.StatusUnauthorized, "mfa_failed"}
	for name, tc := range map[string]struct {
		status int // 0: no answer
		want
	}{
		"500": {500, down}, "502": {502, down}, "503": {503, down}, "no answer": {0, down},
		"400": {400, refused}, "401": {401, refused}, "403": {403, refused}, "429": {429, refused},
	} {
		for _, step := range []string{"/auth/mfa", "/auth/keys/touch"} {
			broken := false
			a := newApp(t, func(c *bff.Config) {
				c.HTTPClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					switch {
					case !broken || r.URL.Path != "/login/mfa":
						return http.DefaultTransport.RoundTrip(r)
					case tc.status == 0:
						return nil, errors.New("connection refused")
					}
					return answers{"/login/mfa": {status: tc.status}}.RoundTrip(r)
				})}
			})
			pw := a.is.AddKeyUser(t, "boss", "admin")
			first := func() *http.Cookie {
				return pendingCookie(t, a.do(http.MethodPost, "/auth/login", loginBody("boss", pw), withXRW()))
			}
			good := assertionsBody(bfftest.GoodAssertion)
			sc := sessionCookie(t, a.do(http.MethodPost, "/auth/mfa", good, withXRW(), withCookie(first())))
			pc, body := first(), good
			if step == "/auth/keys/touch" {
				pc = pendingCookie(t, a.do(http.MethodPost, "/auth/keys/begin", enrolBody(pw, ""), withXRW(), withCookie(sc)))
				body = enrolBody(pw, bfftest.GoodAssertion)
			}
			broken = true
			rec := a.do(http.MethodPost, step, body, withXRW(), withCookie(sc), withCookie(pc))
			var out struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != tc.code || out.Error != tc.word {
				t.Errorf("%s, the issuer says %s: %d %q, want %d %q", step, name, rec.Code, out.Error, tc.code, tc.word)
			}
			if hasSession(rec) {
				t.Errorf("%s, the issuer says %s: a session", step, name)
			}
		}
	}
}
