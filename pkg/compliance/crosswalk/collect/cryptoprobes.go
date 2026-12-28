// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/cryptopolicy"
)

// Probes of a host's crypto facts (ADR-160, S-CNSA-NOW Step 154): what
// unheaded-crypto-facts and crypto-inventory reconcile wrote into huginn's
// textfile directory, judged against the crypto policy of that host.
//
// They read files a timer writes, so each one fails when its file is
// missing, old or incomplete: a pass always rests on facts read in this run.
// The thresholds are the probed host's own (/etc/unheaded/crypto-policy.yaml,
// carried in the probe's output and loaded by pkg/cryptopolicy; no file: the
// shipped policy). The alert rules are generated from the repository's
// policy: a host whose file changes a threshold needs its rules generated
// from that file (wiki/Crypto-Policy.md), or probe and alert judge by
// different numbers. Operational and time-driven like os-supported and
// db-backup-recent, so central-only: none is a Baseline probe.
//
// The paths are the units' defaults, as alert-route's planned_stop.prom is:
// a host that moves --out has no facts where these look, and fails.
const (
	cryptoFactsFile     = "/var/lib/unheaded/textfile/crypto_facts.prom"
	cryptoInventoryFile = "/var/lib/unheaded/textfile/crypto_inventory.prom"

	// The accounts of the units that write them: unheaded-crypto-facts.service
	// has no User=, unheaded-crypto-reconcile.service has its own.
	cryptoFactsAccount     = "root"
	cryptoInventoryAccount = "unheaded-crypto-reconcile"

	// cryptoFactsMaxAge and cryptoInventoryMaxAge are the ages at which the
	// alerts CryptoFactsStale and CryptoInventoryStale call the same files
	// old (cmd/crypto-inventory/rules.go): three runs of the 15-minute
	// timer, three of the daily one. A test holds them to the generated
	// rules, so a probe and its alert cannot disagree about "stale".
	cryptoFactsMaxAge     = 2700 * time.Second
	cryptoInventoryMaxAge = 259200 * time.Second
	// cryptoClockSlack: a fact dated this far after the host's own clock
	// says the clock or the file is wrong, and nothing is judged.
	cryptoClockSlack = 5 * time.Minute

	// cryptoPolicyBytes is the most of a policy file a probe carries; a
	// larger one is not a policy pkg/cryptopolicy loads either.
	cryptoPolicyBytes = 64 << 10
	// cryptoFactLines bounds what one probe prints.
	cryptoFactLines = 2000
	// cryptoFactBlocks of 64 KiB are read of a file at most.
	cryptoFactBlocks = 16
)

// cryptoPolicyCommand prints "policy=file <bytes>" and the host's policy
// file, "policy=shipped" when there is none, or "policy=unreadable". Absent
// is said only when the directory could be searched: a file this account
// cannot see is not a host without one. The closing echo ends a file that
// has no final newline, or the next probe's section header would join its
// last line. It goes last in a command: all that follows the policy= line
// is the file.
var cryptoPolicyCommand = fmt.Sprintf(`if [ -r %[1]s ]; then echo "policy=file $(wc -c < %[1]s)"; head -c %[2]d %[1]s; echo; `+
	`elif [ ! -e /etc/unheaded ] || { [ -x /etc/unheaded ] && [ ! -e %[1]s ]; }; then echo "policy=shipped"; `+
	`else echo "policy=unreadable"; fi`, cryptopolicy.DefaultPath, cryptoPolicyBytes)

// cryptoFactsCommand prints the host's clock and the named series of file,
// as written. Nothing else of the file leaves the host. Other accounts write
// in that directory too, so what is no regular file of account's gives no
// facts, which fails the probe; dd and timeout as in expectationsCommandFor.
func cryptoFactsCommand(file, account string, series ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `echo "now=$(date +%%s)"; f=%s; if [ "$(stat -c '%%F %%U' -- "$f")" = "regular file "%s ]; then `+
		`timeout %d dd if="$f" iflag=nonblock,nofollow bs=65536 count=%d status=none | sed -n`, shQuote(file), shQuote(account), wardenReadSeconds, cryptoFactBlocks)
	for _, s := range series {
		fmt.Fprintf(&b, ` -e '/^%s[{ ]/p'`, s)
	}
	fmt.Fprintf(&b, ` | head -n %d; fi`, cryptoFactLines)
	return b.String()
}

func init() {
	Probes["crypto-cert-not-urgent"] = Probe{
		Command: cryptoFactsCommand(cryptoFactsFile, cryptoFactsAccount, "unheaded_crypto_facts_last_run_seconds",
			"unheaded_crypto_files_over_limit", "unheaded_crypto_cert_not_after_seconds") + "; " + cryptoPolicyCommand,
		Judge: judgeCertNotUrgent,
	}
	Probes["crypto-key-age"] = Probe{
		Command: cryptoFactsCommand(cryptoFactsFile, cryptoFactsAccount, "unheaded_crypto_facts_last_run_seconds",
			"unheaded_crypto_files_over_limit", "unheaded_crypto_key_oldest_seconds") + "; " + cryptoPolicyCommand,
		Judge: judgeKeyAge,
	}
	Probes["crypto-links-reconciled"] = Probe{
		Command: cryptoFactsCommand(cryptoInventoryFile, cryptoInventoryAccount, "unheaded_crypto_inventory_checked_seconds", "unheaded_crypto_inventory_drift"),
		Judge:   judgeLinksReconciled,
	}
}

// cryptoSample is one line of a textfile: a series, its labels, its value.
type cryptoSample struct {
	name   string
	labels map[string]string
	value  int64
}

var (
	// The writers print integers and quote label values with %q; every value
	// is from a fixed list or held to a name pattern there. Anything else in
	// a line that starts like one of our series fails the probe.
	cryptoSampleRe = regexp.MustCompile(`^(unheaded_[a-z0-9_]+)(?:\{([^{}]*)\})? (-?[0-9]{1,18})$`)
	cryptoLabelRe  = regexp.MustCompile(`^([a-z_]+)="([A-Za-z0-9][A-Za-z0-9_.-]{0,63})"$`)
)

// cryptoFacts is a probe's output, read.
type cryptoFacts struct {
	now     int64
	samples []cryptoSample
	// policyState is "file", "shipped", "unreadable" or "" (no policy line).
	policyState string
	policyBytes int64
	policyText  string
	// bad is the first line that looks like a series and does not read.
	bad string
}

func parseCryptoFacts(out string) (cryptoFacts, error) {
	var f cryptoFacts
	facts, policy, hasPolicy := out, "", false
	if i := strings.Index("\n"+out, "\npolicy="); i >= 0 {
		facts = out[:i]
		line, rest, _ := strings.Cut(out[i:], "\n")
		hasPolicy, policy = true, rest
		fields := strings.Fields(strings.TrimPrefix(line, "policy="))
		if len(fields) > 0 {
			f.policyState = fields[0]
		}
		if len(fields) > 1 {
			f.policyBytes, _ = strconv.ParseInt(fields[1], 10, 64)
		}
	}
	gotNow := false
	for _, l := range strings.Split(facts, "\n") {
		l = strings.TrimRight(l, "\r")
		if v, ok := strings.CutPrefix(l, "now="); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 {
				return f, fmt.Errorf("host gave no clock: not checked")
			}
			f.now, gotNow = n, true
			continue
		}
		if !strings.HasPrefix(l, "unheaded_") {
			continue
		}
		m := cryptoSampleRe.FindStringSubmatch(l)
		if m == nil {
			f.bad = l
			continue
		}
		s := cryptoSample{name: m[1], labels: map[string]string{}}
		s.value, _ = strconv.ParseInt(m[3], 10, 64)
		ok := true
		if m[2] != "" {
			for _, kv := range strings.Split(m[2], ",") {
				lm := cryptoLabelRe.FindStringSubmatch(kv)
				if lm == nil {
					ok = false
					break
				}
				s.labels[lm[1]] = lm[2]
			}
		}
		if !ok {
			f.bad = l
			continue
		}
		f.samples = append(f.samples, s)
	}
	if !gotNow {
		return f, fmt.Errorf("host gave no clock: not checked")
	}
	if hasPolicy && f.policyState == "file" {
		f.policyText = policy
	}
	return f, nil
}

func (f cryptoFacts) named(name string) []cryptoSample {
	var out []cryptoSample
	for _, s := range f.samples {
		if s.name == name {
			out = append(out, s)
		}
	}
	return out
}

// fresh reports whether the file's own timestamp series is there and no
// older than maxAge by the host's clock; if not, why.
func (f cryptoFacts) fresh(stamp, file, writer string, maxAge time.Duration) (bool, string) {
	if f.bad != "" {
		return false, fmt.Sprintf("%s has a line that does not read (%.80q): not checked", file, f.bad)
	}
	at := f.named(stamp)
	if len(at) != 1 || len(at[0].labels) != 0 {
		return false, fmt.Sprintf("no facts: %s is missing or does not say when it was written (%s): not checked", file, writer)
	}
	// A stamp of eighteen digits would wrap a Duration and could land
	// inside the limit: anything past a century either way is refused as
	// seconds.
	const century = 100 * 365 * 24 * 3600
	secs := f.now - at[0].value
	if secs > century || secs < -century {
		return false, fmt.Sprintf("%s says it was written %d s from the host's clock (limit %s; %s): not checked", file, secs, humanAge(maxAge), writer)
	}
	age := time.Duration(secs) * time.Second
	if age > maxAge || age < -cryptoClockSlack {
		return false, fmt.Sprintf("%s is %s old (limit %s; %s): not checked", file, humanAge(age), humanAge(maxAge), writer)
	}
	return true, ""
}

// policy loads the thresholds the probed host runs under.
func (f cryptoFacts) policy() (*cryptopolicy.Policy, string, error) {
	switch f.policyState {
	case "shipped":
		return cryptopolicy.Default(), "shipped policy", nil
	case "file":
		if f.policyBytes <= 0 || f.policyBytes > cryptoPolicyBytes {
			return nil, "", fmt.Errorf("%s is %d bytes: not a policy file", cryptopolicy.DefaultPath, f.policyBytes)
		}
		// One newline at the end: the probe's own, and the section's.
		p, err := cryptopolicy.Parse([]byte(strings.TrimRight(f.policyText, "\n")+"\n"), cryptopolicy.DefaultPath)
		if err != nil {
			return nil, "", err
		}
		where := "the host's policy file"
		if len(p.Loosened) > 0 {
			where += ", looser than shipped: " + strings.Join(p.Loosened, "; ")
		}
		return p, where, nil
	}
	return nil, "", fmt.Errorf("%s could not be read", cryptopolicy.DefaultPath)
}

// overLimit names the classes that hold more files than the collector looks
// at: what it did not look at cannot be called inside the policy.
func (f cryptoFacts) overLimit() []string {
	var out []string
	for _, s := range f.named("unheaded_crypto_files_over_limit") {
		if s.value > 0 {
			out = append(out, s.labels["path_class"])
		}
	}
	sort.Strings(out)
	return out
}

func humanAge(d time.Duration) string {
	sign := ""
	if d < 0 {
		sign, d = "-", -d
	}
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%s%dd", sign, int(d/(24*time.Hour)))
	case d >= 2*time.Hour:
		return fmt.Sprintf("%s%dh", sign, int(d/time.Hour))
	}
	return fmt.Sprintf("%s%dm", sign, int(d/time.Minute))
}

const cryptoFactsWriter = "unheaded-crypto-facts.timer"

// cryptoFactsReady is what the two probes of crypto_facts.prom share: the
// output reads, the file is current, nothing was left unlooked at, and the
// host's policy loads.
func cryptoFactsReady(out string) (cryptoFacts, *cryptopolicy.Policy, string, string) {
	f, err := parseCryptoFacts(out)
	if err != nil {
		return f, nil, "", err.Error()
	}
	if ok, why := f.fresh("unheaded_crypto_facts_last_run_seconds", cryptoFactsFile, cryptoFactsWriter, cryptoFactsMaxAge); !ok {
		return f, nil, "", why
	}
	if over := f.overLimit(); len(over) > 0 {
		return f, nil, "", "more files than are looked at in " + firstN(over, 3) + ": not checked"
	}
	p, where, err := f.policy()
	if err != nil {
		return f, nil, "", "crypto policy not loaded, so no threshold: " + err.Error()
	}
	return f, p, where, ""
}

// judgeCertNotUrgent: no certificate on the host's disk ends within the
// policy's cert_expiring_urgent, or has ended. The comparison is
// CertExpiringUrgent's and CertExpired's (time left <= the window).
func judgeCertNotUrgent(out string) (bool, string) {
	f, p, where, why := cryptoFactsReady(out)
	if why != "" {
		return false, why
	}
	window := int64(p.Thresholds.CertExpiringUrgent) * 86400
	certs := f.named("unheaded_crypto_cert_not_after_seconds")
	if len(certs) == 0 {
		return false, "the crypto facts name no certificate: nothing was checked"
	}
	what := func(s cryptoSample) string {
		return s.labels["path_class"] + " " + s.labels["kind"] + " " + s.labels["cert_alg"]
	}
	var urgent []string
	first := certs[0]
	for _, s := range certs {
		if s.labels["path_class"] == "" || s.labels["kind"] == "" || s.labels["cert_alg"] == "" {
			return false, "a certificate series without its labels: not checked"
		}
		if s.value < first.value {
			first = s
		}
		switch left := s.value - f.now; {
		case left <= 0:
			urgent = append(urgent, what(s)+" ended "+humanAge(time.Duration(-left)*time.Second)+" ago")
		case left <= window:
			urgent = append(urgent, what(s)+" ends in "+humanAge(time.Duration(left)*time.Second))
		}
	}
	if len(urgent) > 0 {
		sort.Strings(urgent)
		return false, fmt.Sprintf("inside the urgent window (cert_expiring_urgent %s, %s): %s", p.Thresholds.CertExpiringUrgent, where, firstN(urgent, 3))
	}
	return true, fmt.Sprintf("%d certificate series on disk, the first to end (%s) in %s; cert_expiring_urgent %s (%s)",
		len(certs), what(first), humanAge(time.Duration(first.value-f.now)*time.Second), p.Thresholds.CertExpiringUrgent, where)
}

// keyAgeLimit is the policy's limit for a kind of key file, as KeyOverAge
// applies it: a kind the policy names; "other" (a key whose kind cannot be
// told) is held to the signing key's. tls_key and wireguard_key have none.
func keyAgeLimit(p *cryptopolicy.Policy, kind string) (cryptopolicy.Days, bool) {
	if kind == "other" {
		kind = "signing_key"
	}
	d, ok := p.Thresholds.KeyMaxAge[kind]
	return d, ok && d > 0
}

// judgeKeyAge: no key file on the host's disk is older than the policy's
// key_max_age for its kind. The comparison is KeyOverAge's (age > limit).
func judgeKeyAge(out string) (bool, string) {
	f, p, where, why := cryptoFactsReady(out)
	if why != "" {
		return false, why
	}
	keys := f.named("unheaded_crypto_key_oldest_seconds")
	if len(keys) == 0 {
		return false, "the crypto facts name no key: nothing was checked"
	}
	var over, unlimited []string
	judged := 0
	for _, s := range keys {
		class, kind := s.labels["path_class"], s.labels["kind"]
		if class == "" || kind == "" {
			return false, "a key series without its labels: not checked"
		}
		limit, ok := keyAgeLimit(p, kind)
		if !ok {
			if !slices.Contains(unlimited, kind) {
				unlimited = append(unlimited, kind)
			}
			continue
		}
		judged++
		age := f.now - s.value
		if age < -int64(cryptoClockSlack/time.Second) {
			return false, fmt.Sprintf("%s %s is dated after the host's clock: not checked", class, kind)
		}
		if age > int64(limit)*86400 {
			over = append(over, fmt.Sprintf("%s %s %s old (limit %s)", class, kind, humanAge(time.Duration(age)*time.Second), limit))
		}
	}
	if len(over) > 0 {
		sort.Strings(over)
		return false, fmt.Sprintf("over key_max_age (%s): %s", where, firstN(over, 3))
	}
	if judged == 0 {
		return false, "the crypto facts name no key of a kind the policy limits: nothing was checked"
	}
	detail := fmt.Sprintf("%d key series within key_max_age (%s)", judged, where)
	if len(unlimited) > 0 {
		sort.Strings(unlimited)
		detail += "; no limit in the policy for " + strings.Join(unlimited, ", ")
	}
	return true, detail
}

// judgeLinksReconciled: crypto-inventory reconcile compared the TLS links of
// the last day with the crypto inventory within cryptoInventoryMaxAge and
// found none the inventory does not have. It reads the verdict that program
// wrote, per service; which link differed is in its journal.
func judgeLinksReconciled(out string) (bool, string) {
	f, err := parseCryptoFacts(out)
	if err != nil {
		return false, err.Error()
	}
	if ok, why := f.fresh("unheaded_crypto_inventory_checked_seconds", cryptoInventoryFile, "unheaded-crypto-reconcile.timer", cryptoInventoryMaxAge); !ok {
		return false, why
	}
	services := f.named("unheaded_crypto_inventory_drift")
	if len(services) == 0 {
		return false, "the comparison names no service: nothing was checked"
	}
	var drift []string
	for _, s := range services {
		name := s.labels["service"]
		if name == "" || s.value < 0 {
			return false, "a drift series that does not read: not checked"
		}
		if s.value > 0 {
			drift = append(drift, fmt.Sprintf("%s (%d)", name, s.value))
		}
	}
	if len(drift) > 0 {
		sort.Strings(drift)
		return false, "live TLS links that the crypto inventory does not have: " + firstN(drift, 3) + "; journalctl -u unheaded-crypto-reconcile names them"
	}
	at := f.named("unheaded_crypto_inventory_checked_seconds")[0].value
	return true, fmt.Sprintf("the last day's TLS links of %d services are the crypto inventory's; compared %s ago",
		len(services), humanAge(time.Duration(f.now-at)*time.Second))
}
