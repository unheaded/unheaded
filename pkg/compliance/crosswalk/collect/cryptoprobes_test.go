// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"unheaded/pkg/compliance/crosswalk"
)

const (
	cfNow = int64(1797946973)
	cfDay = int64(86400)
)

// cfOut is a crypto probe's output: the clock, a last-run stamp ago seconds
// back (0: none), the lines, and a policy part.
func cfOut(stamp string, ago int64, policy string, lines ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "now=%d\n", cfNow)
	if ago != 0 {
		fmt.Fprintf(&b, "%s %d\n", stamp, cfNow-ago)
	}
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	b.WriteString(policy)
	return b.String()
}

func cfCert(class, alg, kind string, left int64) string {
	return fmt.Sprintf(`unheaded_crypto_cert_not_after_seconds{path_class=%q,cert_alg=%q,kind=%q} %d`, class, alg, kind, cfNow+left)
}

func cfKey(class, kind string, age int64) string {
	return fmt.Sprintf(`unheaded_crypto_key_oldest_seconds{path_class=%q,kind=%q} %d`, class, kind, cfNow-age)
}

func cfPolicyFile(text string) string {
	return fmt.Sprintf("policy=file %d\n%s\n", len(text), text)
}

const (
	cfShipped  = "policy=shipped\n"
	cfLastRun  = "unheaded_crypto_facts_last_run_seconds"
	cfChecked  = "unheaded_crypto_inventory_checked_seconds"
	cfNoLimit  = `unheaded_crypto_files_over_limit{path_class="tls"} 0`
	cfPolicyHd = "version: 1\nprofile: cnsa2\n"
)

func TestCryptoProbesAreCentralAndReadOnly(t *testing.T) {
	for name, file := range map[string]string{
		"crypto-cert-not-urgent":  cryptoFactsFile,
		"crypto-key-age":          cryptoFactsFile,
		"crypto-links-reconciled": cryptoInventoryFile,
	} {
		p, ok := Probes[name]
		if !ok {
			t.Fatalf("probe %s is not registered", name)
		}
		if p.Baseline {
			t.Errorf("%s is a Baseline probe: the host agent would judge a time-driven fact, and compliance/baseline/baseline.yaml would name it", name)
		}
		if p.JudgeEnv != nil {
			t.Errorf("%s has a JudgeEnv: its thresholds are the probed host's, not the collector's", name)
		}
		if strings.Contains(p.Command, "$UH_PRIV") || strings.Contains(p.Command, "sudo") {
			t.Errorf("%s asks for privilege; the files it reads are world-readable: %s", name, p.Command)
		}
		if !strings.Contains(p.Command, file) {
			t.Errorf("%s does not read %s: %s", name, file, p.Command)
		}
		for _, w := range []string{">", "rm ", "mv ", "tee ", "curl", "ssh "} {
			if strings.Contains(p.Command, w) {
				t.Errorf("%s contains %q; a probe only reads local files: %s", name, w, p.Command)
			}
		}
	}
}

// A stamp so far from the clock that the difference in nanoseconds wraps
// must not come out as a small age (review of 2026-12-22).
func TestCryptoFactsFreshRefusesAnAbsurdStamp(t *testing.T) {
	const now = 1_797_950_000
	for _, stamp := range []int64{now - 18_446_744_074, now + 18_446_744_073} {
		f := cryptoFacts{now: now, samples: []cryptoSample{{name: "stamp", value: stamp}}}
		if ok, why := f.fresh("stamp", "file.prom", "a.timer", 45*time.Minute); ok || !strings.Contains(why, "not checked") {
			t.Errorf("a stamp of %d against a clock of %d: fresh = %v (%s), want refused", stamp, int64(now), ok, why)
		}
	}
	f := cryptoFacts{now: now, samples: []cryptoSample{{name: "stamp", value: now - 60}}}
	if ok, why := f.fresh("stamp", "file.prom", "a.timer", 45*time.Minute); !ok {
		t.Errorf("a stamp a minute old: refused (%s)", why)
	}
}

func TestCryptoCertNotUrgent(t *testing.T) {
	judge := Probes["crypto-cert-not-urgent"].Judge
	far := cfCert("tls", "ECDSA-P256", "ca", 4000*cfDay)
	for _, tc := range []struct {
		name, out string
		pass      bool
		detail    string // a part the detail must have
	}{
		{"all far from their end", cfOut(cfLastRun, 600, cfShipped, cfNoLimit, far, cfCert("tls", "ECDSA-P256", "leaf", 323*cfDay)), true, "cert_expiring_urgent 7d (shipped policy)"},
		{"one inside the window", cfOut(cfLastRun, 600, cfShipped, cfNoLimit, far, cfCert("well-tls", "ECDSA-P384", "leaf", 6*cfDay)), false, "well-tls leaf ECDSA-P384 ends in 6d"},
		{"exactly at the window", cfOut(cfLastRun, 600, cfShipped, far, cfCert("tls", "ECDSA-P256", "leaf", 7*cfDay)), false, "ends in 7d"},
		{"one second outside it", cfOut(cfLastRun, 600, cfShipped, far, cfCert("tls", "ECDSA-P256", "leaf", 7*cfDay+1)), true, ""},
		{"expired", cfOut(cfLastRun, 600, cfShipped, far, cfCert("tls", "RSA", "leaf", -3*cfDay)), false, "tls leaf RSA ended 3d ago"},
		{"ends this second", cfOut(cfLastRun, 600, cfShipped, far, cfCert("tls", "RSA", "leaf", 0)), false, "ended"},
		// The host's own file decides: a shorter window passes what the
		// shipped one fails, and says that it is looser.
		{"host policy with a shorter window", cfOut(cfLastRun, 600, cfPolicyFile(cfPolicyHd+"thresholds: {cert_expiring_urgent: 3d}"), far, cfCert("tls", "ECDSA-P256", "leaf", 6*cfDay)), true, "looser than shipped: cert_expiring_urgent 3d"},
		{"host policy with a longer window", cfOut(cfLastRun, 600, cfPolicyFile(cfPolicyHd+"thresholds: {cert_expiring_urgent: 20d}"), far, cfCert("tls", "ECDSA-P256", "leaf", 15*cfDay)), false, "cert_expiring_urgent 20d, the host's policy file"},
		{"host policy that changes nothing here", cfOut(cfLastRun, 600, cfPolicyFile(cfPolicyHd), far), true, "the host's policy file"},
		// Never a pass on absence.
		{"no facts file", cfOut(cfLastRun, 0, cfShipped), false, "missing"},
		{"facts 46 minutes old", cfOut(cfLastRun, 46*60, cfShipped, far), false, "46m old (limit 45m"},
		{"facts 45 minutes old", cfOut(cfLastRun, 45*60, cfShipped, far), true, ""},
		{"facts dated after the clock", cfOut(cfLastRun, -600, cfShipped, far), false, "not checked"},
		{"no certificate named", cfOut(cfLastRun, 600, cfShipped, cfNoLimit), false, "no certificate"},
		{"a class past its file limit", cfOut(cfLastRun, 600, cfShipped, `unheaded_crypto_files_over_limit{path_class="keys"} 4`, far), false, "more files than are looked at in keys"},
		{"policy unreadable", cfOut(cfLastRun, 600, "policy=unreadable\n", far), false, "crypto policy not loaded"},
		{"no policy line", cfOut(cfLastRun, 600, "", far), false, "crypto policy not loaded"},
		{"policy with an unknown key", cfOut(cfLastRun, 600, cfPolicyFile(cfPolicyHd+"thresholdz: {}"), far), false, "crypto policy not loaded"},
		{"policy that adds a group", cfOut(cfLastRun, 600, cfPolicyFile(cfPolicyHd+"links: {strict: {groups: [X25519]}}"), far), false, "crypto policy not loaded"},
		{"policy file cut at the limit", cfOut(cfLastRun, 600, "policy=file 70000\n"+cfPolicyHd, far), false, "70000 bytes"},
		{"policy file of no size", cfOut(cfLastRun, 600, "policy=file\n"+cfPolicyHd, far), false, "crypto policy not loaded"},
		{"a value that is no integer", cfOut(cfLastRun, 600, cfShipped, far, `unheaded_crypto_cert_not_after_seconds{path_class="tls",cert_alg="RSA",kind="leaf"} NaN`), false, "does not read"},
		{"a label that is no name", cfOut(cfLastRun, 600, cfShipped, far, `unheaded_crypto_cert_not_after_seconds{path_class="t ls",cert_alg="RSA",kind="leaf"} 1`), false, "does not read"},
		{"a certificate without labels", cfOut(cfLastRun, 600, cfShipped, fmt.Sprintf("unheaded_crypto_cert_not_after_seconds %d", cfNow+900*cfDay)), false, "without its labels"},
		{"no clock", strings.TrimPrefix(cfOut(cfLastRun, 600, cfShipped, far), fmt.Sprintf("now=%d\n", cfNow)), false, "no clock"},
		{"two last-run stamps", cfOut(cfLastRun, 600, cfShipped, fmt.Sprintf("%s %d", cfLastRun, cfNow), far), false, "missing or does not say"},
	} {
		pass, detail := judge(tc.out)
		if pass != tc.pass || !strings.Contains(detail, tc.detail) {
			t.Errorf("%s: pass = %v (%s), want %v with %q", tc.name, pass, detail, tc.pass, tc.detail)
		}
	}
}

func TestCryptoKeyAge(t *testing.T) {
	judge := Probes["crypto-key-age"].Judge
	young := cfKey("keys", "service_token_key", 40*cfDay)
	for _, tc := range []struct {
		name, out string
		pass      bool
		detail    string
	}{
		{"all within their limits", cfOut(cfLastRun, 600, cfShipped, cfNoLimit, young, cfKey("wireguard", "wireguard_psk", 3*cfDay),
			cfKey("keys", "signing_key", 300*cfDay), cfKey("keys", "other", 298*cfDay), cfKey("tls", "tls_key", 900*cfDay), cfKey("wireguard", "wireguard_key", 2000*cfDay)),
			true, "4 key series within key_max_age (shipped policy); no limit in the policy for tls_key, wireguard_key"},
		{"a pre-shared key past its eight days", cfOut(cfLastRun, 600, cfShipped, young, cfKey("wireguard", "wireguard_psk", 56*cfDay)), false, "wireguard wireguard_psk 56d old (limit 8d)"},
		{"exactly at the limit", cfOut(cfLastRun, 600, cfShipped, young, cfKey("wireguard", "wireguard_psk", 8*cfDay)), true, ""},
		{"one second past it", cfOut(cfLastRun, 600, cfShipped, young, cfKey("wireguard", "wireguard_psk", 8*cfDay+1)), false, "limit 8d"},
		{"a service key past a year", cfOut(cfLastRun, 600, cfShipped, cfKey("alert-mailer", "service_token_key", 366*cfDay)), false, "alert-mailer service_token_key 366d old (limit 365d)"},
		{"a signing key past two years", cfOut(cfLastRun, 600, cfShipped, young, cfKey("keys", "signing_key", 731*cfDay)), false, "keys signing_key 731d old (limit 730d)"},
		// KeyOverAge holds a key of unknown kind to the signing key's limit.
		{"an unknown kind past two years", cfOut(cfLastRun, 600, cfShipped, young, cfKey("keys", "other", 731*cfDay)), false, "keys other 731d old (limit 730d)"},
		{"an unknown kind within them", cfOut(cfLastRun, 600, cfShipped, cfKey("keys", "other", 729*cfDay)), true, "1 key series"},
		{"host policy with a longer limit", cfOut(cfLastRun, 600, cfPolicyFile(cfPolicyHd+"thresholds:\n  key_max_age: {wireguard_psk: 60d}"), young, cfKey("wireguard", "wireguard_psk", 56*cfDay)), true, "looser than shipped: key_max_age.wireguard_psk 60d (shipped 8d)"},
		{"host policy with a shorter limit", cfOut(cfLastRun, 600, cfPolicyFile(cfPolicyHd+"thresholds:\n  key_max_age: {service_token_key: 30d}"), young), false, "keys service_token_key 40d old (limit 30d)"},
		{"no facts file", cfOut(cfLastRun, 0, cfShipped), false, "missing"},
		{"facts an hour old", cfOut(cfLastRun, 3600, cfShipped, young), false, "60m old (limit 45m"},
		{"no key named", cfOut(cfLastRun, 600, cfShipped, cfNoLimit), false, "name no key: nothing was checked"},
		{"only kinds without a limit", cfOut(cfLastRun, 600, cfShipped, cfKey("tls", "tls_key", 5*cfDay)), false, "no key of a kind the policy limits"},
		{"a class past its file limit", cfOut(cfLastRun, 600, cfShipped, `unheaded_crypto_files_over_limit{path_class="keys"} 1`, young), false, "more files than are looked at"},
		{"a key dated after the clock", cfOut(cfLastRun, 600, cfShipped, cfKey("keys", "service_token_key", -cfDay)), false, "after the host's clock"},
		{"policy unreadable", cfOut(cfLastRun, 600, "policy=unreadable\n", young), false, "crypto policy not loaded"},
		{"a key without labels", cfOut(cfLastRun, 600, cfShipped, fmt.Sprintf("unheaded_crypto_key_oldest_seconds %d", cfNow)), false, "without its labels"},
	} {
		pass, detail := judge(tc.out)
		if pass != tc.pass || !strings.Contains(detail, tc.detail) {
			t.Errorf("%s: pass = %v (%s), want %v with %q", tc.name, pass, detail, tc.pass, tc.detail)
		}
	}
}

func TestCryptoLinksReconciled(t *testing.T) {
	judge := Probes["crypto-links-reconciled"].Judge
	drift := func(service string, n int) string {
		return fmt.Sprintf(`unheaded_crypto_inventory_drift{service=%q} %d`, service, n)
	}
	for _, tc := range []struct {
		name, out string
		pass      bool
		detail    string
	}{
		{"no drift", cfOut(cfChecked, 6*3600, "", drift("wotan", 0), drift("akira", 0)), true, "2 services are the crypto inventory's; compared 6h ago"},
		{"one service drifts", cfOut(cfChecked, 6*3600, "", drift("wotan", 2), drift("akira", 0)), false, "wotan (2)"},
		{"no comparison file", cfOut(cfChecked, 0, ""), false, "missing"},
		{"three days old", cfOut(cfChecked, 3*cfDay, "", drift("wotan", 0)), true, ""},
		{"a second past three days", cfOut(cfChecked, 3*cfDay+1, "", drift("wotan", 0)), false, "3d old (limit 3d"},
		{"compared after the clock", cfOut(cfChecked, -3600, "", drift("wotan", 0)), false, "not checked"},
		{"no service named", cfOut(cfChecked, 3600, ""), false, "names no service"},
		{"a negative count", cfOut(cfChecked, 3600, "", drift("wotan", -1)), false, "does not read"},
		{"a count that is no integer", cfOut(cfChecked, 3600, "", `unheaded_crypto_inventory_drift{service="wotan"} 0.5`), false, "does not read"},
		{"a drift series without a service", cfOut(cfChecked, 3600, "", "unheaded_crypto_inventory_drift 0"), false, "does not read"},
	} {
		pass, detail := judge(tc.out)
		if pass != tc.pass || !strings.Contains(detail, tc.detail) {
			t.Errorf("%s: pass = %v (%s), want %v with %q", tc.name, pass, detail, tc.pass, tc.detail)
		}
	}
}

// cryptoHost is a host's two directories under a temporary root, and a
// HostProbes whose script reads them instead of /var/lib/unheaded/textfile
// and /etc/unheaded.
type cryptoHost struct {
	t             *testing.T
	textfile, etc string
	owner         string // the account the script takes for each writer
}

func newCryptoHost(t *testing.T) *cryptoHost {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	h := &cryptoHost{t: t, owner: me.Username, textfile: filepath.Join(root, "textfile"), etc: filepath.Join(root, "etc-unheaded")}
	for _, d := range []string{h.textfile, h.etc} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h *cryptoHost) write(path, text string) {
	h.t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// facts writes crypto_facts.prom as unheaded-crypto-facts lays it out, its
// last run ago back, with a pre-shared key pskAge and half a day old and a
// leaf certificate that ends in certLeft and half a day: the seconds between
// this and the probe's own clock change no day count.
func (h *cryptoHost) facts(ago, pskAge, certLeft time.Duration) {
	now := time.Now()
	pskAge, certLeft = pskAge+12*time.Hour, certLeft+12*time.Hour
	h.write(filepath.Join(h.textfile, "crypto_facts.prom"), fmt.Sprintf(`# HELP unheaded_crypto_facts_last_run_seconds When unheaded-crypto-facts last ran, as Unix time
# TYPE unheaded_crypto_facts_last_run_seconds gauge
unheaded_crypto_facts_last_run_seconds %d
# HELP unheaded_crypto_cert_not_after_seconds When the first certificate of this class, algorithm and kind ends, as Unix time
# TYPE unheaded_crypto_cert_not_after_seconds gauge
unheaded_crypto_cert_not_after_seconds{path_class="tls",cert_alg="ECDSA-P256",kind="ca"} %d
unheaded_crypto_cert_not_after_seconds{path_class="tls",cert_alg="ECDSA-P256",kind="leaf"} %d
# HELP unheaded_crypto_certs Certificates on disk, by class, algorithm and kind (leaf, ca)
# TYPE unheaded_crypto_certs gauge
unheaded_crypto_certs{path_class="tls",cert_alg="ECDSA-P256",kind="leaf"} 3
# HELP unheaded_crypto_key_oldest_seconds When the oldest key file of this class and kind was written, as Unix time
# TYPE unheaded_crypto_key_oldest_seconds gauge
unheaded_crypto_key_oldest_seconds{path_class="keys",kind="service_token_key"} %d
unheaded_crypto_key_oldest_seconds{path_class="tls",kind="tls_key"} %d
unheaded_crypto_key_oldest_seconds{path_class="wireguard",kind="wireguard_psk"} %d
# HELP unheaded_crypto_files_over_limit Files past the limit of a class, not looked at
# TYPE unheaded_crypto_files_over_limit gauge
unheaded_crypto_files_over_limit{path_class="keys"} 0
unheaded_crypto_files_over_limit{path_class="tls"} 0
`, now.Add(-ago).Unix(), now.Add(9000*24*time.Hour).Unix(), now.Add(certLeft).Unix(),
		now.Add(-40*24*time.Hour).Unix(), now.Add(-900*24*time.Hour).Unix(), now.Add(-pskAge).Unix()))
}

// inventory writes crypto_inventory.prom as crypto-inventory reconcile does.
func (h *cryptoHost) inventory(ago time.Duration, wotanDrift int) {
	h.write(filepath.Join(h.textfile, "crypto_inventory.prom"), fmt.Sprintf(`# HELP unheaded_crypto_inventory_drift Kinds of live TLS link of this service that the crypto inventory does not have
# TYPE unheaded_crypto_inventory_drift gauge
unheaded_crypto_inventory_drift{service="akira"} 0
unheaded_crypto_inventory_drift{service="wotan"} %d
# HELP unheaded_crypto_inventory_checked_seconds When the live links were last compared with the inventory, as Unix time
# TYPE unheaded_crypto_inventory_checked_seconds gauge
unheaded_crypto_inventory_checked_seconds %d
`, wotanDrift, time.Now().Add(-ago).Unix()))
}

// verdicts runs the three probes as HostProbes does, one script with a
// section each, and returns pass or fail and the detail per probe.
func (h *cryptoHost) verdicts() map[string]crosswalk.Record {
	h.t.Helper()
	p := &HostProbes{Hostname: "elsewhere", Direct: true, Run: func(ctx context.Context, _, script string) (string, error) {
		for _, path := range []string{"/var/lib/unheaded/textfile/", "/etc/unheaded"} {
			if !strings.Contains(script, path) {
				h.t.Fatalf("the script does not name %s", path)
			}
		}
		script = strings.ReplaceAll(script, "/var/lib/unheaded/textfile", h.textfile)
		script = strings.ReplaceAll(script, "/etc/unheaded", h.etc)
		for _, account := range []string{cryptoFactsAccount, cryptoInventoryAccount} {
			want := `"regular file "` + shQuote(account)
			if !strings.Contains(script, want) {
				h.t.Fatalf("the script does not ask for %s's own file", account)
			}
			if h.owner != "" {
				script = strings.ReplaceAll(script, want, `"regular file "`+shQuote(h.owner))
			}
		}
		if strings.Contains(script, "/var/lib/unheaded") || strings.Contains(script, "/etc/unheaded") {
			h.t.Fatal("the script still names a path of the real host")
		}
		return RunScript(ctx, "west", script, true)
	}}
	var sources []crosswalk.Source
	names := []string{"crypto-cert-not-urgent", "crypto-key-age", "crypto-links-reconciled"}
	for _, n := range names {
		sources = append(sources, crosswalk.Source{Kind: crosswalk.KindHostProbe, Ref: "west:" + n})
	}
	recs, err := p.Collect(context.Background(), sources)
	if err != nil {
		h.t.Fatal(err)
	}
	out := map[string]crosswalk.Record{}
	for _, r := range recs {
		out[strings.TrimPrefix(r.Source.Ref, "west:")] = r
	}
	for _, n := range names {
		if _, ok := out[n]; !ok {
			h.t.Fatalf("no record for %s: its section was lost (%d records)", n, len(recs))
		}
	}
	return out
}

func (h *cryptoHost) want(got map[string]crosswalk.Record, probe string, pass bool, detail string) {
	h.t.Helper()
	r := got[probe]
	if (r.Verdict == crosswalk.VerdictPass) != pass || !strings.Contains(r.Detail, detail) {
		h.t.Errorf("%s = %s (%s), want pass=%v with %q", probe, r.Verdict, r.Detail, pass, detail)
	}
}

// The commands themselves, run by sh over files laid out as the two writers
// lay them out.
func TestCryptoProbeCommands(t *testing.T) {
	const day = 24 * time.Hour
	t.Run("healthy host without a policy file", func(t *testing.T) {
		h := newCryptoHost(t)
		h.facts(10*time.Minute, 3*day, 300*day)
		h.inventory(6*time.Hour, 0)
		got := h.verdicts()
		h.want(got, "crypto-cert-not-urgent", true, "2 certificate series on disk, the first to end (tls leaf ECDSA-P256) in 300d; cert_expiring_urgent 7d (shipped policy)")
		h.want(got, "crypto-key-age", true, "2 key series within key_max_age (shipped policy); no limit in the policy for tls_key")
		h.want(got, "crypto-links-reconciled", true, "2 services")
	})
	t.Run("no /etc/unheaded at all", func(t *testing.T) {
		h := newCryptoHost(t)
		if err := os.Remove(h.etc); err != nil {
			t.Fatal(err)
		}
		h.facts(10*time.Minute, 3*day, 300*day)
		h.inventory(6*time.Hour, 0)
		got := h.verdicts()
		h.want(got, "crypto-cert-not-urgent", true, "shipped policy")
		h.want(got, "crypto-key-age", true, "shipped policy")
	})
	t.Run("what fails on a host today", func(t *testing.T) {
		h := newCryptoHost(t)
		h.facts(10*time.Minute, 56*day, 5*day)
		h.inventory(6*time.Hour, 1)
		got := h.verdicts()
		h.want(got, "crypto-cert-not-urgent", false, "tls leaf ECDSA-P256 ends in 5d")
		h.want(got, "crypto-key-age", false, "wireguard wireguard_psk 56d old (limit 8d)")
		h.want(got, "crypto-links-reconciled", false, "wotan (1)")
	})
	t.Run("no files", func(t *testing.T) {
		h := newCryptoHost(t)
		got := h.verdicts()
		for _, n := range []string{"crypto-cert-not-urgent", "crypto-key-age", "crypto-links-reconciled"} {
			h.want(got, n, false, "missing")
		}
	})
	// Every collector may write in the directory: what one of them puts in the
	// place of the file neither holds the probe nor passes it.
	for _, put := range []string{"a pipe", "a link", "another account's file"} {
		t.Run(put, func(t *testing.T) {
			h := newCryptoHost(t)
			h.facts(10*time.Minute, 3*day, 300*day)
			h.inventory(6*time.Hour, 0)
			for _, n := range []string{"crypto_facts.prom", "crypto_inventory.prom"} {
				f := filepath.Join(h.textfile, n)
				var err error
				switch put {
				case "a pipe":
					err = errors.Join(os.Remove(f), syscall.Mkfifo(f, 0o644))
				case "a link":
					err = errors.Join(os.Rename(f, f+".real"), os.Symlink(f+".real", f))
				default:
					h.owner = "nobody"
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			got := h.verdicts()
			for _, n := range []string{"crypto-cert-not-urgent", "crypto-key-age", "crypto-links-reconciled"} {
				h.want(got, n, false, "missing")
			}
		})
	}
	t.Run("old files", func(t *testing.T) {
		h := newCryptoHost(t)
		h.facts(time.Hour, 3*day, 300*day)
		h.inventory(4*day, 0)
		got := h.verdicts()
		h.want(got, "crypto-cert-not-urgent", false, "old (limit 45m")
		h.want(got, "crypto-key-age", false, "old (limit 45m")
		h.want(got, "crypto-links-reconciled", false, "4d old (limit 3d")
	})
	// The host's file sets the thresholds. It has no final newline here, and
	// two more sections follow it in the script: without the command's
	// closing echo the next section's header joins the file's last line and
	// that probe gives no record.
	t.Run("the host's policy file, no final newline", func(t *testing.T) {
		h := newCryptoHost(t)
		h.write(filepath.Join(h.etc, "crypto-policy.yaml"), "version: 1\nprofile: cnsa2\nthresholds:\n  cert_expiring_urgent: 3d\n  key_max_age: {wireguard_psk: 60d}")
		h.facts(10*time.Minute, 56*day, 5*day)
		h.inventory(6*time.Hour, 0)
		got := h.verdicts()
		h.want(got, "crypto-cert-not-urgent", true, "looser than shipped: cert_expiring_urgent 3d (shipped 7d)")
		h.want(got, "crypto-key-age", true, "key_max_age.wireguard_psk 60d (shipped 8d)")
		h.want(got, "crypto-links-reconciled", true, "")
	})
	t.Run("a policy file that does not load", func(t *testing.T) {
		h := newCryptoHost(t)
		h.write(filepath.Join(h.etc, "crypto-policy.yaml"), "version: 1\nprofile: cnsa2\nlinks: {strict: {groups: [X25519]}}\n")
		h.facts(10*time.Minute, 3*day, 300*day)
		h.inventory(6*time.Hour, 0)
		got := h.verdicts()
		h.want(got, "crypto-cert-not-urgent", false, "crypto policy not loaded")
		h.want(got, "crypto-key-age", false, "crypto policy not loaded")
	})
	t.Run("a policy file larger than a policy", func(t *testing.T) {
		h := newCryptoHost(t)
		h.write(filepath.Join(h.etc, "crypto-policy.yaml"), "version: 1\nprofile: cnsa2\n"+strings.Repeat("# filler\n", 9000))
		h.facts(10*time.Minute, 3*day, 300*day)
		h.inventory(6*time.Hour, 0)
		got := h.verdicts()
		h.want(got, "crypto-cert-not-urgent", false, "bytes: not a policy file")
		h.want(got, "crypto-key-age", false, "bytes: not a policy file")
	})
	t.Run("a policy file this account cannot read", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads every file")
		}
		for _, hide := range []string{"file", "directory"} {
			h := newCryptoHost(t)
			file := filepath.Join(h.etc, "crypto-policy.yaml")
			h.write(file, "version: 1\nprofile: cnsa2\n")
			target := file
			if hide == "directory" {
				target = h.etc
			}
			if err := os.Chmod(target, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(target, 0o700) })
			h.facts(10*time.Minute, 3*day, 300*day)
			h.inventory(6*time.Hour, 0)
			got := h.verdicts()
			// Not "shipped": a file that cannot be seen is not an absent one.
			h.want(got, "crypto-cert-not-urgent", false, "could not be read")
			h.want(got, "crypto-key-age", false, "could not be read")
		}
	})
}

// A probe and the alert on the same file call it old at the same age, and
// read series the two writers still write under these names.
func TestCryptoProbesAgreeWithRulesAndWriters(t *testing.T) {
	read := func(rel string) string {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	rules := read("monitoring/prometheus/rules/crypto.yml")
	for _, want := range []string{
		fmt.Sprintf("time() - unheaded_crypto_facts_last_run_seconds > %d)", int64(cryptoFactsMaxAge/time.Second)),
		fmt.Sprintf("time() - unheaded_crypto_inventory_checked_seconds > %d)", int64(cryptoInventoryMaxAge/time.Second)),
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("the generated alert rules have no %q: the probe's staleness bound is no longer the alert's", want)
		}
	}
	for file, probes := range map[string][]string{
		"cmd/unheaded-crypto-facts/facts.go": {"crypto-cert-not-urgent", "crypto-key-age"},
		"cmd/crypto-inventory/reconcile.go":  {"crypto-links-reconciled"},
	} {
		src := read(file)
		for _, name := range probes {
			series := 0
			for _, part := range strings.Split(Probes[name].Command, "'") {
				s, ok := strings.CutPrefix(part, "/^")
				if !ok {
					continue
				}
				s = strings.TrimSuffix(s, "[{ ]/p")
				series++
				if !strings.Contains(src, s) {
					t.Errorf("%s reads %s, which %s does not write", name, s, file)
				}
			}
			if series < 2 {
				t.Errorf("%s: found %d series in its command, want its stamp and its facts", name, series)
			}
		}
	}
}
