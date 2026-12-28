// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

type held struct{}

func (held) Hold() (bool, string) { return true, "critical alert firing: WotanDown" }

// The service's own tests hold both rules; here they reach it through build.
func TestBuild_PassesTheHoldAndTheAuthSwitch(t *testing.T) {
	const deploy = `{"service":"web","version":"v1","replicas":1,"strategy":{"type":"recreate"},"health":{"port":8080,"path":"/health"}}`
	log := zerolog.Nop()
	for enabled, want := range map[string]struct {
		code int
		says string
	}{
		"true":  {http.StatusConflict, "WotanDown"},
		"false": {http.StatusForbidden, "AUTH_ENABLED"},
	} {
		t.Setenv("AUTH_ENABLED", enabled)
		s, err := build(config{cuirassURL: "http://127.0.0.1:1", cuirassKey: "k", dataDir: t.TempDir(), hold: held{}}, &log)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(deploy))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, r)
		if rec.Code != want.code || !strings.Contains(rec.Body.String(), want.says) {
			t.Errorf("AUTH_ENABLED=%s: %d %s, want %d naming %s", enabled, rec.Code, rec.Body, want.code, want.says)
		}
	}
}
