// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lib/pq"

	"unheaded/pkg/testport"
)

var errAway = fmt.Errorf("database ping: %w", &net.OpError{Op: "dial", Err: errors.New("x")})

// atStart runs AtStart in a test's own time against a Well that is back
// after down, and returns how long it took, the tries, how often it was said
// and the error.
func atStart(t *testing.T, limit string, down time.Duration, failure error) (took time.Duration, tries, said int, err error) {
	t.Helper()
	t.Setenv(EnvStartWait, limit)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err = AtStart(t.Context(), func(error, time.Duration) { said++ }, func(context.Context) error {
			tries++
			if time.Since(start) < down {
				return failure
			}
			return nil
		})
		took = time.Since(start)
	})
	return took, tries, said, err
}

func TestAtStart(t *testing.T) {
	refused := fmt.Errorf("database ping: %w", io.EOF) // the port's proxy, no database behind it yet
	if took, tries, said, err := atStart(t, "24h", 6*time.Hour, refused); err != nil || took < 6*time.Hour || took > 6*time.Hour+startWaitStep || said < 35 || said > 37 {
		t.Errorf("a stack started six hours after the boot: %v after %s, %d tries, said %d times", err, took, tries, said)
	}
	if took, tries, _, err := atStart(t, "", time.Hour, refused); !errors.Is(err, io.EOF) || tries != 1 || took != 0 {
		t.Errorf("no setting: %v after %s and %d tries, want the failure at once", err, took, tries)
	}
	if took, _, _, err := atStart(t, "1m", time.Hour, refused); !errors.Is(err, io.EOF) || took > time.Minute {
		t.Errorf("past the limit: %v after %s, want the failure within a minute", err, took)
	}
	if _, tries, said, err := atStart(t, "24h", time.Hour, &pq.Error{Code: "28P01"}); err == nil || tries != 1 || said != 0 {
		t.Errorf("a refused password: %v after %d tries, want it at once", err, tries)
	}
	if _, tries, _, err := atStart(t, "soon", 0, nil); err == nil || !strings.Contains(err.Error(), EnvStartWait) || tries != 0 {
		t.Errorf("an unusable setting: %v after %d tries, want a refusal that names it", err, tries)
	}
}

func TestAtStartEndsWithItsContext(t *testing.T) {
	t.Setenv(EnvStartWait, "24h")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		start := time.Now()
		err := AtStart(ctx, func(error, time.Duration) {}, func(context.Context) error { return io.EOF })
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Minute {
			t.Errorf("%v after %s, want the end of the context", err, time.Since(start))
		}
	})
}

func TestNotThereYet(t *testing.T) {
	// A real refused connection, through Connect as the programs make it.
	ln, err := testport.Hold(t).Listen()
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	closing := make(chan struct{})
	go func() { // the port's proxy: it accepts, and closes
		defer close(closing)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	cfg := Config{Host: "127.0.0.1", Port: fmt.Sprint(port), User: "u", Password: "p", DBName: "d", SSLMode: "require"}
	if _, err := Connect(t.Context(), cfg); !NotThereYet(err) {
		t.Errorf("a proxy that closes: %v is not taken as not there yet", err)
	}
	_ = ln.Close()
	<-closing
	if _, err := Connect(t.Context(), cfg); !NotThereYet(err) {
		t.Errorf("nobody listens: %v is not taken as not there yet", err)
	}
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&pq.Error{Code: "57P03"}, true},
		{context.DeadlineExceeded, true},
		{&pq.Error{Code: "28P01"}, false}, // password
		{&pq.Error{Code: "3D000"}, false}, // no such database
		{x509.UnknownAuthorityError{}, false},
		{ErrMissingCredentials, false},
		{errAway, false}, // a dial error with no cause we know
	} {
		if got := NotThereYet(fmt.Errorf("wrapped: %w", c.err)); got != c.want {
			t.Errorf("%v: %v, want %v", c.err, got, c.want)
		}
	}
}
