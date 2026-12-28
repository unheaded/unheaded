// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"unheaded/pkg/boundedfile"
	"unheaded/pkg/expectations"
)

// The host's own files (boots.jsonl, host_state.prom, the registry) are read
// before the mailer's lock is taken: a slow disk must not keep an intrusion
// page waiting. host_state.prom lies in the textfile directory, where every
// collector may replace every file, so it is believed only as a regular file
// of the account that writes it. One that is there and is not read is told:
// in the log at once, and in the next digest.

// hostLook is those files as one look found them.
type hostLook struct {
	events    []BootEvent
	skipped   int
	eventsErr error // not for a file that is not there
	state     []byte
	stateErr  error // likewise
	reg       *expectations.File
	regErr    error
	regRead   bool
}

// lookAtHost reads the host's files; the registry only when it is wanted.
func (m *Mailer) lookAtHost(registry bool) *hostLook {
	l := &hostLook{}
	if m.cfg.BootEventsFile != "" {
		l.events, l.skipped, l.eventsErr = readBootEvents(m.cfg.BootEventsFile)
	}
	if m.cfg.HostStateFile != "" {
		l.state, _, l.stateErr = boundedfile.Read(m.cfg.HostStateFile, boundedfile.Options{Max: hostStateFileMax, Owner: &m.cfg.HostStateUID})
		if errors.Is(l.stateErr, fs.ErrNotExist) {
			l.stateErr = nil
		}
	}
	if registry {
		l.reg, l.regErr = m.registry.load()
		l.regRead = true
	}
	return l
}

// hostFiles is the look taken before the lock. Called with m.mu held.
func (m *Mailer) hostFiles() *hostLook {
	if m.look == nil {
		return m.lookAtHost(false)
	}
	return m.look
}

// loadedRegistry is the registry of that look. It is read here only when the
// digest came due after the look. Called with m.mu held.
func (m *Mailer) loadedRegistry() (*expectations.File, error) {
	if m.look == nil || !m.look.regRead {
		return m.registry.load()
	}
	return m.look.reg, m.look.regErr
}

// registrySoon reports whether the next tick may need the registry: the
// day's digest is due or nearly, and has not been dealt with.
func (m *Mailer) registrySoon() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.beats == nil {
		return false
	}
	now := m.now().In(m.cfg.Loc)
	due := time.Date(now.Year(), now.Month(), now.Day(), m.cfg.DigestH, m.cfg.DigestM, 0, 0, m.cfg.Loc)
	return m.st.LastDigest != m.today() && now.Add(2*tickInterval).After(due)
}

// refusedFile is one host file that was there and was not read. Until: when
// it was read again, or was gone; zero while it is still refused.
type refusedFile struct {
	Why   string    `json:"why"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until,omitzero"`
}

// refusal says why a file was not read, in words of this program's own.
func refusal(err error, uid uint32) string {
	switch {
	case errors.Is(err, boundedfile.ErrNotRegular):
		return "it is no regular file (a link, a pipe or a directory)"
	case errors.Is(err, boundedfile.ErrOwner):
		return fmt.Sprintf("it does not belong to uid %d, which writes it", uid)
	case errors.Is(err, boundedfile.ErrTooLarge):
		return "it is too large"
	case errors.Is(err, fs.ErrPermission):
		return "this mailer may not read it"
	}
	return "it cannot be read"
}

// noteRefused keeps which host files are refused, and logs each change.
// Called with m.mu held.
func (m *Mailer) noteRefused(l *hostLook) error {
	changed := false
	for _, f := range []struct {
		path string
		err  error
	}{{m.cfg.BootEventsFile, l.eventsErr}, {m.cfg.HostStateFile, l.stateErr}} {
		if f.path == "" {
			continue
		}
		name := filepath.Base(f.path)
		was, had := m.st.FilesRefused[name]
		switch {
		case f.err != nil:
			why := refusal(f.err, m.cfg.HostStateUID)
			if had && was.Until.IsZero() && was.Why == why {
				continue
			}
			log.Warn().Err(f.err).Str("file", f.path).Msg("a host file is refused: what it says is not known, and the next digest says so")
			if !had {
				was.Since = m.now().UTC()
			}
			was.Why, was.Until = why, time.Time{}
			if m.st.FilesRefused == nil {
				m.st.FilesRefused = map[string]refusedFile{}
			}
			m.st.FilesRefused[name] = was
			changed = true
		case had && was.Until.IsZero():
			log.Info().Str("file", f.path).Msg("the host file is no longer refused")
			was.Until = m.now().UTC()
			m.st.FilesRefused[name] = was
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return m.save()
}

// refusedText is the digest's part for the refused files, "" for none.
func (m *Mailer) refusedText() string {
	at := func(t time.Time) string { return t.In(m.cfg.Loc).Format(bootTimeLayout) }
	var lines []string
	for name, f := range m.st.FilesRefused {
		if f.Until.IsZero() {
			lines = append(lines, fmt.Sprintf("The mailer refuses the host's %s since %s: %s. What it says is not known.", name, at(f.Since), f.Why))
		} else {
			lines = append(lines, fmt.Sprintf("The mailer refused the host's %s from %s to %s: %s.", name, at(f.Since), at(f.Until), f.Why))
		}
	}
	sort.Strings(lines)
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n\n"
}

// refusedTold forgets the refusals a delivered digest told of that are over;
// one that lasts is told again tomorrow. Called with m.mu held; the caller
// saves.
func (m *Mailer) refusedTold() {
	for name, f := range m.st.FilesRefused {
		if !f.Until.IsZero() {
			delete(m.st.FilesRefused, name)
		}
	}
}

// hostStateUIDFromEnv is the account whose host_state.prom is believed.
func hostStateUIDFromEnv(getenv func(string) string) (uint32, error) {
	v := strings.TrimSpace(getenv("HOST_STATE_UID"))
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(v, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("HOST_STATE_UID %q is not a uid", v)
	}
	return uint32(n), nil
}
