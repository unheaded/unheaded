// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package e2e

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"unheaded/pkg/cryptopolicy"
	pqtls "unheaded/pkg/tls"
)

// rehearse opens a listener on each service certificate of a deployment's
// directory (NAME/NAME.pem, NAME/NAME-key.pem, ca.pem beside them or in
// NAME), as the service would, and connects a first-party client to it. What
// the new code cannot do with the certificates a host has today shows here
// and not on the host.
func rehearse(dir string) (links []cnsaLink, err error) {
	names, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, d := range names {
		if !d.IsDir() {
			continue
		}
		name := d.Name()
		pair, err := tls.LoadX509KeyPair(filepath.Join(dir, name, name+".pem"), filepath.Join(dir, name, name+"-key.pem"))
		if os.IsNotExist(err) {
			continue // a directory of something else
		} else if err != nil {
			return links, fmt.Errorf("%s: %w", name, err)
		}
		ca, err := os.ReadFile(filepath.Join(dir, name, "ca.pem"))
		if os.IsNotExist(err) {
			ca, err = os.ReadFile(filepath.Join(dir, "ca.pem"))
		}
		if err != nil {
			return links, err
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(ca) {
			return links, fmt.Errorf("%s: no certificate in its ca.pem", name)
		}
		if len(pair.Leaf.DNSNames) == 0 {
			return links, fmt.Errorf("%s: the certificate names no host", name)
		}
		for profile, apply := range map[string]func(*tls.Config) *tls.Config{cryptopolicy.LinkBrowser: pqtls.ApplyBrowser, cryptopolicy.LinkStrict: pqtls.ApplyStrict} {
			cs, err := link(apply(&tls.Config{Certificates: []tls.Certificate{pair}}), pqtls.ApplyStrict(&tls.Config{RootCAs: roots, ServerName: pair.Leaf.DNSNames[0]}))
			if err != nil {
				return links, fmt.Errorf("%s, %s listener: %w", name, profile, err)
			}
			links = append(links, observed(name+", "+profile+" listener", cryptopolicy.LinkStrict, cs))
		}
	}
	return links, nil
}

// link makes one HTTP request from client to a listener of srv.
func link(srv, client *tls.Config) (tls.ConnectionState, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return tls.ConnectionState{}, err
	}
	hs := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })}
	go func() { _ = hs.Serve(pqtls.NewListener(ln, srv)) }()
	defer func() { _ = hs.Close() }()
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: client}}
	resp, err := c.Get("https://" + ln.Addr().String() + "/")
	if err != nil {
		return tls.ConnectionState{}, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return *resp.TLS, nil
}

// checkRehearsal holds the links to the new code's version, group and suite;
// the certificates are the ones the host has.
func checkRehearsal(t *testing.T, links []cnsaLink, services int) {
	t.Helper()
	if len(links) != 2*services {
		t.Errorf("%d links, want two for each of %d services", len(links), services)
	}
	for _, l := range links {
		t.Logf("%-40s TLS %s  %s  %s  %s", l.name, l.version, l.group, l.suite, l.c)
		if l.version != "1.3" || l.group != "SecP384r1MLKEM1024" || l.suite != "TLS_AES_256_GCM_SHA384" {
			t.Errorf("%s: TLS %s %s %s", l.name, l.version, l.group, l.suite)
		}
	}
}

// S-CNSA-NOW Step 183: CNSA_E2E_CERT_DIR names a copy of a host's certificate
// directory.
func TestCNSA_TheCertificatesOfAHost(t *testing.T) {
	dir := os.Getenv("CNSA_E2E_CERT_DIR")
	if dir == "" {
		t.Skip("CNSA_E2E_CERT_DIR is unset: no host's certificates to rehearse on")
	}
	keys, err := filepath.Glob(filepath.Join(dir, "*", "*-key.pem"))
	if err != nil || len(keys) == 0 {
		t.Fatalf("no service keys under %s (%v)", dir, err)
	}
	links, err := rehearse(dir)
	if err != nil {
		t.Fatal(err)
	}
	checkRehearsal(t, links, len(keys))
}

// The rehearsal itself, on certificates as they were before ADR-159 (P-256),
// and on ones that must stop it.
func TestCNSA_TheRehearsal(t *testing.T) {
	dir := t.TempDir()
	oldDeployment(t, dir, "wotan", "kanban-app")
	links, err := rehearse(dir)
	if err != nil {
		t.Fatal(err)
	}
	checkRehearsal(t, links, 2)
	for _, l := range links {
		if l.c != "ECDSA-P256" {
			t.Errorf("%s: certificate %s", l.name, l.c)
		}
	}

	other := t.TempDir()
	oldDeployment(t, other, "wotan")
	ca, err := os.ReadFile(filepath.Join(other, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wotan", "ca.pem"), ca, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rehearse(dir); err == nil {
		t.Error("a certificate its ca.pem did not sign passed the rehearsal")
	}
}

// oldDeployment writes a certificate directory as it was made before ADR-159:
// ca.pem, and NAME/NAME.pem with its key, all on P-256.
func oldDeployment(t *testing.T, dir string, names ...string) {
	t.Helper()
	newKey := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	write := func(path, kind string, der []byte) {
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	caKey := newKey()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "old CA"}, NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, caKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "ca.pem"), "CERTIFICATE", der)
	for i, name := range names {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		key := newKey()
		leaf := &x509.Certificate{SerialNumber: big.NewInt(int64(i) + 2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name}, NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, key.Public(), caKey)
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(dir, name, name+".pem"), "CERTIFICATE", der)
		if der, err = x509.MarshalPKCS8PrivateKey(key); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(dir, name, name+"-key.pem"), "PRIVATE KEY", der)
	}
}
