// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"unheaded/pkg/cryptopolicy"
	"unheaded/pkg/httputil"
	"unheaded/pkg/vmquery"
)

// GET /api/v1/crypto/summary feeds the front page's crypto tile (ADR-160,
// "Views"): the first certificate to end on each host, each key's age
// against its limit, whether the links that run are the inventory's, and
// where a key exchange without a post-quantum part is offered or was used.
//
// Every number is read from VictoriaMetrics when asked, as the other tiles'
// are; the limits are the crypto policy's of this process (pkg/cryptopolicy:
// /etc/unheaded/crypto-policy.yaml, or the shipped one), never written here.
// The Grafana board "Crypto" (config/grafana/provisioning/dashboards/kingdom/
// 10_crypto.json) runs the same expressions; a test holds the two together.
const cryptoSummaryPath = "/api/v1/crypto/summary"

// The tile's PromQL. Only series that exist (wiki/Crypto-Policy.md, "What is
// measured"): the host facts of unheaded-crypto-facts, the daily comparison
// of crypto-inventory reconcile, and pkg/tls's handshake counter.
const (
	// Seconds until the first certificate on a host's disk ends.
	qCryptoCertEnds = `min by (host) (unheaded_crypto_cert_not_after_seconds) - time()`
	// Age in seconds of the oldest key file per host, directory and kind.
	qCryptoKeyAges = `time() - min by (host, path_class, kind) (unheaded_crypto_key_oldest_seconds)`
	// Kinds of live TLS link per service that the inventory does not have.
	qCryptoDrift = `max by (service) (unheaded_crypto_inventory_drift)`
	// Seconds since the live links were last compared with the inventory.
	qCryptoDriftChecked = `time() - max(unheaded_crypto_inventory_checked_seconds)`
	// 1 where sshd offers a key exchange without a post-quantum part.
	qCryptoSSHClassical = `max by (host) (unheaded_sshd_kex_classical_offered)`
	// TLS handshakes of the last day whose key exchange had no post-quantum
	// part (the alert CryptoOutboundClassical reads the group the same way),
	// and all of them.
	qCryptoTLSClassical = `sum(increase(unheaded_tls_handshakes_total{group!~".*MLKEM.*"}[1d]))`
	qCryptoTLSAll       = `sum(increase(unheaded_tls_handshakes_total[1d]))`

	// cryptoListMax is the most entries of each list in the answer; the
	// counts beside them are whole.
	cryptoListMax = 10
)

type cryptoLimits struct {
	CertWarnDays   int            `json:"cert_expiring_warn_days"`
	CertUrgentDays int            `json:"cert_expiring_urgent_days"`
	KeyMaxAgeDays  map[string]int `json:"key_max_age_days"`
}

// cryptoCertHost is the first certificate to end on a host: "ok",
// "expiring" (inside cert_expiring_warn), "urgent" (inside
// cert_expiring_urgent) or "expired".
type cryptoCertHost struct {
	Host     string  `json:"host"`
	DaysLeft float64 `json:"days_left"`
	State    string  `json:"state"`
}

// cryptoKey is the oldest key of a kind in one of a host's directories,
// against thresholds.key_max_age of its kind.
type cryptoKey struct {
	Host      string  `json:"host"`
	Where     string  `json:"where"` // path_class: the directory's name
	Kind      string  `json:"kind"`
	AgeDays   float64 `json:"age_days"`
	LimitDays int     `json:"limit_days"`
	Over      bool    `json:"over"`
}

type cryptoSummary struct {
	Timestamp    time.Time    `json:"timestamp"`
	Policy       cryptoLimits `json:"policy"`
	Certificates struct {
		// Count is the hosts that report; Hosts lists the first
		// cryptoListMax, the soonest to end first.
		Count int              `json:"count"`
		Hosts []cryptoCertHost `json:"hosts"`
	} `json:"certificates"`
	Keys struct {
		// Compared have a limit, OverLimit of them are past it;
		// WithoutLimit are of a kind the policy sets none for. Worst lists
		// the first cryptoListMax by share of their limit.
		Compared     int         `json:"compared"`
		OverLimit    int         `json:"over_limit"`
		WithoutLimit int         `json:"without_limit"`
		Worst        []cryptoKey `json:"worst"`
	} `json:"keys"`
	Links struct {
		// Services were compared with the inventory; DriftingCount of them
		// run a link it does not have. CheckedAgeSeconds is null when no
		// comparison is reported.
		Services          int      `json:"services"`
		DriftingCount     int      `json:"drifting_count"`
		Drifting          []string `json:"drifting"`
		CheckedAgeSeconds *float64 `json:"checked_age_seconds"`
	} `json:"links"`
	Classical struct {
		// SSHDReporting hosts say what their sshd offers; on SSHDCount of
		// them it offers a key exchange without a post-quantum part. The
		// TLS numbers are null when no handshake is counted.
		SSHDHosts     []string `json:"sshd_hosts"`
		SSHDCount     int      `json:"sshd_count"`
		SSHDReporting int      `json:"sshd_reporting"`
		TLSClassical  *float64 `json:"tls_classical_1d"`
		TLSAll        *float64 `json:"tls_handshakes_1d"`
	} `json:"classical"`
}

// vmVector runs a query and returns its samples with finite values.
func (s *Server) vmVector(ctx context.Context, promql string) ([]vmquery.Sample, error) {
	if s.vm == nil {
		return nil, errVictoria
	}
	samples, err := s.vm.Instant(ctx, promql)
	if err != nil {
		s.log.Debug().Err(err).Str("query", promql).Msg("victoriametrics query failed")
		return nil, errVictoria
	}
	out := samples[:0:0]
	for _, sm := range samples {
		if finite(sm.Value) != nil {
			out = append(out, sm)
		}
	}
	return out, nil
}

// keyLimit is the limit of a kind of key in days, as the generated alert
// KeyOverAge reads the policy (cmd/crypto-inventory/rules.go): a key whose
// kind cannot be told ("other") is held to the signing key's.
func keyLimit(p *cryptopolicy.Policy, kind string) (int, bool) {
	if kind == "other" {
		kind = "signing_key"
	}
	d, ok := p.Thresholds.KeyMaxAge[kind]
	return int(d), ok && d > 0
}

// certState names where a certificate stands against the policy's windows.
func certState(daysLeft float64, p *cryptopolicy.Policy) string {
	switch {
	case daysLeft <= 0:
		return "expired"
	case daysLeft <= float64(p.Thresholds.CertExpiringUrgent):
		return "urgent"
	case daysLeft <= float64(p.Thresholds.CertExpiringWarn):
		return "expiring"
	}
	return "ok"
}

func (s *Server) cryptoSummaryNow(ctx context.Context) (*cryptoSummary, error) {
	policy := s.cryptoPolicy()
	out := &cryptoSummary{Timestamp: time.Now().UTC()}
	out.Policy = cryptoLimits{CertWarnDays: int(policy.Thresholds.CertExpiringWarn), CertUrgentDays: int(policy.Thresholds.CertExpiringUrgent), KeyMaxAgeDays: map[string]int{}}
	for kind, d := range policy.Thresholds.KeyMaxAge {
		out.Policy.KeyMaxAgeDays[kind] = int(d)
	}

	// Certificates.
	certs, err := s.vmVector(ctx, qCryptoCertEnds)
	if err != nil {
		return nil, err
	}
	out.Certificates.Hosts = []cryptoCertHost{}
	for _, sm := range certs {
		host := topologyLabel(sm.Metric["host"])
		if host == "" {
			continue
		}
		left := sm.Value / 86400
		out.Certificates.Hosts = append(out.Certificates.Hosts, cryptoCertHost{Host: host, DaysLeft: left, State: certState(left, policy)})
	}
	slices.SortFunc(out.Certificates.Hosts, func(x, y cryptoCertHost) int {
		return cmp.Or(cmp.Compare(x.DaysLeft, y.DaysLeft), cmp.Compare(x.Host, y.Host))
	})
	out.Certificates.Count = len(out.Certificates.Hosts)
	out.Certificates.Hosts = out.Certificates.Hosts[:min(len(out.Certificates.Hosts), cryptoListMax)]

	// Keys.
	ages, err := s.vmVector(ctx, qCryptoKeyAges)
	if err != nil {
		return nil, err
	}
	out.Keys.Worst = []cryptoKey{}
	for _, sm := range ages {
		k := cryptoKey{Host: topologyLabel(sm.Metric["host"]), Where: topologyLabel(sm.Metric["path_class"]), Kind: topologyLabel(sm.Metric["kind"]), AgeDays: sm.Value / 86400}
		if k.Host == "" || k.Kind == "" {
			continue
		}
		limit, ok := keyLimit(policy, k.Kind)
		if !ok {
			out.Keys.WithoutLimit++
			continue
		}
		k.LimitDays, k.Over = limit, k.AgeDays > float64(limit)
		out.Keys.Compared++
		if k.Over {
			out.Keys.OverLimit++
		}
		out.Keys.Worst = append(out.Keys.Worst, k)
	}
	slices.SortFunc(out.Keys.Worst, func(x, y cryptoKey) int {
		return cmp.Or(cmp.Compare(y.AgeDays/float64(y.LimitDays), x.AgeDays/float64(x.LimitDays)),
			cmp.Compare(x.Host, y.Host), cmp.Compare(x.Where, y.Where), cmp.Compare(x.Kind, y.Kind))
	})
	out.Keys.Worst = out.Keys.Worst[:min(len(out.Keys.Worst), cryptoListMax)]

	// Links against the inventory.
	drift, err := s.vmVector(ctx, qCryptoDrift)
	if err != nil {
		return nil, err
	}
	out.Links.Drifting = []string{}
	for _, sm := range drift {
		name := topologyLabel(sm.Metric["service"])
		if name == "" {
			continue
		}
		out.Links.Services++
		if sm.Value > 0 {
			out.Links.Drifting = append(out.Links.Drifting, name)
		}
	}
	slices.Sort(out.Links.Drifting)
	out.Links.DriftingCount = len(out.Links.Drifting)
	out.Links.Drifting = out.Links.Drifting[:min(len(out.Links.Drifting), cryptoListMax)]
	if out.Links.CheckedAgeSeconds, err = s.vmScalar(ctx, qCryptoDriftChecked); err != nil {
		return nil, err
	}

	// Classical key exchange.
	sshd, err := s.vmVector(ctx, qCryptoSSHClassical)
	if err != nil {
		return nil, err
	}
	out.Classical.SSHDHosts = []string{}
	for _, sm := range sshd {
		host := topologyLabel(sm.Metric["host"])
		if host == "" {
			continue
		}
		out.Classical.SSHDReporting++
		if sm.Value > 0 {
			out.Classical.SSHDHosts = append(out.Classical.SSHDHosts, host)
		}
	}
	slices.Sort(out.Classical.SSHDHosts)
	out.Classical.SSHDCount = len(out.Classical.SSHDHosts)
	out.Classical.SSHDHosts = out.Classical.SSHDHosts[:min(len(out.Classical.SSHDHosts), cryptoListMax)]
	if out.Classical.TLSClassical, err = s.vmScalar(ctx, qCryptoTLSClassical); err != nil {
		return nil, err
	}
	if out.Classical.TLSAll, err = s.vmScalar(ctx, qCryptoTLSAll); err != nil {
		return nil, err
	}
	return out, nil
}

// handleCryptoSummary serves GET /api/v1/crypto/summary. Without
// VictoriaMetrics, or when one of its answers fails, it answers 503
// {"error":"victoriametrics unavailable"}: half a tile would read as "nothing
// is over its limit".
func (s *Server) handleCryptoSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sum, err := s.cryptoSummaryNow(r.Context())
	if err != nil {
		writeVictoriaDown(w)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, sum)
}
