// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"crypto/tls"
	"os"
	"strings"

	pqtls "unheaded/pkg/tls"
)

// httpTLSConfig is the HTTP listener's TLS (the Browser profile, ADR-159
// ruling 2): TLS 1.3, the ML-KEM-1024 groups and X25519MLKEM768, because
// VictoriaMetrics and curl reach /metrics and the API; a classical-only client
// is refused. Callers show a certificate as rule says (ADR-168 D8).
func httpTLSConfig(cert tls.Certificate, rule *pqtls.ClientCerts) *tls.Config {
	return rule.Install(pqtls.ApplyBrowser(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}))
}

// grpcTLSConfig is the gRPC listener's TLS (ADR-105 Strict): TLS 1.3 and
// hybrid groups only. Both ends are our Go binaries (wotan-client), so a
// classical-only peer is refused instead of downgraded. Callers show a
// certificate under the same rule as on the HTTP listener.
func grpcTLSConfig(cert tls.Certificate, rule *pqtls.ClientCerts) *tls.Config {
	return rule.Install(pqtls.ApplyStrict(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}))
}

// grpcCertFiles picks the gRPC listener's certificate and key. The flags
// win. Without them: the mesh pair that lies beside the HTTP listener's
// (<name>-mesh.pem and <name>-mesh-key.pem, as cert-gen writes them) when
// both files are there, else the HTTP listener's own. mesh reports the
// second case. So a deployment starts using its ML-DSA-87 certificate the
// day its certificates are reissued, with no change to the command line.
func grpcCertFiles(httpCert, httpKey, flagCert, flagKey string) (cert, key string, mesh bool) {
	if flagCert != "" && flagKey != "" {
		return flagCert, flagKey, false
	}
	base, ok := strings.CutSuffix(httpCert, ".pem")
	if !ok {
		return httpCert, httpKey, false
	}
	mc, mk := base+"-mesh.pem", base+"-mesh-key.pem"
	if _, err := os.Stat(mc); err != nil {
		return httpCert, httpKey, false
	}
	if _, err := os.Stat(mk); err != nil {
		return httpCert, httpKey, false
	}
	return mc, mk, true
}
