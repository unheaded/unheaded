// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package champion

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// ctxStore refuses a write whose context has ended, as a database does.
type ctxStore struct{ *mockStore }

func (s ctxStore) UpdateAction(ctx context.Context, id int64, status, result, errMsg string, ms int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.mockStore.UpdateAction(ctx, id, status, result, errMsg, ms)
}

// A caller that goes away in the middle of a swap kills the script after it
// has stopped the old server: the previous model must come back, and the
// action's row must not stay "planned".
func TestModelSwap_ACallerThatGoesAwayLeavesAModelServing(t *testing.T) {
	c, dir := rollbackChampion(t, "fast")
	t.Setenv("GPU_LEASE_TIMEOUT", "60")
	store := ctxStore{&mockStore{}}
	c.store = store
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		// The script has emptied "active" when the old server is stopped.
		for ctx.Err() == nil {
			b, err := os.ReadFile(filepath.Join(dir, "active"))
			if err == nil && len(b) == 0 {
				cancel()
			}
			time.Sleep(time.Millisecond)
		}
	}()
	_, err := c.ModelSwap(ctx, "slow")
	if err == nil || !strings.Contains(err.Error(), "rolled back to fast") {
		t.Fatalf("err %v, want a rollback", err)
	}
	if errors.Is(err, ErrSwapTimeout) {
		t.Errorf("%v: it did not run out of time", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "active")); strings.TrimSpace(string(b)) != "fast" {
		t.Errorf("serving %q, want fast", b)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if got := store.actions[len(store.actions)-1].Status; got != "failed" {
		t.Errorf("the action's row is %q, want failed", got)
	}
}

// A child of the script that keeps its output open must not hold the call,
// and with it the one swap at a time, past the time limit.
func TestModelStatus_AChildThatHoldsTheOutputDoesNotHoldTheCall(t *testing.T) {
	c, _ := newTestChampion(t)
	dir := filepath.Join(c.config.ProjectRoot, "scripts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/bash\nsleep 120 &\necho $! > \"$0.pid\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "switch-model.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b, _ := os.ReadFile(filepath.Join(dir, "switch-model.sh.pid"))
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	done := make(chan error, 1)
	go func() { _, err := c.ModelStatus(context.Background()); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a script that failed was answered as a status")
		}
	case <-time.After(60 * time.Second):
		t.Fatal("still waiting for a child of the script")
	}
}

func TestHashFile_AFileThatCannotBeReadHasNoHash(t *testing.T) {
	// A directory opens and does not read.
	if h, err := hashFile(t.TempDir()); err == nil {
		t.Errorf("hash %s of what was not read", h)
	}
}

func TestRememberMemory_CutsBetweenCharactersAndRefusesNUL(t *testing.T) {
	c, _ := newTestChampion(t)
	store := &fakeMemoryStore{}
	c.WithMemoryStore(store)
	long := strings.Repeat("a", 49) + strings.Repeat("é", 60)
	if _, err := c.RememberMemory(context.Background(), MemoryRecord{Question: "q", Answer: "a", Source: long, Model: long}); err != nil {
		t.Fatal(err)
	}
	m := store.rows[0]
	if !utf8.ValidString(m.Model) || utf8.RuneCountInString(m.Model) != 50 || !utf8.ValidString(m.Source) || utf8.RuneCountInString(m.Source) != 100 {
		t.Errorf("model %q, source %q", m.Model, m.Source)
	}
	if _, err := c.RememberMemory(context.Background(), MemoryRecord{Question: "q", Answer: "a\x00b"}); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Errorf("err %v, want a refusal that names the NUL", err)
	}
}
