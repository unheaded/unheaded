// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"unheaded/pkg/cryptopolicy"
)

// vec is an instant vector: each row is its labels ("k=v,k=v") and a value.
func vec(rows ...string) string {
	var out []string
	for i := 0; i+1 < len(rows); i += 2 {
		labels := map[string]string{}
		for _, kv := range strings.Split(rows[i], ",") {
			if k, v, ok := strings.Cut(kv, "="); ok {
				labels[k] = v
			}
		}
		m, _ := json.Marshal(labels)
		out = append(out, fmt.Sprintf(`{"metric":%s,"value":[1700000000,%q]}`, m, rows[i+1]))
	}
	return "[" + strings.Join(out, ",") + "]"
}

const day = 86400

func days(n float64) string { return fmt.Sprintf("%g", n*day) }

// cryptoVM is a VictoriaMetrics that holds two hosts' crypto facts.
func cryptoVM() *fakeVM {
	return &fakeVM{answers: map[string]string{
		qCryptoCertEnds: vec("host=east", days(400), "host=west", days(20), "host=north", days(3), "host=south", days(-1)),
		qCryptoKeyAges: vec(
			"host=west,path_class=wireguard,kind=wireguard_psk", days(56), // limit 8d: seven times over
			"host=east,path_class=wireguard,kind=wireguard_psk", days(4),
			"host=west,path_class=keys,kind=service_token_key", days(300), // limit 365d
			"host=west,path_class=keys,kind=other", days(800), // held to the signing key's 730d
			"host=west,path_class=keys,kind=signing_key", days(31),
			"host=west,path_class=tls,kind=tls_key", days(42), // no limit in the policy
			"host=west,path_class=wireguard,kind=wireguard_key", days(272),
		),
		qCryptoDrift:        vec("service=akira", "0", "service=wotan", "2", "service=timeguru", "0"),
		qCryptoDriftChecked: one("48975"),
		qCryptoSSHClassical: vec("host=east", "0", "host=west", "1"),
		qCryptoTLSClassical: one("5"),
		qCryptoTLSAll:       one("10137"),
	}}
}

type cryptoBody struct {
	Policy struct {
		Warn   int            `json:"cert_expiring_warn_days"`
		Urgent int            `json:"cert_expiring_urgent_days"`
		Keys   map[string]int `json:"key_max_age_days"`
	} `json:"policy"`
	Certificates struct {
		Count int `json:"count"`
		Hosts []struct {
			Host     string  `json:"host"`
			DaysLeft float64 `json:"days_left"`
			State    string  `json:"state"`
		} `json:"hosts"`
	} `json:"certificates"`
	Keys struct {
		Compared     int `json:"compared"`
		OverLimit    int `json:"over_limit"`
		WithoutLimit int `json:"without_limit"`
		Worst        []struct {
			Host      string  `json:"host"`
			Where     string  `json:"where"`
			Kind      string  `json:"kind"`
			AgeDays   float64 `json:"age_days"`
			LimitDays int     `json:"limit_days"`
			Over      bool    `json:"over"`
		} `json:"worst"`
	} `json:"keys"`
	Links struct {
		Services          int      `json:"services"`
		DriftingCount     int      `json:"drifting_count"`
		Drifting          []string `json:"drifting"`
		CheckedAgeSeconds *float64 `json:"checked_age_seconds"`
	} `json:"links"`
	Classical struct {
		SSHDHosts     []string `json:"sshd_hosts"`
		SSHDCount     int      `json:"sshd_count"`
		SSHDReporting int      `json:"sshd_reporting"`
		TLSClassical  *float64 `json:"tls_classical_1d"`
		TLSAll        *float64 `json:"tls_handshakes_1d"`
	} `json:"classical"`
}

func getCrypto(t *testing.T, s *Server) (int, cryptoBody, string) {
	t.Helper()
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, cryptoSummaryPath, nil))
	var body cryptoBody
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body, w.Body.String()
}

// The tile's numbers need a login like the other tiles' (any reader), and
// nothing writes through the route.
func TestCryptoSummaryNeedsALogin(t *testing.T) {
	hs := httptest.NewServer(cryptoVM())
	t.Cleanup(hs.Close)
	e := newBFFEnv(t, func(c *Config) { c.VMUrl = hs.URL })
	if rec := e.do(http.MethodGet, cryptoSummaryPath, "", nil); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "wireguard") {
		t.Fatalf("nobody: %d %s", rec.Code, rec.Body)
	}
	for _, role := range []string{"viewer", "observer", "operator", "admin"} {
		rec := e.do(http.MethodGet, cryptoSummaryPath, "", nil, e.login(t, role, role))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "wireguard_psk") {
			t.Errorf("%s: %d %s", role, rec.Code, rec.Body)
		}
	}
	if rec := e.do(http.MethodGet, cryptoSummaryPath, "", nil, e.login(t, "passerby", "guest")); rec.Code != http.StatusForbidden {
		t.Errorf("a login without a role: %d, want 403", rec.Code)
	}
	op := e.login(t, "op2", "operator")
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		if rec := e.do(m, cryptoSummaryPath, "{}", xrw, op); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d, want 405", m, rec.Code)
		}
	}
}

func TestCryptoSummaryASaneAnswer(t *testing.T) {
	s := newVMServer(t, cryptoVM())
	code, b, raw := getCrypto(t, s)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, raw)
	}
	// The limits are the shipped policy's.
	if b.Policy.Warn != 30 || b.Policy.Urgent != 7 || b.Policy.Keys["wireguard_psk"] != 8 || b.Policy.Keys["service_token_key"] != 365 || b.Policy.Keys["signing_key"] != 730 {
		t.Errorf("policy: %+v", b.Policy)
	}
	// Certificates: per host, the one that ends first first.
	var certs []string
	for _, h := range b.Certificates.Hosts {
		certs = append(certs, fmt.Sprintf("%s %.0f %s", h.Host, h.DaysLeft, h.State))
	}
	if got := strings.Join(certs, "; "); got != "south -1 expired; north 3 urgent; west 20 expiring; east 400 ok" {
		t.Errorf("certificates: %s", got)
	}
	// Keys: each against its kind's limit, the fullest first.
	if b.Keys.Compared != 5 || b.Keys.OverLimit != 2 || b.Keys.WithoutLimit != 2 {
		t.Errorf("keys: compared %d, over %d, without a limit %d; want 5, 2, 2", b.Keys.Compared, b.Keys.OverLimit, b.Keys.WithoutLimit)
	}
	var keys []string
	for _, k := range b.Keys.Worst {
		keys = append(keys, fmt.Sprintf("%s/%s/%s %.0f of %d %v", k.Host, k.Where, k.Kind, k.AgeDays, k.LimitDays, k.Over))
	}
	want := "west/wireguard/wireguard_psk 56 of 8 true; west/keys/other 800 of 730 true; west/keys/service_token_key 300 of 365 false; east/wireguard/wireguard_psk 4 of 8 false; west/keys/signing_key 31 of 730 false"
	if got := strings.Join(keys, "; "); got != want {
		t.Errorf("keys:\n%s\nwant\n%s", got, want)
	}
	// Links: what runs against the inventory.
	if b.Links.Services != 3 || b.Links.DriftingCount != 1 || strings.Join(b.Links.Drifting, ",") != "wotan" || b.Links.CheckedAgeSeconds == nil || *b.Links.CheckedAgeSeconds != 48975 {
		t.Errorf("links: %+v", b.Links)
	}
	// Classical key exchange: offered by sshd, and used on TLS.
	if strings.Join(b.Classical.SSHDHosts, ",") != "west" || b.Classical.SSHDCount != 1 || b.Classical.SSHDReporting != 2 ||
		b.Classical.TLSClassical == nil || *b.Classical.TLSClassical != 5 || b.Classical.TLSAll == nil || *b.Classical.TLSAll != 10137 {
		t.Errorf("classical: %+v", b.Classical)
	}
}

// A threshold is the policy's, written once: another policy, other verdicts
// from the same readings.
func TestCryptoSummaryJudgesByThePolicy(t *testing.T) {
	s := newVMServer(t, cryptoVM())
	p := *cryptopolicy.Default()
	p.Thresholds = cryptopolicy.Thresholds{CertExpiringWarn: 500, CertExpiringUrgent: 25,
		KeyMaxAge: map[string]cryptopolicy.Days{"wireguard_psk": 90, "signing_key": 900, "tls_key": 30}}
	s.cryptoPolicy = func() *cryptopolicy.Policy { return &p }
	_, b, _ := getCrypto(t, s)
	states := map[string]string{}
	for _, h := range b.Certificates.Hosts {
		states[h.Host] = h.State
	}
	if states["east"] != "expiring" || states["west"] != "urgent" || states["north"] != "urgent" || states["south"] != "expired" {
		t.Errorf("certificates under warn 500d, urgent 25d: %v", states)
	}
	// wireguard_psk 56 of 90: inside. other 800 of 900: inside. tls_key now
	// has a limit, and 42 of 30 is over. service_token_key has none now.
	if b.Keys.Compared != 5 || b.Keys.OverLimit != 1 || b.Keys.WithoutLimit != 2 || b.Keys.Worst[0].Kind != "tls_key" || !b.Keys.Worst[0].Over || b.Keys.Worst[0].LimitDays != 30 {
		t.Errorf("keys under another policy: %+v", b.Keys)
	}
	if b.Policy.Warn != 500 || b.Policy.Keys["wireguard_psk"] != 90 {
		t.Errorf("the answer does not carry the limits it judged by: %+v", b.Policy)
	}
}

// VictoriaMetrics unreachable is said: 503, never a tile of zeros.
func TestCryptoSummaryWhenVictoriaMetricsIsUnreachable(t *testing.T) {
	for name, s := range map[string]*Server{
		"no --vm-url": newTestServer(t),
		"down": func() *Server {
			vm := cryptoVM()
			vm.down.Store(true)
			return newVMServer(t, vm)
		}(),
		"gone": func() *Server {
			hs := httptest.NewServer(cryptoVM())
			cfg := DefaultConfig()
			cfg.WotanAddr, cfg.VMUrl = "localhost:19999", hs.URL
			srv, err := NewServer(cfg, testLogger())
			if err != nil {
				t.Fatal(err)
			}
			hs.Close()
			return srv
		}(),
	} {
		code, _, raw := getCrypto(t, s)
		if code != http.StatusServiceUnavailable || !strings.Contains(raw, `"error":"victoriametrics unavailable"`) {
			t.Errorf("%s: %d %s", name, code, raw)
		}
		for _, word := range []string{"certificates", "keys", "links", "classical"} {
			if strings.Contains(raw, word) {
				t.Errorf("%s: the refusal carries %q", name, word)
			}
		}
	}
	// One query of the seven failing fails the answer: half a tile would
	// read as "nothing over its limit".
	for _, q := range []string{qCryptoCertEnds, qCryptoKeyAges, qCryptoDrift, qCryptoDriftChecked, qCryptoSSHClassical, qCryptoTLSClassical, qCryptoTLSAll} {
		vm := cryptoVM()
		vm.answers[q] = `{"not":"a vector"}`
		if code, _, raw := getCrypto(t, newVMServer(t, vm)); code != http.StatusServiceUnavailable {
			t.Errorf("with %s unreadable: %d %s", q, code, raw)
		}
	}
}

// A VictoriaMetrics that answers and holds no crypto series: empty lists and
// nulls ("not reported"), never a zero that reads as "all is well".
func TestCryptoSummaryWithNothingReported(t *testing.T) {
	code, b, raw := getCrypto(t, newVMServer(t, &fakeVM{}))
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, raw)
	}
	if b.Certificates.Hosts == nil || b.Keys.Worst == nil || b.Links.Drifting == nil || b.Classical.SSHDHosts == nil {
		t.Errorf("a list is null: %s", raw)
	}
	if len(b.Certificates.Hosts)+len(b.Keys.Worst)+len(b.Links.Drifting)+len(b.Classical.SSHDHosts)+b.Keys.Compared+b.Links.Services+b.Classical.SSHDReporting != 0 {
		t.Errorf("something from nothing: %s", raw)
	}
	if b.Links.CheckedAgeSeconds != nil || b.Classical.TLSClassical != nil || b.Classical.TLSAll != nil {
		t.Errorf("a number where nothing was reported: %s", raw)
	}
	for _, null := range []string{`"checked_age_seconds":null`, `"tls_classical_1d":null`, `"tls_handshakes_1d":null`} {
		if !strings.Contains(raw, null) {
			t.Errorf("%s is not in %s", null, raw)
		}
	}
}

// The answer is bounded whatever VictoriaMetrics holds, and the counts stay
// whole.
func TestCryptoSummaryIsBounded(t *testing.T) {
	vm := cryptoVM()
	var keys, certs, drift, sshd []string
	for i := range 300 {
		keys = append(keys, fmt.Sprintf("host=h%03d,path_class=wireguard,kind=wireguard_psk", i), days(float64(9+i)))
		certs = append(certs, fmt.Sprintf("host=h%03d", i), days(float64(i)))
		drift = append(drift, fmt.Sprintf("service=s%03d", i), "1")
		sshd = append(sshd, fmt.Sprintf("host=h%03d", i), "1")
	}
	keys = append(keys, "host="+strings.Repeat("x", 500)+",path_class=a\x1bb,kind=wireguard_psk", days(5000))
	vm.answers[qCryptoKeyAges], vm.answers[qCryptoCertEnds] = vec(keys...), vec(certs...)
	vm.answers[qCryptoDrift], vm.answers[qCryptoSSHClassical] = vec(drift...), vec(sshd...)
	code, b, raw := getCrypto(t, newVMServer(t, vm))
	if code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	if len(b.Keys.Worst) != cryptoListMax || b.Keys.Compared != 301 || b.Keys.OverLimit != 301 {
		t.Errorf("keys: %d listed, %d compared, %d over", len(b.Keys.Worst), b.Keys.Compared, b.Keys.OverLimit)
	}
	if k := b.Keys.Worst[0]; len(k.Host) != topologyLabelMax || k.Where != "ab" {
		t.Errorf("the worst key's labels were not cut and cleaned: %d bytes, %q", len(k.Host), k.Where)
	}
	if len(b.Certificates.Hosts) != cryptoListMax || b.Certificates.Count != 300 || b.Certificates.Hosts[0].Host != "h000" {
		t.Errorf("certificates: %d listed, first %+v", len(b.Certificates.Hosts), b.Certificates.Hosts[0])
	}
	if len(b.Links.Drifting) != cryptoListMax || b.Links.DriftingCount != 300 || b.Links.Services != 300 {
		t.Errorf("links: %d listed of %d", len(b.Links.Drifting), b.Links.DriftingCount)
	}
	if len(b.Classical.SSHDHosts) != cryptoListMax || b.Classical.SSHDCount != 300 {
		t.Errorf("sshd: %d listed of %d", len(b.Classical.SSHDHosts), b.Classical.SSHDCount)
	}
	if len(raw) > 16<<10 {
		t.Errorf("the answer is %d bytes", len(raw))
	}
}
