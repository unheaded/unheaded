// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// S-FEDERATE Step 14: the clients file is read strictly. A client is a
// front's service identity and the exact https redirect URIs it may use;
// nothing a request says adds one.

func writeClients(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "clients.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

const goodClients = `clients:
  - id: dashboard-backend
    redirect_uris:
      - https://dash.example.org/auth/callback
  - id: kanban-app
    redirect_uris:
      - https://board.example.org/auth/callback
      - https://board.example.org:20001/auth/callback
`

func TestClientsLoad(t *testing.T) {
	cs, err := loadClients(writeClients(t, goodClients, 0o600), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 {
		t.Fatalf("clients = %d, want 2", len(cs))
	}
	k := cs["kanban-app"]
	if len(k.RedirectURIs) != 2 || k.RedirectURIs[1] != "https://board.example.org:20001/auth/callback" {
		t.Fatalf("kanban-app = %+v", k)
	}
}

func TestClientsAbsentFileMeansNone(t *testing.T) {
	cs, err := loadClients(filepath.Join(t.TempDir(), "nope.yaml"), false)
	if err != nil || len(cs) != 0 {
		t.Fatalf("absent file: %v, %d clients", err, len(cs))
	}
	cs, err = loadClients("", false)
	if err != nil || len(cs) != 0 {
		t.Fatalf("no path: %v, %d clients", err, len(cs))
	}
}

func TestClientsRefused(t *testing.T) {
	cases := map[string]string{
		"unknown key":       "clients:\n  - id: dashboard-backend\n    redirect_uris: [https://a.example/cb]\n    secret: x\n",
		"unknown top key":   "clients: []\nextra: 1\n",
		"http uri":          "clients:\n  - id: dashboard-backend\n    redirect_uris: [http://a.example/cb]\n",
		"duplicate id":      "clients:\n  - id: dashboard-backend\n    redirect_uris: [https://a.example/cb]\n  - id: dashboard-backend\n    redirect_uris: [https://b.example/cb]\n",
		"fragment":          "clients:\n  - id: dashboard-backend\n    redirect_uris: ['https://a.example/cb#x']\n",
		"empty fragment":    "clients:\n  - id: dashboard-backend\n    redirect_uris: ['https://a.example/cb#']\n",
		"wildcard host":     "clients:\n  - id: dashboard-backend\n    redirect_uris: ['https://*.example/cb']\n",
		"wildcard path":     "clients:\n  - id: dashboard-backend\n    redirect_uris: ['https://a.example/*']\n",
		"no host":           "clients:\n  - id: dashboard-backend\n    redirect_uris: ['https:///cb']\n",
		"userinfo":          "clients:\n  - id: dashboard-backend\n    redirect_uris: ['https://u:p@a.example/cb']\n",
		"no uris":           "clients:\n  - id: dashboard-backend\n    redirect_uris: []\n",
		"bad id":            "clients:\n  - id: Dash Board\n    redirect_uris: [https://a.example/cb]\n",
		"empty id":          "clients:\n  - id: ''\n    redirect_uris: [https://a.example/cb]\n",
		"relative":          "clients:\n  - id: dashboard-backend\n    redirect_uris: [/cb]\n",
		"two documents":     "clients: []\n---\nclients: []\n",
		"not yaml":          "{{{",
		"duplicate uri":     "clients:\n  - id: dashboard-backend\n    redirect_uris: [https://a.example/cb, https://a.example/cb]\n",
		"space in uri":      "clients:\n  - id: dashboard-backend\n    redirect_uris: ['https://a.example/c b']\n",
		"javascript scheme": "clients:\n  - id: dashboard-backend\n    redirect_uris: ['javascript:alert(1)']\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := loadClients(writeClients(t, body, 0o600), false); err == nil {
				t.Fatalf("%s accepted", name)
			}
		})
	}
}

func TestClientsFileModeWiderThan0600Refused(t *testing.T) {
	for _, m := range []os.FileMode{0o640, 0o604, 0o644, 0o666} {
		if _, err := loadClients(writeClients(t, goodClients, m), false); err == nil || !strings.Contains(err.Error(), "0600") {
			t.Fatalf("mode %04o: %v", m, err)
		}
	}
}

func TestClientsHTTPOnlyInDev(t *testing.T) {
	body := "clients:\n  - id: dashboard-backend\n    redirect_uris: [http://127.0.0.1:20000/auth/callback]\n"
	if _, err := loadClients(writeClients(t, body, 0o600), false); err == nil {
		t.Fatal("http redirect URI accepted outside dev")
	}
	if _, err := loadClients(writeClients(t, body, 0o600), true); err != nil {
		t.Fatalf("dev: %v", err)
	}
}

func TestClientsMustBeOfferedAudiences(t *testing.T) {
	f := newFixture(t)
	p := writeClients(t, goodClients, 0o600)
	_, err := newIssuer(issuerConfig{IssuerURL: "http://127.0.0.1:1", KeyFile: f.keyFile, UsersFile: f.usersFile, DevPlaintext: true,
		ClientsFile: p, Audiences: []string{"unheaded", "dashboard-backend"}})
	if err == nil || !strings.Contains(err.Error(), "kanban-app") {
		t.Fatalf("a client the issuer does not offer as an audience: %v", err)
	}
}

func TestAuthorizeWithoutClientsIs404(t *testing.T) {
	f := newFixture(t)
	ts, _ := serve(t, f, nil)
	for _, p := range []string{"/authorize?client_id=dashboard-backend", "/token"} {
		var resp reply
		if p == "/token" {
			resp = postForm(t, ts.URL+p, "", nil)
		} else {
			resp = getJSON(t, ts.URL+p, nil)
		}
		if resp.StatusCode != 404 {
			t.Fatalf("%s with no clients file = %d, want 404", p, resp.StatusCode)
		}
	}
}
