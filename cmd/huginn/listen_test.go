// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// L11: huginn has no auth, so unconfigured it binds loopback.
func TestDefaultListenIsLoopback(t *testing.T) {
	if got := defaultConfig().Listen; got != "127.0.0.1:9110" {
		t.Fatalf("default listen = %q", got)
	}
}

// L11: its callers sit on several internal networks, so it serves a list of
// addresses instead of every interface.
func TestServeAll_ServesEveryAddress(t *testing.T) {
	free := func() string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		return ln.Addr().String()
	}
	a, b := free(), free()
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") }),
		ReadHeaderTimeout: time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- serveAll(srv, a+","+b) }()
	defer func() {
		_ = srv.Close()
		<-done
	}()
	client := &http.Client{Timeout: 5 * time.Second}
	for _, addr := range []string{a, b} {
		var resp *http.Response
		var err error
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if resp, err = client.Get("http://" + addr + "/"); err == nil {
				break
			}
		}
		if err != nil {
			t.Fatalf("GET %s: %v", addr, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != "ok" {
			t.Errorf("GET %s = %q", addr, body)
		}
	}
}

func TestServeAll_RefusesAnAddressItCannotBind(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	srv := &http.Server{ReadHeaderTimeout: time.Second}
	if err := serveAll(srv, taken.Addr().String()); err == nil {
		t.Fatal("serveAll succeeded on a taken port")
	}
}

// freeAddr is a loopback address nothing is listening on.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

func waitForOK(t *testing.T, addr string) {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	var err error
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var resp *http.Response
		if resp, err = client.Get("http://" + addr + "/"); err == nil {
			_ = resp.Body.Close()
			return
		}
	}
	t.Fatalf("GET %s: %v", addr, err)
}

// L11: an address not on the host yet does not stop huginn, whose pushes must
// carry on: the rest of the list serves now, and that one once it appears.
func TestServeAll_WaitsForAnAddressNotOnTheHostYet(t *testing.T) {
	const late = "192.0.2.1:9110" // TEST-NET-1: no host holds it
	if ln, err := net.Listen("tcp", late); err == nil {
		_ = ln.Close()
		t.Skip("this host binds addresses it does not hold (ip_nonlocal_bind)")
	}
	up, stand := freeAddr(t), freeAddr(t)
	savedBind, savedRetry := bindAddr, listenRetry
	t.Cleanup(func() { bindAddr, listenRetry = savedBind, savedRetry })
	listenRetry = 10 * time.Millisecond
	var tries atomic.Int32
	bindAddr = func(addr string) (net.Listener, error) {
		if addr != late {
			return nil, fmt.Errorf("bound %s, want %s", addr, late)
		}
		if tries.Add(1) < 3 {
			return nil, &net.OpError{Op: "listen", Err: syscall.EADDRNOTAVAIL}
		}
		return net.Listen("tcp", stand)
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") }),
		ReadHeaderTimeout: time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- serveAll(srv, up+","+late) }()
	waitForOK(t, up)
	waitForOK(t, stand)
	select {
	case err := <-done:
		t.Fatalf("serveAll returned: %v", err)
	default:
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("serveAll = %v", err)
	}
}

// L11: the unit reads the list from the host's env file, loopback without
// one, and the dashboard's health check uses the address its host cards
// already use, which a host can list.
func TestDeployment_BindAndCallers(t *testing.T) {
	read := func(p string) string {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	unit := read("../../deploy/systemd/huginn.service")
	for _, want := range []string{"\nEnvironment=HUGINN_LISTEN=127.0.0.1:9110\n", "-listen ${HUGINN_LISTEN}"} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q", want)
		}
	}
	if !strings.Contains(read("../../deploy/systemd/huginn.env.example"), "HUGINN_LISTEN=") {
		t.Error("huginn.env.example does not document HUGINN_LISTEN")
	}
	if !strings.Contains(read("../../config/dashboard/services.txt"), "\nhuginn=192.168.13.2:9110\n") {
		t.Error("dashboard services.txt does not reach huginn on 192.168.13.2")
	}
}

// huginn has no auth: which interfaces hear it is named address by address,
// so a wildcard stops the start, wherever in the list it sits.
func TestServeAll_RefusesAWildcard(t *testing.T) {
	for _, list := range []string{
		":0", "0.0.0.0:0", "[::]:0", "*:0", "[0:0:0:0:0:0:0:0]:0", "[::ffff:0.0.0.0]:0",
		"[::%lo]:0", "127.0.0.1:0,0.0.0.0:0",
	} {
		srv := &http.Server{ReadHeaderTimeout: time.Second}
		got := make(chan error, 1)
		go func() { got <- serveAll(srv, list) }()
		select {
		case err := <-got:
			if err == nil || !strings.Contains(err.Error(), "wildcard") {
				t.Errorf("list %q: err = %v, want a wildcard refusal", list, err)
			}
		case <-time.After(20 * time.Second):
			_ = srv.Close()
			t.Errorf("list %q: serveAll listened", list)
		}
	}
}

func TestCheckListen_TakesNamedAddresses(t *testing.T) {
	for _, list := range []string{
		"127.0.0.1:9110", "127.0.0.1:9110,192.168.13.2:9110,[fd00:dead:beef::1]:9110", "localhost:9110",
	} {
		if err := checkListen(list); err != nil {
			t.Errorf("list %q: %v", list, err)
		}
	}
}

// Kingdom audit 2026-12-02 (KA-03): huginn served http.DefaultServeMux, and
// pkg/httputil links net/http/pprof, whose init registers /debug/pprof there:
// heap, goroutine and CPU profiles on every address huginn listens on (east's
// P2P link and the overlay among them), with or without -pprof. Its routes
// are on its own mux, and pprof is not one of them.
func TestMux_NoPprof(t *testing.T) {
	mux := newMux(func(string) any { return map[string]string{} }, "west", func() string { return "x 1\n" })
	for path, want := range map[string]int{"/health": 200, "/metrics": 200, "/host-summary": 200,
		"/debug/pprof/": 404, "/debug/pprof/cmdline": 404, "/debug/pprof/profile": 404, "/debug/vars": 404} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
}
