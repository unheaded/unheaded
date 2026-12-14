// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	pqtls "unheaded/pkg/tls"
	"unheaded/pkg/tls/pqtest"
)

// S-CNSA-NOW Phase 4 (ADR-159): new certificates are ECDSA P-384 where a
// browser or a third-party tool looks and ML-DSA-87 where both ends are the
// Kingdom's own binaries. Certificates made before still verify until they
// are reissued; nothing new is P-256.

func leafOf(t *testing.T, sc *pqtls.ServiceCert) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode(sc.CertPEM)
	if b == nil {
		t.Fatal("no certificate PEM")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCAKinds(t *testing.T) {
	for _, tc := range []struct {
		kind         pqtls.Kind
		alg, sig     string
		keyBlockType string
	}{
		{pqtls.KindBrowser, "ECDSA-P384", "ECDSA-SHA384", "PRIVATE KEY"},
		{pqtls.KindMesh, "ML-DSA-87", "ML-DSA-87", "PRIVATE KEY"},
	} {
		ca, err := pqtls.NewCAOf(tc.kind)
		if err != nil {
			t.Fatalf("NewCAOf(%s): %v", tc.kind, err)
		}
		if ca.Kind() != tc.kind || pqtls.CertAlg(ca.Certificate()) != tc.alg || ca.Certificate().SignatureAlgorithm.String() != tc.sig {
			t.Errorf("%s CA: kind %s, key %s, signature %s", tc.kind, ca.Kind(), pqtls.CertAlg(ca.Certificate()), ca.Certificate().SignatureAlgorithm)
		}
		if b, _ := pem.Decode(ca.KeyPEM()); b == nil || b.Type != tc.keyBlockType {
			t.Errorf("%s CA key is not PKCS #8 PEM", tc.kind)
		}
		sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "svc"})
		if err != nil {
			t.Fatalf("%s: IssueCert: %v", tc.kind, err)
		}
		leaf := leafOf(t, sc)
		if pqtls.CertAlg(leaf) != tc.alg || leaf.SignatureAlgorithm.String() != tc.sig {
			t.Errorf("%s leaf: key %s, signature %s", tc.kind, pqtls.CertAlg(leaf), leaf.SignatureAlgorithm)
		}
		if b, _ := pem.Decode(sc.KeyPEM); b == nil || b.Type != "PRIVATE KEY" {
			t.Errorf("%s leaf key is not PKCS #8 PEM", tc.kind)
		}
		if err := ca.VerifyCert(sc.CertPEM); err != nil {
			t.Errorf("%s: the CA does not verify its own leaf: %v", tc.kind, err)
		}
		// The standard loader takes what was issued.
		if _, err := tls.X509KeyPair(sc.CertPEM, sc.KeyPEM); err != nil {
			t.Errorf("%s: tls.X509KeyPair: %v", tc.kind, err)
		}
		// Loaded again from its PEM it is the same CA and still issues.
		again, err := pqtls.LoadCA(ca.CertPEM(), ca.KeyPEM())
		if err != nil || again.Kind() != tc.kind {
			t.Fatalf("%s: LoadCA: %v", tc.kind, err)
		}
		sc2, err := again.IssueCert(pqtls.CertRequest{ServiceName: "svc2"})
		if err != nil || ca.VerifyCert(sc2.CertPEM) != nil {
			t.Errorf("%s: a reloaded CA's leaf: %v", tc.kind, err)
		}
	}
	// NewCA is the browser kind: what most callers and every test want.
	ca, err := pqtls.NewCA()
	if err != nil || ca.Kind() != pqtls.KindBrowser {
		t.Fatalf("NewCA: %v", err)
	}
	if _, err := pqtls.NewCAOf("p256"); err == nil {
		t.Fatal("NewCAOf made a kind nobody asked for")
	}
}

// oldCA is a CA as pkg/tls made them before ADR-159: ECDSA P-256, its key
// in SEC1 PEM.
func oldCA(t *testing.T) (certPEM, keyPEM []byte, key *ecdsa.PrivateKey, cert *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "Unheaded Internal CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ = x509.ParseCertificate(der)
	kder, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), key, cert
}

func TestCAOldP256StillLoadsAndVerifiesButIssuesNothing(t *testing.T) {
	certPEM, keyPEM, key, cert := oldCA(t)
	ca, err := pqtls.LoadCA(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("an old P-256 CA must still load: %v", err)
	}
	if ca.Kind() != pqtls.KindLegacy || pqtls.CertAlg(ca.Certificate()) != "ECDSA-P256" {
		t.Fatalf("kind %s, alg %s", ca.Kind(), pqtls.CertAlg(ca.Certificate()))
	}
	// A leaf it signed before still verifies.
	lk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ltpl := &x509.Certificate{SerialNumber: big.NewInt(8), Subject: pkix.Name{CommonName: "old leaf"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	lder, err := x509.CreateCertificate(rand.Reader, ltpl, cert, &lk.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.VerifyCert(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: lder})); err != nil {
		t.Fatalf("an old leaf under its old CA: %v", err)
	}
	// It issues nothing new: a new leaf is never under P-256.
	if _, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "svc"}); err == nil || !strings.Contains(err.Error(), "P-256") {
		t.Fatalf("an old CA issued a certificate: %v", err)
	}
	// A key that is not the certificate's is refused, whatever its form.
	other, _ := pqtls.NewCA()
	if _, err := pqtls.LoadCA(certPEM, other.KeyPEM()); err == nil {
		t.Fatal("LoadCA took a key that does not match the certificate")
	}
}

// The overlap: one pool holds the old root and both new ones, and each
// certificate verifies under its own.
func TestCAOverlapPool(t *testing.T) {
	oldPEM, _, _, _ := oldCA(t)
	browser, _ := pqtls.NewCAOf(pqtls.KindBrowser)
	mesh, _ := pqtls.NewCAOf(pqtls.KindMesh)
	bundle := append(append(append([]byte{}, oldPEM...), browser.CertPEM()...), mesh.CertPEM()...)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(bundle) {
		t.Fatal("the bundle did not parse")
	}
	for name, ca := range map[string]*pqtls.CA{"browser": browser, "mesh": mesh} {
		sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: "svc"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := leafOf(t, sc).Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
			t.Errorf("%s leaf under the bundle: %v", name, err)
		}
	}
}

func certPair(t *testing.T, ca *pqtls.CA, name string) tls.Certificate {
	t.Helper()
	sc, err := ca.IssueCert(pqtls.CertRequest{ServiceName: name})
	if err != nil {
		t.Fatal(err)
	}
	c, err := tls.X509KeyPair(sc.CertPEM, sc.KeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCAHandshakes(t *testing.T) {
	// A Strict mutual handshake on mesh certificates: ML-DSA-87 both ways,
	// the 1024 hybrid, AES-256.
	mesh, _ := pqtls.NewCAOf(pqtls.KindMesh)
	srv := pqtls.ApplyStrict(&tls.Config{Certificates: []tls.Certificate{certPair(t, mesh, "server")}, ClientCAs: mesh.CertPool(), ClientAuth: tls.RequireAndVerifyClientCert})
	var clientSeen string
	srv.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
		c, err := x509.ParseCertificate(raw[0])
		if err == nil {
			clientSeen = pqtls.CertAlg(c)
		}
		return err
	}
	cli := pqtls.ApplyStrict(&tls.Config{Certificates: []tls.Certificate{certPair(t, mesh, "client")}, RootCAs: mesh.CertPool(), ServerName: "localhost"})
	cs, err := pqtest.Handshake(t, srv, cli)
	if err != nil {
		t.Fatalf("mesh mutual handshake: %v", err)
	}
	if got := pqtls.CertAlg(cs.PeerCertificates[0]); got != "ML-DSA-87" || clientSeen != "ML-DSA-87" ||
		cs.CurveID != tls.SecP384r1MLKEM1024 || cs.CipherSuite != tls.TLS_AES_256_GCM_SHA384 {
		t.Fatalf("mesh link: server cert %s, client cert %s, group %v, suite %s", got, clientSeen, cs.CurveID, tls.CipherSuiteName(cs.CipherSuite))
	}

	// A browser-profile listener on a browser certificate, reached by a
	// client that knows nothing of ML-DSA certificates' CA.
	browser, _ := pqtls.NewCAOf(pqtls.KindBrowser)
	bsrv := pqtls.ApplyBrowser(&tls.Config{Certificates: []tls.Certificate{certPair(t, browser, "front")}})
	bcli := &tls.Config{RootCAs: browser.CertPool(), ServerName: "localhost", MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}}
	cs, err = pqtest.Handshake(t, bsrv, bcli)
	if err != nil {
		t.Fatalf("browser handshake: %v", err)
	}
	if got := pqtls.CertAlg(cs.PeerCertificates[0]); got != "ECDSA-P384" || cs.PeerCertificates[0].SignatureAlgorithm != x509.ECDSAWithSHA384 {
		t.Fatalf("browser link: cert %s signed %s", got, cs.PeerCertificates[0].SignatureAlgorithm)
	}
}

func TestCertAlg(t *testing.T) {
	_, _, _, old := oldCA(t)
	if got := pqtls.CertAlg(old); got != "ECDSA-P256" {
		t.Errorf("an old CA: %s", got)
	}
	if got := pqtls.CertAlg(nil); got != "" {
		t.Errorf("nil: %q", got)
	}
}
