// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
)

type fakeHandler struct {
	calls []CallToolParams
}

func (f *fakeHandler) ListTools(context.Context) ([]Tool, error) {
	return []Tool{{Name: "echo", Description: "echo back", InputSchema: json.RawMessage(`{"type":"object"}`)}}, nil
}

func (f *fakeHandler) CallTool(_ context.Context, p CallToolParams) CallToolResult {
	f.calls = append(f.calls, p)
	if p.Name != "echo" {
		return ErrorResult("Unknown tool: " + p.Name)
	}
	return TextResult(string(p.Arguments))
}

func run(t *testing.T, h Handler, lines ...string) []map[string]any {
	t.Helper()
	s := &Server{Name: "t", Version: "0", Handler: h}
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var resps []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("response %q: %v", l, err)
		}
		resps = append(resps, m)
	}
	return resps
}

func TestInitializeNegotiatesVersion(t *testing.T) {
	for _, tc := range []struct{ asked, want string }{
		{"2025-06-18", "2025-06-18"},
		{"2025-11-25", "2025-11-25"},
		{"1999-01-01", LatestProtocolVersion},
		{"", LatestProtocolVersion},
	} {
		params := `{}`
		if tc.asked != "" {
			params = `{"protocolVersion":"` + tc.asked + `"}`
		}
		r := run(t, &fakeHandler{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":`+params+`}`)
		res := r[0]["result"].(map[string]any)
		if got := res["protocolVersion"]; got != tc.want {
			t.Errorf("asked %q: protocolVersion %v, want %s", tc.asked, got, tc.want)
		}
		if res["serverInfo"].(map[string]any)["name"] != "t" {
			t.Errorf("serverInfo = %v", res["serverInfo"])
		}
		if _, ok := res["capabilities"].(map[string]any)["tools"]; !ok {
			t.Errorf("capabilities without tools: %v", res["capabilities"])
		}
	}
}

func TestToolsListUsesWireNames(t *testing.T) {
	r := run(t, &fakeHandler{}, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools := r[0]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", tools)
	}
	tl := tools[0].(map[string]any)
	if tl["name"] != "echo" || tl["inputSchema"] == nil {
		t.Errorf("tool on the wire = %v (want name and inputSchema)", tl)
	}
}

func TestToolsCallResultAndIsError(t *testing.T) {
	h := &fakeHandler{}
	r := run(t, h,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"a":1}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{}}`,
	)
	if len(r) != 3 {
		t.Fatalf("responses = %v", r)
	}
	ok := r[0]["result"].(map[string]any)
	if ok["isError"] != false || ok["content"].([]any)[0].(map[string]any)["text"] != `{"a":1}` {
		t.Errorf("echo result = %v", ok)
	}
	bad := r[1]["result"].(map[string]any)
	if bad["isError"] != true {
		t.Errorf("unknown tool result = %v, want isError", bad)
	}
	if e, _ := r[2]["error"].(map[string]any); e == nil || e["code"].(float64) != CodeInvalidParams {
		t.Errorf("call without a name = %v, want invalid params", r[2])
	}
	if len(h.calls) != 2 || string(h.calls[1].Arguments) != "{}" {
		t.Errorf("handler saw %+v (missing arguments must arrive as {})", h.calls)
	}
}

func TestNotificationsGetNoReplyAndUnknownMethodErrors(t *testing.T) {
	r := run(t, &fakeHandler{},
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":6,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":7,"method":"no/such"}`,
		`not json`,
	)
	if len(r) != 3 {
		t.Fatalf("want 3 replies (ping, unknown, parse error), got %v", r)
	}
	if r[1]["error"].(map[string]any)["code"].(float64) != CodeMethodNotFound {
		t.Errorf("unknown method = %v", r[1])
	}
	if r[2]["error"].(map[string]any)["code"].(float64) != CodeParseError {
		t.Errorf("garbage line = %v", r[2])
	}
}

func TestOversizedLineEndsTheStream(t *testing.T) {
	s := &Server{Name: "t", Version: "0", Handler: &fakeHandler{}, MaxMessageBytes: 64}
	in := strings.Repeat("x", 200) + "\n" + `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	var out bytes.Buffer
	err := s.Serve(context.Background(), strings.NewReader(in), &out)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("Serve = %v, want a size error", err)
	}
	if out.Len() != 0 {
		t.Errorf("no reply may follow an oversized line, got %q", out.String())
	}
}

func TestServeNeedsAHandler(t *testing.T) {
	s := &Server{Name: "t"}
	if err := s.Serve(context.Background(), strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("Serve without a handler must fail")
	}
}

// endless gives x without a line ending. It fails once more was asked of it
// than a bounded reader needs, so a lost bound is an error and not a hang.
type endless struct{ given, most int }

var errUnbounded = errors.New("read past the bound")

func (e *endless) Read(p []byte) (int, error) {
	if e.given > e.most {
		return 0, errUnbounded
	}
	for i := range p {
		p[i] = 'x'
	}
	e.given += len(p)
	return len(p), nil
}

// A line that never ends is cut off at the limit, the default one too.
func TestEndlessLineIsBounded(t *testing.T) {
	for _, tc := range []struct{ set, limit int }{{100_000, 100_000}, {0, DefaultMaxMessageBytes}, {-1, DefaultMaxMessageBytes}} {
		s := &Server{Handler: &fakeHandler{}, MaxMessageBytes: tc.set}
		in := &endless{most: tc.limit + 256<<10}
		if err := s.Serve(context.Background(), in, io.Discard); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Errorf("limit %d: Serve = %v after %d bytes, want the size error", tc.set, err, in.given)
		}
	}
}

// The limit counts the line ending; a line of exactly that size is answered,
// one byte more is not. A line longer than the read buffer is put together.
func TestMessageSizeLimit(t *testing.T) {
	msg := func(size int) string {
		head, tail := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"a":"`, "\"}}}\n"
		return head + strings.Repeat("y", size-len(head)-len(tail)) + tail
	}
	const limit = 200_000
	for size, ok := range map[int]bool{limit: true, limit + 1: false} {
		h := &fakeHandler{}
		s := &Server{Handler: h, MaxMessageBytes: limit}
		err := s.Serve(context.Background(), strings.NewReader(msg(size)), io.Discard)
		if (err == nil) != ok || (len(h.calls) == 1) != ok {
			t.Errorf("%d bytes: err %v, %d calls; answered must be %v", size, err, len(h.calls), ok)
		}
		if ok && len(h.calls) == 1 && strings.Count(string(h.calls[0].Arguments), "y") < limit-200 {
			t.Errorf("the handler saw %d bytes of arguments", len(h.calls[0].Arguments))
		}
	}
	// Under the default limit too, when none is set.
	if err := (&Server{Handler: &fakeHandler{}}).Serve(context.Background(), strings.NewReader(msg(DefaultMaxMessageBytes)), io.Discard); err != nil {
		t.Errorf("a message of the default size: %v", err)
	}
}

func TestLineEndingsAndBlankLines(t *testing.T) {
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for _, in := range []string{ping, ping + "\n", ping + "\r\n", "\n\r\n" + ping + "\n\n", ping + "\r\n\r\n"} {
		var out bytes.Buffer
		if err := (&Server{Handler: &fakeHandler{}}).Serve(context.Background(), strings.NewReader(in), &out); err != nil {
			t.Errorf("%q: %v", in, err)
		}
		if got := strings.TrimSpace(out.String()); got != `{"jsonrpc":"2.0","id":1,"result":{}}` {
			t.Errorf("%q answered %q", in, got)
		}
	}
	// Garbage is answered and does not end the stream.
	if r := run(t, &fakeHandler{}, `{`, ping); len(r) != 2 || r[0]["error"] == nil || r[1]["error"] != nil {
		t.Errorf("garbage, then ping: %v", r)
	}
	line, err := ReadLine(bufio.NewReader(strings.NewReader("a\r\nb")), 10)
	if string(line) != "a" || err != nil {
		t.Errorf("ReadLine = %q, %v", line, err)
	}
}

// A call that cannot be read never reaches a tool, and arguments of null are {}.
func TestCallParamsAreChecked(t *testing.T) {
	for _, params := range []string{`[1]`, `"echo"`, `{"name":7}`, `{"arguments":{"a":1}}`, `{"name":"","arguments":{}}`} {
		h := &fakeHandler{}
		r := run(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+params+`}`)
		if e, _ := r[0]["error"].(map[string]any); e == nil || e["code"].(float64) != CodeInvalidParams || len(h.calls) != 0 {
			t.Errorf("params %s: %v, %d calls", params, r[0], len(h.calls))
		}
	}
	h := &fakeHandler{}
	run(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":null}}`)
	if len(h.calls) != 1 || string(h.calls[0].Arguments) != "{}" {
		t.Errorf("null arguments reached the handler as %+v", h.calls)
	}
}

// A message without an id, or with id null, is never answered.
func TestNoReplyWithoutAnID(t *testing.T) {
	for _, id := range []string{"", `"id":null,`} {
		for _, method := range []string{"initialize", "ping", "tools/list", "no/such", "tools/call", "notifications/initialized", "notifications/cancelled"} {
			if r := run(t, &fakeHandler{}, `{"jsonrpc":"2.0",`+id+`"method":"`+method+`"}`); len(r) != 0 {
				t.Errorf("%s with %q answered %v", method, id, r)
			}
		}
	}
}

// A tools/call without an id is a notification: it runs no tool, and the log
// says so. What follows it is still served.
func TestCallWithoutAnIDRunsNothing(t *testing.T) {
	for _, id := range []string{"", `"id":null,`} {
		h := &fakeHandler{}
		var log, out bytes.Buffer
		s := &Server{Handler: h, Log: slog.New(slog.NewTextHandler(&log, nil))}
		in := `{"jsonrpc":"2.0",` + id + `"method":"tools/call","params":{"name":"echo` + strings.Repeat("x", 100) + `"}}` + "\n" +
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo"}}` + "\n"
		if err := s.Serve(t.Context(), strings.NewReader(in), &out); err != nil {
			t.Fatal(err)
		}
		if len(h.calls) != 1 || h.calls[0].Name != "echo" || strings.Count(out.String(), "\n") != 1 {
			t.Errorf("with %q: %d calls %+v, answered %q", id, len(h.calls), h.calls, out.String())
		}
		if l := log.String(); strings.Count(l, "\n") != 1 || !strings.Contains(l, "without an id") || !strings.Contains(l, "tool=echo"+strings.Repeat("x", 60)+"\n") {
			t.Errorf("with %q: logged %q", id, l)
		}
	}
}

type listHandler struct {
	fakeHandler
	tools []Tool
	err   error
}

func (l *listHandler) ListTools(context.Context) ([]Tool, error) { return l.tools, l.err }

func TestToolsListEdges(t *testing.T) {
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if r := run(t, &listHandler{tools: []Tool{{Name: "a"}}, err: errors.New("db password wrong")}, list); r[0]["error"] == nil ||
		strings.Contains(r[0]["error"].(map[string]any)["message"].(string), "password") {
		t.Errorf("a failed listing = %v, want an error without its cause", r[0])
	}
	if got, ok := run(t, &listHandler{}, list)[0]["result"].(map[string]any)["tools"].([]any); !ok || len(got) != 0 {
		t.Errorf("no tools = %v, want []", got)
	}
	r := run(t, &listHandler{tools: []Tool{{Name: "a"}, {Name: "b", InputSchema: json.RawMessage(`{"type":"object","required":["x"]}`)}}}, list)
	tools := r[0]["result"].(map[string]any)["tools"].([]any)
	if s, _ := tools[0].(map[string]any)["inputSchema"].(map[string]any); s["type"] != "object" {
		t.Errorf("a tool without a schema = %v", tools[0])
	}
	if s, _ := tools[1].(map[string]any)["inputSchema"].(map[string]any); s["required"] == nil {
		t.Errorf("a tool's own schema was replaced: %v", tools[1])
	}
}

func TestInstructionsOnlyWhenSet(t *testing.T) {
	for _, text := range []string{"", "read only"} {
		out, ok := (&Server{Instructions: text}).Handle(context.Background(), Request{ID: json.RawMessage("1"), Method: "initialize"})
		got, set := out.Result.(map[string]any)["instructions"]
		if !ok || set != (text != "") || set && got != text {
			t.Errorf("instructions %q sent as %v (%v)", text, got, set)
		}
	}
}

// brokenPipe refuses every write.
type brokenPipe struct{}

func (brokenPipe) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// Once a reply cannot be written, or the caller stopped, no further call runs.
func TestServeStops(t *testing.T) {
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo"}}` + "\n"
	for in, most := range map[string]int{"not json\n" + call: 0, call + call: 1} {
		h := &fakeHandler{}
		if err := (&Server{Handler: h}).Serve(context.Background(), strings.NewReader(in), brokenPipe{}); !errors.Is(err, io.ErrClosedPipe) || len(h.calls) != most {
			t.Errorf("%.20q: %v after %d calls, want the write error after %d", in, err, len(h.calls), most)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := &fakeHandler{}
	if err := (&Server{Handler: h}).Serve(ctx, strings.NewReader(call), io.Discard); !errors.Is(err, context.Canceled) || len(h.calls) != 0 {
		t.Errorf("cancelled: %v after %d calls", err, len(h.calls))
	}
	// A failed read is reported, with or without a part of a line before it.
	for _, part := range []string{"", call[:20]} {
		if err := (&Server{Handler: h}).Serve(context.Background(), io.MultiReader(strings.NewReader(part), &endless{most: -1}), io.Discard); !errors.Is(err, errUnbounded) {
			t.Errorf("a failed read after %q: %v", part, err)
		}
	}
}
