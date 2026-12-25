// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auth

import (
	"path/filepath"
	"testing"
)

// What a caller that asks for its minter at each use pays (zhen-agentd's
// revert, unheaded-cli): it used to read the key file, decode it and derive
// the key every time.
//
//	go test -run '^$' -bench 'BenchmarkServiceTokenMinter' -benchmem ./pkg/auth/
func BenchmarkServiceTokenMinterLoad(b *testing.B) {
	keys := b.TempDir()
	if _, err := GenerateKeyPair(keys, "bench"); err != nil {
		b.Fatal(err)
	}
	keyFile := filepath.Join(keys, "bench.key")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := LoadServiceTokenMinter("bench", keyFile); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkServiceTokenMinterLoadAndMint is that caller's whole step: its
// minter, then a token for one target. Each new minter used to sign anew.
func BenchmarkServiceTokenMinterLoadAndMint(b *testing.B) {
	keys := b.TempDir()
	if _, err := GenerateKeyPair(keys, "bench"); err != nil {
		b.Fatal(err)
	}
	keyFile := filepath.Join(keys, "bench.key")
	b.ReportAllocs()
	for b.Loop() {
		m, err := LoadServiceTokenMinter("bench", keyFile)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := m.Mint("wotan"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkServiceTokenMinterMint is the hot path of a caller that holds
// its minter: a token from the cache.
func BenchmarkServiceTokenMinterMint(b *testing.B) {
	keys := b.TempDir()
	if _, err := GenerateKeyPair(keys, "bench"); err != nil {
		b.Fatal(err)
	}
	m, err := LoadServiceTokenMinter("bench", filepath.Join(keys, "bench.key"))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := m.Mint("wotan"); err != nil {
			b.Fatal(err)
		}
	}
}
