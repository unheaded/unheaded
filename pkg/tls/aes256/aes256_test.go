// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package aes256_test

import (
	"crypto/tls"
	"slices"
	"testing"

	"unheaded/pkg/tls/aes256"
	"unheaded/pkg/tls/pqtest"
)

// S-CNSA-NOW Phase 3 (ADR-159 ruling 3): with this package linked in, Go's
// TLS 1.3 prefers AES-256, and nothing was taken away.

func TestDefaultPeersNegotiateAES256(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	srv := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
	cli := &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost", MinVersion: tls.VersionTLS13}
	cs, err := pqtest.Handshake(t, srv, cli)
	if err != nil {
		t.Fatal(err)
	}
	if cs.CipherSuite != tls.TLS_AES_256_GCM_SHA384 {
		t.Fatalf("a default Go client and server negotiated %s", tls.CipherSuiteName(cs.CipherSuite))
	}
}

func TestActive(t *testing.T) {
	if !aes256.Active() {
		t.Fatal("Active() is false in a build that links the reorder")
	}
	if !aes256.Active() {
		t.Fatal("the cached answer changed")
	}
}

// The reorder keeps every suite Go had: a peer that prefers another one
// still connects to a server that is not Strict.
func TestNothingWasRemoved(t *testing.T) {
	for name, l := range map[string][]uint16{"AES": aes256.ListAES(), "no AES": aes256.ListNoAES()} {
		if len(l) != 3 || l[0] != tls.TLS_AES_256_GCM_SHA384 {
			t.Errorf("%s list: %v", name, names(l))
		}
		for _, s := range []uint16{tls.TLS_AES_256_GCM_SHA384, tls.TLS_CHACHA20_POLY1305_SHA256, tls.TLS_AES_128_GCM_SHA256} {
			if !slices.Contains(l, s) {
				t.Errorf("%s list lost %s", name, tls.CipherSuiteName(s))
			}
		}
	}
}

// reorder leaves a list it does not recognise alone (a Go release that
// changed the internal): Active then says so, and Strict links refuse.
func TestReorderLeavesAnUnknownListAlone(t *testing.T) {
	for _, l := range [][]uint16{
		{tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384},
		{tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384, tls.TLS_CHACHA20_POLY1305_SHA256, 0x1304},
		{tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384, 0x1304},
		nil,
	} {
		before := slices.Clone(l)
		if aes256.Reorder(l) {
			t.Errorf("reorder claimed %v", names(before))
		}
		if !slices.Equal(l, before) {
			t.Errorf("reorder changed a list it does not know: %v -> %v", names(before), names(l))
		}
	}
	l := []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384, tls.TLS_CHACHA20_POLY1305_SHA256}
	if !aes256.Reorder(l) || l[0] != tls.TLS_AES_256_GCM_SHA384 || l[2] != tls.TLS_AES_128_GCM_SHA256 {
		t.Errorf("reorder of Go's own list: %v", names(l))
	}
}

func names(l []uint16) []string {
	var out []string
	for _, s := range l {
		out = append(out, tls.CipherSuiteName(s))
	}
	return out
}

// Active is a measurement, not a belief: with Go's own order back (what a
// release that broke the reorder would leave) it says no.
func TestMeasureSeesALostReorder(t *testing.T) {
	a, b := slices.Clone(aes256.ListAES()), slices.Clone(aes256.ListNoAES())
	t.Cleanup(func() { copy(aes256.ListAES(), a); copy(aes256.ListNoAES(), b) })
	copy(aes256.ListAES(), []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384, tls.TLS_CHACHA20_POLY1305_SHA256})
	copy(aes256.ListNoAES(), []uint16{tls.TLS_CHACHA20_POLY1305_SHA256, tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384})
	if aes256.Measure() {
		t.Fatal("the self-check says AES-256 while the lists are in Go's own order")
	}
	copy(aes256.ListAES(), a)
	copy(aes256.ListNoAES(), b)
	if !aes256.Measure() {
		t.Fatal("the self-check says no with the reorder in place")
	}
}
