// SPDX-License-Identifier: GPL-3.0-or-later

package tls

import "crypto/tls"

// (n) inside unheaded/pkg/tls the profile functions are called bare.
func ApplyStrict(cfg *tls.Config) *tls.Config { return cfg }

func bare() *tls.Config {
	cfg := &tls.Config{}
	ApplyStrict(cfg)
	return cfg
}

// (n) pkg/tls's own ApplyOutbound sets a TLS 1.2 floor for clients of other
// people's servers: third-party, not a finding.
func ApplyOutbound(cfg *tls.Config) *tls.Config {
	cfg.MinVersion = tls.VersionTLS12
	return cfg
}

// (n) the same floor anywhere else in pkg/tls is ours, and a finding.
func weakFloor(cfg *tls.Config) {
	cfg.MinVersion = tls.VersionTLS12
}
