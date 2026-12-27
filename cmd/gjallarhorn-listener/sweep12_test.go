// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package main

import "testing"

// What is no IP address must not become "every address".
func TestUDPAddr(t *testing.T) {
	for _, s := range []string{"localhost", "", "10.0.0", "fd00::1/64"} {
		if a, err := udpAddr(s); err == nil {
			t.Errorf("%q: %v", s, a)
		}
	}
	if a, err := udpAddr("fd00::1"); err != nil || a.String() != "[fd00::1]:16901" {
		t.Errorf("%v, %v", a, err)
	}
}
