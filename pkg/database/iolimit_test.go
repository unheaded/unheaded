// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package database

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestIOLimit(t *testing.T) {
	for env, want := range map[string]time.Duration{
		"": DefaultIOTimeout, " ": DefaultIOTimeout, "90s": 90 * time.Second, "0": 0, "0s": 0, "off": 0,
	} {
		t.Setenv(EnvIOTimeout, env)
		if got, err := ioLimit(0); err != nil || got != want {
			t.Errorf("%s=%q: %s, %v, want %s", EnvIOTimeout, env, got, err, want)
		}
		// What a program says of itself is not the setting's to change.
		if got, err := ioLimit(5 * time.Second); err != nil || got != 5*time.Second {
			t.Errorf("%s=%q: a program's own limit became %s, %v", EnvIOTimeout, env, got, err)
		}
		if got, err := ioLimit(NoIOTimeout); err != nil || got != 0 {
			t.Errorf("%s=%q: no limit became %s, %v", EnvIOTimeout, env, got, err)
		}
	}
	for _, bad := range []string{"60", "-1s", "soon", "10ms"} {
		t.Setenv(EnvIOTimeout, bad)
		if _, err := ioLimit(0); err == nil || !strings.Contains(err.Error(), EnvIOTimeout) {
			t.Errorf("%s=%q was taken: %v", EnvIOTimeout, bad, err)
		}
	}
}

// Connect and OpenDSN hold a program that says nothing of a limit to the
// default: a server that accepts and goes silent does not keep it.
func TestADefaultLimitHoldsEveryProgram(t *testing.T) {
	_, port, err := net.SplitHostPort(silentServer(t, "").Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvIOTimeout, "1s")
	cfg := wellConfig(port, "disable", "")
	for name, open := range map[string]func() error{
		"Connect": func() error {
			db, err := Connect(t.Context(), cfg)
			if err == nil {
				_ = db.Close()
			}
			return err
		},
		"OpenDSN": func() error {
			db, err := OpenDSN(cfg.DSN())
			if err != nil {
				return errors.Join(errors.New("OpenDSN dialled"), err)
			}
			defer func() { _ = db.Close() }()
			return db.PingContext(context.Background())
		},
	} {
		done := make(chan error, 1)
		start := time.Now()
		go func() { done <- open() }()
		select {
		case err := <-done:
			if took := time.Since(start); err == nil || strings.Contains(err.Error(), "dialled") || took > 4*time.Second {
				t.Errorf("%s: %v after %s", name, err, took)
			}
		case <-time.After(6 * time.Second):
			t.Errorf("%s: still waiting after 6s", name)
		}
	}
	t.Setenv(EnvIOTimeout, "soon")
	if _, err := OpenDSN(cfg.DSN()); err == nil {
		t.Error("OpenDSN took a limit that is no duration")
	}
}
