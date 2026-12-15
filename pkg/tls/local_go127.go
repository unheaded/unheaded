// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

//go:build go1.27

package tls

import (
	"crypto/tls"
	"crypto/x509"
	"sync"
)

// presented remembers the algorithm of certificates this process serves, by
// the chain's own backing array: a process has a few, and parsing one at every
// handshake would be most of the observer's cost.
var presented struct {
	sync.Mutex
	alg map[*byte]string
}

const maxPresented = 64

// presentedAlg is the algorithm of the certificate this end showed its peer,
// however the config chose it (Certificates, GetCertificate,
// GetConfigForClient); "" when it showed none. ConnectionState has it since
// go1.27, hence the build line.
func presentedAlg(cs tls.ConnectionState) string {
	if len(cs.LocalCertificate) == 0 || len(cs.LocalCertificate[0]) == 0 {
		return ""
	}
	der := cs.LocalCertificate[0]
	key := &der[0]
	presented.Lock()
	defer presented.Unlock()
	if alg, ok := presented.alg[key]; ok {
		return alg
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return ""
	}
	if presented.alg == nil || len(presented.alg) >= maxPresented {
		presented.alg = map[*byte]string{}
	}
	presented.alg[key] = CertAlg(c)
	return presented.alg[key]
}
