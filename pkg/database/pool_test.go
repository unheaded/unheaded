// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package database

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

func TestMaxOpenConns(t *testing.T) {
	for _, c := range []struct {
		env  string
		want int
		ok   bool
	}{
		{"", DefaultMaxOpenConns, true}, {"  ", DefaultMaxOpenConns, true}, {"7", 7, true}, {" 7 ", 7, true}, {"1", 1, true}, {"100", 100, true},
		{"0", 0, false}, {"-1", 0, false}, {"101", 0, false}, {"7.5", 0, false}, {"seven", 0, false}, {"0x7", 0, false}, {"9999999999999999999", 0, false},
	} {
		t.Setenv(EnvMaxOpenConns, c.env)
		got, err := maxOpenConns()
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("%s=%q: %d, %v; want %d, ok %v", EnvMaxOpenConns, c.env, got, err, c.want, c.ok)
		}
		if err != nil && !strings.Contains(err.Error(), EnvMaxOpenConns) {
			t.Errorf("%q: the error does not name the variable: %v", c.env, err)
		}
	}
}

// A bad value stops Connect before it dials: a pool is never opened at a
// size nobody chose.
func TestConnectRefusesABadPoolSize(t *testing.T) {
	t.Setenv(EnvMaxOpenConns, "lots")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := Connect(ctx, Config{Host: "127.0.0.1", Port: "1", User: "u", Password: "p", DBName: "d", SSLMode: "require"})
	if err == nil || !strings.Contains(err.Error(), EnvMaxOpenConns) {
		t.Fatalf("Connect: %v, want an error naming %s", err, EnvMaxOpenConns)
	}
}

// The pool gets the size, and never more idle connections than open ones.
func TestSizePool(t *testing.T) {
	for n, idle := range map[int]int{1: 1, 3: 3, 7: 5, 10: 5} {
		db, err := sql.Open("postgres", "host=127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		if got := sizePool(db, n); got != idle {
			t.Errorf("size %d: %d idle, want %d", n, got, idle)
		}
		if got := db.Stats().MaxOpenConnections; got != n {
			t.Errorf("size %d: MaxOpenConnections %d", n, got)
		}
		db.Close()
	}
}
