// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"fmt"
	"path/filepath"
	"sync"
)

// One of each for a process.
//
// A service builds its auth by more than one road: NewServiceChain for its
// HTTP listener, NewServiceAuthenticator for gRPC, a minter for each client
// it holds. Each road used to open what it needed for itself, so a process
// with two roads held two pools to the Well where one was meant, read its
// trust directory and its canary file on two timers, kept two caches of one
// key file and of one issuer's keys, and let a flood of unknown kids fetch
// at the issuer once for each road. The audit trail lost events that way.
//
// The constructors of those things now give every caller in the process the
// same one for the same destination. The table is inside the constructor, so
// no caller has to hand anything to the next, and none can forget to.
//
// What is shared is what reads: a pool, a directory's keys, a file's
// records, an issuer's key set, a private key. What decides stays with the
// road that was configured: an allowlist, an audience, a lifetime cap, a
// clock. Sharing never widens whom a road trusts: the destination is part of
// what the road was configured with, so two roads share a reader only when
// both were told to read that very thing.
//
// A destination asked for a second time with other settings is refused when
// the service starts, in a line that names both: the first caller's settings
// are never applied to the second in silence.

// shared is a process's one V for each destination.
type shared[V any] struct {
	what string // in a refusal: "the Well's API-key store"

	mu     sync.Mutex
	held   map[string]sharedEntry[V]
	builds int // how many were built, for the tests
}

type sharedEntry[V any] struct {
	v        V
	settings string // compared, never shown: it may hold a secret's hash
	shown    string // the settings in words
}

// sharedTables is every table, so a test can start from a process that
// holds nothing (forgetShared).
var sharedTables []interface{ forget() }

func newShared[V any](what string) *shared[V] {
	s := &shared[V]{what: what, held: map[string]sharedEntry[V]{}}
	sharedTables = append(sharedTables, s)
	return s
}

// get is the process's V for destination, built at the first ask. settings
// is everything else the caller asks for, and shown is that in words for a
// refusal. A build that fails is not kept: the next ask builds again.
func (s *shared[V]) get(destination, settings, shown string, build func() (V, error)) (v V, built bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.held[destination]; ok {
		if e.settings != settings {
			var none V
			return none, false, fmt.Errorf("auth: %s %s is in use in this process with %s and is asked for again with %s: a process uses it one way; this is a fault in the program, which builds its auth twice with different settings",
				s.what, destination, e.shown, shown)
		}
		return e.v, false, nil
	}
	v, err = build()
	if err != nil {
		return v, false, err
	}
	s.held[destination] = sharedEntry[V]{v: v, settings: settings, shown: shown}
	s.builds++
	return v, true, nil
}

// count is how many destinations the process holds, and how many it built.
func (s *shared[V]) count() (held, builds int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.held), s.builds
}

// forget empties the table without closing what it held.
func (s *shared[V]) forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held, s.builds = map[string]sharedEntry[V]{}, 0
}

// forgetShared empties every table: for a test that needs a process which
// has built nothing yet. Nothing is closed; a test closes what it opened.
func forgetShared() {
	for _, t := range sharedTables {
		t.forget()
	}
}

// fileDestination is how a file is told from another: the directory it is
// in, with every link on the way resolved, and its name as written. The file
// need not be there yet. Two names of one file by hard links are two
// destinations.
func fileDestination(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	dir, name := filepath.Split(abs)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return filepath.Join(dir, name)
}

// dirDestination is fileDestination for a directory: its own links resolved
// too.
func dirDestination(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}
