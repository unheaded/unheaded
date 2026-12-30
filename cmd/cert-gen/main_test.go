// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	unheadedtls "unheaded/pkg/tls"
)

// ─── defaultServices invariants ─────────────────────────────────────────────

func TestDefaultServices_NamesUnique(t *testing.T) {
	t.Parallel()
	seen := make(map[string]int)
	for _, svc := range defaultServices {
		seen[svc.Name]++
	}
	for name, count := range seen {
		if count > 1 {
			t.Errorf("duplicate Name in defaultServices: %s appears %d times", name, count)
		}
	}
}

func TestDefaultServices_IPsUnique(t *testing.T) {
	t.Parallel()
	seen := make(map[string]string)
	for _, svc := range defaultServices {
		if svc.IP == "" {
			continue // no bridge address: compose-only services
		}
		if existing, ok := seen[svc.IP]; ok {
			t.Errorf("duplicate IP %s: assigned to both %s and %s", svc.IP, existing, svc.Name)
		}
		seen[svc.IP] = svc.Name
	}
}

func TestDefaultServices_AllIPsInLXDBridgeSubnet(t *testing.T) {
	t.Parallel()
	// CLAUDE.md "Network Design": Bridge lxdbr0 = 10.10.10.0/24.
	// All cert SANs MUST sit in that subnet to be reachable over the bridge.
	_, subnet, err := net.ParseCIDR("10.10.10.0/24")
	if err != nil {
		t.Fatalf("parse subnet: %v", err)
	}
	for _, svc := range defaultServices {
		if svc.IP == "" {
			continue // no bridge address: compose-only services
		}
		ip := net.ParseIP(svc.IP)
		if ip == nil {
			t.Errorf("invalid IP for %s: %q", svc.Name, svc.IP)
			continue
		}
		if !subnet.Contains(ip) {
			t.Errorf("%s IP %s not in lxdbr0 subnet %s", svc.Name, svc.IP, subnet)
		}
	}
}

func TestDefaultServices_NamesAreLowercaseHyphenated(t *testing.T) {
	t.Parallel()
	// Convention enforced for cert SAN consistency. Catches accidental
	// CamelCase or under_score additions.
	for _, svc := range defaultServices {
		for _, ch := range svc.Name {
			if !(ch == '-' || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')) { //nolint:staticcheck // QF1001: De Morgan would invert allow-list to forbid-list — less readable for char validation
				t.Errorf("%s contains non-[a-z0-9-] char %q", svc.Name, ch)
				break
			}
		}
		if strings.Contains(svc.Name, "_") {
			t.Errorf("%s uses underscore — convention is hyphen", svc.Name)
		}
	}
}

// S-IRON-GATE Phase 8: a certificate for every first-party compose service
// by its compose name (the name a caller dials and so the SAN TLS verifies),
// and one for every program that calls one of them (ADR-168 D8).
func TestDefaultServices_CoverFirstPartyComposeServices(t *testing.T) {
	t.Parallel()
	want := []string{"wotan", "timeguru", "akira", "dashboard-backend", "kanban-app", "cuirass", "auth",
		"sword", "logstore-writer", "unheaded-cli", "victoria", "prometheus", "vector", "alert-mailer", "warden",
		"health-sweep", "trace-collector", "heimdall", "kev-poller", "anomaly", "baseline", "zhen-agentd", "zhen-app",
		"chaos-controller", "compliance-evidence", "zhen-ui-front", "tyrin"}
	have := map[string]bool{}
	for _, s := range defaultServices {
		have[s.Name] = true
	}
	for _, n := range want {
		if !have[n] {
			t.Errorf("no default certificate for %s", n)
		}
	}
}

// A directory the two compose files mount from configs/certs/dev is one this
// program makes by default: a fresh checkout has no other step.
func TestDefaultServices_CoverEveryComposeMount(t *testing.T) {
	t.Parallel()
	have := map[string]bool{"ca.pem": true}
	for _, s := range defaultServices {
		have[s.Name] = true
	}
	mount := regexp.MustCompile(`configs/certs/dev/([a-z0-9.-]+)`)
	n := 0
	for _, f := range []string{"../../docker-compose.yml", "../../monitoring/docker-compose.yml"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if m := mount.FindStringSubmatch(line); m != nil && strings.HasPrefix(strings.TrimSpace(line), "- ") {
				n++
				if !have[m[1]] {
					t.Errorf("%s mounts configs/certs/dev/%s, which nothing makes", f, m[1])
				}
			}
		}
	}
	if n < 12 {
		t.Fatalf("read %d mounts: this test checks too little", n)
	}
}

func TestGenerate_PerServiceLayoutAndReuseCA(t *testing.T) {
	out := t.TempDir()
	o := options{out: out, services: "auth,cuirass", ttl: time.Hour, layout: "per-service", reuseCA: true}
	if err := generate(o, io.Discard); err != nil {
		t.Fatal(err)
	}
	ca1, err := os.ReadFile(filepath.Join(out, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range []string{"auth", "cuirass"} {
		dir := filepath.Join(out, svc)
		for _, f := range []string{svc + ".pem", svc + "-key.pem", "ca.pem"} {
			if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
				t.Errorf("%s/%s: %v", svc, f, err)
			}
		}
		st, err := os.Stat(filepath.Join(dir, svc+"-key.pem"))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s key mode = %v (%v), want 0600", svc, st, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "ca-key.pem")); err == nil {
			t.Errorf("%s: the CA key was copied into a service directory", svc)
		}
	}
	// SANs: the compose name and the auth identity.
	certPEM, _ := os.ReadFile(filepath.Join(out, "cuirass", "cuirass.pem"))
	block, _ := pem.Decode(certPEM)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cuirass", "unheaded-daemon", "localhost"} {
		if err := cert.VerifyHostname(name); err != nil {
			t.Errorf("cuirass cert does not cover %s: %v", name, err)
		}
	}
	if err := cert.VerifyHostname("127.0.0.1"); err != nil {
		t.Errorf("cuirass cert does not cover 127.0.0.1: %v", err)
	}

	// A re-run keeps the CA, so services already running keep trusting it.
	if err := generate(o, io.Discard); err != nil {
		t.Fatal(err)
	}
	ca2, _ := os.ReadFile(filepath.Join(out, "ca.pem"))
	if string(ca1) != string(ca2) {
		t.Fatal("-reuse-ca made a new CA")
	}
	o.reuseCA = false
	if err := generate(o, io.Discard); err != nil {
		t.Fatal(err)
	}
	ca3, _ := os.ReadFile(filepath.Join(out, "ca.pem"))
	if string(ca1) == string(ca3) {
		t.Fatal("without -reuse-ca the CA was kept")
	}
}

func TestGenerate_RejectsBadLayoutAndNames(t *testing.T) {
	if err := generate(options{out: t.TempDir(), layout: "nested"}, io.Discard); err == nil {
		t.Error("unknown layout accepted")
	}
	for _, name := range []string{"../etc", "..", ".", `a\b`} {
		if err := generate(options{out: t.TempDir(), layout: "per-service", services: name}, io.Discard); err == nil {
			t.Errorf("the service name %q was accepted", name)
		}
	}
}

// S-CNSA-NOW Phase 4 (ADR-159): two CAs, one trust bundle, and a mesh
// certificate only for a service whose Strict server needs one.

func pemCerts(t *testing.T, path string) []*x509.Certificate {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []*x509.Certificate
	for {
		var b *pem.Block
		b, raw = pem.Decode(raw)
		if b == nil {
			return out
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		out = append(out, c)
	}
}

func poolOf(certs []*x509.Certificate) *x509.CertPool {
	p := x509.NewCertPool()
	for _, c := range certs {
		p.AddCert(c)
	}
	return p
}

func TestGenerate_TwoCAsOneBundle(t *testing.T) {
	for _, layout := range []string{"per-service", "flat"} {
		out := t.TempDir()
		if err := generate(options{out: out, services: "wotan,kanban-app,grafana", ttl: time.Hour, layout: layout}, io.Discard); err != nil {
			t.Fatal(err)
		}
		at := func(svc, file string) string {
			if layout == "flat" {
				return filepath.Join(out, file)
			}
			return filepath.Join(out, svc, file)
		}
		bundle := pemCerts(t, filepath.Join(out, "ca.pem"))
		if len(bundle) != 2 || unheadedtls.CertAlg(bundle[0]) != "ECDSA-P384" || unheadedtls.CertAlg(bundle[1]) != "ML-DSA-87" {
			t.Fatalf("%s: ca.pem holds %d roots; want the browser root, then the mesh root", layout, len(bundle))
		}
		if mesh := pemCerts(t, filepath.Join(out, "mesh-ca.pem")); len(mesh) != 1 || !mesh[0].Equal(bundle[1]) {
			t.Fatalf("%s: mesh-ca.pem is not the bundle's second root", layout)
		}
		for _, f := range []string{"ca-key.pem", "mesh-ca-key.pem"} {
			if st, err := os.Stat(filepath.Join(out, f)); err != nil || st.Mode().Perm() != 0o600 {
				t.Errorf("%s: %s: %v", layout, f, err)
			}
		}
		pool := poolOf(bundle)
		verify := func(path, want string) {
			t.Helper()
			c := pemCerts(t, path)
			if len(c) != 1 || unheadedtls.CertAlg(c[0]) != want {
				t.Fatalf("%s: %s: want one %s certificate", layout, path, want)
			}
			if left := time.Until(c[0].NotAfter); left > time.Hour || left < 30*time.Minute {
				t.Errorf("%s: %s ends in %v, want the hour asked for", layout, path, left)
			}
			if _, err := c[0].Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
				t.Errorf("%s: %s does not verify under the bundle: %v", layout, path, err)
			}
		}
		for _, svc := range []string{"wotan", "kanban-app", "grafana"} {
			verify(at(svc, svc+".pem"), "ECDSA-P384")
			if layout == "per-service" {
				if got := pemCerts(t, at(svc, "ca.pem")); len(got) != 2 {
					t.Errorf("%s/ca.pem holds %d roots, want the bundle", svc, len(got))
				}
			}
		}
		if err := pemCerts(t, at("wotan", "wotan.pem"))[0].VerifyHostname("10.10.10.10"); err != nil {
			t.Errorf("%s: wotan's bridge address: %v", layout, err)
		}
		// Wotan's gRPC server is Strict: it alone gets a mesh certificate.
		verify(at("wotan", "wotan-mesh.pem"), "ML-DSA-87")
		if st, err := os.Stat(at("wotan", "wotan-mesh-key.pem")); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: wotan's mesh key: %v", layout, err)
		}
		// Nothing a browser or a third-party tool is handed is ML-DSA.
		for _, svc := range []string{"kanban-app", "grafana"} {
			if _, err := os.Stat(at(svc, svc+"-mesh.pem")); err == nil {
				t.Errorf("%s: %s got a mesh certificate", layout, svc)
			}
		}
	}
}

func TestGenerate_AnOldP256CAGoesToTheBundleForTheOverlap(t *testing.T) {
	out := t.TempDir()
	// A PKI as cert-gen made it before ADR-159: a P-256 CA, its key in SEC1.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(9), Subject: pkix.Name{CommonName: "Unheaded Internal CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	old, _ := x509.ParseCertificate(der)
	kder, _ := x509.MarshalECPrivateKey(key)
	_ = os.WriteFile(filepath.Join(out, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
	_ = os.WriteFile(filepath.Join(out, "ca-key.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600)
	// A leaf still in use, signed by the old CA.
	lk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ltpl := &x509.Certificate{SerialNumber: big.NewInt(10), Subject: pkix.Name{CommonName: "old leaf"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	lder, _ := x509.CreateCertificate(rand.Reader, ltpl, old, &lk.PublicKey, key)
	oldLeaf, _ := x509.ParseCertificate(lder)

	var said strings.Builder
	o := options{out: out, services: "auth", ttl: time.Hour, layout: "per-service", reuseCA: true}
	if err := generate(o, &said); err != nil {
		t.Fatal(err)
	}
	bundle := pemCerts(t, filepath.Join(out, "ca.pem"))
	if len(bundle) != 3 || unheadedtls.CertAlg(bundle[0]) != "ECDSA-P384" || unheadedtls.CertAlg(bundle[1]) != "ML-DSA-87" || !bundle[2].Equal(old) {
		t.Fatalf("the bundle: %d roots; want browser, mesh, then the old P-256 root", len(bundle))
	}
	if _, err := os.Stat(filepath.Join(out, "legacy-ca-key.pem")); err != nil {
		t.Errorf("the old key is not where the run said: %v", err)
	}
	if legacy := pemCerts(t, filepath.Join(out, "legacy-ca.pem")); len(legacy) != 1 || !legacy[0].Equal(old) {
		t.Fatal("legacy-ca.pem is not the old root")
	}
	if !strings.Contains(said.String(), "P-256") || !strings.Contains(said.String(), "legacy-ca.pem") {
		t.Errorf("the run did not say what it did with the old CA:\n%s", said.String())
	}
	pool := poolOf(pemCerts(t, filepath.Join(out, "auth", "ca.pem")))
	if _, err := oldLeaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		t.Fatalf("a certificate from before no longer verifies under a service's bundle: %v", err)
	}
	leaf := pemCerts(t, filepath.Join(out, "auth", "auth.pem"))
	if unheadedtls.CertAlg(leaf[0]) != "ECDSA-P384" {
		t.Fatalf("the new leaf is %s", unheadedtls.CertAlg(leaf[0]))
	}
	// A second run keeps all three roots.
	if err := generate(o, io.Discard); err != nil {
		t.Fatal(err)
	}
	again := pemCerts(t, filepath.Join(out, "ca.pem"))
	if len(again) != 3 || !again[0].Equal(bundle[0]) || !again[1].Equal(bundle[1]) || !again[2].Equal(old) {
		t.Fatal("a re-run with -reuse-ca changed a root")
	}
}

// gen-dev-certs.sh re-issues as root into directories the services own.
func TestGenerate_FollowsNoLinkAndNarrowsAKey(t *testing.T) {
	out := t.TempDir()
	o := options{out: out, services: "auth", ttl: time.Hour, layout: "per-service", reuseCA: true}
	if err := generate(o, io.Discard); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(out, "auth", "auth-key.pem")
	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := generate(o, io.Discard); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(key)
	if err != nil || after.Mode().Perm() != 0o600 || !os.SameFile(before, after) {
		t.Errorf("a re-issued key is %v (%v), same file %v; want 0600 and the same file", after.Mode(), err, os.SameFile(before, after))
	}

	for _, name := range []string{"auth-key.pem", "auth.pem", "ca.pem"} {
		victim := filepath.Join(t.TempDir(), "victim")
		if err := os.WriteFile(victim, []byte("root's"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(out, "auth", name)
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, link); err != nil {
			t.Fatal(err)
		}
		err := generate(o, io.Discard)
		if got, _ := os.ReadFile(victim); err == nil || string(got) != "root's" {
			t.Errorf("%s as a link: %v, and the target holds %d bytes", name, err, len(got))
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := generate(o, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
}

// A CA that cannot be kept is an error, never a reason to make a new one: every
// service would stop trusting the others.
func TestGenerate_ReuseRefusesHalfACA(t *testing.T) {
	for _, c := range []struct{ name, from string }{
		{"ca.pem", ""}, {"ca-key.pem", ""}, {"mesh-ca.pem", ""}, {"mesh-ca-key.pem", ""},
		{"mesh-ca", "ca"}, {"ca", "mesh-ca"},
	} {
		out := t.TempDir()
		o := options{out: out, services: "auth", ttl: time.Hour, layout: "flat", reuseCA: true}
		if err := generate(o, io.Discard); err != nil {
			t.Fatal(err)
		}
		if c.from == "" {
			if err := os.Remove(filepath.Join(out, c.name)); err != nil {
				t.Fatal(err)
			}
		} else {
			for _, end := range []string{".pem", "-key.pem"} {
				b, err := os.ReadFile(filepath.Join(out, c.from+end))
				if err == nil {
					err = os.WriteFile(filepath.Join(out, c.name+end), b, 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := generate(o, io.Discard); err == nil {
			t.Errorf("%s gone or replaced by %q: a new certificate was made", c.name, c.from)
		}
	}
}
