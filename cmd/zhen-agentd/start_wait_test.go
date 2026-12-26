// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"errors"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"unheaded/pkg/database"
)

// The daemon's first use of the Well waits for one that is not up yet, for
// as long as its unit says, and without the setting fails at once.
func TestActionStoreWaitsForTheWell(t *testing.T) {
	t.Setenv("WELL_ZHEN_DSN", "postgres://app_zhen:x@127.0.0.1:1/unheaded_zhen?sslmode=disable&connect_timeout=2")
	for _, c := range []struct {
		wait     string
		min, max time.Duration
	}{
		{"", 0, time.Second},
		{"1h", 55 * time.Minute, time.Hour},
	} {
		t.Setenv(database.EnvStartWait, c.wait)
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			_, err := buildActionStore("pg")
			if took := time.Since(start); !errors.Is(err, syscall.ECONNREFUSED) || took < c.min || took > c.max {
				t.Errorf("%s=%q: %v after %s, want a refused connection after %s to %s", database.EnvStartWait, c.wait, err, took, c.min, c.max)
			}
		})
	}
}
