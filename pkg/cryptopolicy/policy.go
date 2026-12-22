// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package cryptopolicy is the Kingdom's crypto policy (ADR-159, CNSA 2.0 as
// the built-in profile): what each class of link may negotiate, which
// signature algorithms sign and verify, and the thresholds the monitoring
// reads. One YAML file states it; the floor is in this package and no file
// loosens it. A file may remove an allowed value and change a threshold. It
// can never add a group, a suite, a TLS version or an algorithm.
//
// Names are the ones Go prints: tls.CurveID.String() for groups,
// tls.CipherSuiteName for suites, "1.3" and "1.2" for versions.
package cryptopolicy

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog/log"
	"gopkg.in/yaml.v3"
)

//go:embed crypto-policy.yaml
var embedded []byte

const (
	// LinkStrict is a link whose two ends are the Kingdom's own Go binaries.
	LinkStrict = "strict"
	// LinkBrowser is a listener a browser or a third-party tool reaches.
	LinkBrowser = "browser"
	// LinkOutbound is a client of somebody else's server: their choice is
	// counted, never refused.
	LinkOutbound = "outbound"

	// SourceEmbedded is Policy.Source for the shipped defaults.
	SourceEmbedded = "embedded"
	// EnvPath names the policy file; DefaultPath is used when it is unset.
	EnvPath     = "UNHEADED_CRYPTO_POLICY"
	DefaultPath = "/etc/unheaded/crypto-policy.yaml"

	profileCNSA2     = "cnsa2"
	maxFileBytes     = 64 << 10
	maxExceptions    = 64
	maxExceptionDays = 180
	maxDays          = 3650
	dateLayout       = "2006-01-02"
)

// floor is everything a policy may allow, per link. A file names a subset.
// Outbound links have a version floor only (ADR-105 decision 2).
var floor = map[string]LinkPolicy{
	LinkStrict: {
		TLS:    []string{"1.3"},
		Groups: []string{"SecP384r1MLKEM1024", "MLKEM1024"},
		Suites: []string{"TLS_AES_256_GCM_SHA384"},
		Cert:   []string{"ML-DSA-87", "ECDSA-P384"},
	},
	LinkBrowser: {
		TLS:    []string{"1.3"},
		Groups: []string{"SecP384r1MLKEM1024", "MLKEM1024", "X25519MLKEM768"},
		Suites: []string{"TLS_AES_256_GCM_SHA384"},
		Cert:   []string{"ECDSA-P384"},
	},
	LinkOutbound: {TLS: []string{"1.3", "1.2"}},
}

var (
	floorSign   = []string{"ML-DSA-87"}
	floorVerify = []string{"ML-DSA-87", "ML-DSA-65"}
	// lastMLDSA65 is the latest accept_mldsa65_until any file may state.
	lastMLDSA65 = Date{2027, time.December, 31}
	keyAges     = []string{"wireguard_psk", "service_token_key", "signing_key"}
)

// Date is a calendar day in UTC; the day itself is included.
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// Time is the first instant of the day.
func (d Date) Time() time.Time { return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, time.UTC) }

// String is YYYY-MM-DD.
func (d Date) String() string { return d.Time().Format(dateLayout) }

// IsZero reports a date nobody wrote.
func (d Date) IsZero() bool { return d == Date{} }

// Over reports whether the day has passed at now.
func (d Date) Over(now time.Time) bool { return !now.Before(d.Time().AddDate(0, 0, 1)) }

// parseDate reads YYYY-MM-DD and nothing else; key names the setting in
// the error.
func parseDate(key, v string) (Date, error) {
	t, err := time.Parse(dateLayout, v)
	if err != nil {
		return Date{}, fmt.Errorf("%s: %q is not a date (YYYY-MM-DD)", key, v)
	}
	return Date{t.Year(), t.Month(), t.Day()}, nil
}

// Days is a whole number of days, written "30d".
type Days int

// parseDays reads "<n>d", 1 to 3650.
func parseDays(key, v string) (Days, error) {
	n, ok := strings.CutSuffix(v, "d")
	i, err := strconv.Atoi(n)
	if !ok || err != nil || i < 1 || i > maxDays || strconv.Itoa(i) != n {
		return 0, fmt.Errorf("%s: %q is not a number of days (1d to %dd)", key, v, maxDays)
	}
	return Days(i), nil
}

func (d Days) String() string { return strconv.Itoa(int(d)) + "d" }

// LinkPolicy is what one class of link may negotiate.
type LinkPolicy struct {
	TLS    []string `yaml:"tls"`
	Groups []string `yaml:"groups"`
	Suites []string `yaml:"suites"`
	Cert   []string `yaml:"cert"`
}

// Signatures says which algorithms sign and which still verify.
type Signatures struct {
	Sign   []string
	Verify []string
	// AcceptMLDSA65Until is the last day an ML-DSA-65 key or signature is
	// accepted.
	AcceptMLDSA65Until Date
}

// Thresholds are the adopter's: the monitoring reads them, nothing is
// refused by them.
type Thresholds struct {
	CertExpiringWarn   Days
	CertExpiringUrgent Days
	KeyMaxAge          map[string]Days
}

// Exception is a dated allowance for one named value on one class of link.
// It never changes what Allows answers: a caller that meets the value
// reports it as excepted until the date.
type Exception struct {
	What   string
	Link   string
	Until  Date
	Reason string
}

// Policy is a loaded policy.
type Policy struct {
	Version    int
	Profile    string
	Links      map[string]LinkPolicy
	Signatures Signatures
	Thresholds Thresholds
	// Exceptions are the ones still running when the file was read.
	Exceptions []Exception

	// Source is SourceEmbedded or the file's path.
	Source string
	// Expired are exceptions whose date had passed: ignored, and reported.
	Expired []Exception
	// Loosened names each threshold looser than the shipped default, for
	// the readers to show.
	Loosened []string
}

// fileDoc is a policy file as written. Dates and day counts stay text
// until parse reads them, so that an error names the key it is about.
type fileDoc struct {
	Version    int                   `yaml:"version"`
	Profile    string                `yaml:"profile"`
	Links      map[string]LinkPolicy `yaml:"links"`
	Signatures struct {
		Sign               []string `yaml:"sign"`
		Verify             []string `yaml:"verify"`
		AcceptMLDSA65Until string   `yaml:"accept_mldsa65_until"`
	} `yaml:"signatures"`
	Thresholds struct {
		CertExpiringWarn   string            `yaml:"cert_expiring_warn"`
		CertExpiringUrgent string            `yaml:"cert_expiring_urgent"`
		KeyMaxAge          map[string]string `yaml:"key_max_age"`
	} `yaml:"thresholds"`
	Exceptions []struct {
		What   string `yaml:"what"`
		Link   string `yaml:"link"`
		Until  string `yaml:"until"`
		Reason string `yaml:"reason"`
	} `yaml:"exceptions"`
}

// Default is the shipped policy. Each call returns its own copy.
func Default() *Policy {
	p, err := parse(embedded, SourceEmbedded, time.Now())
	if err != nil {
		// The embedded file is tested; a build that reaches this is broken.
		panic("cryptopolicy: the embedded policy does not load: " + err.Error())
	}
	return p
}

// Load reads the policy file at path.
func Load(path string) (*Policy, error) {
	// Opened inside its own directory (os.Root): the name cannot lead
	// anywhere else.
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(raw) > maxFileBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, maxFileBytes)
	}
	p, err := parse(raw, path, time.Now())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

// Parse reads a policy document that is already in memory, such as a host's
// file as a compliance probe carried it, under the rules of Load: laid over
// the shipped defaults, strict, nothing outside the floor. source names
// where it came from.
func Parse(raw []byte, source string) (*Policy, error) {
	if len(raw) > maxFileBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", source, maxFileBytes)
	}
	p, err := parse(raw, source, time.Now())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	return p, nil
}

var logOnce sync.Once

// FromEnv is the policy a binary runs under: the file UNHEADED_CRYPTO_POLICY
// names, or /etc/unheaded/crypto-policy.yaml, or, when that default path
// does not exist, the shipped policy. A file that is named and missing, or
// that does not load, is an error: the caller stops, because a policy that
// silently did not apply would be worse than not starting.
func FromEnv() (*Policy, error) {
	host := DefaultPath
	if testing.Testing() {
		// A test says what it tests; the policy of the machine it happens to
		// run on, its dated exceptions with it, is not that.
		host = ""
	}
	p, err := fromEnv(os.Getenv(EnvPath), host)
	if err != nil {
		return nil, err
	}
	logOnce.Do(func() {
		// The shipped policy with nothing changed has nothing to say, and
		// every command-line verifier comes through here.
		if p.Source == SourceEmbedded {
			return
		}
		e := log.Info().Str("profile", p.Profile).Str("source", p.Source).Int("exceptions", len(p.Exceptions))
		if len(p.Expired) > 0 {
			e = e.Int("expired_exceptions", len(p.Expired))
		}
		if len(p.Loosened) > 0 {
			e = e.Strs("looser_than_shipped", p.Loosened)
		}
		e.Msg("crypto policy")
	})
	return p, nil
}

var (
	processOnce   sync.Once
	processPolicy *Policy
)

// Process is the policy this process runs under: FromEnv, read once. A
// policy file that does not load stops the process here (log.Fatal): every
// reader would otherwise have to choose between the shipped policy, which
// the operator replaced on purpose, and nothing. The pointer is shared:
// read it, never change it.
func Process() *Policy {
	processOnce.Do(func() {
		p, err := FromEnv()
		if err != nil {
			log.Fatal().Err(err).Msg("crypto policy does not load; refusing to run under another one")
		}
		processPolicy = p
	})
	return processPolicy
}

func fromEnv(named, fallback string) (*Policy, error) {
	if named != "" {
		return Load(named)
	}
	if fallback == "" {
		return Default(), nil
	}
	p, err := Load(fallback)
	if errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	return p, err
}

// parse reads one policy document over the shipped defaults: a key the
// document does not have keeps its default, and nothing outside the floor is
// accepted.
func parse(raw []byte, source string, now time.Time) (*Policy, error) {
	var doc fileDoc
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("no policy in the file: version and profile are required")
		}
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("one YAML document only")
	}
	if doc.Version != 1 {
		return nil, fmt.Errorf("version %d: this build reads version 1", doc.Version)
	}
	if doc.Profile != profileCNSA2 {
		return nil, fmt.Errorf("profile %q: the only profile is %q", doc.Profile, profileCNSA2)
	}

	p := shipped()
	p.Source = source
	for name, lp := range doc.Links {
		fl, ok := floor[name]
		if !ok {
			return nil, fmt.Errorf("links: %q is not a class of link (strict, browser, outbound)", name)
		}
		cur := p.Links[name]
		for _, f := range []struct {
			key          string
			got          []string
			allowed, dst *[]string
		}{
			{"tls", lp.TLS, &fl.TLS, &cur.TLS}, {"groups", lp.Groups, &fl.Groups, &cur.Groups},
			{"suites", lp.Suites, &fl.Suites, &cur.Suites}, {"cert", lp.Cert, &fl.Cert, &cur.Cert},
		} {
			if f.got == nil {
				continue
			}
			if len(*f.allowed) == 0 {
				return nil, fmt.Errorf("links.%s.%s: outbound links state TLS versions only; the other side chooses the rest", name, f.key)
			}
			if err := subset("links."+name+"."+f.key, f.got, *f.allowed); err != nil {
				return nil, err
			}
			*f.dst = slices.Clone(f.got)
		}
		p.Links[name] = cur
	}

	if s := doc.Signatures.Sign; s != nil {
		if err := subset("signatures.sign", s, floorSign); err != nil {
			return nil, err
		}
		p.Signatures.Sign = slices.Clone(s)
	}
	if v := doc.Signatures.Verify; v != nil {
		if err := subset("signatures.verify", v, floorVerify); err != nil {
			return nil, err
		}
		p.Signatures.Verify = slices.Clone(v)
	}
	for _, a := range p.Signatures.Sign {
		if !slices.Contains(p.Signatures.Verify, a) {
			return nil, fmt.Errorf("signatures.verify: %s is signed with and must be verified", a)
		}
	}
	if v := doc.Signatures.AcceptMLDSA65Until; v != "" {
		d, err := parseDate("signatures.accept_mldsa65_until", v)
		if err != nil {
			return nil, err
		}
		if d.Time().After(lastMLDSA65.Time()) {
			return nil, fmt.Errorf("signatures.accept_mldsa65_until: %s is after %s, the last day any policy may accept ML-DSA-65", d, lastMLDSA65)
		}
		p.Signatures.AcceptMLDSA65Until = d
	}

	def := shipped().Thresholds
	for _, f := range []struct {
		key, v string
		dst    *Days
	}{{"thresholds.cert_expiring_warn", doc.Thresholds.CertExpiringWarn, &p.Thresholds.CertExpiringWarn},
		{"thresholds.cert_expiring_urgent", doc.Thresholds.CertExpiringUrgent, &p.Thresholds.CertExpiringUrgent}} {
		if f.v == "" {
			continue
		}
		d, err := parseDays(f.key, f.v)
		if err != nil {
			return nil, err
		}
		*f.dst = d
	}
	if p.Thresholds.CertExpiringWarn > 365 {
		return nil, fmt.Errorf("thresholds.cert_expiring_warn: %s is more than 365d", p.Thresholds.CertExpiringWarn)
	}
	if p.Thresholds.CertExpiringUrgent > p.Thresholds.CertExpiringWarn {
		return nil, fmt.Errorf("thresholds.cert_expiring_urgent: %s is longer than cert_expiring_warn (%s)", p.Thresholds.CertExpiringUrgent, p.Thresholds.CertExpiringWarn)
	}
	for k, v := range doc.Thresholds.KeyMaxAge {
		if !slices.Contains(keyAges, k) {
			return nil, fmt.Errorf("thresholds.key_max_age: %q is not a kind of key (%s)", k, strings.Join(keyAges, ", "))
		}
		d, err := parseDays("thresholds.key_max_age."+k, v)
		if err != nil {
			return nil, err
		}
		p.Thresholds.KeyMaxAge[k] = d
	}
	// A shorter warning or a longer key age is the adopter's call; say so.
	if p.Thresholds.CertExpiringWarn < def.CertExpiringWarn {
		p.Loosened = append(p.Loosened, fmt.Sprintf("cert_expiring_warn %s (shipped %s)", p.Thresholds.CertExpiringWarn, def.CertExpiringWarn))
	}
	if p.Thresholds.CertExpiringUrgent < def.CertExpiringUrgent {
		p.Loosened = append(p.Loosened, fmt.Sprintf("cert_expiring_urgent %s (shipped %s)", p.Thresholds.CertExpiringUrgent, def.CertExpiringUrgent))
	}
	for _, k := range keyAges {
		if p.Thresholds.KeyMaxAge[k] > def.KeyMaxAge[k] {
			p.Loosened = append(p.Loosened, fmt.Sprintf("key_max_age.%s %s (shipped %s)", k, p.Thresholds.KeyMaxAge[k], def.KeyMaxAge[k]))
		}
	}

	if len(doc.Exceptions) > maxExceptions {
		return nil, fmt.Errorf("exceptions: more than %d", maxExceptions)
	}
	last := now.UTC().AddDate(0, 0, maxExceptionDays)
	for i, w := range doc.Exceptions {
		at := fmt.Sprintf("exceptions[%d]", i)
		switch {
		case !plainName(w.What, 64):
			return nil, fmt.Errorf("%s: what is the one value allowed (a group, suite, version or algorithm name, no spaces)", at)
		case w.Link == "":
			return nil, fmt.Errorf("%s: link is required (strict, browser, outbound)", at)
		case w.Until == "":
			return nil, fmt.Errorf("%s: until is required (YYYY-MM-DD)", at)
		case strings.TrimSpace(w.Reason) == "" || len(w.Reason) > 200 || strings.ContainsAny(w.Reason, "\n\r"):
			return nil, fmt.Errorf("%s: reason is required (one line, 200 bytes at most)", at)
		}
		if _, ok := floor[w.Link]; !ok {
			return nil, fmt.Errorf("%s: link %q is not a class of link (strict, browser, outbound)", at, w.Link)
		}
		until, err := parseDate(at+".until", w.Until)
		if err != nil {
			return nil, err
		}
		if until.Time().After(last) {
			return nil, fmt.Errorf("%s: until %s is more than %d days ahead", at, until, maxExceptionDays)
		}
		e := Exception{What: w.What, Link: w.Link, Until: until, Reason: w.Reason}
		if until.Over(now) {
			p.Expired = append(p.Expired, e)
			continue
		}
		p.Exceptions = append(p.Exceptions, e)
	}
	return p, nil
}

// shipped is the floor as a policy with the shipped thresholds: what a
// document is laid over. The embedded file must equal it (a test holds
// them together), so the defaults exist once in code and once for people.
func shipped() *Policy {
	p := &Policy{Version: 1, Profile: profileCNSA2, Links: map[string]LinkPolicy{},
		Signatures: Signatures{Sign: slices.Clone(floorSign), Verify: slices.Clone(floorVerify), AcceptMLDSA65Until: Date{2027, time.June, 30}},
		Thresholds: Thresholds{CertExpiringWarn: 30, CertExpiringUrgent: 7,
			KeyMaxAge: map[string]Days{"wireguard_psk": 8, "service_token_key": 365, "signing_key": 730}},
	}
	for name, lp := range floor {
		p.Links[name] = LinkPolicy{TLS: slices.Clone(lp.TLS), Groups: slices.Clone(lp.Groups), Suites: slices.Clone(lp.Suites), Cert: slices.Clone(lp.Cert)}
	}
	return p
}

func subset(key string, got, allowed []string) error {
	if len(got) == 0 {
		return fmt.Errorf("%s: an empty list would allow nothing; leave the key out for the default", key)
	}
	for _, v := range got {
		if !slices.Contains(allowed, v) {
			return fmt.Errorf("%s: %q is outside the floor (%s); a policy file removes values, it never adds one", key, v, strings.Join(allowed, ", "))
		}
	}
	return nil
}

func plainName(s string, limit int) bool {
	if s == "" || len(s) > limit {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return false
		}
	}
	return true
}

// Allows reports whether a link of class link may use the given TLS version,
// key-exchange group, cipher suite and certificate algorithm, and if not,
// why. An empty argument is something the caller does not know and is not
// judged. On outbound links only the version is judged. An exception never
// changes the answer: see Exception.
func (p *Policy) Allows(link, version, group, suite, certAlg string) (bool, string) {
	lp, ok := p.Links[link]
	if !ok {
		return false, fmt.Sprintf("%q is not a class of link", link)
	}
	if version != "" && !slices.Contains(lp.TLS, version) {
		return false, fmt.Sprintf("TLS %s is not allowed on %s links", version, link)
	}
	if link == LinkOutbound {
		return true, ""
	}
	for _, c := range []struct {
		what, v string
		in      []string
	}{{"group", group, lp.Groups}, {"suite", suite, lp.Suites}, {"certificate algorithm", certAlg, lp.Cert}} {
		if c.v != "" && !slices.Contains(c.in, c.v) {
			return false, fmt.Sprintf("%s %s is not allowed on %s links", c.what, c.v, link)
		}
	}
	return true, ""
}

// Exception is the running exception for what on link at now, if any.
func (p *Policy) Exception(what, link string, now time.Time) (Exception, bool) {
	for _, e := range p.Exceptions {
		if e.What == what && e.Link == link && !e.Until.Over(now) {
			return e, true
		}
	}
	return Exception{}, false
}

// MaySign reports whether new signatures may be made with alg.
func (p *Policy) MaySign(alg string) bool { return slices.Contains(p.Signatures.Sign, alg) }

// MayVerify reports whether a signature or key of alg is accepted at now:
// ML-DSA-65 only through its last day.
func (p *Policy) MayVerify(alg string, now time.Time) bool {
	if !slices.Contains(p.Signatures.Verify, alg) {
		return false
	}
	return alg != "ML-DSA-65" || !p.Signatures.AcceptMLDSA65Until.Over(now)
}

// LinkNames are the classes of link, sorted.
func LinkNames() []string {
	out := make([]string, 0, len(floor))
	for k := range floor {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
