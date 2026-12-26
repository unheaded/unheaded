// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package yaldabaoth

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Ready says why no experiment could start or be taken back now, or nil. It
// reads the revert journal where it is kept (the Well, or a file whose
// directory must take a write) and may wait for it: the caller bounds it.
//
// What refuses an experiment on purpose is no fault of the controller and is
// not here: the abort file, a critical alert that fires, a cluster outside
// its steady state. Victoria, which the SLO guard reads, is not asked
// either: without it every start is refused, as it must be, and a fault in
// place can still be reverted.
func (s *Service) Ready(ctx context.Context) error {
	s.mu.RLock()
	stopped := s.stopped
	s.mu.RUnlock()
	switch {
	case stopped:
		return errors.New("the controller is stopping")
	case s.journal == nil:
		return errors.New("no revert journal: every experiment is refused")
	case s.deps.Guard == nil:
		return errors.New("no Kingdom SLO guard (VM_URL): every experiment is refused")
	}
	return s.journal.usable(ctx)
}

// usable reads the store, not the entries in memory, and takes no lock: an
// experiment that journals its fault holds the journal's.
func (j *journal) usable(ctx context.Context) error {
	if _, err := j.store.Load(ctx); err != nil {
		return fmt.Errorf("revert journal (%s): %w", j.store.Mode(), err)
	}
	if w, ok := j.store.(interface{ writable() error }); ok {
		if err := w.writable(); err != nil {
			return fmt.Errorf("revert journal (%s): %w", j.store.Mode(), err)
		}
	}
	return nil
}

// writable asks whether the journal's directory takes a new file, without
// making one: a save writes beside the journal and renames. A directory
// that is not there is made by the first save, so its parent is asked.
func (f *fileJournalStore) writable() error {
	dir := filepath.Dir(f.file.Path)
	for {
		err := unix.Access(dir, unix.W_OK|unix.X_OK)
		up := filepath.Dir(dir)
		if !errors.Is(err, unix.ENOENT) || up == dir {
			if err != nil {
				return fmt.Errorf("%s takes no write: %w", dir, err)
			}
			return nil
		}
		dir = up
	}
}
