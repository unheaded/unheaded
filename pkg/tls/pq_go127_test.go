// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

//go:build go1.27

package tls

import (
	"crypto/tls"
	"testing"
)

// TestMLKEM1024Constant pins pq.go's literal to crypto/tls. It lives in its
// own file because go.mod says go 1.26 and vet rejects the go1.27 name.
func TestMLKEM1024Constant(t *testing.T) {
	if tls.MLKEM1024 != MLKEM1024 {
		t.Fatalf("tls.MLKEM1024 = %#x, pq.go's literal %#x", uint16(tls.MLKEM1024), uint16(MLKEM1024))
	}
}
