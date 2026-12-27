// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	crand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math/big"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/cryptopolicy"
	"unheaded/pkg/metrics"
	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
)

// S-CNSA-NOW Step 110 (ADR-160 layer A): every handshake on a profile of
// this package is counted with what it negotiated and how the crypto policy
// judges it, in both roles, and nothing about the counting can change the
// handshake or grow without bound.

// series reads the default registry: "name{labels}" to value.
func series(t testing.TB, name string) map[string]float64 {
	t.Helper()
	var b bytes.Buffer
	if err := metrics.DefaultRegistry.Gather(&b); err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, line := range strings.Split(b.String(), "\n") {
		if !strings.HasPrefix(line, name+"{") && !strings.HasPrefix(line, name+" ") {
			continue
		}
		i := strings.LastIndexByte(line, ' ')
		v, err := strconv.ParseFloat(line[i+1:], 64)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		out[line[:i]] = v
	}
	return out
}

// grew returns the series of name that changed while do ran, and by how much.
func grew(t testing.TB, name string, do func()) map[string]float64 {
	t.Helper()
	before := series(t, name)
	do()
	out := map[string]float64{}
	for k, v := range series(t, name) {
		if d := v - before[k]; d != 0 {
			out[k] = d
		}
	}
	return out
}

// one finds the single changed series holding every wanted label pair.
func one(t testing.TB, got map[string]float64, labels ...string) {
	t.Helper()
	n := 0
	for k, v := range got {
		all := true
		for _, l := range labels {
			all = all && strings.Contains(k, l)
		}
		if all {
			n++
			if v != 1 {
				t.Errorf("%s grew by %v, want 1", k, v)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d series with %v, want 1, in %v", n, labels, got)
	}
}

func serverCfg(cert tls.Certificate) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
}

func clientCfg(cert tls.Certificate) *tls.Config {
	return &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost", MinVersion: tls.VersionTLS13}
}

func TestHandshakesAreCountedInBothRoles(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	certAlg := `cert_alg="` + pqtls.CertAlg(cert.Leaf) + `"`
	for _, tc := range []struct {
		profile  string
		srv, cli func(*tls.Config) *tls.Config
		group    string
	}{
		{"strict", pqtls.ApplyStrict, pqtls.ApplyStrict, "SecP384r1MLKEM1024"},
		{"browser", pqtls.ApplyBrowser, pqtls.ApplyBrowser, "X25519MLKEM768"}, // no listener of ours: Go's own choice
	} {
		got := grew(t, "unheaded_tls_handshakes_total", func() {
			if _, err := pqtest.Handshake(t, tc.srv(serverCfg(cert)), tc.cli(clientCfg(cert))); err != nil {
				t.Fatalf("%s: %v", tc.profile, err)
			}
		})
		if len(got) != 2 {
			t.Errorf("%s: %d series changed: %v", tc.profile, len(got), got)
		}
		for _, role := range []string{"server", "client"} {
			one(t, got, `role="`+role+`"`, `profile="`+tc.profile+`"`, `version="1.3"`, `group="`+tc.group+`"`,
				`suite="TLS_AES_256_GCM_SHA384"`, certAlg)
		}
	}
}

// With client certificates both ends see a peer certificate; the role is
// still told apart.
func TestRoleWithMutualTLS(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	srv, cli := pqtls.ApplyStrict(serverCfg(cert)), pqtls.ApplyStrict(clientCfg(cert))
	srv.ClientAuth, srv.ClientCAs = tls.RequireAnyClientCert, pqtest.Pool(cert)
	cli.Certificates = []tls.Certificate{cert}
	got := grew(t, "unheaded_tls_handshakes_total", func() {
		if _, err := pqtest.Handshake(t, srv, cli); err != nil {
			t.Fatal(err)
		}
	})
	one(t, got, `role="server"`)
	one(t, got, `role="client"`)
}

// A profile applied over another (NewServerTLSConfig, then strict) counts a
// connection once, under the last one.
func TestTwoProfilesCountOnce(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	got := grew(t, "unheaded_tls_handshakes_total", func() {
		srv := pqtls.ApplyStrict(pqtls.ApplyStrict(pqtls.ApplyBrowser(serverCfg(cert))))
		if _, err := pqtest.Handshake(t, srv, &tls.Config{RootCAs: pqtest.Pool(cert), ServerName: "localhost", CurvePreferences: []tls.CurveID{tls.SecP384r1MLKEM1024}}); err != nil {
			t.Fatal(err)
		}
	})
	if len(got) != 1 {
		t.Fatalf("one connection, %d series: %v", len(got), got)
	}
	one(t, got, `role="server"`, `profile="strict"`)
}

// The marker TestTwoProfilesCountOnce depends on: crypto/tls always sets it.
func TestTheStandardLibraryStillSetsTheMarker(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	var server, client bool
	srv, cli := serverCfg(cert), clientCfg(cert)
	srv.VerifyConnection = func(cs tls.ConnectionState) error { server = pqtls.Fresh(cs); return nil }
	cli.VerifyConnection = func(cs tls.ConnectionState) error { client = pqtls.Fresh(cs); return nil }
	if _, err := pqtest.Handshake(t, srv, cli); err != nil {
		t.Fatal(err)
	}
	if !server || !client {
		t.Fatal("a connection straight from crypto/tls reads as already counted: nothing would be counted")
	}
}

// On a link to somebody else's server what the policy does not allow is
// counted, and completes: their server chose.
func TestOutboundBelowPolicyIsCountedAndCompletes(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	defer withChangedPolicy(t, func(p *cryptopolicy.Policy) {
		l := p.Links[cryptopolicy.LinkOutbound]
		l.TLS = []string{"1.3"}
		p.Links[cryptopolicy.LinkOutbound] = l
	})()
	srv := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12}
	got := grew(t, "unheaded_tls_handshakes_total", func() {
		cli := clientCfg(cert)
		cli.MinVersion = tls.VersionTLS12
		if _, err := pqtest.Handshake(t, srv, pqtls.ApplyOutbound(cli)); err != nil {
			t.Fatalf("an outbound link below the policy was refused: %v", err)
		}
	})
	one(t, got, `role="client"`, `profile="outbound"`, `version="1.2"`, `verdict="below_policy"`)
}

func TestVerdicts(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	p := cryptopolicy.Default()
	p.Exceptions = []cryptopolicy.Exception{{What: "X25519", Link: "browser", Until: cryptopolicy.Date{Year: 2027, Month: 1, Day: 31}, Reason: "test"}}
	for _, tc := range []struct{ link, version, group, suite, cert, want string }{
		{"strict", "1.3", "SecP384r1MLKEM1024", "TLS_AES_256_GCM_SHA384", "ML-DSA-87", "ok"},
		{"strict", "1.3", "SecP384r1MLKEM1024", "TLS_AES_256_GCM_SHA384", "ECDSA-P256", "below_policy"},
		{"strict", "1.3", "SecP384r1MLKEM1024", "TLS_AES_256_GCM_SHA384", "unknown", "ok"}, // not known, not judged
		{"browser", "1.3", "X25519MLKEM768", "TLS_AES_256_GCM_SHA384", "ECDSA-P384", "ok"},
		{"browser", "1.3", "X25519MLKEM768", "TLS_AES_128_GCM_SHA256", "ECDSA-P384", "below_policy"},
		{"browser", "1.3", "X25519", "TLS_AES_256_GCM_SHA384", "ECDSA-P384", "excepted"},
		{"browser", "1.3", "X25519", "TLS_AES_256_GCM_SHA384", "ECDSA-P256", "below_policy"}, // the exception covers one of two
		{"browser", "1.3", "CurveP256", "TLS_AES_256_GCM_SHA384", "ECDSA-P384", "below_policy"},
		{"outbound", "1.2", "none", "other", "RSA", "ok"},
		{"outbound", "other", "none", "other", "RSA", "below_policy"},
	} {
		if got := pqtls.Verdict(p, tc.link, tc.version, tc.group, tc.suite, tc.cert, now); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
	if got := pqtls.Verdict(p, "browser", "1.3", "X25519", "TLS_AES_256_GCM_SHA384", "ECDSA-P384", now.AddDate(0, 2, 0)); got != "below_policy" {
		t.Errorf("after the exception's date: %s", got)
	}
}

// capture points the package's refusal log at a buffer.
func capture(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	t.Cleanup(pqtls.SwapRefusalLog(zerolog.New(&b)))
	return &b
}

func refuseOnce(t *testing.T, srv, cli *tls.Config, grpc bool) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var l net.Listener
	if grpc {
		l = tls.NewListener(ln, pqtls.ObserveHellos(srv.Clone()))
	} else {
		l = pqtls.NewListener(ln, srv)
	}
	defer func() { _ = l.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := l.Accept()
		if err == nil {
			_ = c.(*tls.Conn).Handshake()
			_ = c.Close()
		}
	}()
	c, err := tls.Dial("tcp", ln.Addr().String(), cli)
	if err == nil {
		_ = c.Close()
		t.Fatal("the hello was served")
	}
	<-done
}

func TestRefusedHellosAreCountedAndLogged(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	classical := func() *tls.Config {
		c := clientCfg(cert)
		c.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256}
		return c
	}
	old := clientCfg(cert)
	old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
	for _, tc := range []struct {
		name, profile, reason string
		srv                   func(*tls.Config) *tls.Config
		cli                   *tls.Config
		grpc                  bool
	}{
		{"classical client, browser listener", "browser", "no_allowed_group", pqtls.ApplyBrowser, classical(), false},
		{"classical client, strict listener", "strict", "no_allowed_group", pqtls.ApplyStrict, classical(), false},
		{"classical client, gRPC server", "strict", "no_allowed_group", pqtls.ApplyStrict, classical(), true},
		{"TLS 1.2 client", "browser", "version", pqtls.ApplyBrowser, old, false},
	} {
		pqtls.ResetRefusalLimit()
		log := capture(t)
		got := grew(t, "unheaded_tls_refused_total", func() { refuseOnce(t, tc.srv(serverCfg(cert)), tc.cli, tc.grpc) })
		if len(got) != 1 {
			t.Errorf("%s: %v", tc.name, got)
		}
		one(t, got, `profile="`+tc.profile+`"`, `reason="`+tc.reason+`"`)
		line := log.String()
		if strings.Count(line, "\n") != 1 || !strings.Contains(line, `"remote":"127.0.0.1:`) || !strings.Contains(line, `"offered":[`) || !strings.Contains(line, tc.reason) {
			t.Errorf("%s: log %q", tc.name, line)
		}
	}
}

// The other refusal: a strict link that settled on a suite the policy does
// not allow.
func TestARefusedSuiteIsCounted(t *testing.T) {
	pqtls.ResetRefusalLimit()
	log := capture(t)
	cfg := pqtls.ApplyStrict(&tls.Config{})
	cs := tls.ConnectionState{Version: tls.VersionTLS13, CipherSuite: tls.TLS_AES_128_GCM_SHA256, CurveID: tls.SecP384r1MLKEM1024}
	got := grew(t, "unheaded_tls_refused_total", func() {
		if cfg.VerifyConnection(cs) == nil {
			t.Fatal("AES-128 on a strict link was accepted")
		}
	})
	one(t, got, `profile="strict"`, `reason="suite"`)
	if !strings.Contains(log.String(), "TLS_AES_128_GCM_SHA256") {
		t.Errorf("log %q", log.String())
	}
}

func TestAFloodOfRefusalsLogsFiveLines(t *testing.T) {
	pqtls.ResetRefusalLimit()
	log := capture(t)
	now := time.Now()
	clock := func() time.Time { return now }
	flood := func(host string, n int) {
		for i := range n {
			pqtls.Refused(pqtls.Refusal{Profile: "browser", Reason: pqtls.ReasonGroup, Remote: &net.TCPAddr{IP: net.ParseIP(host), Port: 1000 + i}}, clock)
		}
	}
	dropped := grew(t, "unheaded_tls_refused_log_dropped_total", func() {
		counted := grew(t, "unheaded_tls_refused_total", func() { flood("192.0.2.1", 1000) })
		for _, v := range counted {
			if v != 1000 {
				t.Errorf("counted %v of 1000", v)
			}
		}
	})
	if n := strings.Count(log.String(), "\n"); n != 5 {
		t.Errorf("%d log lines for 1000 refusals in a second, want 5", n)
	}
	for _, v := range dropped {
		if v != 995 {
			t.Errorf("dropped %v, want 995", v)
		}
	}
	// Another address still has its own five, and the next second starts over.
	flood("192.0.2.2", 10)
	now = now.Add(time.Second)
	flood("192.0.2.1", 10)
	if n := strings.Count(log.String(), "\n"); n != 15 {
		t.Errorf("%d lines in all, want 15", n)
	}
	// A flood from very many addresses is bounded too.
	before := strings.Count(log.String(), "\n")
	now = now.Add(time.Second)
	for i := range 5000 {
		flood(fmt.Sprintf("10.0.%d.%d", i/250, i%250), 1)
	}
	if n := strings.Count(log.String(), "\n") - before; n > pqtls.MaxRefusalAddrs {
		t.Errorf("%d lines from 5000 addresses in a second", n)
	}
}

// Whatever ids a peer sends, the labels come from fixed lists.
func TestObserverLabelsAreBounded(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	seen := map[string]map[string]bool{"version": {}, "group": {}, "suite": {}, "cert_alg": {}}
	for range 20000 {
		seen["version"][pqtls.VersionLabel(uint16(r.Uint32()))] = true
		seen["group"][pqtls.GroupLabel(tls.CurveID(r.Uint32()))] = true
		seen["suite"][pqtls.SuiteLabel(uint16(r.Uint32()))] = true
		seen["cert_alg"][pqtls.CertLabel(strconv.Itoa(int(r.Uint32())))] = true
	}
	for id := range 0x10000 {
		seen["version"][pqtls.VersionLabel(uint16(id))] = true
		seen["group"][pqtls.GroupLabel(tls.CurveID(id))] = true
		seen["suite"][pqtls.SuiteLabel(uint16(id))] = true
	}
	for label, values := range seen {
		for v := range values {
			if !slices.Contains(pqtls.LabelValues[label], v) {
				t.Errorf("%s=%q is not in the fixed list", label, v)
			}
		}
		if len(pqtls.LabelValues[label]) > 40 {
			t.Errorf("%s has %d values", label, len(pqtls.LabelValues[label]))
		}
	}
	if pqtls.GroupLabel(0xfafa) != "other" || pqtls.SuiteLabel(0xfafa) != "other" || pqtls.VersionLabel(0x0300) != "other" || pqtls.CertLabel("DSA") != "other" {
		t.Error("an unknown id has a label of its own")
	}
	if pqtls.VersionLabel(tls.VersionTLS13) != "1.3" || pqtls.GroupLabel(pqtls.MLKEM1024) != "MLKEM1024" || pqtls.GroupLabel(0) != "none" || pqtls.CertLabel("ML-DSA-87") != "ML-DSA-87" {
		t.Error("a known id lost its name")
	}
}

// The observer has no say: if it panics the handshake completes, and the
// panic is counted.
func TestAPanickingObserverChangesNothing(t *testing.T) {
	cert := pqtest.SelfSigned(t)
	defer pqtls.SwapCountHandshake(func(string, string, tls.ConnectionState, string) { panic("observer") })()
	got := grew(t, "unheaded_tls_observer_errors_total", func() {
		if _, err := pqtest.Handshake(t, pqtls.ApplyStrict(serverCfg(cert)), pqtls.ApplyStrict(clientCfg(cert))); err != nil {
			t.Fatalf("the observer broke a handshake: %v", err)
		}
	})
	for k, v := range got {
		if v != 2 {
			t.Errorf("%s grew by %v, want 2", k, v)
		}
	}
	if len(got) != 1 {
		t.Errorf("observer errors: %v", got)
	}
}

// A certificate's end is a gauge as soon as it is loaded, the earliest one
// when several share a label set, and a replaced one leaves nothing behind.
func TestCertificateExpiryGauges(t *testing.T) {
	ca, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	issue := func(d time.Duration) *pqtls.ServiceCert {
		c, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "svc", TTL: d})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	long, short := issue(48*time.Hour), issue(24*time.Hour)
	value := func() float64 {
		for k, v := range series(t, "unheaded_tls_cert_not_after_seconds") {
			if strings.Contains(k, `role="server"`) && strings.Contains(k, `kind="leaf"`) && strings.Contains(k, `cert_alg="ECDSA-P384"`) {
				return v
			}
		}
		return 0
	}
	defer pqtls.ResetCerts()
	pqtls.ResetCerts()
	pqtls.NoteCertificates("server", "leaf", "a", long.CertPEM)
	want := func(d time.Duration) float64 { return float64(time.Now().Add(d).Unix()) }
	near := func(a, b float64) bool { return a-b < 120 && b-a < 120 }
	if v := value(); !near(v, want(48*time.Hour)) {
		t.Errorf("not_after %v", v)
	}
	pqtls.NoteCertificates("server", "leaf", "b", short.CertPEM)
	if v := value(); !near(v, want(24*time.Hour)) {
		t.Errorf("the earlier of two: %v", v)
	}
	pqtls.NoteCertificates("server", "leaf", "b", long.CertPEM) // reissued
	if v := value(); !near(v, want(48*time.Hour)) {
		t.Errorf("after the short one was replaced: %v", v)
	}
	pqtls.NoteCertificates("server", "leaf", "a")
	pqtls.NoteCertificates("server", "leaf", "b")
	if v := value(); v != 0 {
		t.Errorf("a series outlived its certificates: %v", v)
	}
	// Not PEM, a role outside the list: nothing, and no panic.
	pqtls.NoteCertificates("server", "leaf", "c", []byte("not pem"))
	pqtls.NoteCertificates("attacker", "leaf", "c", long.CertPEM)
	for k := range series(t, "unheaded_tls_cert_not_after_seconds") {
		if strings.Contains(k, "attacker") {
			t.Errorf("series %s", k)
		}
	}
}

func TestListenersNoteTheirCertificate(t *testing.T) {
	defer pqtls.ResetCerts()
	pqtls.ResetCerts()
	cert := pqtest.SelfSigned(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := pqtls.NewListener(ln, pqtls.ApplyBrowser(serverCfg(cert)))
	defer func() { _ = l.Close() }()
	if got := series(t, "unheaded_tls_cert_not_after_seconds"); len(got) != 1 {
		t.Errorf("a listener's certificate: %v", got)
	}
}

func TestPolicyAndReorderGauges(t *testing.T) {
	pqtls.ObserveProcess()
	if got := series(t, "unheaded_tls_suite_reorder_active"); len(got) != 1 || got["unheaded_tls_suite_reorder_active"] != 1 {
		t.Errorf("reorder gauge: %v", got)
	}
	got := series(t, "unheaded_crypto_policy_info")
	if len(got) != 1 {
		t.Fatalf("policy info: %v", got)
	}
	for k, v := range got {
		if v != 1 || !strings.Contains(k, `profile="cnsa2"`) || !strings.Contains(k, `version="1"`) || !strings.Contains(k, `source="embedded"`) {
			t.Errorf("%s = %v", k, v)
		}
	}
}

// withChangedPolicy runs under a changed copy of the shipped policy.
func withChangedPolicy(t *testing.T, change func(*cryptopolicy.Policy)) (restore func()) {
	t.Helper()
	p := cryptopolicy.Default()
	change(p)
	pqtls.ObserveProcess() // once a process: not under this policy
	return pqtls.SwapPolicy(p)
}

func BenchmarkHandshake(b *testing.B) {
	cert := pqtest.SelfSigned(b)
	run := func(b *testing.B) {
		srv, cli := pqtls.ApplyStrict(serverCfg(cert)), pqtls.ApplyStrict(clientCfg(cert))
		b.ReportAllocs()
		for b.Loop() {
			if _, err := pqtest.Handshake(b, srv, cli); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.Run("observed", run)
	b.Run("unobserved", func(b *testing.B) {
		defer pqtls.SwapCountHandshake(func(string, string, tls.ConnectionState, string) {})()
		run(b)
	})
	b.Run("observer_alone", func(b *testing.B) {
		cs := tls.ConnectionState{Version: tls.VersionTLS13, CipherSuite: tls.TLS_AES_256_GCM_SHA384, CurveID: tls.SecP384r1MLKEM1024}
		for b.Loop() {
			pqtls.CountHandshake("server", "strict", cs, "ECDSA-P384")
		}
	})
}

// The server's certificate is judged as it was served, also when the config
// picks it at the handshake, and a client's is judged too.
func TestTheServedCertificateIsJudged(t *testing.T) {
	weak := p256(t)
	if pqtls.CertAlg(weak.Leaf) != "ECDSA-P256" {
		t.Fatal("the weak certificate is not P-256")
	}
	shake := func(srv, cli *tls.Config) map[string]float64 {
		return grew(t, "unheaded_tls_handshakes_total", func() {
			if _, err := pqtest.Handshake(t, srv, cli); err != nil {
				t.Fatal(err)
			}
		})
	}
	picked := pqtls.ApplyStrict(&tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &weak, nil }})
	got := shake(picked, pqtls.ApplyStrict(clientCfg(weak)))
	one(t, got, `role="server"`, `cert_alg="ECDSA-P256"`, `verdict="below_policy"`)

	srv, cli := pqtls.ApplyStrict(serverCfg(strictCert(t))), pqtls.ApplyStrict(&tls.Config{InsecureSkipVerify: true})
	srv.ClientAuth = tls.RequireAnyClientCert
	cli.Certificates = []tls.Certificate{weak}
	got = shake(srv, cli)
	one(t, got, `role="server"`, `cert_alg="ECDSA-P384"`, `verdict="below_policy"`)
	cli.Certificates = []tls.Certificate{strictCert(t)}
	got = shake(srv, cli)
	one(t, got, `role="server"`, `cert_alg="ECDSA-P384"`, `verdict="ok"`)
}

func certOn(t *testing.T, curve elliptic.Curve) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, crand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"localhost"}, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(crand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func p256(t *testing.T) tls.Certificate       { return certOn(t, elliptic.P256()) }
func strictCert(t *testing.T) tls.Certificate { return certOn(t, elliptic.P384()) }

// gRPC makes its own TLS listener: what it refuses and the certificate it
// serves reach the metrics only through ServerTLSConfigToCredentials, where
// Wotan's, the main strict listener, come from.
func TestGRPCCredentialsAreObserved(t *testing.T) {
	defer pqtls.ResetCerts()
	pqtls.ResetCerts()
	pqtls.ResetRefusalLimit()
	capture(t)
	cert := strictCert(t)
	creds := pqtls.ServerTLSConfigToCredentials(pqtls.ApplyStrict(serverCfg(cert)))
	if got := series(t, "unheaded_tls_cert_not_after_seconds"); len(got) != 1 {
		t.Errorf("the gRPC server's certificate: %v", got)
	}
	dial := func(cli *tls.Config) error {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		done := make(chan struct{})
		go func() {
			defer close(done)
			if c, err := ln.Accept(); err == nil {
				if tc, _, err := creds.ServerHandshake(c); err == nil {
					_ = tc.Close()
				}
				_ = c.Close()
			}
		}()
		cli.NextProtos = []string{"h2"}
		c, err := tls.Dial("tcp", ln.Addr().String(), cli)
		if err == nil {
			_ = c.Close()
		}
		<-done
		return err
	}
	classical := clientCfg(cert)
	classical.CurvePreferences = []tls.CurveID{tls.X25519}
	got := grew(t, "unheaded_tls_refused_total", func() {
		if dial(classical) == nil {
			t.Error("a classical client was served")
		}
	})
	one(t, got, `profile="strict"`, `reason="no_allowed_group"`)
	got = grew(t, "unheaded_tls_handshakes_total", func() {
		if err := dial(pqtls.ApplyStrict(clientCfg(cert))); err != nil {
			t.Error(err)
		}
	})
	one(t, got, `role="server"`, `profile="strict"`, `verdict="ok"`)
}

// A caller's GetConfigForClient may answer with a config that has no profile:
// the listener's rules still hold for it, and it is counted.
func TestACallersConfigIsHeldToTheListenersProfile(t *testing.T) {
	cert := strictCert(t)
	bare := &tls.Config{Certificates: []tls.Certificate{cert}}
	cfg := pqtls.ApplyBrowser(serverCfg(cert))
	cfg.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return bare, nil }
	classical := clientCfg(cert)
	classical.CurvePreferences = []tls.CurveID{tls.X25519}
	pqtls.ResetRefusalLimit()
	capture(t)
	refuseOnce(t, cfg, classical, false)
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := pqtls.NewListener(inner, cfg)
	defer func() { _ = ln.Close() }()
	done := make(chan struct{})
	got := grew(t, "unheaded_tls_handshakes_total", func() {
		go func() {
			defer close(done)
			if c, err := ln.Accept(); err == nil {
				_ = c.(*tls.Conn).Handshake()
				_ = c.Close()
			}
		}()
		c, err := tls.Dial("tcp", inner.Addr().String(), clientCfg(cert))
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		<-done
	})
	one(t, got, `role="server"`, `profile="browser"`)
	if bare.CurvePreferences != nil || bare.VerifyConnection != nil {
		t.Error("the caller's own config was changed")
	}
}

// The reorder gauge says nothing until it has been measured: 0 before that
// would be an alarm in a process that has not spoken TLS. A process of its
// own, since the others here have.
func TestReorderGaugeWaitsForItsMeasurement(t *testing.T) {
	if os.Getenv("OBSERVE_FRESH_PROCESS") != "" {
		if got := series(t, "unheaded_tls_suite_reorder_active"); len(got) != 0 {
			t.Fatalf("before any TLS: %v", got)
		}
		pqtls.ObserveProcess()
		if got := series(t, "unheaded_tls_suite_reorder_active"); len(got) != 1 {
			t.Fatalf("after: %v", got)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestReorderGaugeWaitsForItsMeasurement$")
	cmd.Env = append(os.Environ(), "OBSERVE_FRESH_PROCESS=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// An exception for a suite on strict links ends on its date.
func TestAnExpiredSuiteExceptionIsOver(t *testing.T) {
	cs := tls.ConnectionState{Version: tls.VersionTLS13, CipherSuite: tls.TLS_AES_128_GCM_SHA256, CurveID: tls.SecP384r1MLKEM1024}
	for days, allowed := range map[int]bool{1: true, -2: false} {
		at := time.Now().UTC().AddDate(0, 0, days)
		restore := withChangedPolicy(t, func(p *cryptopolicy.Policy) {
			p.Exceptions = []cryptopolicy.Exception{{What: "TLS_AES_128_GCM_SHA256", Link: "strict", Until: cryptopolicy.Date{Year: at.Year(), Month: at.Month(), Day: at.Day()}, Reason: "rollout"}}
		})
		pqtls.ResetRefusalLimit()
		capture(t)
		if err := pqtls.ApplyStrict(&tls.Config{}).VerifyConnection(cs); (err == nil) != allowed {
			t.Errorf("an exception ending in %d days: %v", days, err)
		}
		restore()
	}
}

// twice connects two times to srv, the second resuming the first's session,
// and returns the handshake series that grew.
func twice(t *testing.T, srv *tls.Config, trust tls.Certificate) (got map[string]float64, resumed bool) {
	t.Helper()
	cli := clientCfg(trust)
	cli.ClientSessionCache = tls.NewLRUClientSessionCache(1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := pqtls.NewListener(ln, srv)
	defer func() { _ = l.Close() }()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("x")) // after it the client has the ticket
			_ = c.Close()
		}
	}()
	got = grew(t, "unheaded_tls_handshakes_total", func() {
		for range 2 {
			c, err := tls.Dial("tcp", ln.Addr().String(), cli)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(c)
			resumed = c.ConnectionState().DidResume
			_ = c.Close()
		}
	})
	return got, resumed
}

// A resumed session shows no certificate; it is still judged by the server's.
func TestAResumedSessionIsJudged(t *testing.T) {
	weak := p256(t)
	got, resumed := twice(t, pqtls.ApplyBrowser(serverCfg(weak)), weak)
	if !resumed {
		t.Fatal("the second connection was not resumed: this test shows nothing")
	}
	if len(got) != 1 {
		t.Fatalf("two connections of one kind: %v", got)
	}
	for k, v := range got {
		if v != 2 || !strings.Contains(k, `cert_alg="ECDSA-P256"`) || !strings.Contains(k, `verdict="below_policy"`) {
			t.Errorf("%s grew by %v", k, v)
		}
	}
}

// What a caller's GetConfigForClient returns can be stricter than the
// listener, and never looser.
func TestACallersConfigIsNeverLoosened(t *testing.T) {
	cert := strictCert(t)
	only768 := clientCfg(cert)
	only768.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
	classical := func(c *tls.Config) *tls.Config { c.CurvePreferences = []tls.CurveID{tls.X25519}; return c }
	for name, tc := range map[string]struct {
		listener, returned *tls.Config
	}{
		"strict from a browser listener":           {pqtls.ApplyBrowser(serverCfg(cert)), pqtls.ApplyStrict(serverCfg(cert))},
		"browser from a strict listener":           {pqtls.ApplyStrict(serverCfg(cert)), pqtls.ApplyBrowser(serverCfg(cert))},
		"no profile from a strict listener":        {pqtls.ApplyStrict(serverCfg(cert)), serverCfg(cert)},
		"a classical list from a strict listener":  {pqtls.ApplyStrict(serverCfg(cert)), classical(serverCfg(cert))},
		"a classical list from a browser listener": {pqtls.ApplyBrowser(serverCfg(cert)), classical(serverCfg(cert))},
	} {
		t.Run(name, func(t *testing.T) {
			tc.listener.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return tc.returned, nil }
			pqtls.ResetRefusalLimit()
			capture(t)
			refuseOnce(t, tc.listener, only768, false)
			refuseOnce(t, tc.listener, classical(clientCfg(cert)), false)
		})
	}
}

// A resumed session of a server that picks its certificate at the handshake
// is judged by the last one it presented.
func TestAResumedSessionOfAPickedCertificate(t *testing.T) {
	weak := p256(t)
	srv := pqtls.ApplyBrowser(&tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &weak, nil }})
	got, resumed := twice(t, srv, weak)
	if !resumed || len(got) != 1 {
		t.Fatalf("resumed %v: %v", resumed, got)
	}
	for k := range got {
		if !strings.Contains(k, `cert_alg="ECDSA-P256"`) || !strings.Contains(k, `verdict="below_policy"`) {
			t.Error(k)
		}
	}
}

// Of several certificates in a config, a resumed session is judged by the
// weakest: which one it was made with is not known.
func TestTheWeakestOfSeveralCertificates(t *testing.T) {
	weak, good := p256(t), strictCert(t)
	for _, order := range [][]tls.Certificate{{weak, good}, {good, weak}} {
		if alg := pqtls.OwnCertAlg(&tls.Config{Certificates: order}); alg != "ECDSA-P256" {
			t.Errorf("%s", alg)
		}
	}
	if alg := pqtls.OwnCertAlg(&tls.Config{Certificates: []tls.Certificate{good}}); alg != "ECDSA-P384" {
		t.Errorf("one good certificate: %s", alg)
	}
}

// A returned config without groups gets the listener's, also where those were
// narrowed by hand.
func TestACallersConfigGetsTheListenersGroups(t *testing.T) {
	cert := strictCert(t)
	srv := pqtls.ApplyBrowser(serverCfg(cert))
	srv.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
	srv.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return serverCfg(cert), nil }
	only1024 := clientCfg(cert)
	only1024.CurvePreferences = []tls.CurveID{tls.SecP384r1MLKEM1024}
	pqtls.ResetRefusalLimit()
	capture(t)
	refuseOnce(t, srv, only1024, false)
}

// A refusal because the returned config and the listener have no group in
// common is counted like any other.
func TestARefusedCallersConfigIsCounted(t *testing.T) {
	cert := strictCert(t)
	returned := serverCfg(cert)
	returned.CurvePreferences = []tls.CurveID{tls.X25519}
	srv := pqtls.ApplyStrict(serverCfg(cert))
	srv.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return returned, nil }
	pqtls.ResetRefusalLimit()
	capture(t)
	var seen []pqtls.Refusal
	t.Cleanup(pqtls.OnRefusal(func(r pqtls.Refusal) { seen = append(seen, r) }))
	refuseOnce(t, srv, clientCfg(cert), false)
	if len(seen) != 1 {
		t.Errorf("%d refusals reported: %v", len(seen), seen)
	}
}

// When the exception for the only group of a config is over, nobody is served
// by it: not through the listener's own config, whose list would be left
// empty (Go's default one), and not through a returned one.
func TestNobodyIsServedAfterTheLastGroupsExceptionEnds(t *testing.T) {
	cert := strictCert(t)
	only := func(g ...tls.CurveID) *tls.Config { c := clientCfg(cert); c.CurvePreferences = g; return c }
	old := func() *tls.Config {
		c := pqtls.ApplyBrowser(serverCfg(cert))
		c.CurvePreferences = []tls.CurveID{tls.X25519}
		return c
	}
	// The returned config's groups are kept only where the listener has them,
	// and this listener has X25519 beside its own.
	returning := pqtls.ApplyBrowser(serverCfg(cert))
	returning.CurvePreferences = append(returning.CurvePreferences, tls.X25519)
	returning.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) { return old(), nil }

	for name, srv := range map[string]*tls.Config{"the listener's own config": old(), "a returned config": returning} {
		for client, cli := range map[string]*tls.Config{
			"X25519": only(tls.X25519), "P-256": only(tls.CurveP256), "X25519MLKEM768": only(tls.X25519MLKEM768), "the 1024 hybrid": only(tls.SecP384r1MLKEM1024),
		} {
			t.Run(name+", "+client, func(t *testing.T) {
				pqtls.ResetRefusalLimit()
				capture(t)
				refused := 0
				t.Cleanup(pqtls.OnRefusal(func(pqtls.Refusal) { refused++ }))
				refuseOnce(t, srv, cli, false)
				if refused != 1 {
					t.Errorf("%d refusals reported", refused)
				}
			})
		}
	}
}

// The certificate a resumed session is judged by is the last one presented,
// not the first: after a certificate was replaced, the new one counts.
func TestAResumedSessionIsJudgedByTheLastCertificate(t *testing.T) {
	weak, good := p256(t), strictCert(t)
	served := &good
	srv := pqtls.ApplyBrowser(&tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return served, nil }})
	if _, err := pqtest.Handshake(t, srv, clientCfg(good)); err != nil {
		t.Fatal(err)
	}
	served = &weak
	got, resumed := twice(t, srv, weak)
	if !resumed || len(got) != 1 {
		t.Fatalf("resumed %v: %v", resumed, got)
	}
	for k := range got {
		if !strings.Contains(k, `cert_alg="ECDSA-P256"`) {
			t.Error(k)
		}
	}
}
