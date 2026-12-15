// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package e2e

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/cryptopolicy"
	"unheaded/pkg/metrics"
	pqtls "unheaded/pkg/tls"
)

// S-CNSA-NOW Step 65 (ADR-159): the links of a deployment, in one process,
// on certificates made as cert-gen makes them, each held against the
// shipped crypto policy: TLS version, key-exchange group, cipher suite and
// certificate algorithm. The services themselves are main packages; this
// uses the same pkg/tls entry points they do (ConfigureServer and Serve for
// an HTTP listener, ClientFromEnv for a first-party client, ApplyStrict
// for Wotan's gRPC listener).

type cnsaPKI struct {
	dir     string
	browser *pqtls.CA
	mesh    *pqtls.CA
	bundle  []byte
}

func newCNSAPKI(t *testing.T) *cnsaPKI {
	t.Helper()
	browser, err := pqtls.NewCAOf(pqtls.KindBrowser)
	if err != nil {
		t.Fatal(err)
	}
	mesh, err := pqtls.NewCAOf(pqtls.KindMesh)
	if err != nil {
		t.Fatal(err)
	}
	p := &cnsaPKI{dir: t.TempDir(), browser: browser, mesh: mesh, bundle: append(append([]byte{}, browser.CertPEM()...), mesh.CertPEM()...)}
	p.write(t, "ca.pem", p.bundle)
	return p
}

func (p *cnsaPKI) write(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(p.dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// issue writes name's certificate and key from ca and returns their paths.
func (p *cnsaPKI) issue(t *testing.T, ca *pqtls.CA, name, file string) (cert, key string) {
	t.Helper()
	sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: name, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return p.write(t, file+".pem", sc.CertPEM), p.write(t, file+"-key.pem", sc.KeyPEM)
}

type cnsaLink struct {
	name, class              string // class: the policy's class of link this is held to
	version, group, suite, c string
}

func observed(name, class string, cs tls.ConnectionState) cnsaLink {
	v := map[uint16]string{tls.VersionTLS13: "1.3", tls.VersionTLS12: "1.2"}[cs.Version]
	l := cnsaLink{name: name, class: class, version: v, group: cs.CurveID.String(), suite: tls.CipherSuiteName(cs.CipherSuite)}
	if len(cs.PeerCertificates) > 0 {
		l.c = pqtls.CertAlg(cs.PeerCertificates[0])
	}
	return l
}

func TestCNSA_EveryLinkIsInsideThePolicy(t *testing.T) {
	gather := func() string {
		var b bytes.Buffer
		if err := metrics.DefaultRegistry.Gather(&b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	// Counted for the whole process: other tests here link on old certificates.
	below := func() (lines []string) {
		for _, line := range strings.Split(gather(), "\n") {
			if strings.Contains(line, `verdict="below_policy"`) {
				lines = append(lines, line)
			}
		}
		slices.Sort(lines) // the registry keeps no order
		return lines
	}
	before := below()

	pki := newCNSAPKI(t)
	policy := cryptopolicy.Default()
	var links []cnsaLink

	// 1. A front's HTTP listener, configured from the environment as every
	//    service's is, on its browser-kind certificate.
	cert, key := pki.issue(t, pki.browser, "kanban-app", "kanban-app")
	t.Setenv("UNHEADED_TLS_ENABLED", "true")
	t.Setenv("UNHEADED_TLS_CA_CERT", filepath.Join(pki.dir, "ca.pem"))
	t.Setenv("UNHEADED_TLS_CERT", cert)
	t.Setenv("UNHEADED_TLS_KEY_FILE", key)
	t.Setenv("UNHEADED_TLS_MTLS_ENABLED", "false")
	t.Setenv("UNHEADED_TLS_PROFILE", "")
	srv, on, err := pqtls.MaybeWrapServer("127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	if err != nil || !on {
		t.Fatalf("the front's listener: %v (tls %v)", err, on)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = pqtls.Serve(srv, ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	front := "https://localhost:" + portOf(t, ln.Addr())

	//    a) reached by another first-party service (the issuer's client, a
	//       scraper of ours): a Strict client from the environment.
	client, err := pqtls.ClientFromEnv(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get(front + "/")
	if err != nil {
		t.Fatalf("a first-party client to the front: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	links = append(links, observed("first-party client to a front's HTTP listener", cryptopolicy.LinkStrict, *resp.TLS))
	if resp.ProtoMajor != 2 {
		t.Errorf("the front's listener answered HTTP/%d to a Go client; HTTP/2 was lost", resp.ProtoMajor)
	}

	//    b) reached by a browser: X25519MLKEM768 and no 1024 group, trusting
	//       the browser root only.
	pool := x509.NewCertPool()
	pool.AddCert(pki.browser.Certificate())
	bc, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", ln.Addr().String(),
		&tls.Config{RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519MLKEM768, tls.X25519}})
	if err != nil {
		t.Fatalf("a browser to the front: %v", err)
	}
	links = append(links, observed("browser to a front's HTTP listener", cryptopolicy.LinkBrowser, bc.ConnectionState()))
	_ = bc.Close()

	// 2. Wotan's gRPC listener: Strict, mutual, on mesh certificates; the
	//    client is a first-party service with its own mesh certificate.
	wcert, wkey := pki.issue(t, pki.mesh, "wotan", "wotan-mesh")
	ccert, ckey := pki.issue(t, pki.mesh, "timeguru", "timeguru-mesh")
	wpair, err := tls.LoadX509KeyPair(wcert, wkey)
	if err != nil {
		t.Fatal(err)
	}
	cpair, err := tls.LoadX509KeyPair(ccert, ckey)
	if err != nil {
		t.Fatal(err)
	}
	trust := x509.NewCertPool()
	trust.AppendCertsFromPEM(pki.bundle)
	gln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gl := pqtls.NewListener(gln, pqtls.ApplyStrict(&tls.Config{Certificates: []tls.Certificate{wpair}, ClientCAs: trust, ClientAuth: tls.RequireAndVerifyClientCert}))
	t.Cleanup(func() { _ = gl.Close() })
	go func() {
		for {
			c, err := gl.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _ = c.(*tls.Conn).Handshake(); _, _ = io.Copy(io.Discard, c) }()
		}
	}()
	gc, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", gln.Addr().String(),
		pqtls.ApplyStrict(&tls.Config{Certificates: []tls.Certificate{cpair}, RootCAs: trust, ServerName: "localhost"}))
	if err != nil {
		t.Fatalf("a first-party client to Wotan's gRPC listener: %v", err)
	}
	links = append(links, observed("first-party client to Wotan's gRPC listener", cryptopolicy.LinkStrict, gc.ConnectionState()))
	_ = gc.Close()

	want := map[string]cnsaLink{
		"first-party client to a front's HTTP listener": {version: "1.3", group: "SecP384r1MLKEM1024", suite: "TLS_AES_256_GCM_SHA384", c: "ECDSA-P384"},
		"browser to a front's HTTP listener":            {version: "1.3", group: "X25519MLKEM768", suite: "TLS_AES_256_GCM_SHA384", c: "ECDSA-P384"},
		"first-party client to Wotan's gRPC listener":   {version: "1.3", group: "SecP384r1MLKEM1024", suite: "TLS_AES_256_GCM_SHA384", c: "ML-DSA-87"},
	}
	for _, l := range links {
		t.Logf("%-46s %s  TLS %s  %s  %s  %s", l.name, l.class, l.version, l.group, l.suite, l.c)
		if ok, why := policy.Allows(l.class, l.version, l.group, l.suite, l.c); !ok {
			t.Errorf("%s is outside the policy: %s", l.name, why)
		}
		w := want[l.name]
		if l.version != w.version || l.group != w.group || l.suite != w.suite || l.c != w.c {
			t.Errorf("%s negotiated TLS %s %s %s %s, want TLS %s %s %s %s", l.name, l.version, l.group, l.suite, l.c, w.version, w.group, w.suite, w.c)
		}
	}
	if len(links) != len(want) {
		t.Fatalf("%d links observed, want %d", len(links), len(want))
	}

	// What /metrics says of the same links (ADR-160 layer A, Step 121): both
	// ends of each first-party link and the server's end of the browser's,
	// every one inside the policy.
	for _, w := range []struct{ name, role, profile, group, cert string }{
		{"the front, from a first-party client", "server", "browser", "SecP384r1MLKEM1024", "ECDSA-P384"},
		{"that client", "client", "strict", "SecP384r1MLKEM1024", "ECDSA-P384"},
		{"the front, from a browser", "server", "browser", "X25519MLKEM768", "ECDSA-P384"},
		{"Wotan's gRPC listener", "server", "strict", "SecP384r1MLKEM1024", "ML-DSA-87"},
		{"its client", "client", "strict", "SecP384r1MLKEM1024", "ML-DSA-87"},
	} {
		// In TLS 1.3 the client is done before the server has judged the
		// client's certificate, so the server's series may come a moment
		// later.
		found := false
		for deadline := time.Now().Add(5 * time.Second); !found && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			for _, line := range strings.Split(gather(), "\n") {
				hit := strings.HasPrefix(line, "unheaded_tls_handshakes_total{")
				for _, l := range []string{`role="` + w.role, `profile="` + w.profile, `group="` + w.group, `cert_alg="` + w.cert, `version="1.3`, `suite="TLS_AES_256_GCM_SHA384`, `verdict="ok`} {
					hit = hit && strings.Contains(line, l+`"`)
				}
				found = found || hit
			}
		}
		if !found {
			t.Errorf("%s: no handshake series", w.name)
		}
	}
	if after := below(); !slices.Equal(after, before) {
		t.Errorf("a link of this deployment reads below_policy:\n%s\nbefore:\n%s", strings.Join(after, "\n"), strings.Join(before, "\n"))
	}

	// A browser handed the mesh certificate could not verify it: nothing a
	// browser reaches is given one. (The generator's own test holds the
	// file layout to that; this holds the consequence.)
	if _, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", gln.Addr().String(),
		&tls.Config{RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS13}); err == nil {
		t.Error("a client that trusts the browser root alone verified Wotan's mesh certificate")
	}
}

func portOf(t *testing.T, a net.Addr) string {
	t.Helper()
	_, port, err := net.SplitHostPort(a.String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}
