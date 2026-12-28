// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package storage

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/database"
	mdparser "unheaded/services/timeguru/internal/parser"
	"unheaded/services/timeguru/internal/timeline"
)

const fixture = `# Timeline
**STATUS:** Alpha Development
### Age 1: The Alpha Ascension (IN PROGRESS)
#### Epoch 1.1: The Whispering Void Awakens
**Risk:** Medium
**Owner:** Agent 5
- [ ] packet_marker.bpf
- [x] Initial research
#### Epoch 1.2: The Cuirass Takes Form
**Risk:** Low
- [x] Design complete
`

// fakeWell is timeline_milestones in memory, with an updated_at per row.
type fakeWell struct {
	mu     sync.Mutex
	rows   map[string]database.MilestoneRow
	refuse error // every write's answer, when set
	now    time.Time
}

func newFakeWell() *fakeWell {
	return &fakeWell{rows: map[string]database.MilestoneRow{}, now: time.Unix(1_700_000_000, 0)}
}

func (f *fakeWell) ReplaceMilestones(_ context.Context, rows []database.MilestoneRow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return f.refuse
	}
	keep := map[string]database.MilestoneRow{}
	for _, r := range rows {
		r.UpdatedAt = f.now
		keep[r.Key] = r
	}
	f.rows = keep
	return nil
}

func (f *fakeWell) UpdateMilestone(_ context.Context, key string, progress int, status string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return f.refuse
	}
	r, ok := f.rows[key]
	if !ok {
		return database.ErrMilestoneNotFound
	}
	r.ProgressPct, r.Status, r.UpdatedAt = progress, status, f.now
	f.rows[key] = r
	return nil
}

func (f *fakeWell) NewerThan(_ context.Context, t time.Time) (map[string]database.MilestoneRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]database.MilestoneRow{}
	for k, r := range f.rows {
		if r.UpdatedAt.After(t) {
			out[k] = r
		}
	}
	return out, nil
}

func parseFixture(t *testing.T) *timeline.Timeline {
	t.Helper()
	tl, err := (&mdparser.MarkdownParser{}).ParseContent(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(tl.Milestones) < 2 {
		t.Fatalf("fixture parsed to %d milestones", len(tl.Milestones))
	}
	return tl
}

// The file is the source: loading it writes every milestone to the Well.
func TestFileIsTheSource(t *testing.T) {
	tl := parseFixture(t)
	w := newFakeWell()
	s := New()
	if err := s.Attach(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	if err := s.Load(context.Background(), tl, w.now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(w.rows) != len(tl.Milestones) {
		t.Fatalf("the Well holds %d rows, the file %d milestones", len(w.rows), len(tl.Milestones))
	}
	for _, m := range tl.Milestones {
		r, ok := w.rows[m.ID]
		if !ok || r.Name != m.Name || r.Status != m.Status || r.ProgressPct != m.Progress || r.Risk != m.Risk {
			t.Errorf("milestone %s: row %+v", m.ID, r)
		}
	}
}

// A row updated through the API after the file's modification time keeps
// its status and progress over the file's at start; an older one takes
// the file's.
func TestUpdateSurvivesRestartWhenNewer(t *testing.T) {
	tl := parseFixture(t)
	newer, older := tl.Milestones[0], tl.Milestones[1]
	w := newFakeWell()
	fileMod := w.now
	w.rows[newer.ID] = database.MilestoneRow{Key: newer.ID, Name: newer.Name, Status: "blocked", ProgressPct: 40, UpdatedAt: fileMod.Add(time.Minute)}
	w.rows[older.ID] = database.MilestoneRow{Key: older.ID, Name: older.Name, Status: "blocked", ProgressPct: 40, UpdatedAt: fileMod.Add(-time.Minute)}

	s := New()
	if err := s.Attach(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	if err := s.Load(context.Background(), tl, fileMod); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTimeline(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	gn, _ := got.GetMilestoneByID(newer.ID)
	if gn.Status != "blocked" || gn.Progress != 40 {
		t.Errorf("newer row: %s %d%%, want the API's blocked 40%%", gn.Status, gn.Progress)
	}
	gold, _ := got.GetMilestoneByID(older.ID)
	if gold.Status != older.Status || gold.Progress != older.Progress {
		t.Errorf("older row: %s %d%%, want the file's %s %d%%", gold.Status, gold.Progress, older.Status, older.Progress)
	}
	if r := w.rows[newer.ID]; r.Status != "blocked" || r.ProgressPct != 40 {
		t.Errorf("the Well lost the newer update: %+v", r)
	}
}

// Without the Well, timeguru serves the parsed file, refuses writes, says
// it is waiting, and connects when the Well comes.
func TestWellDownServesReadOnly(t *testing.T) {
	tl := parseFixture(t)
	s := New()
	if err := s.Load(context.Background(), tl, time.Now()); err != nil {
		t.Fatalf("a file load without the Well: %v", err)
	}
	if got, err := s.GetTimeline(context.Background()); err != nil || len(got.Milestones) != len(tl.Milestones) {
		t.Fatalf("GetTimeline without the Well: %v", err)
	}
	if err := s.UpdateMilestone(context.Background(), tl.Milestones[0].ID, 10, "in_progress"); !errors.Is(err, ErrWellUnavailable) {
		t.Errorf("update without the Well: %v, want ErrWellUnavailable", err)
	}
	other := parseFixture(t)
	other.Vision = "imported"
	if err := s.SaveTimeline(context.Background(), other); !errors.Is(err, ErrWellUnavailable) {
		t.Errorf("import without the Well: %v, want ErrWellUnavailable", err)
	}
	if got, _ := s.GetTimeline(context.Background()); got.Vision == "imported" {
		t.Error("a refused import is served")
	}
	if st := s.WellState(); st != "waiting" {
		t.Errorf("WellState = %q, want waiting", st)
	}

	w := newFakeWell()
	var mu sync.Mutex
	tries := 0
	connect := func(context.Context) (Backend, error) {
		mu.Lock()
		defer mu.Unlock()
		tries++
		if tries < 3 {
			return nil, errors.New("connection refused")
		}
		return w, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s.Connect(ctx, connect, time.Millisecond, 4*time.Millisecond)
	if st := s.WellState(); st != "connected" {
		t.Fatalf("after the third try WellState = %q, want connected", st)
	}
	if len(w.rows) != len(tl.Milestones) {
		t.Errorf("on connecting, the Well got %d rows, want the file's %d", len(w.rows), len(tl.Milestones))
	}
	if err := s.UpdateMilestone(context.Background(), tl.Milestones[0].ID, 10, "in_progress"); err != nil {
		t.Errorf("update once connected: %v", err)
	}
	if err := s.UpdateMilestone(context.Background(), "no-such", 10, "in_progress"); !errors.Is(err, ErrMilestoneNotFound) {
		t.Errorf("unknown milestone: %v, want ErrMilestoneNotFound", err)
	}
}

// A change the Well refuses is not served: a restart would lose it. A file is
// served either way, and the refusal is said.
func TestAWriteTheWellRefusesIsNotServed(t *testing.T) {
	ctx := context.Background()
	w := newFakeWell()
	s := New()
	if err := s.Attach(ctx, w); err != nil {
		t.Fatal(err)
	}
	tl := parseFixture(t)
	if err := s.Load(ctx, tl, w.now); err != nil {
		t.Fatal(err)
	}
	w.refuse = errors.New("read-only transaction")
	id := tl.Milestones[0].ID
	if err := s.UpdateMilestone(ctx, id, 77, "blocked"); !errors.Is(err, w.refuse) {
		t.Errorf("update: %v", err)
	}
	other := parseFixture(t)
	other.Vision = "imported"
	if err := s.SaveTimeline(ctx, other); !errors.Is(err, w.refuse) {
		t.Errorf("import: %v", err)
	}
	got, err := s.GetTimeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := got.GetMilestoneByID(id); m.Progress == 77 || got.Vision == "imported" {
		t.Errorf("served what the Well refused: %+v, vision %q", m, got.Vision)
	}
	other.Vision = "from the file"
	if err := s.Load(ctx, other, w.now); !errors.Is(err, w.refuse) || errors.Is(err, ErrRefused) {
		t.Errorf("load: %v", err)
	}
	if got, _ := s.GetTimeline(ctx); got.Vision != "from the file" {
		t.Errorf("vision %q, want the file's", got.Vision)
	}
}

// What the API changed is in the Well and served, and a bad value is neither.
func TestUpdateReachesTheWell(t *testing.T) {
	ctx := context.Background()
	w := newFakeWell()
	s := New()
	if err := s.Attach(ctx, w); err != nil {
		t.Fatal(err)
	}
	tl := parseFixture(t)
	if err := s.Load(ctx, tl, w.now); err != nil {
		t.Fatal(err)
	}
	id := tl.Milestones[0].ID
	if err := s.UpdateMilestone(ctx, id, 77, "blocked"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id       string
		progress int
		status   string
		want     error
	}{
		{"", 1, "pending", ErrEmptyMilestoneID}, {id, -1, "pending", ErrInvalidProgress},
		{id, 101, "pending", ErrInvalidProgress}, {id, 1, "planned", ErrInvalidStatus},
	} {
		if err := s.UpdateMilestone(ctx, c.id, c.progress, c.status); !errors.Is(err, c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	got, err := s.GetTimeline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m, _ := got.GetMilestoneByID(id); m.Progress != 77 || m.Status != "blocked" {
		t.Errorf("served %+v", m)
	}
	if r := w.rows[id]; r.ProgressPct != 77 || r.Status != "blocked" {
		t.Errorf("the Well holds %+v", r)
	}
	got.Milestones[0].Progress = 1 // a caller's copy is its own
	if again, _ := s.GetTimeline(ctx); again.Milestones[0].Progress == 1 {
		t.Error("a caller changed the timeline that is served")
	}
}

// Policy: timeguru has one home. No non-test file under services/timeguru
// imports the SQLite driver.
func TestNoSQLite(t *testing.T) {
	root := filepath.Join("..", "..")
	read := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		read++
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "modernc.org/sqlite" {
				t.Errorf("%s imports modernc.org/sqlite", path)
			}
		}
		return nil
	})
	if err != nil || read < 5 {
		t.Fatalf("read %d files: %v", read, err)
	}
}

// poolWell is a connection that fails its first writes and counts closes.
type poolWell struct {
	*fakeWell
	fail   func() error
	closed *int
	mu     *sync.Mutex
}

func (p *poolWell) ReplaceMilestones(ctx context.Context, rows []database.MilestoneRow) error {
	if err := p.fail(); err != nil {
		return err
	}
	return p.fakeWell.ReplaceMilestones(ctx, rows)
}

func (p *poolWell) Close() error {
	p.mu.Lock()
	*p.closed++
	p.mu.Unlock()
	return nil
}

// REV-4: a connection whose first write fails is closed before the next
// try opens another; the one that attaches is closed by Close.
func TestFailedAttachClosesItsPool(t *testing.T) {
	s := New()
	if err := s.Load(context.Background(), parseFixture(t), time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	opened, closed, writes := 0, 0, 0
	connect := func(context.Context) (Backend, error) {
		mu.Lock()
		opened++
		mu.Unlock()
		return &poolWell{fakeWell: newFakeWell(), closed: &closed, mu: &mu, fail: func() error {
			mu.Lock()
			defer mu.Unlock()
			writes++
			if writes <= 3 {
				return errors.New("the Well refused the write")
			}
			return nil
		}}, nil
	}
	s.Connect(context.Background(), connect, time.Millisecond, time.Millisecond)
	mu.Lock()
	if opened != 4 || closed != 3 {
		t.Fatalf("opened %d pools and closed %d; want 4 opened, the 3 that failed closed", opened, closed)
	}
	mu.Unlock()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if closed != 4 {
		t.Fatalf("Close closed %d pools in all, want 4 (SetCloser was never called)", closed)
	}
}

// REV-4: a milestone the Well cannot hold (milestone_key VARCHAR(64), name
// up to 500 characters) is refused at Load and import, before memory or
// the Well change, so the first write cannot fail on it for ever.
func TestMilestoneTheWellCannotHoldRefused(t *testing.T) {
	cases := map[string]func(*timeline.Milestone){
		"id 65":    func(m *timeline.Milestone) { m.ID = strings.Repeat("a", 65) },
		"name 501": func(m *timeline.Milestone) { m.Name = strings.Repeat("n", 501) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := New()
			w := newFakeWell()
			if err := s.Attach(context.Background(), w); err != nil {
				t.Fatal(err)
			}
			good := parseFixture(t)
			if err := s.Load(context.Background(), good, w.now.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			bad := parseFixture(t)
			mutate(bad.Milestones[0])
			if err := s.Load(context.Background(), bad, w.now.Add(-time.Hour)); !errors.Is(err, ErrWellLimit) {
				t.Errorf("Load: err %v, want ErrWellLimit", err)
			}
			if err := s.SaveTimeline(context.Background(), bad); !errors.Is(err, ErrWellLimit) {
				t.Errorf("SaveTimeline: err %v, want ErrWellLimit", err)
			}
			got, _ := s.GetTimeline(context.Background())
			if got.Milestones[0].ID != good.Milestones[0].ID || got.Milestones[0].Name != good.Milestones[0].Name {
				t.Error("a refused timeline replaced the one in memory")
			}
		})
	}
	// 64 characters fit.
	s := New()
	tl := parseFixture(t)
	tl.Milestones[0].ID = strings.Repeat("é", 64)
	if err := s.Load(context.Background(), tl, time.Unix(0, 0)); err != nil {
		t.Errorf("a 64-character id: %v", err)
	}
}

// hungWell never answers a write until its context ends.
type hungWell struct{ *fakeWell }

func (h hungWell) ReplaceMilestones(ctx context.Context, _ []database.MilestoneRow) error {
	<-ctx.Done()
	return ctx.Err()
}

// REV-4: the first write has a deadline; a Well that accepts the
// connection and never answers does not hold the store's lock for ever.
func TestAttachHasADeadline(t *testing.T) {
	old := wellTimeout
	wellTimeout = 50 * time.Millisecond
	t.Cleanup(func() { wellTimeout = old })
	s := New()
	if err := s.Load(context.Background(), parseFixture(t), time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Attach(context.Background(), hungWell{newFakeWell()}) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Attach to a hung Well: %v, want a deadline", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("Attach to a hung Well did not return")
	}
	if _, err := s.GetTimeline(context.Background()); err != nil {
		t.Fatalf("reads after a hung Attach: %v", err)
	}
}
