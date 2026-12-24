// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/listen"
)

// TestLanProofAgainstTheApp runs scripts/zhen-lan-proof.sh, which is run by
// hand on a host's front, on the app: it passes, and it fails when a route
// answers a stranger or when the front lets /ready and /metrics through.
func TestLanProofAgainstTheApp(t *testing.T) {
	for _, tool := range []string{"bash", "curl", "awk", "sed"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s here", tool)
		}
	}
	w := newWorld(t)
	cfg := mustLoad(t, w.env(nil))
	for name, c := range map[string]struct {
		who  func(*http.Request) (gate.Person, bool)
		past string // a path the front does not stop
		want string
	}{
		"the app":                {front.Person, "", "PASS 87/87"},
		"everybody is let in":    {func(*http.Request) (gate.Person, bool) { return gatetest.Viewer(), true }, "", "GET /api/v1/stats (bare): answered 200, want 401 or 403"},
		"the metrics on the LAN": {front.Person, "/metrics", "GET /metrics: answered 200, want 404"},
		"the readiness, too":     {front.Person, "/ready", "GET /ready: answered 200, want 404"},
	} {
		t.Run(name, func(t *testing.T) {
			h, err := newHandler(cfg, noWellStore(t, cfg), c.who, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case c.past:
					return
				case "/ready", "/metrics": // the front's to refuse
					rw.WriteHeader(http.StatusNotFound)
					return
				}
				h.ServeHTTP(rw, r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "http", Client: "203.0.113.7", Front: true})))
			}))
			defer srv.Close()
			cmd := exec.CommandContext(t.Context(), "bash", "../../scripts/zhen-lan-proof.sh", strings.Replace(srv.URL, "127.0.0.1", "localhost", 1))
			out, err := cmd.CombinedOutput()
			if passes := strings.HasPrefix(c.want, "PASS"); (err == nil) != passes || !strings.Contains(string(out), c.want) {
				t.Errorf("%v\n%.2000s", err, out)
			}
		})
	}
}
