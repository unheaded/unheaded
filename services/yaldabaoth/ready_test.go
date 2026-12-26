// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package yaldabaoth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// awayJournal is a Well that does not answer once it is told to.
type awayJournal struct {
	JournalStore
	err error
}

func (a *awayJournal) Load(context.Context) ([]*JournalEntry, error) { return nil, a.err }

func TestServiceReady(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	ctx := context.Background()
	blind := &fakeGuard{err: errors.New("Victoria is away")}
	dir := filepath.Join(t.TempDir(), "state")
	build := func(cfg Config, deps Deps) *Service {
		t.Helper()
		s, err := NewService(&cfg, deps)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := func(what string, s *Service, text string) {
		t.Helper()
		err := s.Ready(ctx)
		if (err == nil) != (text == "") || err != nil && !strings.Contains(err.Error(), text) {
			t.Errorf("%s: %v, want %q", what, err, text)
		}
	}
	// A guard that cannot read Victoria refuses every start and is no fault
	// of the controller's: what is in place can still be reverted.
	s := build(Config{StateDir: dir}, Deps{Guard: blind})
	want("a state directory the first save makes", s, "")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	want("the directory is there", s, "")
	if err := os.Chmod(dir, 0o500); err != nil { // #nosec G302 -- the case is a directory without write
		t.Fatal(err)
	}
	want("the directory takes no write", s, "takes no write")
	if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- its own mode again
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, journalFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	want("a damaged journal", s, "revert journal (file)")
	if err := os.Remove(filepath.Join(dir, journalFileName)); err != nil {
		t.Fatal(err)
	}

	// Another experiment holds the journal's lock: Ready is not in it.
	s.journal.mu.Lock()
	want("the journal's lock is held", s, "")
	s.journal.mu.Unlock()

	s.Stop()
	want("stopped", s, "stopping")

	want("no guard", build(Config{StateDir: dir}, Deps{}), "VM_URL")
	want("no journal", build(Config{}, Deps{Guard: blind}), "no revert journal")

	away := &awayJournal{JournalStore: NewFileJournal(dir)}
	s = build(Config{Journal: away}, Deps{Guard: blind})
	want("the Well answers", s, "")
	away.err = errors.New("connection refused")
	want("the Well is away", s, "connection refused")
}
