// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package slots

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// crowd counts the requests inside a handler.
type crowd struct{ now, most atomic.Int32 }

func (c *crowd) enter() {
	n := c.now.Add(1)
	for m := c.most.Load(); n > m && !c.most.CompareAndSwap(m, n); m = c.most.Load() {
	}
}

func (c *crowd) leave() { c.now.Add(-1) }

func TestNoMoreThanTheSlotsAreInside(t *testing.T) {
	s := New(3)
	s.patience = time.Minute
	var in crowd
	// Two routes, one set of slots.
	route := func() http.Handler {
		return s.Hold(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			in.enter()
			defer in.leave()
			time.Sleep(5 * time.Millisecond)
		}))
	}
	routes := []http.Handler{route(), route()}
	var all sync.WaitGroup
	for i := range 24 {
		all.Go(func() { routes[i%2].ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil)) })
	}
	all.Wait()
	if n := in.most.Load(); n != 3 {
		t.Errorf("%d at once, want 3", n)
	}
}

// stuck is a client that does not read until it is let go.
type stuck struct {
	*httptest.ResponseRecorder
	writing, let chan struct{}
}

func (c *stuck) Write(b []byte) (int, error) {
	close(c.writing)
	<-c.let
	return len(b), nil
}

func TestTheSlotIsHeldUntilTheAnswerIsWritten(t *testing.T) {
	s := New(1)
	s.patience = 20 * time.Millisecond
	ran := atomic.Int32{}
	h := s.Hold(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ran.Add(1)
		_, _ = w.Write([]byte("an answer"))
	}))
	c := &stuck{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	go func() {
		h.ServeHTTP(c, httptest.NewRequest(http.MethodGet, "/", nil))
		close(done)
	}()
	<-c.writing
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "5" || ran.Load() != 1 ||
		strings.TrimSpace(w.Body.String()) != `{"error":"the app is busy with other large answers; try again in a few seconds"}` {
		t.Errorf("%d %v %s, %d ran", w.Code, w.Header(), w.Body, ran.Load())
	}
	close(c.let)
	<-done
	w = httptest.NewRecorder()
	if h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil)); w.Code != http.StatusOK {
		t.Errorf("the slot did not come back: %d", w.Code)
	}
}

// TestOnePersonHasNotEverySlot: what one runs and waits for is bounded, so
// another finds a slot.
func TestOnePersonHasNotEverySlot(t *testing.T) {
	s := New(3).PerPerson(2, func(r *http.Request) string { return r.Header.Get("Who") })
	s.patience = time.Minute
	entered, let := make(chan struct{}, 8), make(chan struct{})
	h := s.Hold(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		entered <- struct{}{}
		select {
		case <-let:
		case <-time.After(10 * time.Second): // a request that should have been refused
		}
	}))
	ask := func(who string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("Who", who)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	var all sync.WaitGroup
	for _, who := range []string{"vic", "vic", "ann"} {
		all.Go(func() {
			if w := ask(who); w.Code != http.StatusOK {
				t.Errorf("%s: %d", who, w.Code)
			}
		})
		<-entered
	}
	if w := ask("vic"); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "5" ||
		strings.TrimSpace(w.Body.String()) != `{"error":"you have too many of these requests running already: wait for one to end, then send this again"}` {
		t.Errorf("a third of one person: %d %s", w.Code, w.Body)
	}
	close(let)
	all.Wait()
	if w := ask("vic"); w.Code != http.StatusOK || len(s.own) != 0 {
		t.Errorf("after them: %d, %v are counted still", w.Code, s.own)
	}
}

func TestAPanicGivesTheSlotBack(t *testing.T) {
	s := New(1)
	h := s.Hold(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("a fault") }))
	for range 2 { // the second would wait
		func() {
			defer func() { _ = recover() }()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		}()
	}
	if len(s.taken) != 0 {
		t.Error("the slot is still taken")
	}
}

func TestAClientThatLeavesDoesNotWait(t *testing.T) {
	s := New(1)
	s.patience = time.Minute
	s.taken <- struct{}{}
	ctx, leave := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer leave()
	start := time.Now()
	s.Hold(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("it ran") })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("waited %s", d)
	}
}

// TestASlowClientLosesTheSlot, on a real connection: one that never reads its
// answer, and one that never sends the end of its body.
func TestASlowClientLosesTheSlot(t *testing.T) {
	s := New(1)
	s.patience, s.transfer = 30*time.Second, 200*time.Millisecond
	big := make([]byte, 32<<20)
	entered := make(chan struct{}, 3)
	srv := httptest.NewServer(s.Hold(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		switch _, _ = io.Copy(io.Discard, r.Body); r.URL.Path {
		case "/big":
			_, _ = w.Write(big)
		case "/later": // longer than transfer, with nothing to send yet
			select {
			case <-time.After(3 * s.transfer):
			case <-r.Context().Done():
				t.Error("a client that waits was taken for one that left")
			}
		}
	})))
	defer srv.Close()
	for name, request := range map[string]string{
		"does not read": "GET /big HTTP/1.1\r\nHost: x\r\n\r\n",
		"does not send": "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 9\r\n\r\nhalf",
	} {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }() // or srv.Close waits for it
		_, _ = fmt.Fprint(c, request)
		<-entered
		start := time.Now()
		resp, err := http.Get(srv.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if d := time.Since(start); resp.StatusCode != http.StatusOK || d > 10*time.Second {
			t.Fatalf("a client that %s: the next got %d after %s", name, resp.StatusCode, d)
		}
		<-entered
	}
	// The clocks are for the transfers, not for the work between them.
	for _, body := range []io.Reader{nil, strings.NewReader("whole")} {
		resp, err := http.Post(srv.URL+"/later", "text/plain", body)
		if err != nil {
			t.Fatal(err)
		}
		if _ = resp.Body.Close(); resp.StatusCode != http.StatusOK {
			t.Errorf("a slow answer: %d", resp.StatusCode)
		}
		<-entered
	}
}
