// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// silentServer accepts, sends first and never says anything more.
func silentServer(t *testing.T, first string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
			_, _ = c.Write([]byte(first))
		}
	}()
	return ln
}

// TestConnect_ASilentServerCostsOneIOTimeout: before TLS, in the middle of
// its handshake, and at the login. Connect's own context ends none of them.
func TestConnect_ASilentServerCostsOneIOTimeout(t *testing.T) {
	const limit = 300 * time.Millisecond
	for name, c := range map[string]struct{ mode, first string }{
		"no word on TLS": {"require", ""}, "no handshake": {"require", "S"}, "no login": {"disable", ""},
	} {
		_, port, err := net.SplitHostPort(silentServer(t, c.first).Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		cfg := wellConfig(port, c.mode, "")
		cfg.IOTimeout = limit
		done := make(chan error, 1)
		start := time.Now()
		go func() {
			db, err := Connect(t.Context(), cfg)
			if err == nil {
				_ = db.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if took := time.Since(start); err == nil || took < limit || took > 5*limit {
				t.Errorf("%s: %v after %s", name, err, took)
			}
		case <-time.After(10 * limit):
			t.Errorf("%s: still waiting after %s", name, 10*limit)
		}
	}
}

// TestDeadlineConn_TheAnswerIsTimedFromTheRequest: a server that sends a byte
// now and then does not hold a caller, and each request has its own time.
func TestDeadlineConn_TheAnswerIsTimedFromTheRequest(t *testing.T) {
	const limit = 300 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		for {
			if _, err := c.Write([]byte("x")); err != nil {
				return
			}
			time.Sleep(limit / 10)
		}
	}()
	c, err := deadlineDialer{limit}.DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	drain := func() (time.Duration, error) {
		start := time.Now()
		for {
			if _, err := c.Read(make([]byte, 1)); err != nil || time.Since(start) > 10*limit {
				return time.Since(start), err
			}
		}
	}
	for _, request := range []string{"", "a", "b"} { // the first: nothing was asked yet
		if request != "" {
			if _, err := c.Write([]byte(request)); err != nil {
				t.Fatalf("%q: %v", request, err)
			}
		}
		if took, err := drain(); !errors.Is(err, os.ErrDeadlineExceeded) || took > 5*limit {
			t.Errorf("after %q: %v after %s", request, err, took)
		}
	}
	if took, err := drain(); !errors.Is(err, os.ErrDeadlineExceeded) || took > limit {
		t.Errorf("with no request: %v after %s", err, took)
	}
}

func TestDeadlineConn_AWriteThatIsNotTakenEnds(t *testing.T) {
	const limit = 300 * time.Millisecond
	c, err := deadlineDialer{limit}.Dial("tcp", silentServer(t, "").Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	for err == nil && time.Since(start) < 20*limit {
		_, err = c.Write(make([]byte, 1<<20))
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("%v", err)
	}
}

func TestDSN_ReadOnly(t *testing.T) {
	cfg := wellConfig("1", "require", "")
	if strings.Contains(cfg.DSN(), "read_only") {
		t.Errorf("DSN %s", cfg.DSN())
	}
	cfg.ReadOnly = true
	if !strings.HasSuffix(cfg.DSN(), " default_transaction_read_only='on'") {
		t.Errorf("DSN %s", cfg.DSN())
	}
}
