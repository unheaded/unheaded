// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"unheaded/pkg/cryptopolicy"
	"unheaded/pkg/metrics"
	"unheaded/pkg/metrics/auto"
	"unheaded/pkg/metrics/prom"
	"unheaded/pkg/tls/aes256"
)

// What this package's links negotiate, counted (ADR-160 layer A). ApplyStrict,
// ApplyBrowser and ApplyOutbound install it, so a service neither opts in nor
// can forget. Rules the tests hold it to:
//
//   - it never changes a handshake: a panic here is recovered and counted;
//   - every label value comes from a fixed list; a peer's address is in the
//     refusal log line and never in a label;
//   - a flood of refusals is counted in full and logged a few lines a second.
//
// The series are on the default registry, which every service's /metrics
// serves. wiki/Crypto-Policy.md lists them.
var (
	handshakes = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_tls_handshakes_total",
		Help: "TLS connections whose parameters were settled, by role, profile and what was negotiated; verdict is the crypto policy's: ok, excepted or below_policy",
	}, []string{"role", "profile", "version", "group", "suite", "cert_alg", "verdict"})
	refusals = auto.NewCounterVec(prom.CounterOpts{
		Name: "unheaded_tls_refused_total",
		Help: "TLS handshakes this end refused because of the crypto policy, by profile and reason: no_allowed_group, version or suite",
	}, []string{"profile", "reason"})
	refusalsNotLogged = auto.NewCounter(prom.CounterOpts{
		Name: "unheaded_tls_refused_log_dropped_total",
		Help: "Lines about refused TLS handshakes (a few a second from one address) and HTTP/2 faults (a few a second in all) that were not logged",
	})
	observerErrors = auto.NewCounter(prom.CounterOpts{
		Name: "unheaded_tls_observer_errors_total",
		Help: "Times the TLS observer itself failed; the handshakes were not affected",
	})
	certNotAfter = auto.NewGaugeVec(prom.GaugeOpts{
		Name: "unheaded_tls_cert_not_after_seconds",
		Help: "When a loaded certificate ends, as Unix time; the earliest one per label set",
	}, []string{"role", "kind", "cert_alg"})
	// Registered by observeProcess once it has been measured: a gauge that
	// said 0 until then would be CryptoSuiteReorderLost's alarm in a process
	// that has not spoken TLS yet.
	reorderActive = prom.NewGauge(prom.GaugeOpts{
		Name: "unheaded_tls_suite_reorder_active",
		Help: "1 when a default TLS 1.3 handshake in this process settles on AES-256 (pkg/tls/aes256), else 0",
	})
	policyInfo = auto.NewGaugeVec(prom.GaugeOpts{
		Name: "unheaded_crypto_policy_info",
		Help: "Always 1: the crypto policy this process runs under; source is embedded or file",
	}, []string{"profile", "version", "source"})
)

const (
	roleServer = "server"
	roleClient = "client"

	profileOutbound = "outbound"

	reasonGroup   = "no_allowed_group"
	reasonVersion = "version"
	reasonSuite   = "suite"

	labelOther   = "other"
	labelUnknown = "unknown"
	labelNone    = "none"

	verdictOK       = "ok"
	verdictExcepted = "excepted"
	verdictBelow    = "below_policy"
)

// labelValues are all the values the negotiated labels can take.
var labelValues = func() map[string][]string {
	m := map[string][]string{
		"version":  {"1.3", "1.2", labelOther},
		"group":    {labelNone, labelOther},
		"suite":    {labelOther},
		"cert_alg": {"ML-DSA-87", "ML-DSA-65", "ML-DSA-44", "ECDSA-P256", "ECDSA-P384", "ECDSA-P521", "Ed25519", "RSA", labelUnknown, labelOther},
	}
	for name := range groupIDs {
		m["group"] = append(m["group"], name)
	}
	for _, s := range tls.CipherSuites() {
		m["suite"] = append(m["suite"], s.Name)
	}
	return m
}()

func versionLabel(v uint16) string {
	switch v {
	case tls.VersionTLS13:
		return "1.3"
	case tls.VersionTLS12:
		return "1.2"
	}
	return labelOther
}

func groupLabel(id tls.CurveID) string {
	if id == 0 {
		return labelNone // RSA key exchange, or a TLS 1.2 resumption
	}
	for name, g := range groupIDs {
		if g == id {
			return name
		}
	}
	return labelOther
}

func suiteLabel(id uint16) string {
	if name := tls.CipherSuiteName(id); slices.Contains(labelValues["suite"], name) {
		return name
	}
	return labelOther
}

func certLabel(alg string) string {
	if slices.Contains(labelValues["cert_alg"], alg) {
		return alg
	}
	if alg == "" {
		return labelUnknown
	}
	return labelOther
}

// verdict is the policy's judgement of a settled connection. A value that is
// unknown is not judged. excepted means every value below the policy has a
// running exception.
func verdict(p *cryptopolicy.Policy, link, version, group, suite, cert string, now time.Time) string {
	if ok, _ := p.Allows(link, version, "", "", ""); !ok {
		return verdictBelow
	}
	if cert == labelUnknown {
		cert = ""
	}
	out := verdictOK
	for _, one := range [][3]string{{group, "", ""}, {"", suite, ""}, {"", "", cert}} {
		if ok, _ := p.Allows(link, "", one[0], one[1], one[2]); ok {
			continue
		}
		if _, running := p.Exception(one[0]+one[1]+one[2], link, now); !running {
			return verdictBelow
		}
		out = verdictExcepted
	}
	return out
}

// countHandshake adds a settled connection to its series. It is a variable so
// that a test can make it fail.
var countHandshake = func(role, profile string, cs tls.ConnectionState, certAlg string) {
	version, group, suite, cert := versionLabel(cs.Version), groupLabel(cs.CurveID), suiteLabel(cs.CipherSuite), certLabel(certAlg)
	now := time.Now()
	v := verdict(policy(), profile, version, group, suite, cert, now)
	if role == roleServer && len(cs.PeerCertificates) > 0 {
		// Mutual TLS: the client's certificate is judged as well, and the
		// worse of the two is what the series says.
		v = worse(v, verdict(policy(), profile, version, group, suite, certLabel(CertAlg(cs.PeerCertificates[0])), now))
	}
	handshakes.WithLabelValues(role, profile, version, group, suite, cert, v).Inc()
}

func worse(a, b string) string {
	for _, v := range []string{verdictBelow, verdictExcepted} {
		if a == v || b == v {
			return v
		}
	}
	return verdictOK
}

// guarded runs an observer so that nothing it does reaches the handshake.
func guarded(observe func()) {
	defer func() {
		if recover() != nil {
			observerErrors.Inc()
		}
	}()
	observe()
}

// fresh reports whether no observer has counted cs yet, and counted returns
// cs marked as counted. A profile put over another wraps its hook, and one
// connection must be counted once, under the last profile. crypto/tls always
// sets the deprecated NegotiatedProtocolIsMutual, so clearing it on the copy
// handed to the inner hooks is a mark nothing else uses; a test fails if a Go
// release stops setting it.
func fresh(cs tls.ConnectionState) bool {
	return cs.NegotiatedProtocolIsMutual //nolint:staticcheck // deprecated because it is always true, which is the point
}

func counted(cs tls.ConnectionState) tls.ConnectionState {
	cs.NegotiatedProtocolIsMutual = false //nolint:staticcheck // see fresh
	return cs
}

// observe makes cfg count its connections under profile. It wraps the
// VerifyConnection cfg has, which crypto/tls calls on both ends, for every
// connection (resumed ones too), when all parameters are settled.
func observe(cfg *tls.Config, profile string) {
	prev := cfg.VerifyConnection
	own := sync.OnceValue(func() string { return ownCertAlg(cfg) })
	var last atomic.Pointer[string] // the algorithm of the last certificate presented
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if fresh(cs) {
			guarded(func() {
				observeProcess()
				// A server asks for a client certificate only with ClientAuth
				// set; a client always sees the server's certificate. ClientAuth
				// is read from the config the profile was put on: set it there,
				// not on a clone.
				if len(cs.PeerCertificates) == 0 || cfg.ClientAuth != tls.NoClientCert {
					alg := presentedAlg(cs)
					if alg != "" {
						last.Store(&alg)
					} else if alg = own(); alg == "" {
						// A resumed session presents none, and this config picks
						// its certificate at the handshake: the last one it did.
						// With several names on one config that can be another
						// name's; the full handshake before was judged by its own.
						if p := last.Load(); p != nil {
							alg = *p
						}
					}
					countHandshake(roleServer, profile, cs, alg)
				} else {
					countHandshake(roleClient, profile, cs, CertAlg(cs.PeerCertificates[0]))
				}
			})
		}
		if prev != nil {
			return prev(counted(cs))
		}
		return nil
	}
}

// ownCertAlg is the algorithm of a config's certificates: the weakest when
// there are several kinds (which one a session was made with is not known),
// "" when it has none of its own.
func ownCertAlg(cfg *tls.Config) string {
	alg := ""
	for i := range cfg.Certificates {
		leaf := leafOf(&cfg.Certificates[i])
		if leaf == nil {
			return ""
		}
		a := CertAlg(leaf)
		if ok, _ := policy().Allows(cryptopolicy.LinkStrict, "", "", "", a); !ok {
			return a
		}
		alg = a
	}
	return alg
}

func leafOf(c *tls.Certificate) *x509.Certificate {
	if c.Leaf != nil {
		return c.Leaf
	}
	if len(c.Certificate) == 0 {
		return nil
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return nil
	}
	return leaf
}

var processOnce sync.Once

// observeProcess sets the two gauges that describe the process. They wait for
// its first listener or handshake: the self-check behind the first makes a
// handshake of its own, which a command that never speaks TLS need not pay
// for.
func observeProcess() {
	processOnce.Do(func() {
		if aes256.Active() {
			reorderActive.Set(1)
		}
		prom.MustRegister(reorderActive)
		p := policy()
		source := "file"
		if p.Source == cryptopolicy.SourceEmbedded {
			source = cryptopolicy.SourceEmbedded
		}
		policyInfo.WithLabelValues(p.Profile, strconv.Itoa(p.Version), source).Set(1)
	})
}

// ---- refusals ----

// refusalLog is where refused handshakes are logged; nil is the process's
// logger.
var refusalLog atomic.Pointer[zerolog.Logger]

const (
	refusalLinesPerSecond = 5   // from one address
	maxRefusalAddrs       = 256 // addresses logged in one second
)

var refusalLimit struct {
	sync.Mutex
	second int64
	lines  map[string]int
}

func resetRefusalLimit() {
	refusalLimit.Lock()
	defer refusalLimit.Unlock()
	refusalLimit.second, refusalLimit.lines = 0, nil
}

// mayLog says whether a refusal of host is still logged this second.
func mayLog(host string, now time.Time) bool {
	refusalLimit.Lock()
	defer refusalLimit.Unlock()
	if s := now.Unix(); s != refusalLimit.second || refusalLimit.lines == nil {
		refusalLimit.second, refusalLimit.lines = s, map[string]int{}
	}
	n, known := refusalLimit.lines[host]
	if n >= refusalLinesPerSecond || (!known && len(refusalLimit.lines) >= maxRefusalAddrs) {
		return false
	}
	refusalLimit.lines[host] = n + 1
	return true
}

// refused counts a refusal and logs it.
func refused(r Refusal, now func() time.Time) {
	refusals.WithLabelValues(r.Profile, r.Reason).Inc()
	host, remote := "", ""
	if r.Remote != nil {
		remote = r.Remote.String()
		host = remote
		if h, _, err := net.SplitHostPort(remote); err == nil {
			host = h
		}
	}
	if !mayLog(host, now()) {
		refusalsNotLogged.Inc()
		return
	}
	l := refusalLog.Load()
	if l == nil {
		l = &log.Logger
	}
	e := l.Warn().Str("profile", r.Profile).Str("reason", r.Reason).Str("remote", remote)
	if r.Suite != 0 {
		e = e.Str("suite", suiteLabel(r.Suite))
	} else {
		// At most a few dozen entries on the wire, and the log keeps 16.
		offered := make([]string, 0, 16)
		for _, g := range r.Offered[:min(len(r.Offered), 16)] {
			offered = append(offered, g.String())
		}
		e = e.Strs("offered", offered)
	}
	e.Msg("TLS handshake refused by the crypto policy")
}

// helloRefusal says why no hello like chi can be served by a TLS 1.3 server
// with these groups, or "" when one can.
func helloRefusal(chi *tls.ClientHelloInfo, allowed []tls.CurveID) string {
	if len(chi.SupportedVersions) > 0 && !slices.Contains(chi.SupportedVersions, tls.VersionTLS13) {
		return reasonVersion
	}
	for _, g := range chi.SupportedCurves {
		if slices.Contains(allowed, g) {
			return ""
		}
	}
	return reasonGroup
}

// observeHellos makes a server config this package does not listen for itself
// (gRPC's credentials do) report the hellos crypto/tls will refuse. The hook
// decides nothing: crypto/tls goes on with the config it has. NewListener has
// its own.
func observeHellos(cfg *tls.Config) *tls.Config {
	profile := profileOf(cfg.CurvePreferences)
	if profile == "" {
		return cfg
	}
	prev, allowed := cfg.GetConfigForClient, slices.Clone(cfg.CurvePreferences)
	cfg.GetConfigForClient = func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
		if reason := helloRefusal(chi, allowed); reason != "" {
			reportRefusal(profile, reason, chi)
		}
		if prev != nil {
			return prev(chi)
		}
		return nil, nil
	}
	return cfg
}

// ---- certificates ----

type certSource struct{ role, kind, source string }

var certs struct {
	sync.Mutex
	// ends is, per source, the earliest end per certificate algorithm.
	ends map[certSource]map[string]time.Time
}

func resetCerts() {
	certs.Lock()
	defer certs.Unlock()
	certs.ends = nil
	for _, role := range []string{roleServer, roleClient} {
		certNotAfter.DeletePartialMatch(metrics.Labels{"role": role})
	}
}

// NoteCertificates records when the certificates in pems end. role is "server"
// or "client", kind "leaf" or "ca", and source names where they were loaded
// from (a file, a listener): noting a source again replaces what it held, so a
// reissued certificate takes the old one's place. pkg/tls notes what it loads
// itself; a package that loads its own calls this.
func NoteCertificates(role, kind, source string, pems ...[]byte) {
	var list []*x509.Certificate
	for _, b := range pems {
		for block, rest := pem.Decode(b); block != nil; block, rest = pem.Decode(rest) {
			if block.Type != "CERTIFICATE" {
				continue
			}
			if c, err := x509.ParseCertificate(block.Bytes); err == nil {
				list = append(list, c)
			}
		}
	}
	noteCerts(role, kind, source, list)
}

func noteCerts(role, kind, source string, list []*x509.Certificate) {
	if (role != roleServer && role != roleClient) || (kind != "leaf" && kind != "ca") {
		return
	}
	certs.Lock()
	defer certs.Unlock()
	if certs.ends == nil {
		certs.ends = map[certSource]map[string]time.Time{}
	}
	key := certSource{role, kind, source}
	ends := map[string]time.Time{}
	for _, c := range list {
		alg := certLabel(CertAlg(c))
		if old, ok := ends[alg]; !ok || c.NotAfter.Before(old) {
			ends[alg] = c.NotAfter
		}
	}
	if len(ends) == 0 {
		delete(certs.ends, key)
	} else {
		certs.ends[key] = ends
	}
	earliest := map[string]time.Time{}
	for k, m := range certs.ends {
		if k.role != role || k.kind != kind {
			continue
		}
		for alg, end := range m {
			if old, ok := earliest[alg]; !ok || end.Before(old) {
				earliest[alg] = end
			}
		}
	}
	for _, alg := range labelValues["cert_alg"] {
		if end, ok := earliest[alg]; ok {
			certNotAfter.WithLabelValues(role, kind, alg).Set(float64(end.Unix()))
		} else {
			certNotAfter.DeletePartialMatch(metrics.Labels{"role": role, "kind": kind, "cert_alg": alg})
		}
	}
}

// noteServer notes the certificates of a config about to serve at addr.
func noteServer(cfg *tls.Config, addr string) {
	guarded(func() {
		observeProcess()
		var list []*x509.Certificate
		for i := range cfg.Certificates {
			if leaf := leafOf(&cfg.Certificates[i]); leaf != nil {
				list = append(list, leaf)
			}
		}
		noteCerts(roleServer, "leaf", addr, list)
	})
}
