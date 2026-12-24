// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package agentd

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// TestTheReadsAreBoundedToo: what has a place of its own has not every place.
func TestTheReadsAreBoundedToo(t *testing.T) {
	c, entered, letGo := hanging(t)
	var ended sync.WaitGroup
	for range 2 {
		ended.Go(func() { _, _ = c.PauseScheduler(t.Context(), named("olga"), true) })
		<-entered
	}
	if _, err := c.Models(t.Context(), named("olga")); !errors.Is(err, ErrPersonFull) {
		t.Errorf("a third: %v", err)
	}
	if got := c.Running(); len(got) != 2 {
		t.Errorf("running %q", got)
	}
	letGo()
	ended.Wait()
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
