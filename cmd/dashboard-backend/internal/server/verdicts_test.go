// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"unheaded/cmd/dashboard-backend/internal/tyrin"
	"unheaded/pkg/auth/authtest"
)

type fakeRegister struct {
	table *tyrin.Table
	err   error
}

func (f *fakeRegister) Table(context.Context) (*tyrin.Table, error) { return f.table, f.err }

func TestVerdictsAreTyrinsOrNone(t *testing.T) {
	f := &fakeRegister{table: &tyrin.Table{Inventory: "2026-10-29", Rows: []tyrin.Row{{ID: "a", Name: "zerolog", Verdict: "keep", Advisories: []string{}}}}}
	e := newBFFEnv(t, nil)
	seen := e.login(t, "ob", "observer")
	get := func() (int, map[string]any) {
		t.Helper()
		rec := e.do(http.MethodGet, "/api/v1/verdicts", "", nil, seen)
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return rec.Code, body
	}
	if code, body := get(); code != 503 || body["error"] != "Tyrin is not configured" {
		t.Errorf("without TYRIN_URL: %d %v", code, body)
	}
	e.srv.verdicts = f
	if code, body := get(); code != 200 || len(body["rows"].([]any)) != 1 || body["inventory"] != "2026-10-29" {
		t.Errorf("%d %v", code, body)
	}
	if rec := e.do(http.MethodGet, "/api/v1/verdicts", "", nil, seen); rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%v", rec.Header())
	}
	if rec := e.do(http.MethodGet, "/api/v1/verdicts", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("without a login: %d", rec.Code)
	}
	if rec := e.do(http.MethodDelete, "/api/v1/verdicts", "", map[string]string{"X-Requested-With": "unheaded"}, e.login(t, "op", "operator")); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: %d", rec.Code)
	}
	for _, tc := range []struct {
		err  error
		code int
		text string
	}{
		{fmt.Errorf("%w: dial tcp 172.17.0.1:20003: refused", tyrin.ErrDown), 503, "Tyrin is not answering"},
		{tyrin.ErrTooLarge, 502, "Tyrin's answer is too large"},
		{fmt.Errorf("%w: status 403", tyrin.ErrRefused), 502, tyrin.ErrRefused.Error()},
		{errors.New("service token: no key"), 503, "Tyrin is not answering"},
	} {
		f.table, f.err = nil, tc.err
		if code, body := get(); code != tc.code || body["error"] != tc.text || body["rows"] != nil || strings.Contains(fmt.Sprint(body), "172.17") {
			t.Errorf("%v: %d %v", tc.err, code, body)
		}
	}
}

// NewServer wires the register from the environment, and a wrong address
// stops the start.
func TestNewServerReadsTyrinsAddress(t *testing.T) {
	f := authtest.New(t, "dashboard-backend")
	t.Setenv("AUTH_KEY_FILE", f.Config("dashboard-backend").KeyFile)
	cfg := func() *Config {
		c := DefaultConfig()
		c.WotanAddr = "localhost:19999"
		return c
	}
	if s, err := NewServer(cfg(), testLogger()); err != nil || s.verdicts != nil {
		t.Errorf("without an address: %v %v", s.verdicts, err)
	}
	t.Setenv(tyrin.EnvURL, "https://tyrin:20003")
	if s, err := NewServer(cfg(), testLogger()); err != nil || s.verdicts == nil {
		t.Errorf("with one: %v", err)
	}
	t.Setenv(tyrin.EnvURL, "http://tyrin:20003")
	if _, err := NewServer(cfg(), testLogger()); err == nil || !strings.Contains(err.Error(), tyrin.EnvURL) {
		t.Errorf("a wrong one: %v", err)
	}
}
