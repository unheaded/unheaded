// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package logs

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/cmd/dashboard-backend/internal/logsource"
	"unheaded/pkg/auth"
)

// store is a log store whose lines become readable when add is called.
type store struct {
	mu    sync.Mutex
	lines []logsource.Entry
	err   error
	last  logsource.Filter
	hold  chan struct{} // while not nil, a Query waits for it or its caller
	reads int

	breaks int // the read of this number fails
}

func (s *store) add(es ...logsource.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, es...)
}

func (s *store) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *store) Query(ctx context.Context, f logsource.Filter) ([]logsource.Entry, error) {
	s.mu.Lock()
	hold := s.hold
	s.last = f
	s.reads++
	s.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	if s.reads == s.breaks {
		return nil, fmt.Errorf("%w: status 500, code 241", logsource.ErrUnavailable)
	}
	out := []logsource.Entry{}
	for _, e := range s.lines {
		if !e.Timestamp.Before(f.From) && (e.Timestamp.Before(f.To) || (e.Timestamp.Equal(f.To) && e.ID < f.Before)) {
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b logsource.Entry) int {
		return cmp.Or(a.Timestamp.Compare(b.Timestamp), strings.Compare(a.ID, b.ID))
	})
	if len(out) > f.Limit {
		out = out[len(out)-f.Limit:]
	}
	return out, nil
}

func (s *store) Services(context.Context, time.Time) ([]string, error) {
	return []string{"unheaded-wotan"}, s.err
}

func line(id string, ago time.Duration) logsource.Entry {
	return logsource.Entry{ID: id, Timestamp: time.Now().Add(-ago).UTC(), Host: "west", Service: "unheaded-wotan", Level: "info", Message: "line " + id}
}

func quick() Settings {
	return Settings{TailInterval: 20 * time.Millisecond, TailOverlap: time.Minute, Keepalive: 200 * time.Millisecond, StreamLife: time.Minute, MaxStreams: 4, MaxStreamsEach: 4}
}

// serve runs v behind a server whose WriteTimeout is 1 s, as the dashboard's
// is 30 s.
func serve(t *testing.T, v *Viewer, h2 bool) (*http.Client, string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/logs", v.Stream)
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		_, _ = io.WriteString(w, "too late")
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.WriteTimeout = time.Second
	if h2 {
		srv.EnableHTTP2 = true
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(func() { v.Close(); srv.Close() })
	return srv.Client(), srv.URL
}

// events reads a stream's blocks into a channel until it ends.
func events(t *testing.T, c *http.Client, url string) (<-chan string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	ch := make(chan string, 4096)
	go func() {
		defer close(ch)
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		var block []string
		for sc.Scan() {
			if sc.Text() == "" {
				ch <- strings.Join(block, "\n")
				block = nil
				continue
			}
			block = append(block, sc.Text())
		}
	}()
	t.Cleanup(cancel)
	return ch, cancel
}

// until returns the first block that holds want, and those before it.
func until(t *testing.T, ch <-chan string, want string, within time.Duration) (before []string, got string) {
	t.Helper()
	end := time.After(within)
	for {
		select {
		case b, ok := <-ch:
			if !ok {
				t.Fatalf("the stream ended before %q; had %q", want, before)
			}
			if strings.Contains(b, want) {
				return before, b
			}
			before = append(before, b)
		case <-end:
			t.Fatalf("no %q in %s; had %q", want, within, before)
		}
	}
}

func TestTheStreamOutlivesTheServersWriteTimeout(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("HTTP/2 %v", h2), func(t *testing.T) {
			s := &store{}
			c, url := serve(t, New(s, quick()), h2)
			ch, _ := events(t, c, url+"/ws/logs")
			if _, got := until(t, ch, ": open", 2*time.Second); !strings.Contains(got, "retry: 5000") {
				t.Errorf("first block %q", got)
			}
			start, kept := time.Now(), 0
			for time.Since(start) < 2500*time.Millisecond {
				until(t, ch, ": keepalive", time.Second)
				kept++
			}
			if kept < 5 {
				t.Errorf("%d keepalives in 2.5 s", kept)
			}
			s.add(line("late", 0))
			until(t, ch, `"id":"late"`, time.Second)
			// Every other route keeps the limit.
			if resp, err := c.Get(url + "/slow"); err == nil {
				b, rerr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if rerr == nil && len(b) > 0 {
					t.Errorf("a slow answer got through: %q", b)
				}
			}
		})
	}
}

func TestEachLineOnceAlsoWhenItComesLate(t *testing.T) {
	s := &store{}
	s.add(line("old", 2*time.Minute), line("a", 40*time.Second))
	c, url := serve(t, New(s, quick()), false)
	ch, _ := events(t, c, url+"/ws/logs?service=wotan&level=info&search=line&from=2001-01-01T00:00:00Z")
	if before, _ := until(t, ch, `"id":"a"`, 2*time.Second); strings.Contains(strings.Join(before, ""), "old") {
		t.Error("a line older than the overlap")
	}
	s.add(line("b", 0))
	until(t, ch, `"id":"b"`, time.Second)
	// Older than what was sent already, readable only now: another host's batch.
	s.add(line("from-east", 30*time.Second))
	_, got := until(t, ch, `"id":"from-east"`, time.Second)
	var e logsource.Entry
	if err := json.Unmarshal([]byte(strings.TrimPrefix(got, "data: ")), &e); err != nil || e.Message != "line from-east" || e.Host != "west" {
		t.Errorf("%q: %+v %v", got, e, err)
	}
	time.Sleep(200 * time.Millisecond)
	s.add(line("z", 0))
	if before, _ := until(t, ch, `"id":"z"`, time.Second); strings.Contains(strings.Join(before, ""), "data:") {
		t.Errorf("a line twice: %q", before)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last.Service != "wotan" || s.last.Level != "info" || s.last.Search != "line" || s.last.Limit != logsource.MaxLimit || time.Since(s.last.From) > 2*time.Minute {
		t.Errorf("asked for %+v", s.last)
	}
}

func TestATroubledStoreIsSaidAndTheStreamGoesOn(t *testing.T) {
	s := &store{}
	s.fail(fmt.Errorf("%w: status 500, code 241", logsource.ErrUnavailable))
	c, url := serve(t, New(s, quick()), false)
	ch, _ := events(t, c, url+"/ws/logs")
	if _, got := until(t, ch, "event: trouble", time.Second); !strings.Contains(got, "does not answer") || strings.Contains(got, "241") {
		t.Errorf("%q", got)
	}
	s.add(line("after", 0))
	s.fail(nil)
	until(t, ch, "data: {}", time.Second)
	until(t, ch, `"id":"after"`, time.Second)
}

func TestMoreThanOneLookReadsIsSaid(t *testing.T) {
	s := &store{}
	c, url := serve(t, New(s, quick()), false)
	ch, _ := events(t, c, url+"/ws/logs")
	s.add(line("first", 0))
	until(t, ch, `"id":"first"`, time.Second)
	const all = maxPages * logsource.MaxLimit
	flood := make([]logsource.Entry, all+50)
	for i := range flood {
		flood[i] = line(fmt.Sprintf("f%04d", i), 0)
		flood[i].Timestamp = flood[0].Timestamp.Add(time.Duration(i/100) * time.Millisecond)
	}
	s.add(flood...)
	until(t, ch, "event: skipped", 5*time.Second)
	before, _ := until(t, ch, `"id":"f5049"`, 5*time.Second)
	if len(before) != all-1 {
		t.Errorf("%d lines before the last, want %d", len(before), all-1)
	}
	// Said once, not at every look.
	s.add(line("z", 0))
	if before, _ := until(t, ch, `"id":"z"`, 5*time.Second); strings.Contains(strings.Join(before, ""), "skipped") {
		t.Errorf("said again: %q", before)
	}
}

// looks runs a tail by hand: each look at a time of its own.
func looks(s *store) (*tail, func(time.Time) string) {
	tl := newTail(s, logsource.Filter{Limit: logsource.MaxLimit}, 90*time.Second)
	return tl, func(at time.Time) string {
		res := tl.look(context.Background(), at)
		if res.err != nil {
			return "failed"
		}
		ids := make([]string, 0, len(res.lines))
		for _, e := range res.lines {
			ids = append(ids, e.ID)
		}
		if res.skipped {
			ids = append(ids, "skipped")
		}
		return strings.Join(ids, " ")
	}
}

// A late batch larger than one answer, behind lines that are known: every one
// of it is sent, also those that share a time (the review's R1).
func TestALargeLateBatchIsReadWhole(t *testing.T) {
	s, now := &store{}, time.Now()
	_, look := looks(s)
	s.add(logsource.Entry{ID: "west", Timestamp: now.Add(-time.Second)})
	if got := look(now); got != "west" {
		t.Fatal(got)
	}
	for i := range 1500 {
		s.add(logsource.Entry{ID: fmt.Sprintf("e%04d", i), Timestamp: now.Add(-30*time.Second + time.Duration(i/700)*time.Millisecond)})
	}
	got := strings.Fields(look(now.Add(2 * time.Second)))
	if len(got) != 1500 || got[0] != "e0000" || got[1499] != "e1499" || !slices.IsSorted(got) {
		t.Errorf("%d lines, %v", len(got), got[max(0, len(got)-3):])
	}
	// An answer that is exactly full is no gap.
	s = &store{}
	_, look = looks(s)
	for i := range logsource.MaxLimit {
		s.add(logsource.Entry{ID: fmt.Sprintf("e%04d", i), Timestamp: now})
	}
	if got := strings.Fields(look(now)); len(got) != logsource.MaxLimit {
		t.Errorf("exactly full: %d", len(got))
	}
	// The second page fails: the look does, and the next one has it all.
	s = &store{breaks: 2}
	_, look = looks(s)
	for i := range 1500 {
		s.add(logsource.Entry{ID: fmt.Sprintf("e%04d", i), Timestamp: now})
	}
	if got := look(now); got != "failed" {
		t.Errorf("half an answer: %s", got)
	}
	if got := strings.Fields(look(now.Add(time.Second))); len(got) != 1500 {
		t.Errorf("after half an answer: %d", len(got))
	}
}

// A flood that is read in time is no loss; a batch that pushes lines out of
// what one look reads is, also in the middle of a flood. Long lines end a look
// before they fill the memory.
func TestWhatIsLostIsSaidAndNothingElse(t *testing.T) {
	s, t0 := &store{}, time.Now()
	_, look := looks(s)
	sent := 0
	for i := range 120 { // 60 lines/s, 2 s a look
		at := t0.Add(time.Duration(2*i) * time.Second)
		for j := range 120 {
			s.add(logsource.Entry{ID: fmt.Sprintf("%04d-%03d", i, j), Timestamp: at.Add(time.Duration(j-120) * time.Millisecond)})
		}
		got := strings.Fields(look(at))
		if sent += len(got); slices.Contains(got, "skipped") || sent != 120*(i+1) {
			t.Fatalf("look %d: %d sent of %d, %v", i, sent, 120*(i+1), slices.Contains(got, "skipped"))
		}
	}
	at := t0.Add(240 * time.Second)
	for j := range 6000 {
		s.add(logsource.Entry{ID: fmt.Sprintf("late-%04d", j), Timestamp: at.Add(-20 * time.Second)})
	}
	if got := strings.Fields(look(at)); !slices.Contains(got, "skipped") {
		t.Errorf("%d lines of a late batch of 6,000 and not a word", len(got))
	}

	s = &store{}
	tl, _ := looks(s)
	for i := range 5000 {
		s.add(logsource.Entry{ID: fmt.Sprintf("%04d", i), Timestamp: t0, Size: 4096})
	}
	if res := tl.look(t.Context(), t0); len(res.lines) != 3000 || res.skipped {
		t.Errorf("long lines: %d read, want 3 answers (12 MB); skipped on a first look: %v", len(res.lines), res.skipped)
	}
}

// What was written while the store was away comes when it is back, though it
// is older than the overlap by then, and not all of it at once (R2).
func TestAGapLongerThanTheOverlapIsFilled(t *testing.T) {
	s, t0 := &store{}, time.Now()
	tl, look := looks(s)
	sec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	s.add(logsource.Entry{ID: "a", Timestamp: sec(-100)}, logsource.Entry{ID: "b", Timestamp: sec(-1)})
	step := func(at int, want string) {
		t.Helper()
		if got := look(sec(at)); got != want {
			t.Errorf("at %d s: %q, want %q", at, got, want)
		}
	}
	step(0, "b")
	s.fail(logsource.ErrUnavailable)
	step(2, "failed")
	step(180, "failed")
	s.fail(nil)
	s.add(logsource.Entry{ID: "c", Timestamp: sec(5)})
	step(182, "c")
	s.add(logsource.Entry{ID: "d", Timestamp: sec(3)}) // the rest of the backlog
	step(200, "d")
	// Away once more while it catches up: it still knows how far back.
	s.fail(logsource.ErrUnavailable)
	step(210, "failed")
	s.fail(nil)
	s.add(logsource.Entry{ID: "e", Timestamp: sec(4)})
	step(290, "e")
	step(379, "")
	s.add(logsource.Entry{ID: "f", Timestamp: sec(6)}) // too late for the live view; the history has it
	step(381, "")
	if len(tl.seen) != 0 {
		t.Errorf("ids kept: %v", tl.seen)
	}
}

// A client that reads slowly does not outlive the stream's end (R6), and a
// keepalive that falls on the end does not break it.
func TestASlowReaderDoesNotOutliveTheEnd(t *testing.T) {
	set := quick()
	set.StreamLife = 400 * time.Millisecond
	s := &store{}
	v := New(s, set)
	_, url := serve(t, v, false)
	big := strings.Repeat("x", 64<<10)
	for i := range 1000 {
		e := line(fmt.Sprintf("%04d", i), 0)
		e.Message = big
		s.add(e)
	}
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	start := time.Now()
	_ = conn.SetReadDeadline(start.Add(5 * time.Second)) // the connection stays open after the stream
	if _, err := io.WriteString(conn, "GET /ws/logs HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	go func() {
		for buf := make([]byte, 256<<10); ; time.Sleep(20 * time.Millisecond) {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()
	for began := false; !began || open(v) > 0; time.Sleep(5 * time.Millisecond) {
		began = began || open(v) > 0
		if d := time.Since(start); d > set.StreamLife+1500*time.Millisecond {
			t.Fatalf("a stream of %s has lived %s", set.StreamLife, d)
		}
	}
	st := &stream{ends: time.Now(), keepalive: time.Second}
	if err := st.send(": keepalive\n\n"); !errors.Is(err, errEnds) {
		t.Errorf("a write at the end: %v, want errEnds (and so a renew)", err)
	}
}

func open(v *Viewer) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.open
}

func TestTheStreamsEnd(t *testing.T) {
	set := quick()
	set.StreamLife = 300 * time.Millisecond
	s := &store{}
	v := New(s, set)
	c, url := serve(t, v, false)
	ch, _ := events(t, c, url+"/ws/logs")
	until(t, ch, "event: renew", 2*time.Second)
	if _, ok := <-ch; ok {
		t.Error("the stream went on after renew")
	}

	// A store that never answers holds up neither the keepalive nor the end.
	s.mu.Lock()
	s.hold = make(chan struct{})
	s.mu.Unlock()
	ch, _ = events(t, c, url+"/ws/logs")
	until(t, ch, ": keepalive", 2*time.Second)
	until(t, ch, "event: renew", 2*time.Second)

	// A client that left is let go, and so is the store.
	for range 3 * set.MaxStreams {
		ch, leave := events(t, c, url+"/ws/logs")
		until(t, ch, ": open", 2*time.Second)
		leave()
	}
	for deadline := time.Now().Add(3 * time.Second); open(v) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d streams left", open(v))
		}
	}

	// Shutdown, long before the life is over.
	v = New(&store{}, quick())
	c, url = serve(t, v, false)
	ch, _ = events(t, c, url+"/ws/logs")
	until(t, ch, ": open", 2*time.Second)
	v.Close()
	v.Close()
	select {
	case <-time.After(2 * time.Second):
		t.Error("Close did not end the stream")
	case <-drained(ch):
	}
}

// A client that asks and then reads nothing: once the buffers on the way are
// full, its stream ends and its place is free.
func TestAClientThatStopsReadingIsLetGo(t *testing.T) {
	s := &store{}
	v := New(s, quick())
	_, url := serve(t, v, false)
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET /ws/logs HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 64<<10)
	flood := make([]logsource.Entry, 400)
	for i := range flood {
		flood[i] = line(fmt.Sprint(i), 0)
		flood[i].Message = big
	}
	for deadline := time.Now().Add(3 * time.Second); open(v) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the stream never began")
		}
	}
	s.add(flood...)
	for deadline := time.Now().Add(5 * time.Second); open(v) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a client that reads nothing still holds its stream")
		}
	}
}

func drained(ch <-chan string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		for range ch {
		}
		close(done)
	}()
	return done
}

// byQuery logs in whom the request names.
type byQuery struct{}

func (byQuery) Authenticate(_ context.Context, r *http.Request) (*auth.Identity, error) {
	return &auth.Identity{Subject: r.URL.Query().Get("who")}, nil
}

func TestAtMostSoManyStreams(t *testing.T) {
	set := quick()
	set.MaxStreams, set.MaxStreamsEach = 3, 2
	v := New(&store{}, set)
	mux := http.NewServeMux()
	mux.Handle("/in", auth.Middleware(byQuery{})(http.HandlerFunc(v.Stream)))
	mux.HandleFunc("/off", v.Stream)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { v.Close(); srv.Close() })
	stream := func(who string) (<-chan string, func()) {
		if who == "" {
			return events(t, srv.Client(), srv.URL+"/off")
		}
		return events(t, srv.Client(), srv.URL+"/in?who="+who)
	}
	busy := func(who string) {
		t.Helper()
		ch, _ := stream(who)
		if _, got := until(t, ch, "event: busy", time.Second); !strings.Contains(got, "too many") {
			t.Errorf("%q", got)
		}
		if _, ok := <-ch; ok {
			t.Error("the stream went on")
		}
	}
	ok := func(who string) func() {
		t.Helper()
		ch, leave := stream(who)
		until(t, ch, ": keepalive", time.Second)
		return leave
	}
	leave := ok("ann")
	ok("ann")
	busy("ann") // a third of one person
	ok("ben")
	busy("cat") // a fourth of all
	busy("")
	leave()
	for deadline := time.Now().Add(2 * time.Second); open(v) > 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a place is not given back")
		}
	}
	ok("") // without logins there is no person to count
}

func TestWhatIsSeenIsBounded(t *testing.T) {
	s := &store{}
	tl := newTail(s, logsource.Filter{Limit: logsource.MaxLimit}, time.Minute)
	now := time.Now()
	for i := range 600 {
		s.lines = []logsource.Entry{{ID: fmt.Sprint(i), Timestamp: now}}
		if res := tl.look(t.Context(), now); len(res.lines) != 1 || res.err != nil {
			t.Fatalf("look %d: %+v", i, res)
		}
		now = now.Add(time.Second)
	}
	if len(tl.seen) > 62 {
		t.Errorf("%d ids kept for an overlap of 60", len(tl.seen))
	}
}

func ask(h http.HandlerFunc, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestHistoryAndServices(t *testing.T) {
	s := &store{}
	a := line("a", time.Minute)
	s.add(a, a, line("b", 0)) // a twice, as Vector may send it
	v := New(s, quick())
	rec := ask(v.History, "GET", "/api/v1/logs?service=wotan&limit=500")
	var got []logsource.Entry
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || len(got) != 2 || got[0].ID != "a" || s.last.Limit != 500 {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
	}
	if rec := ask(v.Services, "GET", "/api/v1/logs/services"); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `["unheaded-wotan"]` {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := ask(v.History, "GET", "/api/v1/logs?level=loud"); rec.Code != 400 || !strings.Contains(rec.Body.String(), "one of trace") {
		t.Errorf("a refused filter: %d %s", rec.Code, rec.Body)
	}
	if rec := ask(v.Stream, "GET", "/ws/logs?level=loud"); rec.Code != 400 {
		t.Errorf("a refused filter on the stream: %d", rec.Code)
	}
	s.fail(fmt.Errorf("%w: status 500, code 241", logsource.ErrUnavailable))
	for name, h := range map[string]http.HandlerFunc{"history": v.History, "services": v.Services} {
		if rec := ask(h, "GET", "/x"); rec.Code != 503 || !strings.Contains(rec.Body.String(), "does not answer") || strings.Contains(rec.Body.String(), "241") {
			t.Errorf("%s of a store that does not answer: %d %s", name, rec.Code, rec.Body)
		}
		if rec := ask(h, "POST", "/x"); rec.Code != 405 {
			t.Errorf("POST %s: %d", name, rec.Code)
		}
	}
	none := New(nil, quick())
	for name, h := range map[string]http.HandlerFunc{"history": none.History, "services": none.Services, "stream": none.Stream} {
		if rec := ask(h, "GET", "/x"); rec.Code != 503 || !strings.Contains(rec.Body.String(), "not configured") {
			t.Errorf("%s without a store: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestSettingsFromEnv(t *testing.T) {
	if s, err := SettingsFromEnv(); err != nil || s != DefaultSettings() {
		t.Fatalf("%+v %v", s, err)
	}
	t.Setenv("DASHBOARD_LOG_TAIL_INTERVAL", "5s")
	t.Setenv("DASHBOARD_LOG_MAX_STREAMS", "3")
	t.Setenv("DASHBOARD_LOG_MAX_STREAMS_EACH", "2")
	if s, err := SettingsFromEnv(); err != nil || s.TailInterval != 5*time.Second || s.MaxStreams != 3 || s.MaxStreamsEach != 2 {
		t.Fatalf("%+v %v", s, err)
	}
	for _, kv := range [][2]string{{"DASHBOARD_LOG_TAIL_INTERVAL", "1ms"}, {"DASHBOARD_LOG_TAIL_OVERLAP", "never"}, {"DASHBOARD_LOG_KEEPALIVE", "1h"}, {"DASHBOARD_LOG_STREAM_LIFE", "24h"}, {"DASHBOARD_LOG_MAX_STREAMS", "0"}, {"DASHBOARD_LOG_MAX_STREAMS_EACH", "x"}} {
		t.Run(kv[0], func(t *testing.T) {
			t.Setenv(kv[0], kv[1])
			if _, err := SettingsFromEnv(); err == nil || !strings.Contains(err.Error(), kv[0]) {
				t.Errorf("%s=%s: %v", kv[0], kv[1], err)
			}
		})
	}
}
