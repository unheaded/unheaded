// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auth"
	"unheaded/pkg/auth/authtest"
)

// Deleted and archived cards need a login to read: a secret pasted into a
// card and deleted must not stay readable to everybody. A reader's role is
// enough. The board itself stays public (CLAUDE.md, The Meta Moment).
func TestArchive_NeedsALogin(t *testing.T) {
	f := authtest.New(t, "kanban-app", "zhen-agentd")
	when := time.Now()
	gone := card("gone")
	gone.Description, gone.DeletedAt = "a secret", &when
	filed := card("filed")
	filed.Description, filed.ArchivedAt = "a secret", &when
	w := newMemWell(card("live"), gone, filed)
	g := newWellGate()
	g.attach(w)
	s := newServerOnGate(Config{}, g)
	t.Cleanup(s.cancel)
	s.sync = s.newWellSync(time.Hour)
	s.sync.step(s.ctx)
	cfg := f.Config("kanban-app", "zhen-agentd")
	cfg.ClientCerts = authtest.NetworkAlone(t, "kanban-app") // the public board takes this setting (ADR-168 D5, D8)
	h, err := s.buildHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(h http.Handler, method, path, authz string) (int, string) {
		r := httptest.NewRequest(method, path, nil)
		if authz != "" {
			r.Header.Set("Authorization", authz)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code, rec.Body.String()
	}
	for _, p := range []string{"/api/v1/tasks/deleted", "/api/v1/tasks/archived", "/api/v1/tasks/deleted?x=1",
		"/api/v1/tasks/%64eleted", "/api/v1/tasks/./deleted", "//api/v1/tasks/deleted", "/api/v1/tasks/x/../archived"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			if code, body := ask(h, method, p, ""); code == http.StatusOK || strings.Contains(body, "secret") {
				t.Errorf("%s %s without a login: %d %s", method, p, code, body)
			}
		}
	}
	for _, p := range []string{"/api/v1/tasks/deleted", "/api/v1/tasks/archived"} {
		if code, _ := ask(h, http.MethodGet, p, ""); code != http.StatusUnauthorized {
			t.Errorf("GET %s without a login: %d, want 401", p, code)
		}
		if code, body := ask(h, http.MethodGet, p, f.Bearer("zhen-agentd", "kanban-app")); code != http.StatusOK || !strings.Contains(body, "secret") {
			t.Errorf("GET %s with a credential: %d %s", p, code, body)
		}
	}
	// By id or on the lists that stay public, neither card shows.
	for _, p := range []string{"/api/v1/tasks", "/api/v1/tasks/completed", "/api/v1/tasks/gone", "/api/v1/tasks/filed"} {
		if code, body := ask(h, http.MethodGet, p, ""); strings.Contains(body, "secret") || code == http.StatusUnauthorized {
			t.Errorf("GET %s without a login: %d %s", p, code, body)
		}
	}
	// The handler does not rely on the chain in front of it.
	if code, body := ask(http.HandlerFunc(s.handleTaskByID), http.MethodGet, "/api/v1/tasks/deleted", ""); code != http.StatusUnauthorized {
		t.Errorf("the handler alone: %d %s, want 401", code, body)
	}

	// A person with a reader's role, by session.
	for role, want := range map[string]int{auth.RoleViewer: 200, auth.RoleObserver: 200, auth.RoleOperator: 200, "stranger": 403} {
		h, err := s.archiveBehindLogin(http.HandlerFunc(s.handleTaskByID), f.Config("kanban-app", "zhen-agentd"),
			auth.ServiceRoutes{OpenReads: []string{"/"}, Authenticators: []auth.Authenticator{fixedID{&auth.Identity{Subject: "r", Roles: []string{role}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if code, _ := ask(h, http.MethodGet, "/api/v1/tasks/deleted", ""); code != want {
			t.Errorf("GET deleted as %s: %d, want %d", role, code, want)
		}
	}

	// With auth off there is no login to ask for.
	off := newServerOnGate(Config{}, g)
	t.Cleanup(off.cancel)
	if h, err = off.buildHandler(auth.ServiceAuthConfig{}); err != nil {
		t.Fatal(err)
	}
	if code, _ := ask(h, http.MethodGet, "/api/v1/tasks/deleted", ""); code != http.StatusOK {
		t.Errorf("auth off: %d, want 200", code)
	}
}

// The public stream says which card went, not what was in it.
func TestStream_ADeletedCardIsNamedNotShown(t *testing.T) {
	s := &Server{sseClients: map[chan []byte]bool{}}
	l := openPage(s)
	c := card("a")
	c.Description, c.UpdatedAt = "a secret", time.Date(2026, 12, 26, 1, 2, 3, 123456000, time.UTC)
	s.broadcastUpdate("task.deleted", &c)
	msg := string(<-l.ch)
	var e struct{ Data map[string]any }
	if err := json.Unmarshal([]byte(msg), &e); err != nil || strings.Contains(msg, "secret") || strings.Contains(msg, c.Title) ||
		e.Data["id"] != "a" || e.Data["updated_at"] != "2026-12-26T01:02:03.123456Z" {
		t.Errorf("told %s (%v)", msg, err)
	}
}
