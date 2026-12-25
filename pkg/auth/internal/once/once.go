// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package once keeps the list of pkg/auth's process-wide tables (one trust
// directory, one pool, one key source for a process), so that a test can
// start from a process that holds none of them. It is internal: only
// pkg/auth and its test helpers (pkg/auth/authtest) can reach it, and no
// binary has cause to.
package once

import "sync"

var (
	mu     sync.Mutex
	tables []func()
)

// Register adds a table by the function that empties it.
func Register(forget func()) {
	mu.Lock()
	defer mu.Unlock()
	tables = append(tables, forget)
}

// ForgetAll empties every table. Nothing is closed that a table does not
// close for itself.
func ForgetAll() {
	mu.Lock()
	all := append([]func(){}, tables...)
	mu.Unlock()
	for _, forget := range all {
		forget()
	}
}
