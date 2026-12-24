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
	stdlog "log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/front"
	"unheaded/cmd/zhen-app/internal/gate"
	"unheaded/cmd/zhen-app/internal/gate/gatetest"
	"unheaded/cmd/zhen-app/internal/listen"
	"unheaded/cmd/zhen-app/internal/web"
	"unheaded/cmd/zhen-app/internal/well"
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

// noWell is a database host that is not there. The default is localhost:5432,
// which on a host that runs the Well is the live one.
const (
	noWellDir = "/nonexistent/unheaded-zhen-app-tests-dial-no-well"
	noWell    = "ZHEN_DB_HOST=" + noWellDir
)

// child is this program, with nothing of the test's own environment. It is
// killed after 30 s: one that should have refused to start serves for ever.
func child(t *testing.T, env ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0])
	// Under -coverprofile the child is a coverage build too, and one without
	// GOCOVERDIR adds a line of its own to stderr.
	cmd.Env = append([]string{childEnv + "=1", noWell, "GOCOVERDIR=" + t.TempDir()}, env...)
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
	cmd, stderr, resp := start(t, socket, "ZHEN_DB_PASSWORD="+canary, "ZHEN_DB_SSLMODE=require", "ZHEN_ALLOWED_HOSTS=zhen.test",
		"ZHEN_AGENTD_URL=http://localhost:20111/"+canary, "VOR_URL=http://localhost:20110/"+canary, "ZHEN_INFERENCE_URL=http://localhost:8081/"+canary,
		"ZHEN_HEALTH_TARGETS=x=http://localhost:1/"+canary)
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK ||
		strings.TrimSpace(string(body)) != `{"status":"ok","rag_ready":true,"well_connected":false,"error":null}` {
		t.Fatalf("/health: %d %s %v", resp.StatusCode, body, err)
	}
	for target, want := range map[string]int{"http://zhen.test/health": 200, "http://other.test/health": 403,
		"http://localhost/": 200, "http://localhost/static/chat.js": 200, "http://localhost/view/source": 401,
		"http://localhost/api/v1/stats": 401, "http://localhost/x": 404} {
		resp, err := client(socket).Get(target)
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
	var line map[string]any
	for l := range strings.Lines(stderr.String()) {
		if err := json.Unmarshal([]byte(l), &line); err != nil {
			t.Fatalf("a log line is no JSON: %q", l)
		}
		if line["socket"] != nil {
			break
		}
	}
	if line["service"] != "zhen-app" || line["socket"] != socket || line["agentd"] != "http://localhost:20111" ||
		line["vor"] != "http://localhost:20110" || line["inference"] != "http://localhost:8081" || line["well_password_set"] != true {
		t.Errorf("start line %v", line)
	}
	if !strings.Contains(stderr.String(), "dial unix "+noWellDir) {
		t.Errorf("the test's program did not dial the directory that is not there: %s", stderr)
	}
	if strings.Contains(stderr.String(), canary) {
		t.Errorf("a secret is in the log: %s", stderr)
	}
}

// TestTheAppServesWhateverTheWellDoes: a database server that accepts and says
// nothing is asked at the start, and nobody waits for it.
func TestTheAppServesWhateverTheWellDoes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	asked := make(chan struct{})
	go func() {
		if c, err := ln.Accept(); err == nil {
			defer c.Close()
			close(asked)
			<-t.Context().Done()
		}
	}()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(rundir(t), "app.sock")
	cmd, stderr := child(t, "ZHEN_UI_SOCKET="+socket, "ZHEN_DB_HOST=127.0.0.1", "ZHEN_DB_PORT="+port, "ZHEN_DB_PASSWORD=p",
		"ZHEN_DB_SSLMODE=require", "ZHEN_DB_TIMEOUT=1h")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Error("the Well was not asked at the start")
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		resp, err := client(socket).Get("http://localhost/")
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the page waits for the Well: %v", err)
		}
	}
	// And it stops when told to, though the question is still open.
	stopped := make(chan error, 1)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	go func() { stopped <- cmd.Wait() }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Errorf("SIGTERM: %v\n%s", err, stderr)
		}
	case <-time.After(10 * time.Second):
		t.Error("the app does not stop while the Well is silent")
		_ = cmd.Process.Kill()
		<-stopped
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
	if err := cmd.Run(); err == nil || !strings.Contains(stderr.String(), "locked by another copy") || strings.Count(stderr.String(), "\n") != 1 {
		t.Errorf("%v, %s", err, stderr)
	}
	resp, err := client(socket).Get("http://localhost/health")
	if err != nil {
		t.Fatalf("the first copy no longer answers: %v", err)
	}
	_ = resp.Body.Close()
}

// TestTheServerHasItsLimits: nothing a client does slowly holds a connection
// without end, and the longest call the app makes fits inside the time a
// response may take, after the slowest upload.
func TestTheServerHasItsLimits(t *testing.T) {
	const longest = 2 * time.Hour
	srv := newServer(mustLoad(t, map[string]string{"ZHEN_RUNBOOK_TIMEOUT": longest.String()}), http.NotFoundHandler(), zerolog.New(io.Discard))
	for name, c := range map[string]struct{ got, low, high time.Duration }{
		"ReadHeaderTimeout": {srv.ReadHeaderTimeout, time.Second, 10 * time.Second},
		"ReadTimeout":       {srv.ReadTimeout, 30 * time.Second, 2 * time.Minute},
		"IdleTimeout":       {srv.IdleTimeout, 31 * time.Second, 5 * time.Minute}, // the front's is 30 s
		// Its clock starts at the end of the headers, so the upload is in it.
		"WriteTimeout": {srv.WriteTimeout, longest + srv.ReadTimeout + time.Second, longest + srv.ReadTimeout + time.Minute},
	} {
		if c.got < c.low || c.got > c.high {
			t.Errorf("%s is %s, want %s to %s", name, c.got, c.low, c.high)
		}
	}
	// A question is several calls one after the other.
	q := newServer(mustLoad(t, map[string]string{"ZHEN_ASK_TIMEOUT": "1h", "ZHEN_VOR_TIMEOUT": "2h"}), http.NotFoundHandler(), zerolog.New(io.Discard))
	if q.WriteTimeout < 3*time.Hour+q.ReadTimeout {
		t.Errorf("a question that takes 3 h is cut after %s", q.WriteTimeout)
	}
	if srv.MaxHeaderBytes <= 32<<10 || srv.MaxHeaderBytes > 128<<10 { // over the front's own cap
		t.Errorf("MaxHeaderBytes %d", srv.MaxHeaderBytes)
	}
	if p := srv.Protocols; p == nil || !p.HTTP1() || p.HTTP2() || p.UnencryptedHTTP2() {
		t.Errorf("protocols %v, want HTTP/1 alone", p)
	}
	if !srv.DisableGeneralOptionsHandler {
		t.Error("OPTIONS * does not reach the gate")
	}
}

// TestASlowUploadIsCut: bytes that keep coming do not move the deadline. The
// server is the app's, its limit made short.
func TestASlowUploadIsCut(t *testing.T) {
	const limit = 300 * time.Millisecond
	read := make(chan error, 1)
	srv := newServer(mustLoad(t, nil), http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		read <- err
	}), zerolog.New(io.Discard))
	srv.ReadTimeout = min(srv.ReadTimeout, limit)
	socket := filepath.Join(rundir(t), "app.sock")
	ln, err := listen.Bind(socket)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = ln.Serve(srv) }()
	defer func() { _ = srv.Close() }()
	c, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := io.WriteString(c, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 1000000\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	for began := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		_, _ = c.Write([]byte("x"))
		select {
		case err := <-read:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("the upload ended with %v", err)
			}
			return
		default:
		}
		if time.Since(began) > 20*limit {
			t.Fatal("a slow upload is still being read")
		}
	}
}

// TestTheChatPageSendsItsPolicyBeforeAndAfterLogin, on the app as main
// builds it (raft/tests/test_zhen_page_policy.py).
func TestTheChatPageSendsItsPolicyBeforeAndAfterLogin(t *testing.T) {
	for name, who := range map[string]gate.Person{"before": nil, "after": gatetest.Operator()} {
		cfg := mustLoad(t, nil) // no password: no Well
		h, err := newHandler(cfg, noWellStore(t, cfg), func(*http.Request) (gate.Person, bool) { return who, who != nil }, zerolog.Nop())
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

// TestThePersonTheFrontNamesReachesTheDaemon runs the app as run builds it,
// on a socket, with this process as its peer: not the front, so nobody. The
// same request marked as the front's goes through to zhen-agentd.
func TestThePersonTheFrontNamesReachesTheDaemon(t *testing.T) {
	var bearers []string
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearers = append(bearers, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	defer daemon.Close()
	socket := filepath.Join(rundir(t), "app.sock")
	_, _, resp := start(t, socket, "ZHEN_AGENTD_URL="+daemon.URL)
	_ = resp.Body.Close()

	ask := func() *http.Request {
		r, err := http.NewRequest(http.MethodPost, "http://localhost/api/v1/agent/confirm", strings.NewReader(`{"token":"pend-1"}`))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{
			"Origin": "https://localhost", "Cookie": "zhen_csrf=t", "X-Zhen-CSRF": "t", "Content-Type": "application/json",
			"X-Unheaded-User": "stevie", "X-Unheaded-Roles": "admin", "X-Unheaded-Act-Token": "act.stevie",
		} {
			r.Header.Set(k, v)
		}
		return r
	}
	resp, err := client(socket).Do(ask())
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || len(bearers) != 0 {
		t.Errorf("a peer that is not the front: %d, the daemon heard %q", resp.StatusCode, bearers)
	}

	cfg := mustLoad(t, map[string]string{"ZHEN_AGENTD_URL": daemon.URL})
	h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	r := ask()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true})))
	if w.Code != http.StatusOK || len(bearers) != 1 || bearers[0] != "Bearer act.stevie" {
		t.Errorf("the front: %d %s, the daemon heard %q", w.Code, w.Body, bearers)
	}
}

// TestCallsOutUseNoProxy: a person's token goes to the daemon and to no
// proxy the environment names; TLS on with a CA that cannot be read is an
// error before the socket is bound.
func TestCallsOutUseNoProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	for _, url := range []string{"http://127.0.0.1:1", "https://agentd.test"} {
		tr, err := transport(url)
		if err != nil || tr.Proxy != nil {
			t.Errorf("%s: a proxy is used (%v)", url, err)
		}
	}
	if tr, err := transport("http://127.0.0.1:1", "https://agentd.test"); err != nil || tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("a mixed list: %v", err)
	}
	t.Setenv("UNHEADED_TLS_ENABLED", "true")
	t.Setenv("UNHEADED_TLS_CA_CERT", filepath.Join(t.TempDir(), "none.pem"))
	for _, urls := range [][]string{{"https://agentd.test"}, {"http://127.0.0.1:1", "HTTPS://agentd.test"}} {
		if _, err := transport(urls...); err == nil {
			t.Errorf("%q with no CA to trust was taken", urls)
		}
	}
	if _, err := transport("http://127.0.0.1:1"); err != nil {
		t.Errorf("plain http on this host needs no CA: %v", err)
	}
}

// TestWithoutTheCAOnlyTheProbesAreDown: the unit turns TLS on, and all that is
// https:// by default is four health targets. A host without the CA's file gets
// an app that says they are down. What carries a question or a person's token
// still needs the CA, and a file that is no CA is a mistake.
func TestWithoutTheCAOnlyTheProbesAreDown(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) }))
	defer up.Close()
	secure := httptest.NewUnstartedServer(up.Config.Handler)
	secure.Config.ErrorLog = stdlog.New(io.Discard, "", 0)
	var called atomic.Int32
	secure.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			called.Add(1)
		}
	}
	secure.StartTLS()
	defer secure.Close()
	missing, garbage := filepath.Join(t.TempDir(), "none.pem"), filepath.Join(t.TempDir(), "x.pem")
	if err := os.WriteFile(garbage, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	build := func(ca string, more ...string) (config, *lockedBuffer, error) {
		env := map[string]string{"UNHEADED_TLS_ENABLED": "true", "UNHEADED_TLS_CA_CERT": ca, "VOR_URL": up.URL, "ZHEN_AGENTD_URL": up.URL, "ZHEN_INFERENCE_URL": up.URL,
			"ZHEN_HEALTH_TARGETS": "kanban=" + secure.URL + "/health,wiki=" + up.URL + "/health"}
		for i := 0; i < len(more); i += 2 {
			env[more[i]] = more[i+1]
		}
		for k, v := range env {
			t.Setenv(k, v)
		}
		cfg, log := mustLoad(t, env), &lockedBuffer{}
		_, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.New(log))
		return cfg, log, err
	}
	cfg, log, err := build(missing)
	if err != nil {
		t.Fatalf("the app does not start: %v", err)
	}
	if text := log.String(); !strings.Contains(text, "none.pem") || !strings.Contains(text, "count as down") {
		t.Errorf("log %s", text)
	}
	probes, err := newProbes(cfg, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	if got := probes.Up(t.Context(), secure.URL, up.URL); !slices.Equal(got, []bool{false, true}) || called.Load() != 0 {
		t.Errorf("https, http: %v, and %d calls over https with nothing to check the other side by", got, called.Load())
	}
	if _, _, err := build(garbage); err == nil {
		t.Error("a file that is no CA was taken")
	}
	for _, key := range []string{"VOR_URL", "ZHEN_AGENTD_URL"} {
		if _, _, err := build(missing, key, secure.URL); err == nil {
			t.Errorf("%s over https with no CA was taken", key)
		}
	}
}

// TestTheAppHasNoLogin: the front does it (contract, outcome F). The app
// builds no login front, keeps no session and holds no service key.
func TestTheAppHasNoLogin(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		for _, bad := range []string{`"unheaded/pkg/bff"`, `"unheaded/pkg/auth"`, "AUTH_", "X-API-Key", "__Host-"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s holds %s", path, bad)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// noWellStore is the store of an app with no database password: it dials
// nothing.
func noWellStore(t *testing.T, cfg config) *well.Store {
	t.Helper()
	db, err := well.Open(well.Config(cfg.Well), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestTheWellsRoutesAreBuilt: with no Well each route of internal/well says so
// itself, and none is the table's 501.
func TestTheWellsRoutesAreBuilt(t *testing.T) {
	cfg := mustLoad(t, nil)
	h, err := newHandler(cfg, noWellStore(t, cfg), func(*http.Request) (gate.Person, bool) { return gatetest.Operator(), true }, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]string{
		"GET /api/v1/conversations":        `200 {"conversations":[],"error":"The Well is not connected"}`,
		"GET /api/v1/conversations/search": `200 {"error":"The Well is not connected","results":[]}`,
		"GET /api/v1/audit/recent":         `503 {"error":"The Well not connected","rows":[]}`,
		"GET /api/v1/runbooks/recent":      `503 {"error":"The Well not connected","rows":[]}`,
		"GET /api/v1/kanban/summary":       `503 {"error":"The Well not connected"}`,
		"POST /api/v1/remember":            `503 {"error":"The Well is not connected — cannot persist memories"}`,
		"POST /api/v1/forget":              `503 {"error":"The Well is not connected"}`,
		"GET /health":                      `200 {"status":"ok","rag_ready":true,"well_connected":false,"error":null}`,
	} {
		method, path, _ := strings.Cut(target, " ")
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader("{}"))
		r = r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true}))
		if method == http.MethodPost {
			for k, v := range map[string]string{"Origin": "https://localhost", "Cookie": "zhen_csrf=t", "X-Zhen-CSRF": "t", "Content-Type": "application/json"} {
				r.Header.Set(k, v)
			}
		}
		h.ServeHTTP(w, r)
		if got := strconv.Itoa(w.Code) + " " + strings.TrimSpace(w.Body.String()); got != want {
			t.Errorf("%s: %s, want %s", target, got, want)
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
		{gatetest.Operator(), http.MethodPost, "/api/v1/highlight", body + strings.Repeat(" ", 100), http.StatusRequestEntityTooLarge, "ZHEN_MAX_BODY_BYTES"},
	} {
		h, err := newHandler(cfg, noWellStore(t, cfg), func(*http.Request) (gate.Person, bool) { return c.who, c.who != nil }, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		// Sent as the page sends it: same origin, with the token in both places.
		r := httptest.NewRequest(c.method, "http://localhost"+c.path, strings.NewReader(c.body))
		for k, v := range map[string]string{
			"Content-Type": "application/json", "Origin": "https://localhost", "Sec-Fetch-Site": "same-origin",
			"X-Requested-With": "unheaded", "X-Zhen-CSRF": "t", "Cookie": "zhen_csrf=t",
		} {
			r.Header.Set(k, v)
		}
		r = r.WithContext(listen.NewContext(r.Context(), listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s %s: %d %.200s", c.method, c.path, w.Code, w.Body)
		}
	}
}

// TestTheLargeAnswersShareTheSlots: a sheet and a coloured body take a slot
// before anything is asked or read, and there are as many as the setting says.
func TestTheLargeAnswersShareTheSlots(t *testing.T) {
	asked, answer := make(chan struct{}, 8), make(chan struct{})
	open := sync.OnceFunc(func() { close(answer) })
	vor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked <- struct{}{}
		<-answer
		_, _ = w.Write([]byte(`{"name":"x","content":"x"}`))
	}))
	defer vor.Close()
	defer open()
	cfg := mustLoad(t, map[string]string{"VOR_URL": vor.URL, "ZHEN_SOURCE_TIMEOUT": "1m", "ZHEN_MAX_LARGE_ANSWERS": "3"})
	h, err := newHandler(cfg, noWellStore(t, cfg), func(*http.Request) (gate.Person, bool) { return gatetest.Viewer(), true }, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	ask := func(ctx context.Context, method, target string) int {
		r := httptest.NewRequest(method, "http://localhost"+target, strings.NewReader(`{"blocks": []}`))
		for k, v := range map[string]string{"Content-Type": "application/json", "Origin": "https://localhost", "X-Zhen-CSRF": "t", "Cookie": "zhen_csrf=t"} {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(listen.NewContext(ctx, listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true})))
		return w.Code
	}
	const sheet, colour = "/api/v1/source?id=x", "/api/v1/highlight"
	var all sync.WaitGroup
	for range 3 {
		all.Go(func() {
			if code := ask(t.Context(), http.MethodGet, sheet); code != http.StatusOK {
				t.Errorf("a sheet with a slot: %d", code)
			}
		})
	}
	for range 3 {
		select {
		case <-asked:
		case <-time.After(20 * time.Second):
			t.Fatal("fewer than three got a slot")
		}
	}
	for target, method := range map[string]string{sheet: http.MethodGet, colour: http.MethodPost, "/api/v1/highlight.css": http.MethodGet} {
		ctx, leave := context.WithTimeout(t.Context(), 50*time.Millisecond) // shorter than the wait for a slot
		want := http.StatusServiceUnavailable
		if strings.HasSuffix(target, ".css") {
			want = http.StatusOK
		}
		if code := ask(ctx, method, target); code != want {
			t.Errorf("%s with the slots taken: %d, want %d", target, code, want)
		}
		leave()
	}
	if len(asked) != 0 {
		t.Error("vor was asked for a sheet that had no slot")
	}
	open()
	all.Wait()
	if code := ask(t.Context(), http.MethodPost, colour); code != http.StatusOK {
		t.Errorf("after them: %d", code)
	}
}

// TestTheRetrievalsAreCounted: ZHEN_MAX_SEARCHES is how many ask vor at once,
// a question's too, which waits for its turn and is not refused.
func TestTheRetrievalsAreCounted(t *testing.T) {
	var now, most atomic.Int32
	vor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n := now.Add(1); n > most.Load() {
			most.Store(n)
		}
		time.Sleep(50 * time.Millisecond)
		now.Add(-1)
		_, _ = io.WriteString(w, `[]`)
	}))
	defer vor.Close()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"answer":"a"}`) }))
	defer daemon.Close()
	cfg := mustLoad(t, map[string]string{"VOR_URL": vor.URL, "ZHEN_AGENTD_URL": daemon.URL, "ZHEN_INFERENCE_URL": daemon.URL, "ZHEN_MAX_SEARCHES": "1"})
	h, err := newHandler(cfg, noWellStore(t, cfg), front.Person, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	var all sync.WaitGroup
	for range 3 {
		all.Go(func() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, asTheFront(http.MethodPost, "http://localhost/api/v1/query", `{"question":"wotan"}`))
			if w.Code != http.StatusOK {
				t.Errorf("%d %s", w.Code, w.Body)
			}
		})
	}
	all.Wait()
	if most.Load() != 1 {
		t.Errorf("%d questions asked vor at once", most.Load())
	}
}

// TestTheSearchesAreCounted: search and context share their slots, one person
// has not all of them, and a question needs none.
func TestTheSearchesAreCounted(t *testing.T) {
	asked, answer := make(chan struct{}, 64), make(chan struct{})
	open := sync.OnceFunc(func() { close(answer) })
	vor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked <- struct{}{}
		select {
		case <-answer:
		case <-time.After(10 * time.Second): // a request that should have been refused
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer vor.Close()
	defer open()
	cfg := mustLoad(t, map[string]string{"VOR_URL": vor.URL, "ZHEN_MAX_SEARCHES": "3", "ZHEN_MAX_SEARCHES_PER_PERSON": "2"})
	h, err := newHandler(cfg, noWellStore(t, cfg), func(r *http.Request) (gate.Person, bool) {
		return gatetest.Person{Name: r.Header.Get("Who"), RoleList: []string{"observer"}}, true
	}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	ask := func(ctx context.Context, who, target string) int {
		r := httptest.NewRequest(http.MethodPost, "http://localhost"+target, strings.NewReader(`{"query":"wotan","task":"wotan"}`))
		for k, v := range map[string]string{"Who": who, "Content-Type": "application/json", "Origin": "https://localhost", "X-Zhen-CSRF": "t", "Cookie": "zhen_csrf=t"} {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(listen.NewContext(ctx, listen.Request{Scheme: "https", Client: "203.0.113.7", Front: true})))
		return w.Code
	}
	const search, sheets = "/api/v1/search", "/api/v1/context"
	var all sync.WaitGroup
	for _, c := range [][2]string{{"vic", search}, {"vic", sheets}, {"ann", search}} {
		all.Go(func() {
			if code := ask(t.Context(), c[0], c[1]); code != http.StatusOK {
				t.Errorf("%v: %d", c, code)
			}
		})
		select {
		case <-asked:
		case <-time.After(5 * time.Second):
			t.Fatalf("%v got no slot", c)
		}
	}
	for _, target := range []string{search, sheets} {
		if code := ask(t.Context(), "vic", target); code != http.StatusTooManyRequests {
			t.Errorf("a third of one person, %s: %d", target, code)
		}
		ctx, leave := context.WithTimeout(t.Context(), 50*time.Millisecond) // shorter than the wait for a slot
		if code := ask(ctx, "eve", target); code != http.StatusServiceUnavailable {
			t.Errorf("a fourth, %s: %d", target, code)
		}
		leave()
	}
	open()
	all.Wait()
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
