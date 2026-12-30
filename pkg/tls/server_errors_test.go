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
	"encoding/asn1"
	stdlog "log"
	"math/big"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	pqtls "unheaded/pkg/tls"
)

func serveLogged(t *testing.T, front bool, errlog *lockedBuffer) string {
	wrap := pqtls.MaybeWrapServer
	if front {
		wrap = pqtls.MaybeWrapFront
	}
	srv, on, err := wrap("127.0.0.1:0", http.NotFoundHandler())
	if err != nil || !on {
		t.Fatal(on, err)
	}
	was := stdlog.Writer()
	stdlog.SetOutput(errlog)
	t.Cleanup(func() { stdlog.SetOutput(was) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = pqtls.Serve(srv, ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "https://" + ln.Addr().String() + "/"
}

func revKey(t *testing.T) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// a certificate whose SAN holds one URI that cannot be parsed
func badURI(t *testing.T, n int) tls.Certificate {
	k := revKey(t)
	san, err := asn1.Marshal([]asn1.RawValue{{Class: 2, Tag: 6, Bytes: []byte("http://[" + strings.Repeat("\x01", n))}})
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtraExtensions: []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 17}, Value: san}}}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, k.Public(), k)
	if der == nil {
		t.Fatal("no der")
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
}

// a leaf under an intermediate of the stranger's own with a long name whose signature does not hold
func longIssuer(t *testing.T, n int) tls.Certificate {
	k, ck, other := revKey(t), revKey(t), revKey(t)
	name := pkix.Name{CommonName: strings.Repeat("\x01", n)}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: name, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, ck.Public(), ck)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, DNSNames: []string{"x"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, k.Public(), other)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{leafDER, caDER}, PrivateKey: k}
}

func TestServe_HandshakeErrorsAreCutAndLimited(t *testing.T) {
	c := makeCallers(t)
	for _, front := range []bool{false, true} {
		for name, cert := range map[string]tls.Certificate{"bad URI": badURI(t, 50000), "long issuer": longIssuer(t, 50000)} {
			var lines, errs lockedBuffer
			restore := pqtls.SwapRefusalLog(zerolog.New(&lines))
			pqtls.ResetRefusalLimit()
			url := serveLogged(t, front, &errs)
			for i := 0; i < 20; i++ {
				ask(url, c.pool, forced(cert))
			}
			time.Sleep(500 * time.Millisecond)
			restore()
			lineCount := strings.Count(errs.String(), "\n")
			quiet := front && name == "long issuer"                                          // a front takes no chain for wrong, so nothing failed
			if s := errs.String(); (s == "") != quiet || len(s) > 20*400 || lineCount > 15 { // 5 a second, over a second or two
				t.Errorf("front %v, %s: %d bytes in %d lines", front, name, len(s), lineCount)
			}
		}
	}
}

// One connection to a front, no certificate, no login, no request: GOAWAY frames with error code 1 only.
func TestServe_HTTP2LinesAreLimited(t *testing.T) {
	c := makeCallers(t)
	pqtls.ResetRefusalLimit()
	var errs lockedBuffer
	url := serveLogged(t, true, &errs)
	conn, err := tls.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(url, "https://"), "/"),
		&tls.Config{RootCAs: c.pool, MinVersion: tls.VersionTLS13, NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	b := []byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n\x00\x00\x00\x04\x00\x00\x00\x00\x00")
	// GOAWAY, 16 bytes of debug data
	f := append([]byte{0, 0, 24, 7, 0, 0, 0, 0, 0}, 0, 0, 0, 0, 0, 0, 0, 1)
	f = append(f, "sixteen bytes of"...)
	for range 20000 {
		b = append(b, f...)
	}
	if _, err := conn.Write(b); err != nil {
		t.Logf("the server stopped reading: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	lines := strings.Count(errs.String(), "\n")
	if lines == 0 || lines > 15 { // 5 a second
		t.Errorf("%d lines from one connection of a stranger", lines)
	}
}
