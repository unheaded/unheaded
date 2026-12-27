// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/cryptopolicy"
	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
)

// S-CNSA-NOW Phase 2 (ADR-159 rulings 1 and 2): what each profile
// negotiates is read from the handshake, never from the config.

// listen serves cfg through pqtls.NewListener on loopback and returns the
// address; every accepted connection is handshaken and closed.
func listen(t *testing.T, cfg *tls.Config, wrap func(net.Listener, *tls.Config) net.Listener) string {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := wrap(inner, cfg)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				if tc, ok := c.(*tls.Conn); ok && tc.Handshake() == nil {
					_, _ = io.Copy(io.Discard, c)
				}
			}()
		}
	}()
	return inner.Addr().String()
}

func dialGroups(addr string, cert tls.Certificate, groups ...tls.CurveID) (tls.ConnectionState, error) {
	cfg := &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost", MinVersion: tls.VersionTLS13, CurvePreferences: groups}
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, cfg)
	if err != nil {
		return tls.ConnectionState{}, err
	}
	defer c.Close()
	return c.ConnectionState(), nil
}

func withPolicy(t *testing.T, doc string) {
	t.Helper()
	pqtls.ObserveProcess() // once a process: not under this policy
	f := t.TempDir() + "/policy.yaml"
	if err := os.WriteFile(f, []byte("version: 1\nprofile: cnsa2\n"+doc), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := cryptopolicy.Load(f)
	if err != nil {
		t.Fatal(err)
	}
	pqtls.UsePolicy(p)
	t.Cleanup(func() { pqtls.UsePolicy(cryptopolicy.Default()) })
}

func TestKEX_GroupsAreThePolicys(t *testing.T) {
	if got, want := pqtls.StrictKEX(), []tls.CurveID{tls.SecP384r1MLKEM1024, pqtls.MLKEM1024}; !slices.Equal(got, want) {
		t.Fatalf("StrictKEX() = %v, want %v", got, want)
	}
	if got, want := pqtls.BrowserKEX(), []tls.CurveID{tls.SecP384r1MLKEM1024, pqtls.MLKEM1024, tls.X25519MLKEM768}; !slices.Equal(got, want) {
		t.Fatalf("BrowserKEX() = %v, want %v", got, want)
	}
	p := cryptopolicy.Default()
	for link, got := range map[string][]tls.CurveID{cryptopolicy.LinkStrict: pqtls.StrictKEX(), cryptopolicy.LinkBrowser: pqtls.BrowserKEX()} {
		var names []string
		for _, g := range got {
			names = append(names, g.String())
		}
		if !slices.Equal(names, p.Links[link].Groups) {
			t.Errorf("%s: profile %v, policy %v", link, names, p.Links[link].Groups)
		}
	}
	for _, g := range pqtls.StrictKEX() {
		if !pqtls.IsCNSA(g) {
			t.Errorf("Strict holds %v, which is not an ML-KEM-1024 group", g)
		}
	}
	if pqtls.IsCNSA(tls.X25519MLKEM768) || pqtls.IsCNSA(tls.X25519) || pqtls.IsCNSA(tls.CurveP384) {
		t.Error("IsCNSA admits a group that is not ML-KEM-1024")
	}
	// A host's file that removes a group takes it out of the profile.
	withPolicy(t, "links:\n  strict: {groups: [SecP384r1MLKEM1024]}\n  browser: {groups: [SecP384r1MLKEM1024, MLKEM1024]}\n")
	if got := pqtls.StrictKEX(); !slices.Equal(got, []tls.CurveID{tls.SecP384r1MLKEM1024}) {
		t.Fatalf("after the file removed MLKEM1024: %v", got)
	}
	if slices.Contains(pqtls.BrowserKEX(), tls.X25519MLKEM768) {
		t.Fatal("after the file removed X25519MLKEM768 from browser links it is still offered")
	}
}

func TestKEX_Strict(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	addr := listen(t, pqtls.ApplyStrict(&tls.Config{Certificates: []tls.Certificate{cert}}), pqtls.NewListener)

	// Strict to Strict.
	cli := pqtls.ApplyStrict(&tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost"})
	c, err := tls.Dial("tcp", addr, cli)
	if err != nil {
		t.Fatalf("Strict to Strict: %v", err)
	}
	if g := c.ConnectionState().CurveID; g != tls.SecP384r1MLKEM1024 {
		t.Errorf("Strict to Strict negotiated %v, want SecP384r1MLKEM1024", g)
	}
	_ = c.Close()

	for name, tc := range map[string]struct {
		offer []tls.CurveID
		want  tls.CurveID // 0: refused
	}{
		"pure ML-KEM-1024 only":      {[]tls.CurveID{pqtls.MLKEM1024}, pqtls.MLKEM1024},
		"Go's default list":          {nil, tls.SecP384r1MLKEM1024},
		"768 first, then the hybrid": {[]tls.CurveID{tls.X25519MLKEM768, tls.SecP384r1MLKEM1024}, tls.SecP384r1MLKEM1024},
		"X25519MLKEM768 only":        {[]tls.CurveID{tls.X25519MLKEM768}, 0},
		"SecP256r1MLKEM768 only":     {[]tls.CurveID{tls.SecP256r1MLKEM768}, 0},
		"X25519 only":                {[]tls.CurveID{tls.X25519}, 0},
		"P-384 only":                 {[]tls.CurveID{tls.CurveP384}, 0},
	} {
		cs, err := dialGroups(addr, cert, tc.offer...)
		switch {
		case tc.want == 0 && err == nil:
			t.Errorf("%s: a Strict listener negotiated %v", name, cs.CurveID)
		case tc.want != 0 && err != nil:
			t.Errorf("%s: refused: %v", name, err)
		case tc.want != 0 && cs.CurveID != tc.want:
			t.Errorf("%s: negotiated %v, want %v", name, cs.CurveID, tc.want)
		}
	}
}

type refusals struct {
	mu  sync.Mutex
	got []pqtls.Refusal
}

func (r *refusals) add(x pqtls.Refusal) { r.mu.Lock(); r.got = append(r.got, x); r.mu.Unlock() }
func (r *refusals) take() []pqtls.Refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.got
	r.got = nil
	return out
}

func TestKEX_Browser(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	var seen refusals
	t.Cleanup(pqtls.OnRefusal(seen.add))
	addr := listen(t, pqtls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{cert}}), pqtls.NewListener)

	for name, tc := range map[string]struct {
		offer []tls.CurveID
		want  tls.CurveID
	}{
		// The point of the listener's hook: Go alone would give 768 here.
		"768 first, then the 1024 hybrid": {[]tls.CurveID{tls.X25519MLKEM768, tls.SecP384r1MLKEM1024}, tls.SecP384r1MLKEM1024},
		"Go's default list":               {nil, tls.SecP384r1MLKEM1024},
		"pure ML-KEM-1024 and 768":        {[]tls.CurveID{tls.X25519MLKEM768, pqtls.MLKEM1024}, pqtls.MLKEM1024},
		"a browser: 768 and X25519":       {[]tls.CurveID{tls.X25519MLKEM768, tls.X25519}, tls.X25519MLKEM768},
		"768 only":                        {[]tls.CurveID{tls.X25519MLKEM768}, tls.X25519MLKEM768},
	} {
		cs, err := dialGroups(addr, cert, tc.offer...)
		if err != nil {
			t.Errorf("%s: refused: %v", name, err)
			continue
		}
		if cs.CurveID != tc.want {
			t.Errorf("%s: negotiated %v, want %v", name, cs.CurveID, tc.want)
		}
	}
	if r := seen.take(); len(r) != 0 {
		t.Fatalf("refusals reported for clients that were served: %+v", r)
	}

	for name, offer := range map[string][]tls.CurveID{
		"X25519 only":      {tls.X25519},
		"X25519 and P-256": {tls.X25519, tls.CurveP256},
		"P-384 only":       {tls.CurveP384},
		"the 256 hybrid":   {tls.SecP256r1MLKEM768},
	} {
		if cs, err := dialGroups(addr, cert, offer...); err == nil {
			t.Errorf("%s: a Browser listener negotiated %v", name, cs.CurveID)
		}
		r := seen.take()
		if len(r) != 1 || r[0].Profile != pqtls.ProfileBrowser || r[0].Reason != "no_allowed_group" || !slices.Equal(r[0].Offered, offer) || r[0].Remote == nil {
			t.Errorf("%s: refusal reported as %+v", name, r)
		}
	}
}

// Without this package's listener the profile is still a static list: a
// classical client is refused and a browser served; only the upgrade of a
// 1024-capable client is the listener's.
func TestKEX_BrowserProfileIsSafeOnAPlainListener(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	addr := listen(t, pqtls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{cert}}), tls.NewListener)
	if cs, err := dialGroups(addr, cert, tls.X25519); err == nil {
		t.Fatalf("classical client negotiated %v", cs.CurveID)
	}
	if cs, err := dialGroups(addr, cert, tls.X25519MLKEM768, tls.X25519); err != nil || cs.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("a browser: %v %v", cs.CurveID, err)
	}
}

func TestKEX_ListenerChainsTheCallersHook(t *testing.T) {
	cert, other := pqtest.SelfSigned(t), pqtest.SelfSigned(t)
	var mode string
	var calls int
	cfg := pqtls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{cert}})
	cfg.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		calls++
		switch mode {
		case "error":
			return nil, errors.New("the caller says no")
		case "other-cert":
			return pqtls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{other}}), nil
		case "classical":
			return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519}}, nil
		}
		return nil, nil
	}
	addr := listen(t, cfg, pqtls.NewListener)

	// nil from the caller: the listener's own config, still upgraded.
	if cs, err := dialGroups(addr, cert); err != nil || cs.CurveID != tls.SecP384r1MLKEM1024 || calls != 1 {
		t.Fatalf("caller returned nil: %v %v (calls %d)", cs.CurveID, err, calls)
	}
	// Another config from the caller: served, and held to the same rule.
	mode = "other-cert"
	if cs, err := dialGroups(addr, other, tls.X25519MLKEM768, tls.SecP384r1MLKEM1024); err != nil || cs.CurveID != tls.SecP384r1MLKEM1024 {
		t.Fatalf("caller's config: %v %v", cs.CurveID, err)
	}
	if _, err := dialGroups(addr, cert); err == nil {
		t.Fatal("the caller's certificate was not the one served")
	}
	// The caller cannot bring a classical list in.
	mode = "classical"
	if cs, err := dialGroups(addr, cert, tls.X25519); err == nil {
		t.Fatalf("the caller's classical list was honoured: %v", cs.CurveID)
	}
	mode = "error"
	if _, err := dialGroups(addr, cert); err == nil {
		t.Fatal("the caller's error was swallowed")
	}
}

func TestKEX_BrowserException(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	until := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	withPolicy(t, "exceptions:\n  - {what: X25519, link: browser, until: "+until+", reason: \"a log shipper on OpenSSL 3.0\"}\n  - {what: X25519, link: strict, until: "+until+", reason: \"never honoured\"}\n")
	if !slices.Contains(pqtls.BrowserKEX(), tls.X25519) {
		t.Fatal("a running exception is not in the Browser profile")
	}
	if slices.Contains(pqtls.StrictKEX(), tls.X25519) {
		t.Fatal("Strict took an exception: both ends are ours, there is nobody to wait for")
	}
	var seen refusals
	t.Cleanup(pqtls.OnRefusal(seen.add))
	addr := listen(t, pqtls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{cert}}), pqtls.NewListener)
	if cs, err := dialGroups(addr, cert, tls.X25519); err != nil || cs.CurveID != tls.X25519 {
		t.Fatalf("the excepted client: %v %v", cs.CurveID, err)
	}
	// Nobody who can do better is given the excepted group.
	if cs, err := dialGroups(addr, cert, tls.X25519, tls.X25519MLKEM768); err != nil || cs.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("a browser beside an exception: %v %v", cs.CurveID, err)
	}
	if cs, err := dialGroups(addr, cert); err != nil || cs.CurveID != tls.SecP384r1MLKEM1024 {
		t.Fatalf("a Go client beside an exception: %v %v", cs.CurveID, err)
	}
	if cs, err := dialGroups(addr, cert, tls.CurveP256); err == nil {
		t.Fatalf("a group the exception does not name: %v", cs.CurveID)
	}
	seen.take()
	// The exception ends (here: the policy changes under a running
	// listener, as a date passing does): the same client is refused.
	pqtls.UsePolicy(cryptopolicy.Default())
	if cs, err := dialGroups(addr, cert, tls.X25519); err == nil {
		t.Fatalf("after the exception ended the client negotiated %v", cs.CurveID)
	}
	if r := seen.take(); len(r) != 1 {
		t.Fatalf("the refusal after the exception ended: %+v", r)
	}
	if cs, err := dialGroups(addr, cert, tls.X25519MLKEM768); err != nil || cs.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("a browser after the exception ended: %v %v", cs.CurveID, err)
	}
}

func TestKEX_Outbound(t *testing.T) {
	cfg := pqtls.ApplyOutbound(&tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11, CurvePreferences: []tls.CurveID{tls.X25519}})
	if cfg.MinVersion != tls.VersionTLS12 || cfg.MaxVersion != tls.VersionTLS12 || cfg.CurvePreferences != nil {
		t.Fatalf("outbound from a weak config: min %x max %x groups %v", cfg.MinVersion, cfg.MaxVersion, cfg.CurvePreferences)
	}
	if cfg := pqtls.ApplyOutbound(&tls.Config{MinVersion: tls.VersionTLS13}); cfg.MinVersion != tls.VersionTLS13 {
		t.Fatalf("outbound lowered a TLS 1.3 floor to %x", cfg.MinVersion)
	}
	if cfg := pqtls.ApplyOutbound(nil); cfg == nil || cfg.MinVersion != tls.VersionTLS12 {
		t.Fatal("ApplyOutbound(nil)")
	}
	// Their server chooses: a classical-only server is reached.
	cert := pqtest.SelfSigned(t)
	srv := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, CurvePreferences: []tls.CurveID{tls.X25519}}
	cs, err := pqtest.Handshake(t, srv, pqtls.ApplyOutbound(&tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost"}))
	if err != nil || cs.CurveID != tls.X25519 {
		t.Fatalf("outbound to a classical server: %v %v", cs.CurveID, err)
	}
}

// The reason the hook lives in the listener: served through this package,
// a Browser listener still speaks HTTP/2 and gives a Go client the 1024
// hybrid. A hook that copied the caller's config would lose "h2".
func TestKEX_ServeKeepsHTTP2(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	for name, tc := range map[string]struct {
		h1only bool
		want   int
	}{"default protocols": {false, 2}, "HTTP/1.1 only": {true, 1}} {
		srv := &http.Server{
			Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }),
			TLSConfig:         pqtls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{cert}}),
			ReadHeaderTimeout: time.Second,
		}
		if tc.h1only {
			p := new(http.Protocols)
			p.SetHTTP1(true)
			srv.Protocols = p
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = pqtls.Serve(srv, ln) }()
		tr := &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost", MinVersion: tls.VersionTLS13}}
		resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get("https://" + ln.Addr().String() + "/")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.ProtoMajor != tc.want {
			t.Errorf("%s: HTTP/%d, want HTTP/%d", name, resp.ProtoMajor, tc.want)
		}
		if resp.TLS == nil || resp.TLS.CurveID != tls.SecP384r1MLKEM1024 {
			t.Errorf("%s: group %v, want SecP384r1MLKEM1024", name, resp.TLS.CurveID)
		}
		tr.CloseIdleConnections()
		_ = srv.Close()
	}
}

// One http.Server on two listeners at once (zhen-ui-front does this): the
// ALPN names are added once, and -race stays quiet.
func TestKEX_ServeOneServerOnTwoListeners(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }),
		TLSConfig:         pqtls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{cert}}),
		ReadHeaderTimeout: time.Second,
	}
	t.Cleanup(func() { _ = srv.Close() })
	var addrs []string
	for range 2 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addrs = append(addrs, ln.Addr().String())
		go func() { _ = pqtls.Serve(srv, ln) }()
	}
	for _, addr := range addrs {
		var cs tls.ConnectionState
		var err error
		for range 50 { // the listener goroutines may not be accepting yet
			if cs, err = dialGroups(addr, cert); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil || cs.CurveID != tls.SecP384r1MLKEM1024 {
			t.Fatalf("%s: %v %v", addr, cs.CurveID, err)
		}
	}
}
