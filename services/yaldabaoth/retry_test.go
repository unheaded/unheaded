// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package yaldabaoth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// heals fails every revert until the good-th and notes when each was tried.
type heals struct {
	*fakeInjector
	start time.Time
	tries atomic.Int64
	good  int64
	at    []time.Duration
}

func (h *heals) Revert(ctx context.Context, r Recipe) error {
	h.at = append(h.at, time.Since(h.start)) // one revert of a fault at a time
	if h.tries.Add(1) < h.good {
		return errors.New("tc: device busy")
	}
	return h.fakeInjector.Revert(ctx, r)
}

func scrape(t *testing.T, s *Service) string {
	t.Helper()
	var b bytes.Buffer
	if err := s.Registry().Gather(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// journaled puts one fault into dir's journal, as a dead controller left it.
func journaled(t *testing.T, dir string) {
	t.Helper()
	j, err := openJournal(NewFileJournal(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := j.add(&JournalEntry{ID: "left", Type: ExpTypeNetworkDelay, Recipe: Recipe{"fault": "x"}}); err != nil {
		t.Fatal(err)
	}
}

// A revert that fails is tried again after a pause that doubles up to the
// longest, until the fault is gone. Each failure is counted and published, and
// the fault is listed as failing until then.
func TestRevert_AFailureIsTriedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir, pub := t.TempDir(), &recordingPublisher{}
		journaled(t, dir)
		cfg := DefaultConfig()
		cfg.StateDir, cfg.AbortFile = dir, ""
		cfg.RevertRetry, cfg.RevertRetryMax = 30*time.Second, 2*time.Minute
		s, err := NewService(cfg, Deps{Publisher: pub})
		if err != nil {
			t.Fatal(err)
		}
		inj := &heals{fakeInjector: newFakeInjector(), start: time.Now(), good: 6}
		s.RegisterInjector(ExpTypeNetworkDelay, inj)
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer s.Stop()

		time.Sleep(4 * time.Minute)
		synctest.Wait()
		if m := scrape(t, s); !strings.Contains(m, "chaos_revert_failures_total 4") || !strings.Contains(m, "chaos_reverts_failing 1") {
			t.Errorf("after four failures:\n%s", m)
		}
		if f := fmt.Sprint(s.Stats()["failing_reverts"]); !strings.Contains(f, "failures:4") || !strings.Contains(f, "id:left") {
			t.Errorf("/health lists %s", f)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		want := []time.Duration{0, 30 * time.Second, 90 * time.Second, 210 * time.Second, 330 * time.Second, 450 * time.Second}
		if !slices.Equal(inj.at, want) {
			t.Errorf("tried at %v, want %v", inj.at, want)
		}
		if n := pub.count(TopicRevertFailed); n != 5 {
			t.Errorf("%d failures published, want 5", n)
		}
		if m := scrape(t, s); len(s.JournalEntries()) != 0 || !strings.Contains(m, "chaos_revert_failures_total 5") || !strings.Contains(m, "chaos_reverts_failing 0") {
			t.Errorf("after the revert, journal %v:\n%s", s.JournalEntries(), m)
		}
	})
}

// A stopped controller tries nothing more: the unit's revert-all takes over,
// which itself makes one pass and leaves no timer.
func TestRevert_NoRetryAfterStopOrInRevertAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		journaled(t, dir)
		for name, started := range map[string]bool{"stopped": true, "revert-all": false} {
			cfg := DefaultConfig()
			cfg.StateDir, cfg.AbortFile = dir, ""
			s, err := NewService(cfg, Deps{})
			if err != nil {
				t.Fatal(err)
			}
			inj := &heals{fakeInjector: newFakeInjector(), start: time.Now(), good: 1000}
			s.RegisterInjector(ExpTypeNetworkDelay, inj)
			if started {
				if err := s.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				s.Stop()
			}
			if left, err := s.RevertAll(t.Context()); left != 1 || err == nil {
				t.Errorf("%s: %d left, %v", name, left, err)
			}
			tries := inj.tries.Load()
			time.Sleep(time.Hour)
			synctest.Wait()
			if n := inj.tries.Load(); n != tries {
				t.Errorf("%s: %d more tries", name, n-tries)
			}
		}
	})
}
