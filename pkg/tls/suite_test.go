// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"crypto/tls"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
	_ "unsafe" // for go:linkname only

	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
)

// S-CNSA-NOW Phase 3 (ADR-159 ruling 3): a Strict link is AES-256, and the
// check does not depend on the reorder it guards.

// The test reaches crypto/tls's list the way pkg/tls/aes256 does, to put it
// back in Go's own order: what a Go release that broke the reorder would
// look like.
//
//go:linkname stdSuitesTLS13 crypto/tls.defaultCipherSuitesTLS13
var stdSuitesTLS13 []uint16

//go:linkname stdSuitesTLS13NoAES crypto/tls.defaultCipherSuitesTLS13NoAES
var stdSuitesTLS13NoAES []uint16

func withGoSuiteOrder(t *testing.T) {
	t.Helper()
	pqtls.ObserveProcess() // once a process: not while the order is Go's
	a, b := append([]uint16(nil), stdSuitesTLS13...), append([]uint16(nil), stdSuitesTLS13NoAES...)
	copy(stdSuitesTLS13, []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384, tls.TLS_CHACHA20_POLY1305_SHA256})
	copy(stdSuitesTLS13NoAES, []uint16{tls.TLS_CHACHA20_POLY1305_SHA256, tls.TLS_AES_128_GCM_SHA256, tls.TLS_AES_256_GCM_SHA384})
	t.Cleanup(func() { copy(stdSuitesTLS13, a); copy(stdSuitesTLS13NoAES, b) })
}

func strictPair(t *testing.T) (srv, cli *tls.Config) {
	t.Helper()
	cert := pqtest.SelfSigned(t)
	return pqtls.ApplyStrict(&tls.Config{Certificates: []tls.Certificate{cert}}),
		pqtls.ApplyStrict(&tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost"})
}

func TestSuite_StrictIsAES256(t *testing.T) {
	srv, cli := strictPair(t)
	cs, err := pqtest.Handshake(t, srv, cli)
	if err != nil {
		t.Fatal(err)
	}
	if cs.CipherSuite != tls.TLS_AES_256_GCM_SHA384 || cs.CurveID != tls.SecP384r1MLKEM1024 {
		t.Fatalf("Strict to Strict: %s, %v", tls.CipherSuiteName(cs.CipherSuite), cs.CurveID)
	}
}

// With the reorder gone the handshake would settle on AES-128. Each end of
// a Strict link refuses that on its own.
func TestSuite_StrictRefusesAnotherSuiteWithoutTheReorder(t *testing.T) {
	withGoSuiteOrder(t)
	cert := pqtest.SelfSigned(t)
	plainSrv := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13, CurvePreferences: pqtls.StrictKEX()}
	plainCli := &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost", MinVersion: tls.VersionTLS13, CurvePreferences: pqtls.StrictKEX()}
	// The premise: without the profile's check this is what happens.
	cs, err := pqtest.Handshake(t, plainSrv, plainCli)
	if err != nil || cs.CipherSuite != tls.TLS_AES_128_GCM_SHA256 {
		t.Fatalf("premise: Go's own order should give AES-128: %s %v", tls.CipherSuiteName(cs.CipherSuite), err)
	}
	srv, cli := strictPair(t)
	for name, pair := range map[string][2]*tls.Config{
		"a Strict server":  {srv, plainCli},
		"a Strict client":  {plainSrv, cli},
		"both ends Strict": {srv, cli},
	} {
		cs, err := pqtest.Handshake(t, pair[0], pair[1])
		if err == nil {
			t.Errorf("%s accepted %s", name, tls.CipherSuiteName(cs.CipherSuite))
		}
	}
	// And it says what it saw.
	if err := srv.VerifyConnection(tls.ConnectionState{CipherSuite: tls.TLS_AES_128_GCM_SHA256}); err == nil ||
		!strings.Contains(err.Error(), "TLS_AES_128_GCM_SHA256") || !strings.Contains(err.Error(), "TLS_AES_256_GCM_SHA384") {
		t.Fatalf("the refusal: %v", err)
	}
}

func TestSuite_StrictKeepsTheCallersVerifyConnection(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	no := errors.New("the caller says no")
	called := 0
	srv := pqtls.ApplyStrict(&tls.Config{Certificates: []tls.Certificate{cert}})
	cli := pqtls.ApplyStrict(&tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost",
		VerifyConnection: func(tls.ConnectionState) error { called++; return no }})
	if _, err := pqtest.Handshake(t, srv, cli); !errors.Is(err, no) || called != 1 {
		t.Fatalf("the caller's check: err %v, called %d", err, called)
	}
	// Applied twice (a listener config goes through two profiles) it still
	// checks and still calls the caller once per profile application.
	twice := pqtls.ApplyStrict(pqtls.ApplyStrict(&tls.Config{}))
	if err := twice.VerifyConnection(tls.ConnectionState{CipherSuite: tls.TLS_CHACHA20_POLY1305_SHA256}); err == nil {
		t.Fatal("ApplyStrict twice lost the suite check")
	}
	if err := twice.VerifyConnection(tls.ConnectionState{CipherSuite: tls.TLS_AES_256_GCM_SHA384}); err != nil {
		t.Fatalf("ApplyStrict twice refuses AES-256: %v", err)
	}
}

// Browser and outbound configs refuse no suite: a browser listener relies on
// the server's preference, and somebody else's server chooses. Their
// VerifyConnection only counts (observe.go).
func TestSuite_OnlyStrictRefuses(t *testing.T) {
	for name, cfg := range map[string]*tls.Config{
		"browser": pqtls.ApplyBrowser(&tls.Config{}), "outbound": pqtls.ApplyOutbound(&tls.Config{}),
	} {
		for _, suite := range []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_CHACHA20_POLY1305_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256, 0xfafa} {
			if err := cfg.VerifyConnection(tls.ConnectionState{CipherSuite: suite}); err != nil {
				t.Errorf("%s refuses suite %#x: %v", name, suite, err)
			}
		}
	}
}

// For the days of a rollout, when a new client meets a server built before
// the reorder: a dated exception for the old suite on strict links.
func TestSuite_ADatedExceptionAdmitsTheOldSuite(t *testing.T) {
	withGoSuiteOrder(t)
	until := time.Now().UTC().AddDate(0, 0, 14).Format("2006-01-02")
	withPolicy(t, "exceptions:\n  - {what: TLS_AES_128_GCM_SHA256, link: strict, until: "+until+", reason: \"rollout: servers built before the reorder\"}\n")
	srv, cli := strictPair(t)
	cs, err := pqtest.Handshake(t, srv, cli)
	if err != nil || cs.CipherSuite != tls.TLS_AES_128_GCM_SHA256 {
		t.Fatalf("under the exception: %s %v", tls.CipherSuiteName(cs.CipherSuite), err)
	}
	if err := srv.VerifyConnection(tls.ConnectionState{CipherSuite: tls.TLS_CHACHA20_POLY1305_SHA256}); err == nil {
		t.Fatal("the exception for one suite admitted another")
	}
}

// A Strict listener holds a Browser config its caller returned to the Strict
// suite too, should the reorder be lost.
func TestSuite_AReturnedConfigIsHeldToAES256(t *testing.T) {
	withGoSuiteOrder(t)
	cert := pqtest.SelfSigned(t)
	srv, _ := strictPair(t)
	srv.Certificates = []tls.Certificate{cert}
	srv.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		return pqtls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{cert}}), nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := pqtls.NewListener(ln, srv)
	defer func() { _ = l.Close() }()
	served := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			err = c.(*tls.Conn).Handshake()
			_ = c.Close()
		}
		served <- err
	}()
	// In TLS 1.3 the client is done first: the server's word counts.
	if c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost", MinVersion: tls.VersionTLS13, CurvePreferences: pqtls.StrictKEX()}); err == nil {
		_ = c.Close()
	}
	if err := <-served; err == nil || !strings.Contains(err.Error(), "TLS_AES_128_GCM_SHA256") {
		t.Errorf("a Strict listener took AES-128 through a returned config: %v", err)
	}
}
