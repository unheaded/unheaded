// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"

	"unheaded/cmd/zhen-app/internal/front"
)

// TestLogsCarryNoSecret is gate G14 over the whole app: whatever is sent, and
// whatever goes wrong with it, the log holds no password, token, cookie,
// question, answer or file. It says who, from where, which route, what came of
// it, how much and how long.
//
// The login itself is the front's: cmd/zhen-ui-front and pkg/bff hold their
// logs to the same (TestServerSession_NoSecretReachesTheLog).
func TestLogsCarryNoSecret(t *testing.T) {
	const (
		password = "canary-password-1"
		token    = "canary-token-2" // the front's, in the person's name
		session  = "canary-session-3"
		csrf     = "canary-csrf-4"
		wellPass = "canary-well-5"
		question = "canary-question-6"
		answer   = "canary-answer-7"
		file     = "canary-file-8"
		pending  = "canary-pending-9"
		reason   = "canary-reason-10" // what the daemon quotes back
		path     = "canary-path-11"
	)
	secrets := []string{password, token, session, csrf, wellPass, question, answer, file, pending, reason, path}

	// Everything the process can write a log to.
	var out lockedBuffer
	log := zerolog.New(&out)
	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	oldStderr, oldStdout, oldLog, oldZlog := os.Stderr, os.Stdout, stdlog.Writer(), zlog.Logger
	os.Stderr, os.Stdout, zlog.Logger = stderr, stderr, log
	stdlog.SetOutput(&out)
	defer func() {
		os.Stderr, os.Stdout, zlog.Logger = oldStderr, oldStdout, oldZlog
		stdlog.SetOutput(oldLog)
		_ = stderr.Close()
	}()

	w := newWorld(t)
	w.answer = answer
	closed := newFakeWell(t)
	open := newFakeWell(t)
	open.letIn(true) // and then it refuses each statement, and quotes its values
	refusals := []func(http.ResponseWriter, string){
		nil,
		func(rw http.ResponseWriter, body string) { say(rw, 400, map[string]string{"error": reason + body}) },
		func(rw http.ResponseWriter, body string) { say(rw, 500, map[string]string{"reason": reason + body}) },
		func(rw http.ResponseWriter, body string) { _, _ = io.WriteString(rw, reason+body) }, // no JSON
		func(rw http.ResponseWriter, body string) { // no HTTP
			c, _, err := http.NewResponseController(rw).Hijack()
			if err == nil {
				_, _ = io.WriteString(c, reason+body+"\r\n\r\n")
				_ = c.Close()
			}
		},
	}
	requests := []struct{ method, path, body string }{
		{"GET", "/", ""},
		{"POST", "/api/v1/query", `{"question":"what is wotan ` + question + `","file_content":"` + file + `","session_id":"` + session + `"}`},
		{"POST", "/api/v1/query", `{"question":"recall ` + question + `"}`},
		{"POST", "/api/v1/query", `{"question":"what did we decide about ` + question + `"}`},
		{"POST", "/api/v1/query", `{"question":"schedule ` + question + ` every 30m"}`},
		{"POST", "/api/v1/query", `{"question":"` + strings.Repeat(question, 1000) + `"}`},
		{"POST", "/api/v1/query", `{"question":"` + question + `"`},
		{"POST", "/api/v1/search", `{"query":"` + question + `"}`},
		{"POST", "/api/v1/remember", `{"question":"` + question + `","answer":"` + answer + `"}`},
		{"POST", "/api/v1/remember", `{"question":"` + question + `","answer":{"` + answer + `":1}}`},
		{"GET", "/api/v1/conversations/search?q=" + question, ""},
		{"GET", "/api/v1/audit/recent?action_type=" + question, ""},
		{"POST", "/api/v1/highlight", `{"blocks":[{"lang":"go","code":"` + file + `"}]}`},
		{"POST", "/api/v1/generate-file", `{"filename":"` + file + `","content":"` + file + `"}`},
		{"POST", "/api/v1/kanban/create", `{"task":{"id":"` + question + `"}}`},
		{"POST", "/api/v1/runbooks/reload/execute", `{"dry_run":true}`},
		{"POST", "/api/v1/agent/confirm", `{"token":"` + pending + `"}`},
		{"GET", "/api/v1/source?id=wotan", ""},
		{"GET", "/view/source?id=" + path, ""},
		{"GET", "/" + path + "?q=" + path, ""},
		{"GET", "/static/" + path, ""},
		{"GET", "/api/v1/runbooks/" + path, ""},
		// A login that came past the front.
		{"POST", "/auth/login", `{"username":"stevie","password":"` + password + `"}`},
	}
	for _, db := range []*fakeWell{closed, open} {
		socket := rundir(t) + "/app.sock"
		serveAsTheFrontSeesIt(t, socket, mustLoad(t, w.env(db.env(wellPass))), log)
		// Connections are kept, as the front keeps them: on one that ends with
		// the answer the server does not read the rest of a body it refused,
		// and the client's write may fail.
		c := client(socket)
		c.Transport.(*http.Transport).DisableKeepAlives = false
		t.Cleanup(c.CloseIdleConnections)
		for _, refuse := range refusals {
			w.mu.Lock()
			w.refuse = refuse
			w.mu.Unlock()
			for _, q := range requests {
				for _, who := range []string{"stevie", ""} {
					r := from(t, who, "operator", q.method, q.path, q.body)
					r.Header.Set("Cookie", "zhen_csrf="+csrf+"; __Host-unheaded_session_zhen_ui_front="+session)
					r.Header.Set("X-Zhen-CSRF", csrf)
					r.Header.Set("Referer", "https://localhost/"+path)
					r.Header.Set("User-Agent", path)
					if who != "" {
						r.Header.Set(front.HeaderAct, "act."+token)
					}
					send(t, c, r)
				}
			}
		}
		// Not HTTP, and a header net/http does not take.
		for _, raw := range []string{"POST /" + path + " " + question + "\r\n\r\n", "GET / HTTP/1.1\r\nHost: localhost\r\n" + path + "\x01: " + question + "\r\n\r\n"} {
			conn, err := net.Dial("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(conn, raw)
			_, _ = io.Copy(io.Discard, conn)
			_ = conn.Close()
		}
	}

	// The source viewer writes its own line, when vor fails.
	bad := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusInternalServerError) }))
	t.Cleanup(bad.Close)
	for _, vor := range []string{bad.URL, "http://127.0.0.1:1"} {
		socket := rundir(t) + "/app.sock"
		env := w.env(nil)
		env["VOR_URL"] = vor
		serveAsTheFrontSeesIt(t, socket, mustLoad(t, env), log)
		for _, q := range []string{"id=" + path, "path=" + path} {
			if got, _ := send(t, client(socket), from(t, "stevie", "operator", "GET", "/api/v1/source?"+q, "")); got.StatusCode != http.StatusServiceUnavailable {
				t.Errorf("a source without vor: %d", got.StatusCode)
			}
		}
	}

	// The run did what it was to do.
	if passwords, _ := closed.seen(); !slices.Contains(passwords, wellPass) {
		t.Error("the Well was not asked with its password")
	}
	if _, statements := open.seen(); statements < 5 {
		t.Errorf("%d statements were refused", statements)
	}
	asked, strange := w.seen()
	if !slices.Contains(asked, "daemon POST /api/v1/agent/ask") || len(strange) != 0 {
		t.Errorf("asked %q, strange %q", asked, strange)
	}
	raw, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	text := out.String() + string(raw)
	for _, secret := range secrets {
		if i := strings.Index(text, secret); i >= 0 {
			line := text[strings.LastIndex(text[:i], "\n")+1:]
			line, _, _ = strings.Cut(line, "\n")
			t.Errorf("the log holds %s: %.400s", secret, line)
		}
	}
	for _, says := range []string{"28P01", "42501", "gate is required", "a question was not answered", "vor did not answer"} { // what went wrong is said
		if !strings.Contains(text, says) {
			t.Errorf("the log says nothing of %q", says)
		}
	}
	found := false
	for l := range strings.Lines(out.String()) {
		var line map[string]any
		if json.Unmarshal([]byte(l), &line) != nil || line["route"] != "POST /api/v1/query" || line["status"] != 200.0 {
			continue
		}
		size, _ := line["bytes_in"].(float64)
		sent, _ := line["bytes_out"].(float64)
		_, timed := line["ms"].(float64)
		found = found || line["subject"] == "stevie" && line["client"] == "203.0.113.7" && size > 0 && sent > 0 && timed
	}
	if !found {
		t.Errorf("no line says who asked, from where, how much and how long:\n%.3000s", out.String())
	}
}
