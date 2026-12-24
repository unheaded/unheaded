// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package well

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

const testBody, testSaved = 1 << 10, 200

// routes are this package's handlers under their routes.
func routes(s *Store) map[string]http.Handler {
	return map[string]http.Handler{
		"GET /api/v1/conversations":        http.HandlerFunc(s.Conversations),
		"GET /api/v1/conversations/search": http.HandlerFunc(s.SearchConversations),
		"GET /api/v1/audit/recent":         http.HandlerFunc(s.RecentActions),
		"GET /api/v1/runbooks/recent":      http.HandlerFunc(s.RecentRuns),
		"GET /api/v1/kanban/summary":       http.HandlerFunc(s.BoardSummary),
		"POST /api/v1/remember":            s.Remember(testBody),
		"POST /api/v1/forget":              s.Forget(testBody),
	}
}

// ask sends "GET /path?query", or "POST /path" with a body.
func ask(t *testing.T, s *Store, target, body string) (int, string) {
	t.Helper()
	method, path, _ := strings.Cut(target, " ")
	route, _, _ := strings.Cut(target, "?")
	h := routes(s)[route]
	if h == nil {
		t.Fatalf("no handler for %s", route)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body)))
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("%s: Content-Type %q", target, ct)
	}
	return w.Code, strings.TrimSpace(w.Body.String())
}

// goodRequest is one request a route takes.
var goodRequest = map[string]string{
	"GET /api/v1/conversations":            "",
	"GET /api/v1/conversations/search?q=x": "",
	"GET /api/v1/audit/recent":             "",
	"GET /api/v1/runbooks/recent":          "",
	"GET /api/v1/kanban/summary":           "",
	"POST /api/v1/remember":                `{"question":"q","answer":"a"}`,
	"POST /api/v1/forget":                  `{"memory_id":1}`,
}

// awayAnswer is what each route says without a Well: what the Python says.
var awayAnswer = map[string]struct {
	status int
	body   string
}{
	"GET /api/v1/conversations":            {200, `{"conversations":[],"error":"The Well is not connected"}`},
	"GET /api/v1/conversations/search?q=x": {200, `{"error":"The Well is not connected","results":[]}`},
	"GET /api/v1/audit/recent":             {503, `{"error":"The Well not connected","rows":[]}`},
	"GET /api/v1/runbooks/recent":          {503, `{"error":"The Well not connected","rows":[]}`},
	"GET /api/v1/kanban/summary":           {503, `{"error":"The Well not connected"}`},
	"POST /api/v1/remember":                {503, `{"error":"The Well is not connected — cannot persist memories"}`},
	"POST /api/v1/forget":                  {503, `{"error":"The Well is not connected"}`},
}

// TestReadOnlyWithoutAWell is gate G10: no password, a server that is down
// from the start, and one that goes away between two statements. No route is
// a 500 and none writes.
func TestReadOnlyWithoutAWell(t *testing.T) {
	check := func(t *testing.T, how string, b *bench) {
		for target, body := range goodRequest {
			status, got := ask(t, b.Store, target, body)
			if want := awayAnswer[target]; status != want.status || got != want.body {
				t.Errorf("%s, %s: %d %s\nwant %d %s", how, target, status, got, want.status, want.body)
			}
		}
	}
	check(t, "no password", noWell(t))
	// The Well comes first: what else is wrong with a request does not matter.
	for target, like := range map[string]string{
		"GET /api/v1/conversations?limit=x": "GET /api/v1/conversations", "GET /api/v1/conversations/search": "GET /api/v1/conversations/search?q=x",
		"GET /api/v1/audit/recent?limit=x": "GET /api/v1/audit/recent", "GET /api/v1/runbooks/recent?limit=x": "GET /api/v1/runbooks/recent",
		"POST /api/v1/remember": "POST /api/v1/remember", "POST /api/v1/forget": "POST /api/v1/forget",
	} {
		if status, got := ask(t, noWell(t).Store, target, "not json"); status != awayAnswer[like].status || got != awayAnswer[like].body {
			t.Errorf("a bad request, %s: %d %s", target, status, got)
		}
	}
	down := newBench(t, testConfig())
	down.dialErr = errors.New("connection refused")
	check(t, "down", down)
	if n := len(down.zhen.asked()) + len(down.board.asked()); n != 0 {
		t.Errorf("%d statements were tried", n)
	}
	for _, lost := range []error{errors.New("broken pipe"), refusal("57P01"), refusal("53300"), refusal("08006")} {
		for target, body := range goodRequest {
			b := up(t)
			b.zhen.fails(lost)
			b.board.fails(lost)
			status, got := ask(t, b.Store, target, body)
			if want := awayAnswer[target]; status != want.status || got != want.body {
				t.Errorf("%v, %s: %d %s", lost, target, status, got)
			}
			// The next question asks whether it is back, at once.
			b.zhen.setPing(errors.New("connection refused"))
			if !strings.Contains(target, "kanban") && b.Connected() {
				t.Errorf("%v, %s: still connected", lost, target)
			}
		}
	}
}

func TestARefusedStatementIsAFixedWord(t *testing.T) {
	for target, body := range goodRequest {
		b := up(t)
		b.zhen.fails(refusal("42501"))
		b.board.fails(refusal("42501"))
		status, got := ask(t, b.Store, target, body)
		if status != 500 || !strings.Contains(got, `"error":"well_error"`) || strings.Contains(got, "canary") {
			t.Errorf("%s: %d %s", target, status, got)
		}
		if s := b.log.String(); !strings.Contains(s, "42501") || strings.Contains(s, "canary") {
			t.Errorf("%s: log %s", target, s)
		}
		if !b.Connected() {
			t.Errorf("%s: a refusal is taken for a lost Well", target)
		}
	}
}

func TestLimits(t *testing.T) {
	for target, want := range map[string][2]int64{
		"GET /api/v1/conversations?":            {50, 200},
		"GET /api/v1/conversations/search?q=x&": {20, 100},
		"GET /api/v1/audit/recent?":             {25, 200},
		"GET /api/v1/runbooks/recent?":          {10, 50},
	} {
		for query, n := range map[string]int64{
			"": want[0], "limit=1": 1, "limit=0": 0, fmt.Sprintf("limit=%d", want[1]): want[1],
			fmt.Sprintf("limit=%d", want[1]+1): want[1], "limit=99999999999999999999999": want[1],
		} {
			b := up(t)
			status, body := ask(t, b.Store, target+query, "")
			calls := b.zhen.asked()
			if status != 200 || len(calls) != 1 {
				t.Errorf("%s%s: %d %s", target, query, status, body)
				continue
			}
			if args := calls[0].args; args[len(args)-1] != n {
				t.Errorf("%s%s: limit %v, want %d", target, query, args[len(args)-1], n)
			}
		}
		for _, bad := range []string{"limit=x", "limit=", "limit=-1", "limit=1.5", "limit=-99999999999999999999999", "limit=1%3BDROP"} {
			b := up(t)
			if status, body := ask(t, b.Store, target+bad, ""); status != 400 || !strings.Contains(body, "limit") || len(b.zhen.asked()) != 0 {
				t.Errorf("%s%s: %d %s", target, bad, status, body)
			}
		}
	}
}

func turnRow(more ...driver.Value) []driver.Value {
	return append([]driver.Value{int64(3), "s-1", "user", "<b>hi</b>", []byte(`[{"id": 1}]`), "m", int64(1), int64(2), int64(3), when.Add(120 * time.Microsecond)}, more...)
}

const turnJSON = `"content":"\u003cb\u003ehi\u003c/b\u003e","sources":[{"id":1}],"model":"m","tokens_input":1,"tokens_output":2,"elapsed_ms":3,"created_at":"2026-10-01T12:00:00.000120+00:00"`

func TestConversations(t *testing.T) {
	b := up(t)
	empty := turnRow()
	empty[4], empty[9] = []byte(`{}`), when
	b.zhen.queue(turnRow(), empty)
	status, body := ask(t, b.Store, "GET /api/v1/conversations", "")
	want := `{"conversations":[{"id":3,"session_id":"s-1","role":"user",` + turnJSON + `},` +
		`{"id":3,"session_id":"s-1","role":"user",` + strings.NewReplacer(`[{"id":1}]`, `[]`, `.000120`, ``).Replace(turnJSON) + `}],"total":2}`
	if status != 200 || body != want {
		t.Errorf("%d\n%s\nwant\n%s", status, body, want)
	}
	if calls := b.zhen.asked(); calls[0].sql != conversationsSQL {
		t.Errorf("asked %q", calls)
	}
}

func TestSearchConversations(t *testing.T) {
	b := up(t)
	b.zhen.queue(turnRow(0.5))
	status, body := ask(t, b.Store, "GET /api/v1/conversations/search?q=%20%27)%20OR%20wotan%00%ff%20", "")
	rows := `[{"id":3,"session_id":"s-1","role":"user",` + turnJSON + `,"rank":0.5}]`
	// The page reads "conversations" (static/chat.js, loadHistory). The Python
	// answered "results" alone, so its search showed nothing.
	want := `{"conversations":` + rows + `,"query":"') OR wotan` + "\uFFFD" + `","results":` + rows + `,"total":1}`
	if status != 200 || body != want {
		t.Errorf("%d\n%s\nwant\n%s", status, body, want)
	}
	if calls := b.zhen.asked(); !reflect.DeepEqual(calls, []call{{searchSQL, []any{"') OR wotan\uFFFD", int64(testSaved), int64(20)}}}) {
		t.Errorf("asked %q", calls)
	}
	for _, q := range []string{"", "?q=", "?q=%20%00"} {
		if status, body := ask(t, b.Store, "GET /api/v1/conversations/search"+q, ""); status != 400 || body != `{"error":"q parameter required","results":[]}` {
			t.Errorf("%q: %d %s", q, status, body)
		}
	}
	if status, body := ask(t, b.Store, "GET /api/v1/conversations/search?q=none", ""); status != 200 || body != `{"conversations":[],"query":"none","results":[],"total":0}` {
		t.Errorf("%d %s", status, body)
	}
}

func TestRecentActions(t *testing.T) {
	b := up(t)
	b.zhen.queue([]driver.Value{int64(9), "file.read", "completed", "look", []byte(`{"path":"/x"}`), "ok", "", "zhen", when, nil, int64(12)})
	status, body := ask(t, b.Store, "GET /api/v1/audit/recent", "")
	want := `{"limit":25,"rows":[{"id":9,"action_type":"file.read","status":"completed","intent":"look","parameters":{"path":"/x"},` +
		`"result_summary":"ok","error":"","triggered_by":"zhen","planned_at":"2026-10-01T12:00:00+00:00","completed_at":null,"elapsed_ms":12}]}`
	if status != 200 || body != want {
		t.Errorf("%d\n%s", status, body)
	}
	const hostile = `'%; DROP TABLE zhen_actions; --`
	if status, body := ask(t, b.Store, "GET /api/v1/audit/recent?action_type=%27%25%3B+DROP+TABLE+zhen_actions%3B+--&limit=3", ""); status != 200 || body != `{"limit":3,"rows":[]}` {
		t.Errorf("%d %s", status, body)
	}
	calls := b.zhen.asked()
	if !reflect.DeepEqual(calls[0].args, []any{"%", int64(testSaved), int64(25)}) || !reflect.DeepEqual(calls[1].args, []any{hostile + "%", int64(testSaved), int64(3)}) ||
		calls[0].sql != actionsSQL || calls[1].sql != actionsSQL {
		t.Errorf("asked %q", calls)
	}
}

func TestRecentRuns(t *testing.T) {
	b := up(t)
	b.zhen.queue([]driver.Value{int64(5), "failed", "sweep", []byte(`{}`), "", "exit 1", when, when, int64(12)})
	status, body := ask(t, b.Store, "GET /api/v1/runbooks/recent", "")
	want := `{"rows":[{"id":5,"status":"failed","intent":"sweep","parameters":{},"result_summary":"","error":"exit 1",` +
		`"planned_at":"2026-10-01T12:00:00+00:00","completed_at":"2026-10-01T12:00:00+00:00","elapsed_ms":12}]}`
	if status != 200 || body != want {
		t.Errorf("%d\n%s", status, body)
	}
	if !strings.Contains(b.zhen.asked()[0].sql, "action_type = 'runbook.execute'") {
		t.Errorf("asked %q", b.zhen.asked())
	}
}

// TestTheBoardSummaryReadsTheBoard is X1: the Python asked unheaded_zhen,
// where kanban_tasks has not been since migration 053.
func TestTheBoardSummaryReadsTheBoard(t *testing.T) {
	b := up(t)
	b.board.queue([]driver.Value{"done", int64(1)}, []driver.Value{"todo", int64(2)}).
		queue([]driver.Value{"card-1", "a card", "todo", "zhen", int64(40), when})
	status, body := ask(t, b.Store, "GET /api/v1/kanban/summary", "")
	want := `{"counts":{"done":1,"todo":2},"kanban_url":"http://localhost:20001",` +
		`"recent_tasks":[{"id":"card-1","title":"a card","status":"todo","owner":"zhen","progress":40,"updated_at":"2026-10-01T12:00:00+00:00"}],"total":3}`
	if status != 200 || body != want {
		t.Errorf("%d\n%s", status, body)
	}
	if len(b.zhen.asked()) != 0 || len(b.board.asked()) != 2 {
		t.Errorf("Zhen's database was asked %q, the board %q", b.zhen.asked(), b.board.asked())
	}
	if status, body := ask(t, b.Store, "GET /api/v1/kanban/summary", ""); status != 200 || body != `{"counts":{},"kanban_url":"http://localhost:20001","recent_tasks":[],"total":0}` {
		t.Errorf("an empty board: %d %s", status, body)
	}
}

func TestRemember(t *testing.T) {
	b := up(t)
	b.zhen.queue([]driver.Value{int64(41)})
	status, body := ask(t, b.Store, "POST /api/v1/remember", `{"question":" restart wotan? ","answer":"use\u0000 the runbook\n","model":"`+strings.Repeat("m", 60)+`"}`)
	if status != 200 || body != `{"memory_id":41,"status":"remembered"}` {
		t.Errorf("%d %s", status, body)
	}
	calls := b.zhen.asked()
	if len(calls) != 1 || !reflect.DeepEqual(calls[0].args, []any{"restart wotan?", "use the runbook", strings.Repeat("m", 50)}) {
		t.Fatalf("asked %q", calls)
	}
	if got := squash(calls[0].sql); got != "INSERT INTO zhen_memories (question, answer, source, model) VALUES ($1, $2, 'user', $3) RETURNING id" {
		t.Errorf("statement %s", got)
	}
}

// TestRememberIsRedacted: a memory has no end date and is shown to everyone.
func TestRememberIsRedacted(t *testing.T) {
	b := up(t)
	b.zhen.queue([]driver.Value{int64(1)})
	ask(t, b.Store, "POST /api/v1/remember", `{"question":"who is `+mail+`?","answer":"password=hun\u0000ter2222","model":"m\u0000`+strings.Repeat("m", 40)+` `+mail+`"}`)
	want := []any{"who is " + redactedMail + "?", "password=[REDACTED:assignment]", "m" + strings.Repeat("m", 40) + " " + redactedMail[:8]}
	if calls := b.zhen.asked(); len(calls) != 1 || !reflect.DeepEqual(calls[0].args, want) {
		t.Errorf("asked %q", calls)
	}
}

// TestRememberHasASize: one memory too large for a tsvector turns every side
// note off, and zhen-agentd's recall with it.
func TestRememberHasASize(t *testing.T) {
	b := up(t)
	b.zhen.queue([]driver.Value{int64(1)})
	fits := `{"question":"é","answer":"` + strings.Repeat("a", testSaved-2) + `"}`
	if status, got := ask(t, b.Store, "POST /api/v1/remember", fits); status != 200 {
		t.Errorf("%d bytes: %d %s", testSaved, status, got)
	}
	status, got := ask(t, b.Store, "POST /api/v1/remember", strings.Replace(fits, "é", "éa", 1))
	if want := `{"error":"This question and answer are too long to remember: 201 bytes, and at most 200 are kept."}`; status != 413 || got != want {
		t.Errorf("%d %s", status, got)
	}
	if n := len(b.zhen.asked()); n != 1 {
		t.Errorf("%d statements", n)
	}
}

func TestForget(t *testing.T) {
	b := up(t)
	for _, id := range []string{"41", `"41"`} {
		if status, body := ask(t, b.Store, "POST /api/v1/forget", `{"memory_id":`+id+`}`); status != 200 || body != `{"memory_id":41,"status":"forgotten"}` {
			t.Errorf("%s: %d %s", id, status, body)
		}
	}
	for _, c := range b.zhen.asked() {
		if !reflect.DeepEqual(c, call{"DELETE FROM zhen_memories WHERE id = $1", []any{int64(41)}}) {
			t.Errorf("asked %q", c)
		}
	}
}

func TestAWriteThatIsNotWholeIsRefused(t *testing.T) {
	b := up(t)
	for _, c := range []struct {
		target, body string
		status       int
		word         string
	}{
		{"POST /api/v1/remember", `{"question":"q"}`, 400, "question and answer required"},
		{"POST /api/v1/remember", `{"answer":"a","question":" \u0000"}`, 400, "question and answer required"},
		{"POST /api/v1/remember", `{"question":1,"answer":"a"}`, 400, "JSON"},
		{"POST /api/v1/remember", ``, 400, "JSON"},
		{"POST /api/v1/remember", `[]`, 400, "JSON"},
		{"POST /api/v1/remember", `{"question":"q","answer":"` + strings.Repeat("a", testBody) + `"}`, 413, "1024 bytes"},
		{"POST /api/v1/forget", `{}`, 400, "memory_id required"},
		{"POST /api/v1/forget", `{"memory_id":0}`, 400, "memory_id"},
		{"POST /api/v1/forget", `{"memory_id":-1}`, 400, "memory_id"},
		{"POST /api/v1/forget", `{"memory_id":1.5}`, 400, "memory_id"},
		{"POST /api/v1/forget", `{"memory_id":"1 OR true"}`, 400, "JSON"},
		{"POST /api/v1/forget", strings.Repeat(" ", testBody+1) + `{"memory_id":1}`, 413, "1024 bytes"},
	} {
		if status, body := ask(t, b.Store, c.target, c.body); status != c.status || !strings.Contains(body, c.word) {
			t.Errorf("%s %.40s: %d %s", c.target, c.body, status, body)
		}
	}
	if len(b.zhen.asked()) != 0 {
		t.Errorf("asked %q", b.zhen.asked())
	}
}
