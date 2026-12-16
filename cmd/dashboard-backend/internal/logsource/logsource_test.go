// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package logsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 15, 21, 0, 0, 0, time.UTC)

func TestParseFilter(t *testing.T) {
	f, err := ParseFilter(url.Values{}, now)
	if err != nil || !f.To.Equal(now) || !f.From.Equal(now.Add(-time.Hour)) || f.Limit != DefaultLimit {
		t.Fatalf("defaults: %+v %v", f, err)
	}
	f, err = ParseFilter(url.Values{"service": {"wotan"}, "level": {"warn"}, "search": {"50% 'x' \\ {a:String}"}, "from": {"2026-12-15T20:30:00Z"}, "to": {"1797368400"}, "limit": {"9999"}}, now)
	if err != nil || f.Service != "wotan" || f.Level != "warn" || f.Search != "50% 'x' \\ {a:String}" || f.Limit != MaxLimit || f.To.Sub(f.From) != 30*time.Minute+(f.To.Sub(now)) {
		t.Fatalf("%+v %v", f, err)
	}
	if f, err := ParseFilter(url.Values{"from": {now.Add(-MaxRange - time.Second).Format(time.RFC3339)}}, now); err != nil {
		t.Errorf("seven days by a clock a second apart: %+v %v", f, err)
	}
	for name, q := range map[string]url.Values{
		"a long service":       {"service": {strings.Repeat("s", maxService+1)}},
		"a line in a service":  {"service": {"a\nb"}},
		"an unknown level":     {"level": {"err"}},
		"a long search":        {"search": {strings.Repeat("s", maxSearch+1)}},
		"a NUL in a search":    {"search": {"a\x00b"}},
		"a search not UTF-8":   {"search": {"\xff"}},
		"eight days":           {"from": {now.Add(-8 * 24 * time.Hour).Format(time.RFC3339)}},
		"from after to":        {"from": {now.Add(time.Hour).Format(time.RFC3339)}},
		"from in another form": {"from": {"yesterday"}},
		"a time out of range":  {"from": {"99999999999999"}},
		"limit 0":              {"limit": {"0"}},
		"limit not a number":   {"limit": {"1; DROP TABLE logs"}},
	} {
		if f, err := ParseFilter(q, now); !errors.Is(err, ErrFilter) {
			t.Errorf("%s: %+v %v", name, f, err)
		}
	}
}

// fake plays ClickHouse's HTTP interface and keeps what it was asked.
type fake struct {
	status  int
	header  http.Header
	answer  string
	request *http.Request
	body    string
}

func (f *fake) reader(t *testing.T) *ClickHouse {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.request, f.body = r.Clone(context.Background()), string(b)
		for k, v := range f.header {
			w.Header()[k] = v
		}
		if f.status != 0 {
			w.WriteHeader(f.status)
		}
		_, _ = io.WriteString(w, f.answer)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClickHouse(srv.URL, "dashboard_logs", "pw-for-the-test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestQuerySendsValuesAsParameters(t *testing.T) {
	f := &fake{}
	c := f.reader(t)
	nasty := `'; DROP TABLE x -- \t {limit:UInt32}`
	if _, err := c.Query(t.Context(), Filter{Service: nasty, Level: "warn", Search: nasty, From: now.Add(-time.Hour), To: now, Before: nasty, Limit: 5000}); err != nil {
		t.Fatal(err)
	}
	if f.body != queryLines {
		t.Errorf("the statement is not the fixed one:\n%s", f.body)
	}
	q := f.request.URL.Query()
	want := map[string]string{
		"param_service": strings.ReplaceAll(nasty, `\`, `\\`), "param_search": strings.ReplaceAll(nasty, `\`, `\\`), "param_level": "warn", "param_before": strings.ReplaceAll(nasty, `\`, `\\`),
		"param_limit": "1000", "param_from": "1797364800000", "param_to": "1797368400000",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if len(q) != len(want) {
		t.Errorf("parameters: %v", q)
	}
	if f.request.Method != http.MethodPost || f.request.Header.Get("X-ClickHouse-User") != "dashboard_logs" || f.request.Header.Get("X-ClickHouse-Key") != "pw-for-the-test" {
		t.Errorf("%s %v", f.request.Method, f.request.Header)
	}
	if strings.Contains(f.request.URL.String(), "pw-for-the-test") {
		t.Error("the password is in the address")
	}
}

func TestQueryReadsRows(t *testing.T) {
	f := &fake{answer: `{"ts":"1797368399500","host":"west","unit":"unheaded-akira","lvl":"info","msg":"\u001b[90m2026-12-15T20:59:59Z\u001b[0m \u001b[32mINF\u001b[0m done","entry":"c"}
{"ts":"1797368399000","host":"west","unit":"unheaded-wotan","lvl":"warn","msg":"{\"level\":\"warn\",\"service\":\"wotan\",\"time\":\"x\",\"status_code\":403,\"message\":\"http_request_failed\"}","entry":"b"}
{"ts":"1797368398000","host":"east","unit":"kernel","lvl":"fatal","msg":"{not json","entry":"a"}
`}
	es, err := f.reader(t).Query(t.Context(), Filter{From: now.Add(-time.Hour), To: now, Limit: 10})
	if err != nil || len(es) != 3 {
		t.Fatalf("%v %v", es, err)
	}
	if es[0].ID != "a" || es[2].ID != "c" {
		t.Errorf("not oldest first: %v", es)
	}
	if es[0].Message != "{not json" || es[0].Host != "east" || es[0].Fields != nil {
		t.Errorf("%+v", es[0])
	}
	if es[1].Message != "http_request_failed" || len(es[1].Fields) != 1 || es[1].Fields["status_code"] != json.Number("403") {
		t.Errorf("a JSON line: %+v", es[1])
	}
	if es[2].Message != "2026-12-15T20:59:59Z INF done" || !es[2].Timestamp.Equal(now.Add(-500*time.Millisecond)) {
		t.Errorf("a console line: %+v", es[2])
	}
	// A number as it was written, a decoded escape that is no text, a cut.
	f.answer = `{"ts":"1797368399000","lvl":"info","msg":"{\"flow_id\":9007199254740993,\"message\":\"\\u001b]52;c;ZXZpbA==\\u0007\\u001b[2J\\u009bhi\\tthere\"}","entry":"b"}
{"ts":"1797368398000","lvl":"info","msg":"long","cut":1,"entry":"a"}
`
	es, err = f.reader(t).Query(t.Context(), Filter{From: now.Add(-time.Hour), To: now, Limit: 10})
	if err != nil || len(es) != 2 || es[1].Message != "]52;c;ZXZpbA==[2Jhi\tthere" || es[1].Fields["flow_id"] != "9007199254740993" || es[0].Message != "long ... (cut at 4096 bytes)" {
		t.Errorf("%+v %v", es, err)
	}
	for raw, want := range map[string]string{
		`{"message":"a","n":1e400,"d":{"l":[12345678901234567890,0.25,-3]}}`: `a {"d":{"l":["12345678901234567890",0.25,-3]},"n":"1e400"}`,
		`{"message":"ok"}} rest`:         `{"message":"ok"}} rest null`,
		`{"message":"ok"} ] the rest`:    `{"message":"ok"} ] the rest null`,
		`{"message":"ok"} {"message":1}`: `{"message":"ok"} {"message":1} null`,
		`{"message":"ok"} ` + "\n":       `ok null`,
	} {
		m, fields := readMessage(raw)
		b, err := json.Marshal(fields)
		if err != nil || m+" "+string(b) != want {
			t.Errorf("%q: %q %s %v", raw, m, b, err)
		}
	}
	f.answer = ""
	if es, err := f.reader(t).Query(t.Context(), Filter{From: now.Add(-time.Hour), To: now, Limit: 10}); err != nil || es == nil || len(es) != 0 {
		t.Errorf("no rows: %v %v (nil would be null to the page)", es, err)
	}
}

func TestServices(t *testing.T) {
	f := &fake{answer: "{\"unit\":\"\"}\n{\"unit\":\"huginn.service\"}\n{\"unit\":\"unheaded-wotan\"}\n"}
	s, err := f.reader(t).Services(t.Context(), now)
	if err != nil || strings.Join(s, ",") != "huginn.service,unheaded-wotan" || f.body != queryServices || f.request.URL.Query().Get("param_from") != "1797368400000" {
		t.Fatalf("%v %v %s", s, err, f.request.URL)
	}
}

// What went wrong is said without the statement, the address or the password.
func TestErrorsNameNoSecretAndNoStatement(t *testing.T) {
	secret := "Code: 241. DB::Exception: ... (while executing SELECT hunter2)"
	for name, f := range map[string]*fake{
		"a refusal":                   {status: 500, header: http.Header{"X-Clickhouse-Exception-Code": {"241"}}, answer: secret},
		"a made-up code":              {status: 500, header: http.Header{"X-Clickhouse-Exception-Code": {"hunter2"}}, answer: secret},
		"an error behind rows":        {answer: "{\"ts\":\"1\"}\n" + secret},
		"too long an answer":          {answer: strings.Repeat("\n", maxBody+10)},
		"a redirect somewhere else":   {status: 302, header: http.Header{"Location": {"http://hunter2.invalid/"}}},
		"a time that is not a number": {answer: `{"ts":"hunter2"}`},
	} {
		_, err := f.reader(t).Query(t.Context(), Filter{Search: "hunter2", From: now.Add(-time.Hour), To: now, Limit: 1})
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, no := range []string{"hunter2", "SELECT", "pw-for-the-test", "param_"} {
			if strings.Contains(err.Error(), no) {
				t.Errorf("%s: %q in %v", name, no, err)
			}
		}
	}
	// A server that sends without end, or never answers.
	var sent atomic.Int64
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-ClickHouse-User") == "silent" {
			select {
			case <-stop:
			case <-r.Context().Done():
			}
			return
		}
		for chunk := bytes.Repeat([]byte("\n"), 1<<20); sent.Load() < 100<<20; {
			n, err := w.Write(chunk)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	defer close(stop)
	for _, user := range []string{"endless", "silent"} {
		c, err := NewClickHouse(srv.URL, user, "p")
		if err != nil {
			t.Fatal(err)
		}
		if c.client.Timeout != requestTimeout {
			t.Errorf("the client waits %s", c.client.Timeout)
		}
		c.client.Timeout = 500 * time.Millisecond
		if user == "endless" {
			c.client.Timeout = requestTimeout
		}
		if _, err := c.Query(t.Context(), Filter{}); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", user, err)
		}
	}
	if n := sent.Load(); n > 64<<20 {
		t.Errorf("%d MiB of an endless answer were read", n>>20)
	}
	c, err := NewClickHouse("http://127.0.0.1:1", "u", "pw-for-the-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Query(t.Context(), Filter{Search: "hunter2", From: now, To: now}); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("nobody there: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Query(ctx, Filter{}); !errors.Is(err, context.Canceled) {
		t.Errorf("a reader that left: %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	set := func(u, user, pw string) (*ClickHouse, error) {
		t.Setenv(EnvURL, u)
		t.Setenv(EnvUser, user)
		t.Setenv(EnvPassword, pw)
		return FromEnv()
	}
	if c, err := set("http://clickhouse:8123", "", "pw"); err != nil || c.user != "dashboard_logs" || c.endpoint.String() != "http://clickhouse:8123/" {
		t.Errorf("%+v %v", c, err)
	}
	for _, e := range [][3]string{{"", "", "pw"}, {"http://clickhouse:8123", "", ""}} {
		if _, err := set(e[0], e[1], e[2]); !errors.Is(err, ErrNotConfigured) {
			t.Errorf("%v: %v", e, err)
		}
	}
	for _, u := range []string{"clickhouse:8123", "http://u:hunter2@clickhouse:8123", "ftp://clickhouse", "http://clickhouse/db", "http://clickhouse?user=hunter2", "http://"} {
		if _, err := set(u, "", "pw"); err == nil || errors.Is(err, ErrNotConfigured) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

// Whatever the page's query string holds, the statement is the fixed one and
// the values are parameters (Step 26).
func FuzzFilter(f *testing.F) {
	f.Add("service=wotan&level=warn&search=x&from=2026-12-15T20:00:00Z&limit=5")
	f.Add(`search=%27%20OR%201%3D1%20--%20%5Ct&service=%5C%27`)
	f.Add("from=-1&to=99999999999&limit=-5")
	var got string
	var params url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, params = string(b), r.URL.Query()
	}))
	f.Cleanup(srv.Close)
	c, err := NewClickHouse(srv.URL, "u", "p")
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		q, err := url.ParseQuery(raw)
		if err != nil {
			return
		}
		fl, err := ParseFilter(q, now)
		if err != nil {
			return
		}
		if fl.Limit < 1 || fl.Limit > MaxLimit || !fl.From.Before(fl.To) || fl.To.Sub(fl.From) > MaxRange+5*time.Minute {
			t.Fatalf("%q -> %+v", raw, fl)
		}
		if _, err := c.Query(t.Context(), fl); err != nil {
			t.Fatal(err)
		}
		if got != queryLines || len(params) != 7 {
			t.Fatalf("%q changed the request: %v\n%s", raw, params, got)
		}
		for _, k := range []string{"param_service", "param_search"} {
			if strings.ContainsAny(params.Get(k), "\t\n\r\x00") {
				t.Fatalf("%q: a raw control character in %s", raw, k)
			}
		}
	})
}
