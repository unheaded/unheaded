// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const testScrape = "scrape_configs:\n  - {job_name: wotan, scheme: https}\n  - {job_name: node, scheme: http}\n  - {job_name: akira, scheme: https}\n"

// rulesWith renders the rules of a small repository whose policy is the
// shipped one after edit.
func rulesWith(t *testing.T, scrape string, edit func(string) string) ([]byte, error) {
	t.Helper()
	b, err := os.ReadFile("../../config/crypto-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	top := t.TempDir()
	for name, text := range map[string]string{policyFile: edit(string(b)), scrapeFile: scrape} {
		p := filepath.Join(top, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return generateRules(top)
}

func same(s string) string { return s }

type parsedRule struct {
	Alert, Expr, For    string
	Labels, Annotations map[string]string
}

func parseRules(t *testing.T, b []byte) map[string]parsedRule {
	t.Helper()
	var doc struct {
		Groups []struct {
			Name  string
			Rules []parsedRule
		}
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatalf("the generated rules are not YAML: %v", err)
	}
	out := map[string]parsedRule{}
	for _, r := range doc.Groups[0].Rules {
		out[r.Alert] = r
	}
	return out
}

func TestRulesAreDeterministicAndComplete(t *testing.T) {
	a, err := rulesWith(t, testScrape, same)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := rulesWith(t, testScrape, same)
	if !bytes.Equal(a, b) {
		t.Fatal("the same policy gave two files")
	}
	rules := parseRules(t, a)
	for _, name := range []string{"CryptoBelowPolicy", "CryptoDowngradeRefused", "MTLSNotRequired", "CryptoSuiteReorderLost", "CertExpiring", "CertExpiringUrgent", "CertExpired", "KeyOverAge", "KeyFileExposed", "SSHClassicalOffered", "CryptoOutboundClassical", "CryptoTelemetryAbsent", "CryptoFactsStale", "CryptoInventoryDrift", "CryptoInventoryStale", "SigningKeyEnding"} {
		r, ok := rules[name]
		if !ok {
			t.Errorf("no %s", name)
			continue
		}
		if r.Labels["urgency"] != "none" || r.Labels["severity"] == "" || r.Annotations["runbook_url"] != cryptoPage || r.Annotations["summary"] == "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if len(rules) != 16 {
		t.Errorf("%d rules", len(rules))
	}
	if e := rules["CryptoTelemetryAbsent"].Expr; !strings.Contains(e, `{job="akira"}`) || !strings.Contains(e, `{job="wotan"}`) || strings.Contains(e, "node") {
		t.Errorf("CryptoTelemetryAbsent watches the https jobs: %s", e)
	}
}

// A threshold is written once: changing it in the policy changes the rules
// that read it and no other.
func TestAThresholdChangesOnlyItsRules(t *testing.T) {
	base, err := rulesWith(t, testScrape, same)
	if err != nil {
		t.Fatal(err)
	}
	was := parseRules(t, base)
	for from, tc := range map[string]struct {
		to      string
		changed []string
		has     string
	}{
		"cert_expiring_warn: 30d":          {"cert_expiring_warn: 45d", []string{"CertExpiring"}, fmt.Sprint(45 * 86400)},
		"cert_expiring_urgent: 7d":         {"cert_expiring_urgent: 10d", []string{"CertExpiring", "CertExpiringUrgent"}, fmt.Sprint(10 * 86400)},
		"accept_mldsa65_until: 2027-06-30": {"accept_mldsa65_until: 2027-03-31", []string{"SigningKeyEnding"}, fmt.Sprint(time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC).Unix())},
		"wireguard_psk: 8d":                {"wireguard_psk: 15d", []string{"KeyOverAge"}, fmt.Sprint(15 * 86400)},
	} {
		got, err := rulesWith(t, testScrape, func(s string) string {
			if !strings.Contains(s, from) {
				t.Fatalf("the shipped policy has no %q", from)
			}
			return strings.Replace(s, from, tc.to, 1)
		})
		if err != nil {
			t.Fatal(err)
		}
		var changed []string
		for name, r := range parseRules(t, got) {
			if r.Expr != was[name].Expr {
				changed = append(changed, name)
				if !strings.Contains(r.Expr, tc.has) {
					t.Errorf("%s: %s lacks %s", from, name, tc.has)
				}
			}
		}
		slices.Sort(changed)
		if !slices.Equal(changed, tc.changed) {
			t.Errorf("%s -> %s changed %v, want %v", from, tc.to, changed, tc.changed)
		}
	}
}

func TestRulesRefuse(t *testing.T) {
	for name, scrape := range map[string]string{
		"no https job":   "scrape_configs:\n  - {job_name: node}\n",
		"a job injected": "scrape_configs:\n  - {job_name: 'x\"} or up', scheme: https}\n",
		"not YAML":       "scrape_configs: [",
	} {
		if b, err := rulesWith(t, scrape, same); err == nil {
			t.Errorf("%s: %s", name, b)
		}
	}
	if _, err := rulesWith(t, testScrape, func(s string) string { return s + "\nnonsense: 1\n" }); err == nil {
		t.Error("a policy that does not load gave rules")
	}
}

// ---- reconcile ----

func cbomBytes(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../../compliance/crypto/cbom.cdx.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func repoClaims(t *testing.T) claims {
	t.Helper()
	b, err := os.ReadFile("../../compliance/crypto/cbom.cdx.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := readClaims(b)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestClaimsOfThisRepository(t *testing.T) {
	c := repoClaims(t)
	for _, tc := range []struct {
		l  liveLink
		ok bool
	}{
		{liveLink{"wotan", "strict", "1.3", "SecP384r1MLKEM1024", "ok"}, true},
		{liveLink{"wotan", "strict", "1.3", "X25519MLKEM768", "ok"}, false}, // a build from before ADR-159
		{liveLink{"kanban-app", "browser", "1.3", "X25519MLKEM768", "ok"}, true},
		{liveLink{"kanban-app", "browser", "1.3", "X25519", "ok"}, false},
		{liveLink{"kanban-app", "browser", "1.2", "X25519MLKEM768", "ok"}, false},
		{liveLink{"kev-poller", "outbound", "1.2", "CurveP256", "ok"}, true},
		{liveLink{"wotan", "preferred", "1.3", "X25519MLKEM768", "ok"}, false},
		{liveLink{"logstore-writer", "browser", "1.3", "X25519", "excepted"}, true}, // Vector's, until its date
		{liveLink{"logstore-writer", "browser", "1.3", "X25519", "below_policy"}, false},
	} {
		if want, ok := c.expected(tc.l); ok != tc.ok {
			t.Errorf("%+v: %v (%s)", tc.l, ok, want)
		}
	}
	for _, in := range []string{"{}", "not json", `{"components":[{"properties":[{"name":"unheaded:pq-status","value":"hybrid"}]}]}`,
		// Rows of a peer's, not ours, claim nothing for our links.
		strings.ReplaceAll(string(cbomBytes(t)), "first-party", "third-party-peer")} {
		if _, err := readClaims([]byte(in)); err == nil {
			t.Errorf("%q passed for an inventory", in)
		}
	}
}

// An outbound link needs a row that describes one.
func TestOutboundNeedsItsRow(t *testing.T) {
	l := liveLink{"kev-poller", "outbound", "1.3", "X25519MLKEM768", "ok"}
	if want, ok := (claims{}).expected(l); ok {
		t.Errorf("covered by %q in an inventory without outbound rows", want)
	}
}

func TestReconcileCommand(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" || !strings.Contains(r.FormValue("query"), "unheaded_tls_handshakes_total") {
			http.Error(w, "unexpected", http.StatusTeapot)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	vector := func(links ...string) string {
		var rs []string
		for _, l := range links {
			f := strings.Fields(l)
			rs = append(rs, fmt.Sprintf(`{"metric":{"job":%q,"profile":%q,"version":%q,"group":%q},"value":[%d,"3"]}`, f[0], f[1], f[2], f[3], time.Now().Unix()))
		}
		return `{"status":"success","data":{"resultType":"vector","result":[` + strings.Join(rs, ",") + `]}}`
	}
	out := filepath.Join(t.TempDir(), "crypto_inventory.prom")
	const cbom = "../../compliance/crypto/cbom.cdx.json"
	do := func() (int, string, string) {
		var o, e bytes.Buffer
		rc := run([]string{"reconcile", "--prom", srv.URL, "--cbom", cbom, "--out", out}, &o, &e)
		return rc, o.String(), e.String()
	}

	answer = vector("wotan strict 1.3 SecP384r1MLKEM1024", "kanban-app browser 1.3 X25519MLKEM768")
	if rc, o, e := do(); rc != 0 || strings.Contains(o, "DRIFT") {
		t.Fatalf("no drift: rc %d\n%s%s", rc, o, e)
	}
	if b, _ := os.ReadFile(out); !strings.Contains(string(b), `unheaded_crypto_inventory_drift{service="wotan"} 0`+"\n") || !strings.Contains(string(b), "unheaded_crypto_inventory_checked_seconds ") {
		t.Fatalf("textfile:\n%s", b)
	}

	answer = vector("wotan strict 1.3 X25519MLKEM768", "wotan strict 1.3 SecP384r1MLKEM1024", "kanban-app browser 1.3 X25519MLKEM768")
	rc, o, _ := do()
	if rc != 1 || !strings.Contains(o, "DRIFT wotan: a strict link with TLS 1.3, X25519MLKEM768") {
		t.Fatalf("drift: rc %d\n%s", rc, o)
	}
	b, _ := os.ReadFile(out)
	if !strings.Contains(string(b), `drift{service="wotan"} 1`+"\n") || !strings.Contains(string(b), `drift{service="kanban-app"} 0`+"\n") {
		t.Fatalf("textfile:\n%s", b)
	}

	// When it cannot tell, it says so and leaves the last answer to grow old.
	for name, a := range map[string]string{"no link": vector(), "an error": `{"status":"error","error":"x"}`, "not JSON": "<html>", "an odd job": strings.Replace(vector("wotan strict 1.3 x"), "wotan", `w\"o`, 1)} {
		answer = a
		if rc, _, e := do(); rc != 2 || e == "" {
			t.Errorf("%s: rc %d, %q", name, rc, e)
		}
		if now, _ := os.ReadFile(out); !bytes.Equal(now, b) {
			t.Errorf("%s: the textfile changed", name)
		}
	}
}
