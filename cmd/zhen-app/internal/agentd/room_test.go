// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package agentd

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/time/rate"

	"unheaded/cmd/zhen-app/internal/gate/gatetest"
)

func named(name string) gatetest.Person {
	return gatetest.Person{Name: name, RoleList: []string{"operator"}, Bearer: "test-" + name}
}

// hanging is a client (4 calls, 2 a person) of a daemon that holds every call
// but one to the paths in quick until the test lets go.
func hanging(t *testing.T, quick ...string) (c *Client, entered chan string, letGo func()) {
	t.Helper()
	entered, hold := make(chan string, 64), make(chan struct{})
	c = client(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if !slices.Contains(quick, r.URL.Path) {
			entered <- r.URL.Path
			<-hold
		}
		_, _ = io.WriteString(w, `{"status":"ok","answer":"a"}`)
	}, 15*time.Second) // so a call that should have been refused ends, and says so
	letGo = sync.OnceFunc(func() { close(hold) })
	t.Cleanup(letGo) // before the server's own Close
	return c, entered, letGo
}

// TestCallsAreBounded: a closed tab gives its connection back but its call
// runs on, so the calls are what is counted.
func TestCallsAreBounded(t *testing.T) {
	c, entered, letGo := hanging(t)
	left, leave := context.WithCancel(t.Context())
	var ended sync.WaitGroup
	for _, who := range []string{"olga", "olga", "ann", "ann"} {
		ended.Go(func() {
			if _, err := c.Confirm(left, named(who), "t"); err != nil {
				t.Errorf("%s: %v", who, err)
			}
		})
		<-entered
	}
	leave() // every tab is closed
	if _, err := c.Confirm(t.Context(), named("olga"), "t"); !errors.Is(err, ErrPersonFull) {
		t.Errorf("a third call of one person: %v", err)
	}
	if _, err := c.Confirm(t.Context(), named("eve"), "t"); !errors.Is(err, ErrFull) {
		t.Errorf("a fifth call: %v", err)
	}
	if _, err := c.Ask(t.Context(), named("eve"), NewQuestion("q", "q")); !errors.Is(err, ErrFull) {
		t.Errorf("a question counts as well: %v", err)
	}
	if _, err := c.ToolExec(t.Context(), named("eve"), "kanban_create", nil, "x"); !errors.Is(err, ErrFull) {
		t.Errorf("a tool counts as well: %v", err)
	}
	got := c.Running()
	if len(got) != 4 || !strings.HasPrefix(got[0], "confirm for olga, ") || !strings.HasPrefix(got[3], "confirm for ann, ") {
		t.Errorf("running %q", got)
	}
	letGo()
	ended.Wait()
	if got := c.Running(); len(got) != 0 {
		t.Errorf("still running: %q", got)
	}
	if _, err := c.Confirm(t.Context(), named("olga"), "t"); err != nil {
		t.Errorf("a place that came free is not given: %v", err)
	}
}

// TestTheEmergencyStopHasAPlaceOfItsOwn: the person whose calls hang is the
// one who wants it.
func TestTheEmergencyStopHasAPlaceOfItsOwn(t *testing.T) {
	c, entered, letGo := hanging(t, "/api/v1/scheduler/pause", "/api/v1/scheduler/list", "/api/v1/models")
	var ended sync.WaitGroup
	for _, who := range []string{"olga", "olga", "ann", "ann"} {
		ended.Go(func() { _, _ = c.Confirm(t.Context(), named(who), "t") })
		<-entered
	}
	if _, err := c.PauseScheduler(t.Context(), named("olga"), true); err != nil {
		t.Errorf("the emergency stop: %v", err)
	}
	if _, err := c.Schedules(t.Context(), named("olga")); err != nil {
		t.Errorf("a read: %v", err)
	}
	if _, err := c.Models(t.Context(), named("olga")); err != nil {
		t.Errorf("a read: %v", err)
	}
	if _, err := c.Schedule(t.Context(), named("olga"), "x", "1h"); !errors.Is(err, ErrPersonFull) {
		t.Errorf("a schedule change is not urgent: %v", err)
	}
	letGo()
	ended.Wait()
}

// TestTheEmergencyStopWaitsForNoRead, one's own or another's, and for no
// resume, which looks like it.
func TestTheEmergencyStopWaitsForNoRead(t *testing.T) {
	stops := make(chan struct{}, 64)
	entered, hold := make(chan struct{}, 64), make(chan struct{})
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if b, _ := io.ReadAll(r.Body); strings.Contains(string(b), `"paused":true`) {
			stops <- struct{}{}
		} else {
			entered <- struct{}{}
			<-hold
		}
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}, 15*time.Second)
	letGo := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(letGo)
	var ended sync.WaitGroup
	hang := func(call func()) {
		ended.Go(call)
		<-entered
	}
	for _, who := range []string{"olga", "olga", "ann", "ann"} {
		hang(func() { _, _ = c.Schedules(t.Context(), named(who)) })
		hang(func() { _, _ = c.PauseScheduler(t.Context(), named(who), false) })
	}
	for _, who := range []string{"olga", "eve"} {
		if reply, err := c.PauseScheduler(t.Context(), named(who), true); err != nil || reply.Status != http.StatusOK {
			t.Errorf("%s's emergency stop: %d %v", who, reply.Status, err)
		}
	}
	if len(stops) != 2 {
		t.Errorf("the daemon heard %d stops", len(stops))
	}
	letGo()
	ended.Wait()
}

// TestTheReadsAndTheStopsAreBoundedToo: what has a place of its own has not
// every place.
func TestTheReadsAndTheStopsAreBoundedToo(t *testing.T) {
	c, entered, letGo := hanging(t)
	var ended sync.WaitGroup
	stop := func() error { _, err := c.PauseScheduler(t.Context(), named("olga"), true); return err }
	read := func() error { _, err := c.Models(t.Context(), named("olga")); return err }
	for _, call := range []func() error{stop, stop, read, read} {
		ended.Go(func() { _ = call() })
		<-entered
	}
	for name, call := range map[string]func() error{"stop": stop, "read": read} {
		if err := call(); !errors.Is(err, ErrPersonFull) {
			t.Errorf("a third %s: %v", name, err)
		}
	}
	if got := c.Running(); len(got) != 4 {
		t.Errorf("running %q", got)
	}
	letGo()
	ended.Wait()
}

// limited is a daemon with zhen-agentd's limit for one address: rate calls a
// second and burst at once. It counts what it refuses.
func limited(t *testing.T, perSecond, burst int) (base string, refused *atomic.Int32, spend func()) {
	t.Helper()
	bucket := rate.NewLimiter(rate.Limit(perSecond), burst)
	refused = &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if !bucket.Allow() {
			refused.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"rate limit exceeded"}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok","answer":"a"}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, refused, func() {
		for bucket.Allow() {
		}
	}
}

// TestTheAppStaysUnderTheDaemonsLimit: one person with many quick calls. The
// daemon refuses none, so it has room for the stop, and another person's call
// waits a moment and is made.
func TestTheAppStaysUnderTheDaemonsLimit(t *testing.T) {
	base, refused, _ := limited(t, 50, 100)
	c, err := New(Config{BaseURL: base, Transport: &http.Transport{}, MaxCalls: 16, MaxCallsPerPerson: 4, CallsPerSecond: 40, Log: zerolog.Nop(),
		Limits: Limits{Ask: time.Minute, Scheduler: time.Minute, Probe: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	var loops sync.WaitGroup
	began, done := time.Now(), make(chan struct{})
	for range 4 {
		loops.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					_, _ = c.Schedules(t.Context(), named("olga"))
				}
			}
		})
	}
	for time.Since(began) < 2*time.Second {
		for name, call := range map[string]func() (Reply, error){
			"a stop": func() (Reply, error) { return c.PauseScheduler(t.Context(), named("ann"), true) },
			"a read": func() (Reply, error) { return c.Models(t.Context(), named("ann")) },
		} {
			start := time.Now()
			if reply, err := call(); err != nil || reply.Status != http.StatusOK || time.Since(start) > 5*time.Second {
				t.Errorf("%s: %d %v after %s", name, reply.Status, err, time.Since(start))
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	close(done)
	loops.Wait()
	if n := refused.Load(); n != 0 {
		t.Errorf("the daemon refused %d calls", n)
	}
}

// TestAStopDoesNotWaitItsTurn: with every turn of the next seconds given away.
func TestAStopDoesNotWaitItsTurn(t *testing.T) {
	base, _, _ := limited(t, 1000, 1000)
	c, err := New(Config{BaseURL: base, Transport: &http.Transport{}, MaxCalls: 16, MaxCallsPerPerson: 8, CallsPerSecond: 1, Log: zerolog.Nop(),
		Limits: Limits{Scheduler: time.Minute, Probe: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, leave := context.WithCancel(t.Context())
	var waiting sync.WaitGroup
	for range 8 { // two are sent at once, the last in six seconds
		waiting.Go(func() { _, _ = c.Schedules(ctx, named("olga")) })
	}
	for len(c.Running()) != 6 {
		time.Sleep(time.Millisecond)
	}
	began := time.Now()
	if reply, err := c.PauseScheduler(t.Context(), named("olga"), true); err != nil || reply.Status != http.StatusOK || time.Since(began) > 3*time.Second {
		t.Errorf("%d %v after %s", reply.Status, err, time.Since(began))
	}
	leave()
	waiting.Wait()
}

// TestAStopIsSentAgain: other programs share the app's address at the daemon
// and can have spent its allowance. No other call is repeated.
func TestAStopIsSentAgain(t *testing.T) {
	base, refused, spend := limited(t, 1, 1)
	c := clientAt(t, base, 20*time.Second, io.Discard)
	spend()
	if reply, err := c.PauseScheduler(t.Context(), named("olga"), true); err != nil || reply.Status != http.StatusOK || refused.Load() == 0 {
		t.Errorf("a stop: %d %v, refused %d times", reply.Status, err, refused.Load())
	}
	// From here a spent allowance stays spent, however slow the machine is.
	base, refused, spend = limited(t, 0, 1)
	c = clientAt(t, base, 20*time.Second, io.Discard)
	spend()
	if reply, err := c.PauseScheduler(t.Context(), named("olga"), false); err != nil || reply.Status != http.StatusTooManyRequests || refused.Load() != 1 {
		t.Errorf("a resume: %d %v, refused %d times", reply.Status, err, refused.Load())
	}
	// And it ends: with a daemon that refuses it for good, at the call's limit.
	refused.Store(0)
	never := clientAt(t, base, 2*time.Second, io.Discard)
	began := time.Now()
	if reply, _ := never.PauseScheduler(t.Context(), named("olga"), true); reply.Status != http.StatusTooManyRequests || time.Since(began) > 10*time.Second || refused.Load() < 2 {
		t.Errorf("%d after %s", reply.Status, time.Since(began))
	}
}

// TestAStopThatFailsIsSaidSoon: the person waits for the answer, and has
// another way to stop the scheduler. The call's own limit is far longer.
func TestAStopThatFailsIsSaidSoon(t *testing.T) {
	var asked atomic.Int64
	c := client(t, func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":"rate limit exceeded"}`)
	}, 20*time.Second)
	began := time.Now()
	reply, err := c.PauseScheduler(t.Context(), named("olga"), true)
	if took := time.Since(began); err != nil || reply.Reason() != "rate limit exceeded" || took < 3*time.Second || took > 8*time.Second || asked.Load() < 10 {
		t.Errorf("%d %q %v after %s, sent %d times", reply.Status, reply.Reason(), err, took, asked.Load())
	}
}

// TestAPlaceIsTakenBeforeTheQuestionIsReady, and is one of the person's.
func TestAPlaceIsTakenBeforeTheQuestionIsReady(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"answer":"a"}`) }, time.Minute)
	first, err := c.Place(named("olga"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Place(named("olga"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Place(named("olga")); !errors.Is(err, ErrPersonFull) {
		t.Errorf("a third: %v", err)
	}
	if got := c.Running(); len(got) != 2 || !strings.HasPrefix(got[0], "question for olga, ") {
		t.Errorf("running %q", got)
	}
	// Every place is taken, and the question asked from one needs no other.
	if a, err := first.Ask(t.Context(), NewQuestion("q", "q")); err != nil || a.Text != "a" {
		t.Errorf("%+v %v", a, err)
	}
	first.Leave()
	second.Leave()
	if got := c.Running(); len(got) != 0 {
		t.Errorf("still running: %q", got)
	}
	if _, err := c.Place(nil); err == nil {
		t.Error("nobody has a place")
	}
}

func TestWhatTheBrowserIsTold(t *testing.T) {
	for err, want := range map[error]struct {
		status int
		says   string
	}{
		ErrPersonFull:           {http.StatusTooManyRequests, "you have too many calls running in zhen-agentd already: wait for one to end, then send this again"},
		ErrFull:                 {http.StatusServiceUnavailable, "too many calls are running in zhen-agentd: try again in a moment"},
		ErrBadReply:             {http.StatusBadGateway, "zhen-agentd gave no usable answer"},
		ErrUnreachable:          {http.StatusServiceUnavailable, "zhen-agentd unreachable"},
		gateError("as it says"): {http.StatusServiceUnavailable, "as it says"},
	} {
		for _, e := range []error{err, errors.Join(errors.New("canary detail"), err)} {
			if status, says := Refusal(e); status != want.status || says != want.says {
				t.Errorf("%v: %d %q", e, status, says)
			}
		}
	}
}
