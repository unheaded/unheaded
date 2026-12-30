// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	pqtls "unheaded/pkg/tls"
)

// A stranger's self-signed certificate with very long DNS names, shown to a
// front, must not make a long log line.
func TestRefusalLine_AStrangersNamesAreCut(t *testing.T) {
	c := makeCallers(t)
	var lines lockedBuffer
	defer pqtls.SwapRefusalLog(zerolog.New(&lines))()
	pqtls.ResetRefusalLimit()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := 0; i < 8; i++ {
		names = append(names, strings.Repeat("\x01", 7000)+string(rune('a'+i)))
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: names}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	url := serveMode(t, true)
	ask(url, c.pool, forced(tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}))
	waitFor(t, func() bool { return lines.String() != "" }, "a line")
	if n := len(lines.String()); n > 4096 {
		t.Errorf("one handshake of a stranger wrote a log line of %d bytes", n)
	}
}
