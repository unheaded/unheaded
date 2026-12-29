// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"unheaded/pkg/cryptopolicy"
)

// The alert rules over the crypto series (ADR-160 layer A, S-CNSA-NOW Phase
// 9), generated so that a threshold is written once, in the crypto policy.

const (
	policyFile   = "config/crypto-policy.yaml"
	scrapeFile   = "config/victoria/scrape.yml"
	defaultRules = "monitoring/prometheus/rules/crypto.yml"
	cryptoPage   = "wiki/Crypto-Policy.md"
)

type rule struct {
	alert, expr, hold, severity, summary, description string
}

var reJob = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// tlsJobs are the scrape jobs that reach one of our services over TLS: the
// https jobs of the scrape list of record. Every one of them carries the
// crypto series, or its observer is gone.
func tlsJobs(scrape []byte) ([]string, error) {
	var doc struct {
		ScrapeConfigs []struct {
			JobName string `yaml:"job_name"`
			Scheme  string `yaml:"scheme"`
		} `yaml:"scrape_configs"`
	}
	if err := yaml.Unmarshal(scrape, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", scrapeFile, err)
	}
	var jobs []string
	for _, c := range doc.ScrapeConfigs {
		if c.Scheme != "https" {
			continue
		}
		if !reJob.MatchString(c.JobName) {
			return nil, fmt.Errorf("%s: job name %q", scrapeFile, c.JobName)
		}
		jobs = append(jobs, c.JobName)
	}
	if len(jobs) == 0 {
		return nil, fmt.Errorf("%s: no https job: nothing would notice a service without crypto telemetry", scrapeFile)
	}
	slices.Sort(jobs)
	return jobs, nil
}

// rose is true when a counter went up in window, or appeared: increase()
// does not see a series born with its first event. A series is not new when
// its count is the last one seen in the 7 days before AND its process started
// when it did then: a target whose scrapes failed (one failure leaves a stale
// marker) comes back with its old counts, which the decoy rules took for new
// on 2026-12-15; a restarted process counting the same again is new. As in
// rules/decoys.yml. The last_over_time(up) keeps a Prometheus without its
// history from taking every old counter for new, and lets one back from a
// gap of its own see what rose in it. Not caught: a service without
// process_start_time_seconds that comes back with the same count is still
// taken for new (a false alert, not a missed one; pkg/metrics publishes it
// under ProcSubset=pid too, from the clocks); a target gone longer than 7
// days is new again.
func rose(selector, window string) string {
	return fmt.Sprintf("(increase(%[1]s[%[2]s]) > 0)\n"+
		"  or ((%[1]s > 0 unless %[1]s offset %[2]s\n"+
		"      unless (%[1]s == last_over_time(%[1]s[7d] offset %[2]s)\n"+
		"        and on(job, instance) ((process_start_time_seconds == last_over_time(process_start_time_seconds[7d] offset %[2]s)) > 0 unless process_start_time_seconds offset %[2]s)))\n"+
		"    and on() (count(last_over_time(up[7d] offset %[2]s)) > 0))", selector, window)
}

func seconds(d cryptopolicy.Days) int { return int(d) * 86400 }

// ends is the time left, in seconds, of every certificate a process loaded
// or a host has on disk, between lo (excluded) and hi (included); "" is open.
func ends(lo, hi string) string {
	var parts []string
	for _, m := range []string{"unheaded_tls_cert_not_after_seconds", "unheaded_crypto_cert_not_after_seconds"} {
		e := "(" + m + " - time())"
		switch {
		case lo == "":
			e += " <= " + hi
		default:
			e = fmt.Sprintf("(%s <= %s) > %s", e, hi, lo)
		}
		parts = append(parts, "("+e+")")
	}
	return strings.Join(parts, "\n  or ")
}

func cryptoRules(p *cryptopolicy.Policy, jobs []string) ([]rule, error) {
	warn, urgent := p.Thresholds.CertExpiringWarn, p.Thresholds.CertExpiringUrgent
	where := "{{ with $labels.job }}{{ . }}{{ end }}{{ with $labels.path_class }}{{ . }}, on disk{{ end }}{{ with $labels.host }} on {{ . }}{{ end }}"
	rules := []rule{
		{"CryptoBelowPolicy", rose(`unheaded_tls_handshakes_total{verdict="below_policy",profile!="outbound"}`, "15m"), "", "warning",
			"{{ $labels.job }}: a {{ $labels.profile }} link is below the crypto policy",
			"TLS {{ $labels.version }}, {{ $labels.group }}, {{ $labels.suite }}, certificate {{ $labels.cert_alg }}, as {{ $labels.role }}. The policy does not allow one of them and no exception runs for it. A certificate from before ADR-159 (ECDSA-P256) reads this way until it is reissued"},
		{"CryptoDowngradeRefused", rose(`unheaded_tls_refused_total{profile="strict"}`, "15m"), "", "warning",
			"{{ $labels.job }} refused a peer on a strict link ({{ $labels.reason }})",
			"Both ends of a strict link are the Kingdom's own binaries, so a refusal is an old binary, a wrong configuration, or somebody else. The peer's address and what it offered are in the service's log line \"TLS handshake refused by the crypto policy\""},
		{"MTLSNotRequired", `unheaded_tls_mtls_mode{mode!="require"} == 1`, "15m", "warning",
			"{{ $labels.service }} does not require a client certificate (mode {{ $labels.mode }})",
			"UNHEADED_TLS_MTLS_ENABLED is ask or false there: whoever is in AUTH_ANONYMOUS_FROM reads what programs read, by address alone. It is a setting for a roll-out; unset it when every caller has a certificate"},
		{"CryptoSuiteReorderLost", "unheaded_tls_suite_reorder_active == 0", "10m", "warning",
			"{{ $labels.job }} no longer puts AES-256 first on TLS 1.3",
			"pkg/tls/aes256 reorders an internal list of crypto/tls; a Go release changed it. Strict links refuse AES-128 by themselves, so they may be failing; browser links settle on AES-128"},
		{"CertExpiring", ends(fmt.Sprint(seconds(urgent)), fmt.Sprint(seconds(warn))), "15m", "warning",
			"Certificate ends in {{ $value | humanizeDuration }}: {{ $labels.kind }}, {{ $labels.cert_alg }}, " + where,
			fmt.Sprintf("Inside the %s window (cert_expiring_warn). Which file: sudo unheaded-crypto-facts --list", warn)},
		{"CertExpiringUrgent", ends("0", fmt.Sprint(seconds(urgent))), "5m", "critical",
			"Certificate ends in {{ $value | humanizeDuration }}: {{ $labels.kind }}, {{ $labels.cert_alg }}, " + where,
			fmt.Sprintf("Inside the %s window (cert_expiring_urgent): reissue it now. Which file: sudo unheaded-crypto-facts --list", urgent)},
		{"CertExpired", ends("", "0"), "", "critical",
			"Certificate has expired: {{ $labels.kind }}, {{ $labels.cert_alg }}, " + where,
			"Clients refuse it. If nothing uses the file any more, delete it. Which file: sudo unheaded-crypto-facts --list"},
	}
	kinds := make([]string, 0, len(p.Thresholds.KeyMaxAge))
	for kind := range p.Thresholds.KeyMaxAge {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	var over []string
	for _, kind := range kinds {
		if !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(kind) {
			return nil, fmt.Errorf("%s: key_max_age has a kind %q", policyFile, kind)
		}
		limit := seconds(p.Thresholds.KeyMaxAge[kind])
		over = append(over, fmt.Sprintf(`((time() - unheaded_crypto_key_oldest_seconds{kind=%q}) > %d)`, kind, limit))
		if kind == "signing_key" {
			// A key whose kind cannot be told (no public half beside it, as
			// for an enrolled ML-DSA-87 key) is held to the longest limit.
			over = append(over, fmt.Sprintf(`((time() - unheaded_crypto_key_oldest_seconds{kind="other"}) > %d)`, limit))
			// The signer's own report of the key it holds: the same kind of
			// key, also where no host collector runs.
			over = append(over, fmt.Sprintf(`((time() - unheaded_key_created_seconds) > %d)`, limit))
		}
	}
	if len(over) == 0 {
		return nil, fmt.Errorf("%s: no key_max_age: a key could never be over age", policyFile)
	}
	rules = append(rules,
		rule{"KeyOverAge", strings.Join(over, "\n  or "), "1h", "warning",
			"A key is {{ $value | humanizeDuration }} old, past the crypto policy's limit: {{ with $labels.kind }}{{ . }}{{ end }}{{ with $labels.purpose }}signing key for {{ . }} ({{ $labels.job }}){{ end }}{{ with $labels.host }} on {{ . }}{{ end }}",
			"The limit is thresholds.key_max_age of the crypto policy. Which file: sudo unheaded-crypto-facts --list. Rolling a signing key: wiki/Crypto-Policy.md"},
		rule{"KeyFileExposed", "unheaded_crypto_key_files_exposed > 0", "15m", "critical",
			"{{ $value }} private key file(s) in {{ $labels.path_class }} on {{ $labels.host }} can be read or changed by others",
			"sudo unheaded-crypto-facts --list marks them EXPOSED. Treat the key as read: replace it, do not only fix the mode"},
		rule{"SSHClassicalOffered", "unheaded_sshd_kex_classical_offered == 1", "1h", "info",
			"sshd on {{ $labels.host }} offers a key exchange without a post-quantum part",
			"A client that has none can still log in. What it offers: the unheaded_sshd_kex_info series"},
		rule{"CryptoOutboundClassical", "sum by (job) (increase(unheaded_tls_handshakes_total{profile=\"outbound\",group!~\".*MLKEM.*\"}[1d]))\n  / sum by (job) (increase(unheaded_tls_handshakes_total{profile=\"outbound\"}[1d])) > 0", "1h", "info",
			"{{ $value | humanizePercentage }} of {{ $labels.job }}'s links to other people's servers have no post-quantum key exchange",
			"Their server chooses; this is for information"},
	)
	// One absent() per job: a job that is gone has no series to say so, and a
	// federated job's up does not reach Prometheus. Where up does, each
	// instance is held to it, so one silent host of two is seen.
	var absent []string
	for _, j := range jobs {
		absent = append(absent, fmt.Sprintf(`absent(unheaded_crypto_policy_info{job=%q})`, j))
	}
	absent = append(absent, fmt.Sprintf(`(up{job=~%q} == 1 unless on (job, instance) unheaded_crypto_policy_info)`, strings.Join(jobs, "|")))
	rules = append(rules,
		rule{"CryptoTelemetryAbsent", strings.Join(absent, "\n  or "), "30m", "warning",
			"{{ $labels.job }}{{ with $labels.instance }} ({{ . }}){{ end }} reports nothing about its TLS",
			"The job is scraped over TLS, so its service speaks TLS, and its crypto series are missing: it is down, it was built before ADR-160, or its observer is gone"},
		rule{"CryptoFactsStale", "(time() - unheaded_crypto_facts_last_run_seconds > 2700)\n  or (unheaded_crypto_facts_collect_error > 0)\n  or (unheaded_crypto_files_over_limit > 0)\n  or (count by (host) (huginn_textfile_mtime_seconds) unless on (host) unheaded_crypto_facts_last_run_seconds)", "15m", "warning",
			"The crypto facts of {{ $labels.host }} are missing, old or incomplete{{ with $labels.source }}: {{ . }} could not be read{{ end }}{{ with $labels.path_class }}: {{ . }} holds more files than are looked at{{ end }}",
			"Nothing about this host's keys and certificates can alert meanwhile. unheaded-crypto-facts.timer runs every 15 minutes. systemctl status unheaded-crypto-facts.timer; journalctl -u unheaded-crypto-facts -n 30 --no-pager"},
		rule{"CryptoInventoryDrift", "unheaded_crypto_inventory_drift > 0", "1h", "warning",
			"{{ $value }} live TLS link(s) of {{ $labels.service }} are not in the crypto inventory",
			"What is negotiated and what compliance/crypto/cbom.cdx.json says differ: go run ./cmd/crypto-inventory reconcile --prom URL lists them"},
		rule{"CryptoInventoryStale", "(time() - unheaded_crypto_inventory_checked_seconds > 259200)\n  or absent(unheaded_crypto_inventory_checked_seconds)", "1h", "warning",
			"No comparison of the live TLS links with the crypto inventory in the last three days has arrived",
			"unheaded-crypto-reconcile.timer runs daily and writes nothing when it cannot tell; huginn forwards what it wrote. journalctl -u unheaded-crypto-reconcile -n 30 --no-pager"},
		rule{"SigningKeyEnding", fmt.Sprintf("((max by (job, purpose) (unheaded_key_created_seconds{alg=\"ml-dsa-65\"}) > 0)\n    or (sum by (job, purpose) (increase(unheaded_sig_operations_total{alg=\"ml-dsa-65\",op=\"sign\"}[1d])) > 0\n        unless on (job, purpose) unheaded_key_created_seconds))\n  and on () (vector(%d) - time() < %d)", p.Signatures.AcceptMLDSA65Until.Time().AddDate(0, 0, 1).Unix(), 90*86400), "1h", "warning",
			"{{ $labels.job }} still holds an ML-DSA-65 key to sign with ({{ $labels.purpose }}), and verifiers stop accepting it after " + p.Signatures.AcceptMLDSA65Until.String(),
			"Make an ML-DSA-87 key and enrol it beside the old one: wiki/Crypto-Policy.md, Rolling a signing key"},
	)
	return rules, nil
}

func yamlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func renderRules(rules []rule) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, `# GENERATED by go run ./cmd/crypto-inventory rules from %s and the https
# jobs of %s. Do not edit.
# The crypto series against the crypto policy (ADR-160 layer A): the
# thresholds are the policy's. Every rule is urgency "none"; which ones reach
# the daily digest is observability/alerting/policy.yaml's promote list.
# What each means and what to do: %s, "Alerts".
groups:
  - name: crypto
    interval: 1m
    rules:
`, policyFile, scrapeFile, cryptoPage)
	for i, r := range rules {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "      - alert: %s\n        expr: |\n", r.alert)
		for _, l := range strings.Split(r.expr, "\n") {
			fmt.Fprintf(&b, "          %s\n", l)
		}
		if r.hold != "" {
			fmt.Fprintf(&b, "        for: %s\n", r.hold)
		}
		fmt.Fprintf(&b, "        labels:\n          severity: %s\n          urgency: none\n", r.severity)
		fmt.Fprintf(&b, "        annotations:\n          summary: %s\n          description: %s\n          runbook_url: %q\n", yamlString(r.summary), yamlString(r.description), cryptoPage)
	}
	return b.Bytes()
}

// generateRules renders the rules from the repository's policy and scrape
// list.
func generateRules(top string) ([]byte, error) {
	p, err := cryptopolicy.Load(filepath.Join(top, policyFile))
	if err != nil {
		return nil, err
	}
	scrape, err := readNamed(filepath.Join(top, scrapeFile))
	if err != nil {
		return nil, err
	}
	jobs, err := tlsJobs(scrape)
	if err != nil {
		return nil, err
	}
	rules, err := cryptoRules(p, jobs)
	if err != nil {
		return nil, err
	}
	return renderRules(rules), nil
}

func cmdRules(root string, check bool, stdout, stderr io.Writer) int {
	tr, err := gitTree(root)
	if err != nil {
		fmt.Fprintln(stderr, "crypto-inventory:", err)
		return 2
	}
	top := tr.Root
	want, err := generateRules(top)
	if err != nil {
		fmt.Fprintln(stderr, "crypto-inventory:", err)
		return 2
	}
	if !check {
		if err := writeRepoFile(top, defaultRules, want); err != nil {
			fmt.Fprintln(stderr, "crypto-inventory:", err)
			return 2
		}
		fmt.Fprintln(stdout, "wrote", defaultRules)
		return 0
	}
	have, err := readNamed(filepath.Join(top, defaultRules))
	if err != nil || !bytes.Equal(have, want) {
		fmt.Fprintf(stderr, "[FAIL] %s is not what %s gives: go run ./cmd/crypto-inventory rules\n", defaultRules, policyFile)
		return 1
	}
	fmt.Fprintf(stdout, "[PASS] %s matches %s\n", defaultRules, policyFile)
	return 0
}
