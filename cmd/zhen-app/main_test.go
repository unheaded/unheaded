// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/web"
)

// childEnv makes this test binary run main instead of the tests, so a test
// can stop a real process.
const childEnv = "ZHEN_APP_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func rundir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "za")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// child is this program, with nothing of the test's own environment. It is
// killed after 30 s: one that should have refused to start serves for ever.
func child(t *testing.T, env ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append([]string{childEnv + "=1"}, env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	return cmd, &stderr
}

func client(socket string) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
	}}
}

// start runs the program and waits until it answers.
func start(t *testing.T, socket string, env ...string) (*exec.Cmd, *bytes.Buffer, *http.Response) {
	t.Helper()
	cmd, stderr := child(t, append(env, "ZHEN_UI_SOCKET="+socket)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		resp, err := client(socket).Get("http://localhost/health")
		if err == nil {
			return cmd, stderr, resp
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatalf("no answer on the socket: %v\n%s", err, stderr)
		}
	}
}

func TestAStoppedProcessTakesItsSocketWithIt(t *testing.T) {
	const canary = "canary-7731"
	socket := filepath.Join(rundir(t), "app.sock")
	cmd, stderr, resp := start(t, socket, "ZHEN_DB_PASSWORD="+canary, "ZHEN_AGENTD_URL=http://u:"+canary+"@localhost:20111")
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK ||
		strings.TrimSpace(string(body)) != `{"status":"degraded","rag_ready":false,"well_connected":false,"error":null}` {
		t.Fatalf("/health: %d %s %v", resp.StatusCode, body, err)
	}
	for target, want := range map[string]int{"/": 200, "/static/chat.js": 200, "/view/source": 401, "/api/v1/stats": 401, "/x": 404} {
		resp, err := client(socket).Get("http://localhost" + target)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", target, resp.StatusCode, want)
		}
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("SIGTERM: %v\n%s", err, stderr)
	}
	if _, err := os.Lstat(socket); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket is still there: %v", err)
	}
	// One line says what started, as JSON, with no secret in it.
	first, _, _ := strings.Cut(stderr.String(), "\n")
	var line map[string]any
	if err := json.Unmarshal([]byte(first), &line); err != nil {
		t.Fatalf("the start line is no JSON: %q", first)
	}
	if line["service"] != "zhen-app" || line["socket"] != socket || line["agentd"] != "http://localhost:20111" || line["well_password_set"] != true {
		t.Errorf("start line %v", line)
	}
	if strings.Contains(stderr.String(), canary) {
		t.Errorf("a secret is in the log: %s", stderr)
	}
}

func TestABadSettingStopsTheProcess(t *testing.T) {
	socket := filepath.Join(rundir(t), "app.sock")
	for _, setting := range []string{"VOR_URL=file:///etc/passwd", "ZHEN_PROJECT_ROOT=x", "ZHEN_PROXY_VIA_AGENTD=0", "ZHEN_BIND_ADDR=0.0.0.0"} {
		cmd, stderr := child(t, "ZHEN_UI_SOCKET="+socket, setting)
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Errorf("%s: %v", setting, err)
		}
		key, _, _ := strings.Cut(setting, "=")
		if !strings.Contains(stderr.String(), key) || strings.Count(stderr.String(), "\n") != 1 {
			t.Errorf("%s: stderr %q", setting, stderr)
		}
		if _, err := os.Lstat(socket); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: a socket was made", setting)
		}
	}
}

func TestASecondCopyDoesNotStart(t *testing.T) {
	socket := filepath.Join(rundir(t), "app.sock")
	_, _, resp := start(t, socket)
	_ = resp.Body.Close()
	cmd, stderr := child(t, "ZHEN_UI_SOCKET="+socket)
	if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), "already has a listener") {
		t.Errorf("%v, %s", err, stderr)
	}
	resp, err := client(socket).Get("http://localhost/health")
	if err != nil {
		t.Fatalf("the first copy no longer answers: %v", err)
	}
	_ = resp.Body.Close()
}

// TestTheServerHasItsLimits: the longest call the app makes must fit inside
// the time a response may take.
func TestTheServerHasItsLimits(t *testing.T) {
	cfg := mustLoad(t, map[string]string{"ZHEN_RUNBOOK_TIMEOUT": "2h"})
	srv := newServer(cfg, http.NotFoundHandler(), zerolog.New(io.Discard))
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.IdleTimeout <= 30*time.Second || srv.MaxHeaderBytes <= 32<<10 {
		t.Errorf("limits %+v", srv)
	}
	if srv.WriteTimeout <= 2*time.Hour {
		t.Errorf("WriteTimeout %s is inside the runbook limit", srv.WriteTimeout)
	}
}

// TestTheChatPageSendsItsPolicyBeforeAndAfterLogin, on the app as main
// builds it (raft/tests/test_zhen_page_policy.py).
func TestTheChatPageSendsItsPolicyBeforeAndAfterLogin(t *testing.T) {
	for name, who := range map[string]gate.Person{"before": nil, "after": gatetest.Operator()} {
		h, err := newHandler(mustLoad(t, nil), func(*http.Request) gate.Person { return who })
		if err != nil {
			t.Fatal(err)
		}
		for target, want := range map[string]string{
			"/": web.PageCSP, "/view/source?id=x": web.PageCSP, "/health": web.ClosedCSP, "/static/chat.js": web.ClosedCSP,
			"/api/v1/stats": web.ClosedCSP, "/api/v1/highlight.css": web.ClosedCSP, "/no-such-route": web.ClosedCSP,
		} {
			if who == nil && target == "/view/source?id=x" {
				want = web.ClosedCSP // a stranger gets the refusal, not the page
			}
			r := httptest.NewRequest(http.MethodGet, "http://localhost"+target, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if got := w.Header().Values("Content-Security-Policy"); len(got) != 1 || got[0] != want {
				t.Errorf("%s login, %s: policy %q, want %q", name, target, got, want)
			}
			for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY"} {
				if got := w.Header().Get(k); got != v {
					t.Errorf("%s login, %s: %s %q", name, target, k, got)
				}
			}
			if strings.HasPrefix(target, "/api/") && w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s: Cache-Control %q", target, w.Header().Get("Cache-Control"))
			}
		}
	}
}

// TestTheHighlighterIsOnItsRoutes: the stylesheet before login, the blocks
// after it, a viewer's too, and a body no longer than the setting.
func TestTheHighlighterIsOnItsRoutes(t *testing.T) {
	const body = `{"blocks": [{"lang": "go", "code": "func"}, {"lang": "x", "code": "func"}]}`
	cfg := mustLoad(t, map[string]string{"ZHEN_MAX_BODY_BYTES": "100"})
	for _, c := range []struct {
		who          gate.Person
		method, path string
		body         string
		status       int
		want         string
	}{
		{nil, http.MethodGet, "/api/v1/highlight.css", "", http.StatusOK, ".msg.zhen pre code .hl-k"},
		{nil, http.MethodPost, "/api/v1/highlight", body, http.StatusUnauthorized, "login_required"},
		{gatetest.Viewer(), http.MethodPost, "/api/v1/highlight", body, http.StatusOK, `{"html":["\u003cspan class=\"hl-k\"\u003efunc\u003c/span\u003e",null]}`},
		{gatetest.Operator(), http.MethodPost, "/api/v1/highlight", body + strings.Repeat(" ", 100), http.StatusRequestEntityTooLarge, "body_too_large"},
	} {
		h, err := newHandler(cfg, func(*http.Request) gate.Person { return c.who })
		if err != nil {
			t.Fatal(err)
		}
		// Sent as the page sends it: same origin, with the token in both places.
		r := httptest.NewRequest(c.method, "http://localhost"+c.path, strings.NewReader(c.body))
		for k, v := range map[string]string{
			"Content-Type": "application/json", "Origin": "http://localhost", "Sec-Fetch-Site": "same-origin",
			"X-Requested-With": "unheaded", "X-Zhen-CSRF": "t", "Cookie": "zhen_csrf=t",
		} {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s %s: %d %.200s", c.method, c.path, w.Code, w.Body)
		}
	}
}

// TestNoProgramImportsTheTestPerson: gatetest answers for anyone.
func TestNoProgramImportsTheTestPerson(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), "internal/gate/gatetest\"") {
			t.Errorf("%s imports gatetest", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
