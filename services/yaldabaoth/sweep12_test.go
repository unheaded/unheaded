// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package yaldabaoth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/database"
	"unheaded/pkg/sloguard"
	wotanClient "unheaded/pkg/wotan-client"
)

// memJournal is a JournalStore in memory whose writes can be made to fail.
type memJournal struct {
	mu                sync.Mutex
	loaded            []*JournalEntry
	added, removed    []string
	addErr, removeErr error
}

func (m *memJournal) Mode() string                                  { return "mem" }
func (m *memJournal) Load(context.Context) ([]*JournalEntry, error) { return m.loaded, nil }

func (m *memJournal) Add(_ context.Context, e *JournalEntry, _ []*JournalEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.addErr != nil {
		return m.addErr
	}
	m.added = append(m.added, e.ID)
	return nil
}

func (m *memJournal) Remove(_ context.Context, id, _ string, _ []*JournalEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.removeErr != nil {
		return m.removeErr
	}
	m.removed = append(m.removed, id)
	return nil
}

func (m *memJournal) setRemoveErr(err error) {
	m.mu.Lock()
	m.removeErr = err
	m.mu.Unlock()
}

// hookInjector runs the hooks it has around a fakeInjector.
type hookInjector struct {
	*fakeInjector
	budget   time.Duration
	plan     func()
	inject   func()
	revert   func(ctx context.Context, r Recipe) error
	verified error
}

func (h *hookInjector) RevertBudget() time.Duration { return h.budget }

func (h *hookInjector) Plan(ctx context.Context, t ResolvedTarget, p Params) (Recipe, error) {
	if h.plan != nil {
		h.plan()
	}
	return h.fakeInjector.Plan(ctx, t, p)
}

func (h *hookInjector) Inject(ctx context.Context, t ResolvedTarget, p Params, r Recipe) error {
	if h.inject != nil {
		h.inject()
	}
	return h.fakeInjector.Inject(ctx, t, p, r)
}

func (h *hookInjector) Revert(ctx context.Context, r Recipe) error {
	if h.revert != nil {
		if err := h.revert(ctx, r); err != nil {
			return err
		}
	}
	return h.fakeInjector.Revert(ctx, r)
}

func (h *hookInjector) Reverted(ctx context.Context, r Recipe) (bool, error) {
	if h.verified != nil {
		return false, h.verified
	}
	return h.fakeInjector.Reverted(ctx, r)
}

func (fx *fixture) hook() *hookInjector {
	h := &hookInjector{fakeInjector: fx.inj}
	fx.s.RegisterInjector(ExpTypeNetworkDelay, h)
	return h
}

func entry(id, fault string) *JournalEntry {
	return &JournalEntry{ID: id, Type: ExpTypeNetworkDelay, Recipe: Recipe{"fault": fault},
		Created: time.Now().UTC(), Expires: time.Now().UTC().Add(time.Hour)}
}

// --- the time a revert gets ---

// A revert gets the time its injector asks for. It got 30 s whatever it
// asked: an instance that Cuirass healed in 31 to 90 s was called not
// reverted, and a killed unit was never started, because the 30 s wait for
// its own Restart= had used the time up.
func TestRevert_GetsItsInjectorsBudget(t *testing.T) {
	fx := newFixture(t)
	h := fx.hook()
	h.budget = 7 * time.Minute
	var left time.Duration
	h.revert = func(ctx context.Context, _ Recipe) error {
		d, _ := ctx.Deadline()
		left = time.Until(d)
		return nil
	}
	e := fx.wait(t, fx.start(t, delayExp("steel-echo-v2-0", 20*time.Millisecond)).ID)
	if !e.Results.Reverted || left < 6*time.Minute || left > h.budget {
		t.Fatalf("reverted %v with %v to do it, want about %v", e.Results.Reverted, left, h.budget)
	}
}

func TestRevertBudget(t *testing.T) {
	kill, stop := NewSystemdKill(nil, "east", east, nil), NewSystemdStop(nil, "east", east, nil)
	container := NewContainerInjector(nil, "kill", 0, nil)
	for name, c := range map[string]struct {
		inj  Injector
		more time.Duration // than this
	}{
		"a killed unit: the wait for Restart=, then a whole start": {kill, kill.inactiveGrace + revertTimeout},
		"a container: its MTTR":                         {container, defaultMTTR},
		"a stopped unit":                                {stop, revertTimeout - 1},
		"an injector that asks for less than the usual": {&hookInjector{budget: time.Second}, revertTimeout - 1},
		"an injector that asks for nothing":             {newFakeInjector(), revertTimeout - 1},
	} {
		if got := revertBudget(c.inj); got <= c.more {
			t.Errorf("%s: %v, want more than %v", name, got, c.more)
		}
	}
}

// One fault that takes long to heal does not hold up the others: revert-all
// runs under the unit's stop timeout.
func TestRevertAll_ASlowFaultDoesNotHoldUpTheRest(t *testing.T) {
	st := &memJournal{loaded: []*JournalEntry{entry("a", "slow"), entry("b", "quick")}}
	s, err := NewService(&Config{Journal: st}, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	h := &hookInjector{fakeInjector: newFakeInjector()}
	h.active["slow"], h.active["quick"] = true, true
	release := make(chan struct{})
	h.revert = func(_ context.Context, r Recipe) error {
		if r["fault"] == "slow" {
			<-release
		}
		return nil
	}
	s.RegisterInjector(ExpTypeNetworkDelay, h)
	done := make(chan int, 1)
	go func() { left, _ := s.RevertAll(context.Background()); done <- left }()
	defer func() {
		close(release)
		if left := <-done; left != 0 {
			t.Errorf("%d fault(s) left", left)
		}
		if n := len(s.reverting); n != 0 {
			t.Errorf("%d revert lock(s) kept for faults that are gone", n)
		}
	}()
	waitFor(t, "the quick fault's revert while the slow one heals", func() bool {
		es := s.JournalEntries()
		return len(es) == 1 && es[0].ID == "a"
	})
}

// Two callers never revert one fault at the same time.
func TestRevert_OneAtATimePerFault(t *testing.T) {
	st := &memJournal{loaded: []*JournalEntry{entry("a", "x")}}
	s, err := NewService(&Config{Journal: st}, Deps{})
	if err != nil {
		t.Fatal(err)
	}
	h := &hookInjector{fakeInjector: newFakeInjector()}
	h.active["x"] = true
	var mu sync.Mutex
	in, most := 0, 0
	h.revert = func(context.Context, Recipe) error {
		mu.Lock()
		in++
		most = max(most, in)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		in--
		mu.Unlock()
		return nil
	}
	s.RegisterInjector(ExpTypeNetworkDelay, h)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { s.revertEntry("a", "test") })
	}
	wg.Wait()
	if most != 1 || h.reverts != 1 || len(st.removed) != 1 {
		t.Fatalf("%d at once, %d reverts, removed %v", most, h.reverts, st.removed)
	}
}

// --- the journal ---

// What a crash leaves is what is on disk: the entry is in the file before
// the fault is in place.
func TestJournal_OnDiskBeforeTheFault(t *testing.T) {
	fx := newFixture(t)
	var onDisk []*JournalEntry
	var loadErr error
	fx.hook().inject = func() { onDisk, loadErr = NewFileJournal(fx.dir).Load(context.Background()) }
	exp := fx.start(t, delayExp("steel-echo-v2-0", 20*time.Millisecond))
	fx.wait(t, exp.ID)
	if loadErr != nil || len(onDisk) != 1 || onDisk[0].ID != exp.ID || onDisk[0].Recipe["fault"] != "lxd/steel-echo-v2-0" {
		t.Fatalf("journal file at injection: %+v, %v", onDisk, loadErr)
	}
}

func TestJournal_NothingInjectedWhenItCannotBeWritten(t *testing.T) {
	fx := newFixture(t, func(c *Config, _ *Deps) { c.Journal = &memJournal{addErr: errors.New("disk full")} })
	e := fx.wait(t, fx.start(t, delayExp("steel-echo-v2-0", time.Second)).ID)
	if e.Status != StatusFailed || !strings.Contains(e.Results.Message, "disk full") || e.Results.Success {
		t.Fatalf("%s %+v", e.Status, e.Results)
	}
	if fx.inj.injectedCount() != 0 || len(fx.s.JournalEntries()) != 0 {
		t.Fatal("a fault nobody could revert after a crash was injected")
	}
}

// Every way a revert can go wrong keeps the entry for the next pass.
func TestRevert_AFailureKeepsTheEntry(t *testing.T) {
	st := &memJournal{}
	for name, c := range map[string]struct {
		set   func(*fixture, *hookInjector)
		cause string
	}{
		"the revert fails":         {func(fx *fixture, _ *hookInjector) { fx.inj.revertErr = errors.New("tc said no") }, "tc said no"},
		"the check fails":          {func(_ *fixture, h *hookInjector) { h.verified = errors.New("cannot look") }, "cannot look"},
		"no injector for its type": {func(fx *fixture, _ *hookInjector) { fx.s.RegisterInjector(ExpTypeNetworkDelay, nil) }, "no injector"},
		"the journal cannot close": {func(*fixture, *hookInjector) { st.setRemoveErr(errors.New("well down")) }, "well down"},
	} {
		t.Run(name, func(t *testing.T) {
			st.setRemoveErr(nil)
			fx := newFixture(t, func(c *Config, _ *Deps) { c.Journal = st })
			h := fx.hook()
			h.inject = func() { c.set(fx, h) }
			e := fx.wait(t, fx.start(t, delayExp("steel-echo-v2-0", 20*time.Millisecond)).ID)
			if e.Results.Success || e.Results.Reverted || len(e.Results.Findings) != 1 || !strings.Contains(e.Results.Findings[0].Description, c.cause) {
				t.Errorf("result %+v, want one finding about %q", e.Results, c.cause)
			}
			if len(fx.s.JournalEntries()) != 1 || fx.pub.count(TopicRevertFailed) != 1 {
				t.Errorf("journal %d, revert_failed events %d; want 1 and 1", len(fx.s.JournalEntries()), fx.pub.count(TopicRevertFailed))
			}
		})
	}
}

func TestJournal_AmbiguousIDsAreFatal(t *testing.T) {
	for name, es := range map[string][]*JournalEntry{
		"no id": {entry("", "x")}, "the same id twice": {entry("a", "x"), entry("a", "y")}, "null": {nil},
	} {
		if _, err := NewService(&Config{Journal: &memJournal{loaded: es}}, Deps{}); err == nil {
			t.Errorf("%s: loaded; one of the faults would be forgotten", name)
		}
	}
}

// Moving the file journal into the Well: the Well first, then the file, so a
// failure at any point leaves every fault in at least one of the two.
func TestImportFileJournal(t *testing.T) {
	setup := func(t *testing.T, es ...*JournalEntry) string {
		dir := t.TempDir()
		if err := NewFileJournal(dir).(*fileJournalStore).save(es); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	inFile := func(t *testing.T, dir string) int {
		es, err := NewFileJournal(dir).Load(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return len(es)
	}
	t.Run("moved", func(t *testing.T) {
		dir, st := setup(t, entry("a", "x"), entry("b", "y")), &memJournal{}
		if err := importFileJournal(dir, st, nil); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(st.added, []string{"a", "b"}) || inFile(t, dir) != 0 {
			t.Fatalf("added %v, %d left in the file", st.added, inFile(t, dir))
		}
	})
	t.Run("the Well refuses", func(t *testing.T) {
		dir := setup(t, entry("a", "x"))
		if err := importFileJournal(dir, &memJournal{addErr: errors.New("well down")}, nil); err == nil || inFile(t, dir) != 1 {
			t.Fatalf("err %v, %d left in the file; want an error and the entry kept", err, inFile(t, dir))
		}
	})
	t.Run("moved before a crash", func(t *testing.T) {
		dir := setup(t, entry("a", "x"))
		if err := importFileJournal(dir, &memJournal{addErr: fmt.Errorf("append: %w", database.ErrDuplicate)}, nil); err != nil || inFile(t, dir) != 0 {
			t.Fatalf("err %v, %d left in the file; want it emptied", err, inFile(t, dir))
		}
	})
	t.Run("no id", func(t *testing.T) {
		dir := setup(t, entry("", "x"))
		if err := importFileJournal(dir, &memJournal{}, nil); err == nil || inFile(t, dir) != 1 {
			t.Fatalf("err %v, %d left", err, inFile(t, dir))
		}
	})
}

// --- the target, again ---

func TestRun_TargetIsCheckedAgainBeforeTheFault(t *testing.T) {
	fx := newFixture(t)
	fx.hook().plan = func() {
		fx.res.mu.Lock()
		delete(fx.res.inst["steel-echo-v2-0"].Labels, "chaos")
		fx.res.mu.Unlock()
	}
	e := fx.wait(t, fx.start(t, delayExp("steel-echo-v2-0", time.Second)).ID)
	if e.Status != StatusFailed || !strings.Contains(e.Results.Message, "no longer allowed") {
		t.Fatalf("%s %q", e.Status, e.Results.Message)
	}
	if fx.inj.injectedCount() != 0 || len(fx.s.JournalEntries()) != 0 {
		t.Fatal("a target that had left the allowlist was hit")
	}
}

// --- who may stop a run, and who may not ---

func TestStop_NothingStartsAfterIt(t *testing.T) {
	fx := newFixture(t)
	fx.s.Stop()
	if _, err := fx.s.StartExperiment(context.Background(), delayExp("steel-echo-v2-0", time.Second)); !isRefusal(err, RefuseStopped) {
		t.Fatalf("after Stop: %v", err)
	}

	g := &abortingGuard{fakeGuard: okGuard()}
	fx = newFixture(t, func(_ *Config, d *Deps) { d.Guard = g })
	g.abort = func() { fx.s.Stop() } // while the envelope is being checked
	if _, err := fx.s.StartExperiment(context.Background(), delayExp("steel-echo-v2-0", time.Second)); !isRefusal(err, RefuseStopped) {
		t.Fatalf("Stop during the checks: %v", err)
	}
	if fx.inj.injectedCount() != 0 {
		t.Fatal("injected after Stop")
	}
}

type abortSourceFunc func(ctx context.Context, topic, name string, onMsg func(*wotanClient.Message)) error

func (f abortSourceFunc) SubscribeWithRetry(ctx context.Context, topic, name string, onMsg func(*wotanClient.Message)) error {
	return f(ctx, topic, name, onMsg)
}

// Start joins Wotan's chaos.abort, and a message there stops a run.
func TestStart_SubscribesToChaosAbort(t *testing.T) {
	handler := make(chan func(*wotanClient.Message), 1)
	var topic, name string
	fx := newFixture(t, func(_ *Config, d *Deps) {
		d.Subscriber = abortSourceFunc(func(ctx context.Context, to, na string, onMsg func(*wotanClient.Message)) error {
			topic, name = to, na
			handler <- onMsg
			<-ctx.Done()
			return ctx.Err()
		})
	})
	var onMsg func(*wotanClient.Message)
	select {
	case onMsg = <-handler:
	case <-time.After(10 * time.Second):
		t.Fatal("chaos.abort was never subscribed to")
	}
	if topic != "chaos.abort" || name != WotanName {
		t.Fatalf("joined %q as %q", topic, name)
	}
	exp := fx.start(t, delayExp("steel-echo-v2-0", time.Minute))
	waitFor(t, "injection", func() bool { return fx.inj.activeCount() == 1 })
	onMsg(&wotanClient.Message{Topic: topic, Payload: "{}"})
	if e := fx.wait(t, exp.ID); e.Status != StatusAborted || !e.Results.Reverted {
		t.Fatalf("%s %+v", e.Status, e.Results)
	}
}

func TestReplayed_RemembersABoundedNumber(t *testing.T) {
	fx := newFixture(t)
	for i := range maxSeenAborts + 5 {
		fx.s.replayed(&wotanClient.Message{MessageID: fmt.Sprint(i)})
	}
	if a, b := len(fx.s.seenAborts), len(fx.s.seenOrder); a != maxSeenAborts || b != maxSeenAborts {
		t.Fatalf("remembers %d and %d, want %d", a, b, maxSeenAborts)
	}
	if !fx.s.replayed(&wotanClient.Message{MessageID: fmt.Sprint(maxSeenAborts + 4)}) {
		t.Fatal("forgot the newest instead of the oldest")
	}
}

func TestRunAndWait_AnEndedContextRevertsFirst(t *testing.T) {
	fx := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for fx.inj.activeCount() == 0 && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	time.AfterFunc(20*time.Second, cancel)
	e, err := fx.s.RunAndWait(ctx, delayExp("steel-echo-v2-0", time.Minute))
	if err != nil || e.Status != StatusAborted || fx.inj.activeCount() != 0 || len(fx.s.JournalEntries()) != 0 {
		t.Fatalf("err %v, %+v, active %d", err, e, fx.inj.activeCount())
	}
}

// An experiment started over HTTP outlives its request.
func TestStart_TheCallersContextDoesNotEndTheRun(t *testing.T) {
	fx := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	exp, err := fx.s.StartExperiment(ctx, delayExp("steel-echo-v2-0", 100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if e := fx.wait(t, exp.ID); e.Status != StatusCompleted || !e.Results.Success {
		t.Fatalf("%s %+v", e.Status, e.Results)
	}
}

func TestStart_TheAllowlistCapsConcurrency(t *testing.T) {
	fx := newFixture(t, func(c *Config, _ *Deps) { c.MaxConcurrentExperiments = 5 }) // the allowlist says 1
	fx.start(t, delayExp("steel-echo-v2-0", time.Minute))
	if _, err := fx.s.StartExperiment(context.Background(), delayExp("steel-echo-v2-1", time.Minute)); !isRefusal(err, RefuseConcurrency) {
		t.Fatalf("a second experiment: %v", err)
	}
}

func TestStart_IgnoresAResultInTheRequest(t *testing.T) {
	fx := newFixture(t)
	in := delayExp("steel-echo-v2-0", 20*time.Millisecond)
	in.Status, in.Results = StatusCompleted, &ExperimentResult{Success: true, Message: "all good"}
	in.CompletedAt = &time.Time{}
	got := fx.start(t, in)
	if got.Status != StatusRunning || got.Results.Success || got.Results.Message != "" || got.CompletedAt != nil {
		t.Fatalf("%s %+v completed %v", got.Status, got.Results, got.CompletedAt)
	}
}

// --- steady state ---

// The verdict is what holds after the revert.
func TestVerdict_NeedsTheSteadyStateBack(t *testing.T) {
	t.Run("guard", func(t *testing.T) {
		fx := newFixture(t, func(c *Config, _ *Deps) { c.SafetyCheckInterval = time.Hour })
		fx.hook().revert = func(context.Context, Recipe) error {
			fx.guard.set(sloguard.Verdict{Reason: "burning"}, nil)
			return nil
		}
		e := fx.wait(t, fx.start(t, delayExp("steel-echo-v2-0", 20*time.Millisecond)).ID)
		if e.Status != StatusCompleted || !e.Results.Reverted || e.Results.HypothesisValid || e.Results.Success {
			t.Fatalf("%s %+v", e.Status, e.Results)
		}
	})
	t.Run("probes", func(t *testing.T) {
		fx := newFixture(t)
		var mu sync.Mutex
		status := http.StatusOK
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			w.WriteHeader(status)
		}))
		defer srv.Close()
		fx.s.setProbeURL(func(*InstanceInfo, Probe) (string, error) { return srv.URL, nil })
		fx.hook().revert = func(context.Context, Recipe) error {
			mu.Lock()
			status = http.StatusBadGateway
			mu.Unlock()
			return nil
		}
		in := delayExp("steel-echo-v2-0", 20*time.Millisecond)
		in.SteadyState = &SteadyState{Probes: []Probe{{Name: "h", Port: 80, Path: "/health"}}}
		e := fx.wait(t, fx.start(t, in).ID)
		if e.Status != StatusCompleted || !e.Results.Reverted || e.Results.HypothesisValid || e.Results.Success {
			t.Fatalf("%s %+v", e.Status, e.Results)
		}
		if n := len(e.Results.SteadyStateProbes); n != 2 {
			t.Errorf("%d probe results, want before and after only: probes abort nothing without abort_below", n)
		}
	})
}

func TestSteadyState_AnUnreadableGuardAborts(t *testing.T) {
	fx := newFixture(t)
	exp := fx.start(t, delayExp("steel-echo-v2-0", time.Minute))
	waitFor(t, "injection", func() bool { return fx.inj.activeCount() == 1 })
	fx.guard.set(sloguard.Verdict{}, errors.New("victoria down"))
	e := fx.wait(t, exp.ID)
	if e.Status != StatusAborted || !strings.Contains(e.Results.AbortReason, "victoria down") || !e.Results.Reverted {
		t.Fatalf("%s %+v", e.Status, e.Results)
	}
}

// Without abort_below failing probes measure the impact; they stop nothing.
func TestSteadyState_ProbesWithoutAbortBelowStopNothing(t *testing.T) {
	fx := newFixture(t)
	e := delayExp("steel-echo-v2-0", time.Minute)
	e.SteadyState = &SteadyState{Probes: []Probe{{Name: "bad", Port: 0, Path: "/"}}}
	if path, why := fx.s.shouldAbort(context.Background(), e); why != "" {
		t.Fatalf("aborted by %s: %s", path, why)
	}
	e.SteadyState.AbortBelow = 0.5
	if path, _ := fx.s.shouldAbort(context.Background(), e); path != "probes" {
		t.Fatalf("with abort_below: %q", path)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProbe_TimeoutAndPort(t *testing.T) {
	var left time.Duration
	calls := 0
	fx := newFixture(t, func(_ *Config, d *Deps) {
		d.HTTPClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			dl, _ := r.Context().Deadline()
			left = time.Until(dl)
			return &http.Response{StatusCode: 200, Body: http.NoBody, Request: r}, nil
		})}
	})
	e := delayExp("steel-echo-v2-0", time.Minute)
	if r := fx.s.runProbe(context.Background(), e, Probe{Port: 80, Path: "/", TimeoutMS: 3_600_000}); !r.Success || left > maxProbeTimeout {
		t.Errorf("a probe asking for an hour got %v: %+v", left, r)
	}
	calls = 0
	for _, port := range []int{-1, 0, 65536} {
		if r := fx.s.runProbe(context.Background(), e, Probe{Port: port, Path: "/"}); r.Success || !strings.Contains(r.Error, "out of range") {
			t.Errorf("port %d: %+v", port, r)
		}
	}
	if calls != 0 {
		t.Errorf("%d requests to a port out of range", calls)
	}
}

// --- the abort file ---

// A file that cannot be looked at counts as there.
func TestAbortFile_UnreadableCountsAsPresent(t *testing.T) {
	plain := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fx := newFixture(t, func(c *Config, _ *Deps) { c.AbortFile = filepath.Join(plain, "ABORT") }) // ENOTDIR
	if _, err := fx.s.StartExperiment(context.Background(), delayExp("steel-echo-v2-0", time.Second)); !isRefusal(err, RefuseAbortFile) {
		t.Fatalf("err %v", err)
	}
}

// --- the allowlist's limits ---

func TestAllowlist_Limits(t *testing.T) {
	a := testAllowlist(t)
	for name, c := range map[string]struct {
		def time.Duration
		mut func(*Experiment)
	}{
		"an unknown parameter":        {time.Minute, func(e *Experiment) { e.Parameters["rate"] = 1.0 }},
		"duplicates over the limit":   {time.Minute, func(e *Experiment) { e.Parameters["duplicate_percent"] = 51.0 }},
		"a negative duration":         {time.Minute, func(e *Experiment) { e.Schedule.Duration = -time.Second }},
		"no duration, a long default": {time.Hour, func(e *Experiment) { e.Schedule = nil }},
	} {
		e := delayExp("steel-echo-v2-0", time.Minute)
		c.mut(e)
		env := checkEnv(newResolver(), "west")
		env.DefaultDuration = c.def
		if _, err := a.Check(context.Background(), e, env); !isRefusal(err, RefuseLimits) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var none *Allowlist
	if _, err := none.Check(context.Background(), delayExp("steel-echo-v2-0", time.Minute), CheckEnv{}); !isRefusal(err, RefuseAllowlist) {
		t.Errorf("no allowlist: %v", err)
	}
	env := checkEnv(newResolver(), "east")
	env.Hostname = func() (string, error) { return "east", errors.New("uname") }
	if _, err := a.CheckTarget(context.Background(), Target{Kind: KindSystemd, ID: timeguru}, env); !isRefusal(err, RefuseAllowlist) {
		t.Errorf("a host that cannot say its name: %v", err)
	}
}

func TestParseAllowlist_LimitsHaveBounds(t *testing.T) {
	const f = `lxd: {project: unheaded, label: chaos=allowed}
netns: '^steel[0-9]+$'
packet_interfaces: '^steel[0-9]+-h$'
systemd: {host: east, units: [unheaded-timeguru.service]}
limits: {max_concurrent: %s, max_duration: %s, max_loss_percent: %s, max_delay: %s}
`
	parse := func(a ...any) error { _, err := ParseAllowlist(fmt.Appendf(nil, f, a...)); return err }
	if err := parse("10", "24h", "100", "1m"); err != nil {
		t.Fatalf("the bounds themselves: %v", err)
	}
	for _, bad := range [][]any{
		{"0", "10m", "50", "2s"}, {"11", "10m", "50", "2s"}, {"1", "0s", "50", "2s"}, {"1", "25h", "50", "2s"},
		{"1", "10m", "-1", "2s"}, {"1", "10m", "101", "2s"}, {"1", "10m", ".nan", "2s"}, {"1", "10m", "50", "-1s"}, {"1", "10m", "50", "61s"},
	} {
		if parse(bad...) == nil {
			t.Errorf("limits %v accepted", bad)
		}
	}
}

// --- the injectors' own checks ---

func TestNetem_ErrorsAreNotSwallowed(t *testing.T) {
	for _, m := range []NetemMode{NetemLoss, NetemDuplicate, NetemCorrupt} {
		if args, err := netemArgs(m, Params{}); err == nil {
			t.Errorf("%s without a percentage: %v", m, args)
		}
	}
	if _, err := NewNetemInjector("melt", &fakeRunner{}, newResolver(), nil); err == nil {
		t.Error("an unknown mode was accepted")
	}
	inj, err := NewNetemInjector(NetemPartition, &fakeRunner{failReplace: errors.New("no such device")}, newResolver(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := inj.Inject(t.Context(), ResolvedTarget{}, nil, Recipe{"iface": "steel1-h"}); err == nil {
		t.Error("a failed tc counted as an injected fault")
	}
}

func TestContainer_AFailedKillIsAnError(t *testing.T) {
	inj := containerInjector(&fakeCuirass{killErr: errors.New("403")}, time.Second)
	if err := inj.Inject(t.Context(), ResolvedTarget{}, nil, Recipe{"id": "steel-echo-v2-1", "action": "kill"}); err == nil {
		t.Error("a refused kill counted as an injected fault")
	}
}

func TestContainerClient_StatusAndHealth(t *testing.T) {
	code, state := http.StatusOK, `{"a":{"status":"running","health":"unhealthy"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(state))
	}))
	defer srv.Close()
	c, err := NewContainerChaosClient(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Healthy(t.Context(), "a"); ok || err != nil {
		t.Errorf("running but unhealthy: %v, %v", ok, err)
	}
	code = http.StatusForbidden
	if err := c.Chaos(t.Context(), "a", "kill", "test"); err == nil {
		t.Error("a 403 to the kill is not an error")
	}
}

func TestSystemd_ItsOwnChecksAndErrors(t *testing.T) {
	nameless := func() (string, error) { return "east", errors.New("uname") }
	for name, host := range map[string]func() (string, error){"west": west, "a host that cannot say its name": nameless} {
		run := &fakeRunner{active: true}
		// A recipe can come from a journal, without Plan.
		if err := sysdStop(run, host).Inject(t.Context(), ResolvedTarget{}, nil, Recipe{"unit": timeguru}); err == nil || len(run.calls) != 0 {
			t.Errorf("%s: err %v, ran %v", name, err, run.calls)
		}
	}
	if err := sysdStop(&fakeRunner{failStart: errors.New("denied")}, east).Revert(t.Context(), Recipe{"unit": timeguru}); err == nil {
		t.Error("a start that failed counted as a revert")
	}
}

func TestRenderPolkitRule_Refuses(t *testing.T) {
	for name, units := range map[string][]string{"no units": nil, "ssh": {"ssh.service"}, "a target": {"basic.target"}, "a quote": {`x".service`}} {
		a := testAllowlist(t)
		a.Systemd.Units = units
		if rule, err := RenderPolkitRule(a); err == nil {
			t.Errorf("%s: rendered\n%s", name, rule)
		}
	}
}

// runnerFunc is a Runner.
type runnerFunc func(context.Context, *Experiment) (*Experiment, error)

func (f runnerFunc) RunAndWait(ctx context.Context, e *Experiment) (*Experiment, error) {
	return f(ctx, e)
}

func TestGameDay_StopsAfterAnExperimentThatDidNotSucceed(t *testing.T) {
	for name, res := range map[string]*ExperimentResult{"refuted": {AbortReason: "steady state lost"}, "no result": nil} {
		var ran []string
		g := NewGameDayScheduler(nil, runnerFunc(func(_ context.Context, e *Experiment) (*Experiment, error) {
			ran = append(ran, e.Name)
			return &Experiment{ID: e.Name, Status: StatusCompleted, Results: res}, nil
		}), nil)
		if err := g.Schedule(context.Background(), GameDayScenario{Name: "day", Duration: time.Hour, Stages: []Stage{
			stageOf("one", Experiment{Name: "a"}), stageOf("two", Experiment{Name: "b"})}}); err != nil {
			t.Fatal(err)
		}
		if st := waitState(t, g, StateAborted); len(ran) != 1 || !strings.Contains(st.Error, "did not succeed") {
			t.Errorf("%s: ran %v, error %q", name, ran, st.Error)
		}
	}
}

func TestGameDay_EndsAtItsDuration(t *testing.T) {
	g := NewGameDayScheduler(nil, runnerFunc(func(ctx context.Context, e *Experiment) (*Experiment, error) {
		<-ctx.Done()
		return &Experiment{ID: e.Name, Results: &ExperimentResult{Success: true}}, nil
	}), nil)
	defer g.Cancel()
	if err := g.Schedule(context.Background(), GameDayScenario{Name: "day", Duration: 20 * time.Millisecond, Stages: []Stage{stageOf("one", Experiment{Name: "a"})}}); err != nil {
		t.Fatal(err)
	}
	waitState(t, g, StateAborted)
}
