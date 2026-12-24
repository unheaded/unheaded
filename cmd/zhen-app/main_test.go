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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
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

// child is this program, with nothing of the test's own environment.
func child(t *testing.T, env ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0])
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
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("/health: %d %s %v", resp.StatusCode, body, err)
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
