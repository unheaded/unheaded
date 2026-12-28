// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package champion

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var errStoreDown = errors.New("the store refused it")

type brokenKanban struct{ *mockKanbanStore }

func (brokenKanban) CreateTask(context.Context, *KanbanTask) error { return errStoreDown }
func (brokenKanban) UpdateTask(context.Context, string, map[string]any) error {
	return errStoreDown
}

type brokenMemory struct{ fakeMemoryStore }

func (*brokenMemory) Remember(context.Context, MemoryRecord) (int64, error) { return 0, errStoreDown }

// A write its store refused is an error to the caller and a failed row in the
// action log, never a success.
func TestMutations_StoreRefusalIsReported(t *testing.T) {
	ctx := context.Background()
	for name, call := range map[string]func(*Champion) error{
		"kanban_create": func(c *Champion) error { return c.CreateKanbanTask(ctx, &KanbanTask{ID: "1", Title: "t"}) },
		"kanban_update": func(c *Champion) error { return c.UpdateKanbanTask(ctx, "1", map[string]any{"status": "done"}) },
		"memory_write": func(c *Champion) error {
			_, err := c.RememberMemory(ctx, MemoryRecord{Question: "q", Answer: "a", Source: "ui:x"})
			return err
		},
	} {
		c, store := newTestChampion(t)
		cards := newMockKanbanStore()
		cards.tasks["1"] = &KanbanTask{ID: "1"}
		c.WithKanbanStore(brokenKanban{cards}).WithMemoryStore(&brokenMemory{})
		if err := call(c); !errors.Is(err, errStoreDown) {
			t.Errorf("%s = %v", name, err)
		}
		if len(store.actions) != 1 || store.actions[0].Status != "failed" || !strings.Contains(store.actions[0].Error, errStoreDown.Error()) {
			t.Errorf("%s: action log %+v", name, store.actions)
		}
	}
}

type countingScheduler struct{ n int }

func (s *countingScheduler) UpdateSchedule(context.Context, string, map[string]any) (any, error) {
	s.n++
	return nil, nil
}

// The mutations TestMutations_AuditStoreDownFailClosed leaves out.
func TestMutations_AuditStoreDownMemoryScheduleTeach(t *testing.T) {
	ctx := context.Background()
	taught := filepath.Join(t.TempDir(), "zhen-taught")
	if err := os.Mkdir(taught, 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{ProjectRoot: t.TempDir()}, downStore{logErr: errors.New("down")})
	if err != nil {
		t.Fatal(err)
	}
	mem, sched := &fakeMemoryStore{}, &countingScheduler{}
	c = c.WithMemoryStore(mem).WithScheduleUpdater(sched).WithTaughtDir(taught)
	if _, err := c.RememberMemory(ctx, MemoryRecord{Question: "q", Answer: "a", Source: "ui:x"}); !errors.Is(err, ErrAuditUnavailable) || len(mem.rows) != 0 {
		t.Errorf("memory_write = %v, %d rows", err, len(mem.rows))
	}
	if _, err := c.ScheduleUpdate(ctx, "add", map[string]any{}); !errors.Is(err, ErrAuditUnavailable) || sched.n != 0 {
		t.Errorf("schedule_update = %v, %d changes", err, sched.n)
	}
	if _, err := c.teachWrite(ctx, ToolCall{Name: teachTool, Args: teachArgs("a note", "body")}); !errors.Is(err, ErrAuditUnavailable) {
		t.Errorf("teach_write = %v", err)
	}
	if left, err := os.ReadDir(taught); err != nil || len(left) != 0 {
		t.Errorf("a lesson was written with no audit row: %v %v", left, err)
	}
}

// A memory has no end date and is shown to others: no field keeps a secret.
func TestRememberMemory_RedactsEveryField(t *testing.T) {
	c, _ := newTestChampion(t)
	mem := &fakeMemoryStore{}
	c.WithMemoryStore(mem)
	token := "gh" + "p_" + strings.Repeat("a", 36)
	if _, err := c.RememberMemory(context.Background(), MemoryRecord{Question: "q " + token, Answer: "a " + token, Source: "s " + token, Model: "m " + token}); err != nil {
		t.Fatal(err)
	}
	r := mem.rows[0]
	for name, v := range map[string]string{"question": r.Question, "answer": r.Answer, "source": r.Source, "model": r.Model} {
		if strings.Contains(v, "aaaa") || !strings.Contains(v, "REDACTED") {
			t.Errorf("%s = %q", name, v)
		}
	}
}

// What a runbook prints is cut at 64 KiB and says so; a file too large to be
// a runbook is not shown at all.
func TestRunbook_OutputBounds(t *testing.T) {
	needPython(t)
	c, store, p := rbRoot(t, "infra/safe", safeRunbook, entry("infra/safe"))
	script := filepath.Join(c.config.ProjectRoot, "scripts", "run-runbook.py")
	if err := os.WriteFile(script, []byte("print('x' * 200000)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := c.RunbookExecute(context.Background(), "infra/safe", false)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(res.Output, "x"); n != 64<<10 || !strings.Contains(res.Output, "truncated to 64 KiB") {
		t.Errorf("%d bytes of output, ending %q", n, res.Output[len(res.Output)-40:])
	}
	if err := os.WriteFile(p, []byte(safeRunbook+strings.Repeat("#", 256<<10)), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := c.RunbookShow(context.Background(), "infra/safe"); err == nil || !strings.Contains(err.Error(), "over") || out != "" {
		t.Errorf("a runbook past the cap: %d bytes, %v", len(out), err)
	}
	if last := store.actions[len(store.actions)-1]; last.Status != "failed" {
		t.Errorf("action %+v", last)
	}
}

// A source that did not answer is no trusted provenance, beside a trusted one
// or alone: the write waits for a person.
func TestUnavailableSourceHoldsAWrite(t *testing.T) {
	c, _ := newTestChampion(t)
	for _, refs := range [][]Reference{{Unavailable("vor")}, {canonicalRef("t"), Unavailable("vor")}} {
		tc := writeCall(c, "out.txt", "x")
		tc.Justification = refs
		if d, _ := c.AcceptToolCall(context.Background(), tc); d.Allow || !d.PendingConfirmation {
			t.Errorf("%+v: %+v", refs, d)
		}
	}
}

func TestParseModelStatus_Refuses(t *testing.T) {
	for _, raw := range []string{"usage: switch-model.sh", `{}`, `{"active":"fast","models":[]}`, `{"models":[{"key":"fast"},{"key":"--json"}]}`, `{"models":[{"key":"a b"}]}`} {
		if st, err := ParseModelStatus([]byte(raw)); err == nil {
			t.Errorf("%s: %+v", raw, st)
		}
	}
	if st, err := ParseModelStatus([]byte(`{"active":"fast","models":[{"key":"fast"}]}`)); err != nil || st.Active != "fast" {
		t.Errorf("a good status: %+v %v", st, err)
	}
}
