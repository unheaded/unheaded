// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"unheaded/pkg/metrics"
	pqtls "unheaded/pkg/tls"
)

func TestParseClientCertMode(t *testing.T) {
	for v, want := range map[string]pqtls.ClientCertMode{"": pqtls.CertRequire, "true": pqtls.CertRequire, " true ": pqtls.CertRequire, "ask": pqtls.CertAsk, "false": pqtls.CertOff} {
		if got, err := pqtls.ParseClientCertMode(v); err != nil || got != want {
			t.Errorf("%q: %q, %v, want %q", v, got, err, want)
		}
	}
	for _, v := range []string{"no", "0", "False", "off", "require", "aks", "true,ask"} {
		if _, err := pqtls.ParseClientCertMode(v); err == nil || !strings.Contains(err.Error(), pqtls.EnvMTLS) {
			t.Errorf("%q: %v, want an error naming %s", v, err, pqtls.EnvMTLS)
		}
	}
	devPKI(t)
	for k, v := range map[string]string{pqtls.EnvMTLS: "yes", pqtls.EnvClientNames: "a*b"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := pqtls.ConfigureServer(&http.Server{ReadHeaderTimeout: time.Second}); err == nil || !strings.Contains(err.Error(), k) {
				t.Errorf("the start: %v, want an error naming %s", err, k)
			}
		})
	}
}

// callers are the certificates the table below shows.
type callers struct {
	pool                                               *x509.CertPool
	good, unnamed, foreign, unrelated, serverOnly, old tls.Certificate
}

func pair(t *testing.T, sc *pqtls.ServiceCert, err error) tls.Certificate {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	c, err := tls.X509KeyPair(sc.CertPEM, sc.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// makeCallers writes a deployment's files, names them in the environment and
// returns callers of all kinds.
func makeCallers(t *testing.T) callers {
	t.Helper()
	ca, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	other, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	issue := func(ca *pqtls.CA, name string) tls.Certificate {
		sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: name, TTL: time.Hour})
		return pair(t, sc, err)
	}
	dir := t.TempDir()
	own, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "svc", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"ca.pem": ca.CertPEM(), "svc.pem": own.CertPEM, "svc-key.pem": own.KeyPEM} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{pqtls.EnvEnabled: "true", pqtls.EnvCACert: "ca.pem", pqtls.EnvCert: "svc.pem", pqtls.EnvKeyFile: "svc-key.pem"} {
		if v != "true" {
			v = filepath.Join(dir, v)
		}
		t.Setenv(k, v)
	}
	for _, k := range []string{pqtls.EnvMTLS, pqtls.EnvClientNames, pqtls.EnvProfile, pqtls.EnvClientCert, pqtls.EnvClientKeyFile} {
		t.Setenv(k, "")
	}
	return callers{
		unrelated: leafWith(t, nil, "a-person", []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, time.Now().Add(time.Hour)),
		pool:      ca.CertPool(), good: issue(ca, "prober"), unnamed: issue(ca, "somebody"), foreign: issue(other, "prober"),
		serverOnly: leafWith(t, ca, "prober", []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, time.Now().Add(time.Hour)),
		old:        leafWith(t, ca, "prober", []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, time.Now().Add(-time.Minute)),
	}
}

// forced shows c whatever CAs the server says it takes, as curl --cert does.
func forced(c tls.Certificate) func(*tls.Config) {
	return func(cfg *tls.Config) {
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &c, nil }
	}
}

// serveMode starts a service or a front from the environment. Its handler
// answers what the rule says of the request.
func serveMode(t *testing.T, front bool) string {
	t.Helper()
	rule, err := pqtls.ClientCertsFromEnv(pqtls.ProgramName())
	if err != nil {
		t.Fatal(err)
	}
	wrap := pqtls.MaybeWrapServer
	if front {
		wrap = pqtls.MaybeWrapFront
	}
	srv, on, err := wrap("127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rule.Verify(r.TLS) == nil {
			_, _ = io.WriteString(w, "cert")
			return
		}
		_, _ = io.WriteString(w, "nobody")
	}))
	if err != nil || !on {
		t.Fatal(on, err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = pqtls.Serve(srv, ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "https://" + ln.Addr().String() + "/"
}

func ask(url string, pool *x509.CertPool, set func(*tls.Config)) string {
	cfg := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}
	if set != nil {
		set(cfg)
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, ForceAttemptHTTP2: true}}
	defer client.CloseIdleConnections()
	resp, err := client.Get(url)
	if err != nil {
		return "refused"
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func certCount(result string) float64 {
	return seriesValue("unheaded_tls_client_cert_total", map[string]string{"service": pqtls.ProgramName(), "result": result})
}

func seriesValue(name string, labels map[string]string) float64 {
	var b strings.Builder
	if err := metrics.DefaultRegistry.Gather(&b); err != nil {
		return -1
	}
next:
	for _, line := range strings.Split(b.String(), "\n") {
		if !strings.HasPrefix(line, name+"{") {
			continue
		}
		for k, v := range labels {
			if !strings.Contains(line, k+`="`+v+`"`) {
				continue next
			}
		}
		f, err := strconv.ParseFloat(line[strings.LastIndexByte(line, ' ')+1:], 64)
		if err != nil {
			return -1
		}
		return f
	}
	return 0
}

// The whole table (Step 136): who gets what from a service and from a front in
// each mode, what is counted, and what the line says.
func TestClientCertTable(t *testing.T) {
	c := makeCallers(t)
	t.Setenv(pqtls.EnvClientNames, "prober")
	var lines lockedBuffer
	defer pqtls.SwapRefusalLog(zerolog.New(&lines))()
	shows := map[string]func(*tls.Config){
		"none": nil, "good": forced(c.good), "name": forced(c.unnamed), "foreign": forced(c.foreign), "server-only": forced(c.serverOnly), "ended": forced(c.old), "unrelated": forced(c.unrelated),
		// A client that chooses by the CAs the server names, as browsers do.
		"unrelated, unasked": func(cfg *tls.Config) { cfg.Certificates = []tls.Certificate{c.unrelated} },
	}
	counted := map[string]string{"none": "none", "good": "shown", "name": "refused_name", "foreign": "refused_chain", "server-only": "refused_chain", "ended": "refused_chain", "unrelated": "refused_chain", "unrelated, unasked": "none"}
	for _, mode := range []string{"", "ask", "false"} {
		for _, front := range []bool{false, true} {
			t.Setenv(pqtls.EnvMTLS, mode)
			url := serveMode(t, front)
			for who, set := range shows {
				want, result := "nobody", counted[who]
				switch {
				case mode == "false":
					result = ""
				case who == "good":
					want = "cert"
				case mode == "" && !front:
					want = "refused"
				}
				pqtls.ResetRefusalLimit()
				lines.Reset()
				before := certCount(result)
				if got := ask(url, c.pool, set); got != want {
					t.Errorf("mode %q, front %v, %s: %s, want %s", mode, front, who, got, want)
				}
				if result == "" {
					continue
				}
				waitFor(t, func() bool { return certCount(result) == before+1 }, "mode %q, front %v, %s: %s counted", mode, front, who, result)
				if result == "shown" || result == "none" && front {
					continue
				}
				waitFor(t, func() bool { return strings.Contains(lines.String(), `"result":"`+result+`"`) }, "mode %q, front %v, %s: a line", mode, front, who)
				line := lines.String()
				if !strings.Contains(line, `"remote":"127.0.0.1:`) || strings.Contains(line, "BEGIN") {
					t.Errorf("%s: %s", who, line)
				}
				if name := map[string]string{"name": "somebody", "foreign": "prober"}[who]; name != "" && !strings.Contains(line, `"`+name+`"`) {
					t.Errorf("%s: the line does not name it: %s", who, line)
				}
			}
			for m, v := range map[string]float64{"require": 0, "ask": 0, "off": 0} {
				if m == map[string]string{"": "require", "ask": "ask", "false": "off"}[mode] {
					v = 1
				}
				if got := seriesValue("unheaded_tls_mtls_mode", map[string]string{"service": pqtls.ProgramName(), "mode": m}); got != v {
					t.Errorf("mode %q: the series of %s is %v", mode, m, got)
				}
			}
		}
	}
}

// Unset, every certificate the CA signed is taken, one without a DNS name too;
// with names set such a one is refused.
func TestCertWithoutADNSName(t *testing.T) {
	c := makeCallers(t)
	ca, err := pqtls.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	bare := leafWith(t, ca, "", []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, time.Now().Add(time.Hour))
	both := append([]byte{}, ca.CertPEM()...)
	own, err := os.ReadFile(os.Getenv(pqtls.EnvCACert))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv(pqtls.EnvCACert), append(both, own...), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ask(serveMode(t, false), c.pool, forced(bare)); got != "cert" {
		t.Errorf("no names set: %s", got)
	}
	t.Setenv(pqtls.EnvClientNames, "*.example.com")
	if got := ask(serveMode(t, false), c.pool, forced(bare)); got != "refused" {
		t.Errorf("names set: %s", got)
	}
}

// A resumed session does not carry an old answer: the names are asked again.
func TestResumedSessionIsJudgedAgain(t *testing.T) {
	c := makeCallers(t)
	for _, front := range []bool{false, true} {
		url := serveMode(t, front)
		cache := tls.NewLRUClientSessionCache(8)
		client := func() *http.Client {
			cfg := &tls.Config{RootCAs: c.pool, MinVersion: tls.VersionTLS13, ClientSessionCache: cache, Certificates: []tls.Certificate{c.good}}
			return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}}
		}
		resumed := false
		for range 4 {
			resp, err := client().Get(url)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if string(b) != "cert" {
				t.Fatalf("front %v, resumed %v: %s", front, resp.TLS.DidResume, b)
			}
			resumed = resumed || resp.TLS.DidResume
		}
		if !resumed {
			t.Errorf("front %v: no session was resumed, so nothing was shown", front)
		}
	}
	// The rule itself, asked about a connection made before it changed.
	cs := &tls.ConnectionState{DidResume: true, PeerCertificates: []*x509.Certificate{mustLeaf(t, c.good)}}
	t.Setenv(pqtls.EnvClientNames, "somebody-else")
	rule, err := pqtls.ClientCertsFromEnv("x")
	if err != nil {
		t.Fatal(err)
	}
	if rule.Verify(cs) == nil {
		t.Error("a name no longer allowed still passes")
	}
	if (&pqtls.ClientCerts{}).Verify(cs) == nil || (*pqtls.ClientCerts)(nil).Verify(cs) == nil {
		t.Error("a rule nobody made accepts a certificate")
	}
	if (*pqtls.ClientCerts)(nil).Mode() != pqtls.CertRequire {
		t.Error("a rule nobody made does not require")
	}
}

func TestGRPCListenerJudgesTheSame(t *testing.T) {
	c := makeCallers(t)
	t.Setenv(pqtls.EnvClientNames, "prober")
	cfg, err := pqtls.LoadServiceTLSConfig().ServerTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(pqtls.ServerTLSConfigToCredentials(cfg)))
	healthpb.RegisterHealthServer(srv, health.NewServer())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Stop()
	for who, cse := range map[string]struct {
		set    func(*tls.Config)
		ok     bool
		result string
	}{"none": {nil, false, "none"}, "good": {forced(c.good), true, "shown"}, "name": {forced(c.unnamed), false, "refused_name"}, "foreign": {forced(c.foreign), false, "refused_chain"}} {
		cc := &tls.Config{RootCAs: c.pool, MinVersion: tls.VersionTLS13}
		if cse.set != nil {
			cse.set(cc)
		}
		before := certCount(cse.result)
		conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(cc)))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
		cancel()
		_ = conn.Close()
		if (err == nil) != cse.ok {
			t.Errorf("%s: %v", who, err)
		}
		waitFor(t, func() bool { return certCount(cse.result) > before }, "%s: %s counted", who, cse.result)
	}
}

// The outbound transport shows its certificate to the deployment's servers and
// to no public one.
func TestClientCertIsShownOnlyToTheDeployment(t *testing.T) {
	c := makeCallers(t)
	url := serveMode(t, true)
	tr, err := pqtls.TransportTrustingDeploymentCA()
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "cert" {
		t.Errorf("to our own server: %s", b)
	}
	get := tr.TLSClientConfig.GetClientCertificate
	for name, cas := range map[string][][]byte{"a server that names no CA": nil, "another CA": {mustLeaf(t, c.unrelated).RawIssuer}} {
		got, err := get(&tls.CertificateRequestInfo{AcceptableCAs: cas, Version: tls.VersionTLS13, SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256}})
		if err != nil || len(got.Certificate) != 0 {
			t.Errorf("%s was shown a certificate (%v)", name, err)
		}
	}
	// A pair of its own as a client, and half a pair.
	t.Setenv(pqtls.EnvClientCert, os.Getenv(pqtls.EnvCert))
	if _, err := pqtls.ClientFromEnv(0); err == nil || !strings.Contains(err.Error(), pqtls.EnvClientKeyFile) {
		t.Errorf("half a pair: %v", err)
	}
	t.Setenv(pqtls.EnvClientKeyFile, os.Getenv(pqtls.EnvKeyFile))
	t.Setenv(pqtls.EnvCert, "")
	t.Setenv(pqtls.EnvKeyFile, "")
	if pqtls.ServesTLS() {
		t.Error("a client certificate made the program a TLS server")
	}
	cl, err := pqtls.ClientFromEnv(0)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err = cl.Get(url); err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "cert" {
		t.Errorf("with a client pair of its own: %s", b)
	}
}

func waitFor(t *testing.T, ok func() bool, what string, args ...any) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("not seen: "+what, args...)
			return
		}
	}
}

func mustLeaf(t *testing.T, c tls.Certificate) *x509.Certificate {
	t.Helper()
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

// leafWith is a certificate as IssueCert makes none: with these key usages,
// this end, and no DNS name when name is "". A nil ca is one of somebody else's,
// with a name of its own.
func leafWith(t *testing.T, ca *pqtls.CA, name string, use []x509.ExtKeyUsage, end time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(end.UnixNano()), Subject: pkix.Name{CommonName: "leaf"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: end,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: use}
	if name != "" {
		leaf.DNSNames = []string{name}
	}
	var parent *x509.Certificate
	var signer any
	if ca != nil {
		parent = ca.Certificate()
		if signer, err = pqtls.ParseKeyPEM(ca.KeyPEM()); err != nil {
			t.Fatal(err)
		}
	} else {
		signer = key
		parent = &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Somebody's bank"}, NotBefore: leaf.NotBefore, NotAfter: end, IsCA: true, BasicConstraintsValid: true}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, parent, key.Public(), signer)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// lockedBuffer is a log two goroutines may use.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuffer) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}
