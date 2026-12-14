// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package aes256 makes Go's TLS 1.3 prefer AES-256 (ADR-159 ruling 3).
//
// Go fixes the TLS 1.3 suite order, AES-128 first, in two unexported lists
// of crypto/tls; Config.CipherSuites does not apply to TLS 1.3. CNSA 2.0
// asks for AES-256. Linking this package reorders both lists in place, at
// init, to AES-256, ChaCha20-Poly1305, AES-128, for the whole process:
// nothing is removed, so a client of somebody else's server still agrees
// on whatever that server has.
//
// The lists are reached with go:linkname. crypto/tls keeps both names
// reachable on purpose (its source says so beside each), but they are
// internals: a Go release may change them. Nothing here trusts the trick.
// reorder touches only a list it recognises, Active measures what a real
// handshake negotiates, and pkg/tls's Strict profile refuses any other
// suite through public API, so a lost reorder turns handshakes and tests
// red instead of quietly negotiating AES-128. Remove this package the day
// Go lets TLS 1.3 suites be ordered.
package aes256

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"slices"
	"sync"
	"time"
	_ "unsafe" // for go:linkname only
)

//go:linkname defaultCipherSuitesTLS13 crypto/tls.defaultCipherSuitesTLS13
var defaultCipherSuitesTLS13 []uint16

//go:linkname defaultCipherSuitesTLS13NoAES crypto/tls.defaultCipherSuitesTLS13NoAES
var defaultCipherSuitesTLS13NoAES []uint16

// order is the preference this package sets.
var order = [3]uint16{tls.TLS_AES_256_GCM_SHA384, tls.TLS_CHACHA20_POLY1305_SHA256, tls.TLS_AES_128_GCM_SHA256}

func init() {
	reorder(defaultCipherSuitesTLS13)
	reorder(defaultCipherSuitesTLS13NoAES)
}

// reorder puts l in this package's order, in place, if l is exactly Go's
// three TLS 1.3 suites in any order. Anything else (another length, a suite
// it does not know) is left as it is and reported false.
func reorder(l []uint16) bool {
	if len(l) != len(order) {
		return false
	}
	for _, s := range order {
		if !slices.Contains(l, s) {
			return false
		}
	}
	copy(l, order[:])
	return true
}

// Active reports whether a default Go client and server in this process
// negotiate TLS_AES_256_GCM_SHA384. It makes one in-memory handshake the
// first time and remembers the answer.
var Active = sync.OnceValue(measure)

func measure() bool {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return false
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "aes256 self-check"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"aes256.invalid"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return false
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return false
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	sc, cc := net.Pipe()
	defer func() { _ = sc.Close() }()
	defer func() { _ = cc.Close() }()
	deadline := now.Add(10 * time.Second)
	_ = sc.SetDeadline(deadline)
	_ = cc.SetDeadline(deadline)
	// No session tickets: the server would write them after the client has
	// stopped reading, and the pipe has no buffer.
	server := tls.Server(sc, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}},
		MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true})
	client := tls.Client(cc, &tls.Config{RootCAs: pool, ServerName: "aes256.invalid", MinVersion: tls.VersionTLS13})
	done := make(chan error, 1)
	go func() { done <- server.Handshake() }()
	if err := client.Handshake(); err != nil {
		return false
	}
	if err := <-done; err != nil {
		return false
	}
	return client.ConnectionState().CipherSuite == tls.TLS_AES_256_GCM_SHA384
}
