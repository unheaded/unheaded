// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// /ready says whether anybody could sign in now, and /health goes on saying
// that the process answers: the container is judged by that one.
func TestReadySaysWhetherAnybodyCanSignIn(t *testing.T) {
	f := newFixture(t)
	state := filepath.Join(f.dir, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	ts, iss := serve(t, f, func(c *issuerConfig) { c.StateDir = state })
	want := func(what string, code int) {
		t.Helper()
		if r := getJSON(t, ts.URL+"/ready", nil); r.StatusCode != code {
			t.Errorf("%s: /ready = %d, want %d", what, r.StatusCode, code)
		}
		if r := getJSON(t, ts.URL+"/health", nil); r.StatusCode != http.StatusOK {
			t.Errorf("%s: /health = %d, want 200", what, r.StatusCode)
		}
	}
	want("two users", 200)

	// A login holds the users' lock as long as it likes: /ready is not in it.
	iss.mu.Lock()
	want("the users' lock is held", 200)
	iss.mu.Unlock()

	f.writeUsers(t, nil, "")
	if err := iss.ReloadUsers(); err != nil {
		t.Fatal(err)
	}
	want("no user left", 503)
	iss.fed = &federation{}
	want("no user, and a provider signs people in", 200)
	iss.fed = nil
	f.writeUsers(t, map[string][]string{"dev": {"operator"}}, "correct horse battery")
	if err := iss.ReloadUsers(); err != nil {
		t.Fatal(err)
	}
	want("a user again", 200)

	// A refused users file keeps the users already loaded, who sign in as before.
	if err := os.WriteFile(f.usersFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if iss.ReloadUsers() == nil {
		t.Fatal("half a users file was taken")
	}
	want("a refused users file", 200)

	// A key's touch that cannot be written down is refused: no admin gets in.
	if err := os.RemoveAll(state); err != nil {
		t.Fatal(err)
	}
	if iss.mfa.advance([]byte{1}, 1, time.Now()) == nil {
		t.Fatal("a touch was accepted with nowhere to write it")
	}
	want("the last touch could not be saved", 503)
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := iss.mfa.advance([]byte{1}, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	want("a touch was saved again", 200)
}
