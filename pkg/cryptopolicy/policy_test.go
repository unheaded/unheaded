// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cryptopolicy

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// S-CNSA-NOW Step 17 (ADR-159): the policy file states what is allowed; the
// floor is in code and no file loosens it.

var testNow = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func mustParse(t *testing.T, doc string) *Policy {
	t.Helper()
	p, err := parse([]byte(doc), "test", testNow)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, doc)
	}
	return p
}

func refused(t *testing.T, doc, want string) {
	t.Helper()
	p, err := parse([]byte(doc), "test", testNow)
	if err == nil {
		t.Fatalf("accepted, want an error naming %q:\n%s\n%+v", want, doc, p)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not name %q", err, want)
	}
}

const head = "version: 1\nprofile: cnsa2\n"

func TestShippedFileLoadsAndIsTheEmbeddedOne(t *testing.T) {
	onDisk, err := os.ReadFile(filepath.Join("..", "..", "config", "crypto-policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onDisk, embedded) {
		t.Fatal("config/crypto-policy.yaml and pkg/cryptopolicy/crypto-policy.yaml differ: they are one file kept twice")
	}
	p := Default()
	if p.Source != SourceEmbedded || p.Version != 1 || p.Profile != "cnsa2" {
		t.Fatalf("default: %+v", p)
	}
	for link, want := range map[string][]string{
		LinkStrict:  {"SecP384r1MLKEM1024", "MLKEM1024"},
		LinkBrowser: {"SecP384r1MLKEM1024", "MLKEM1024", "X25519MLKEM768"},
	} {
		if got := p.Links[link].Groups; strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s groups = %v, want %v", link, got, want)
		}
	}
	if got := p.Links[LinkOutbound].TLS; strings.Join(got, ",") != "1.3,1.2" {
		t.Errorf("outbound versions = %v", got)
	}
	if p.Signatures.AcceptMLDSA65Until.String() != "2027-06-30" {
		t.Errorf("accept_mldsa65_until = %s", p.Signatures.AcceptMLDSA65Until)
	}
	if p.Thresholds.CertExpiringWarn != 30 || p.Thresholds.CertExpiringUrgent != 7 || p.Thresholds.KeyMaxAge["wireguard_psk"] != 8 {
		t.Errorf("thresholds: %+v", p.Thresholds)
	}
	if len(p.Loosened) != 0 || len(p.Expired) != 0 {
		t.Errorf("the shipped file reports %v %v", p.Loosened, p.Expired)
	}
	// The shipped file is the floor itself: every list equals the code's,
	// so the defaults exist once in code and once for people to read.
	want := shipped()
	want.Source = SourceEmbedded
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("the embedded file and the code's defaults differ:\nfile %+v\ncode %+v", p, want)
	}
	q, err := Load(filepath.Join("..", "..", "config", "crypto-policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if q.Source == SourceEmbedded {
		t.Fatal("a loaded file says it is embedded")
	}
}

// The one host-style policy file the repository ships: logstore-writer's
// exception for Vector. It must load, and say only that.
func TestLogstoreWritersExceptionLoads(t *testing.T) {
	p, err := Load(filepath.Join("..", "..", "config", "logstore-writer", "crypto-policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	all := append(append([]Exception{}, p.Exceptions...), p.Expired...)
	if len(all) != 1 || all[0].What != "X25519" || all[0].Link != LinkBrowser {
		t.Fatalf("exceptions: running %v, expired %v", p.Exceptions, p.Expired)
	}
	want := Default()
	want.Source, want.Exceptions, want.Expired = p.Source, p.Exceptions, p.Expired
	if !reflect.DeepEqual(p, want) {
		t.Fatal("logstore-writer's file changes more than its one exception")
	}
}

func TestStrictYAML(t *testing.T) {
	refused(t, head+"colour: blue\n", "colour")
	refused(t, head+"links:\n  strict: {groups: [MLKEM1024], curves: [x]}\n", "curves")
	refused(t, head+"---\nversion: 1\n", "one YAML document")
	refused(t, "version: 2\nprofile: cnsa2\n", "version")
	refused(t, "version: 1\nprofile: fips\n", "profile")
	refused(t, "", "version")
	refused(t, head+"links:\n  backdoor: {tls: [\"1.3\"]}\n", "backdoor")
}

func TestAFileMayTightenNeverLoosen(t *testing.T) {
	// Tighter: fewer groups, an earlier date, a shorter key age.
	p := mustParse(t, head+`links:
  strict: {groups: [SecP384r1MLKEM1024]}
  browser: {groups: [SecP384r1MLKEM1024, MLKEM1024]}
  outbound: {tls: ["1.3"]}
signatures: {accept_mldsa65_until: 2027-01-31}
thresholds:
  key_max_age: {wireguard_psk: 3d}
`)
	if got := p.Links[LinkStrict].Groups; len(got) != 1 || got[0] != "SecP384r1MLKEM1024" {
		t.Fatalf("strict groups %v", got)
	}
	// What the file did not say keeps the default.
	if got := p.Links[LinkStrict].Suites; len(got) != 1 || got[0] != "TLS_AES_256_GCM_SHA384" {
		t.Fatalf("strict suites %v", got)
	}
	if ok, _ := p.Allows(LinkBrowser, "1.3", "X25519MLKEM768", "", ""); ok {
		t.Fatal("the file removed X25519MLKEM768 from browser links and it is still allowed")
	}
	if ok, _ := p.Allows(LinkOutbound, "1.2", "", "", ""); ok {
		t.Fatal("the file removed TLS 1.2 from outbound links and it is still allowed")
	}
	if p.Thresholds.KeyMaxAge["wireguard_psk"] != 3 || p.Thresholds.KeyMaxAge["signing_key"] != 730 {
		t.Fatalf("key ages %v", p.Thresholds.KeyMaxAge)
	}

	// Looser: each attempt is refused, and the error names what was tried.
	for doc, name := range map[string]string{
		"links:\n  strict: {groups: [SecP384r1MLKEM1024, X25519MLKEM768]}\n": "X25519MLKEM768",
		"links:\n  strict: {groups: [X25519]}\n":                             "X25519",
		"links:\n  browser: {groups: [X25519MLKEM768, X25519]}\n":            "X25519",
		"links:\n  browser: {groups: [P-384]}\n":                             "P-384",
		"links:\n  strict: {suites: [TLS_AES_128_GCM_SHA256]}\n":             "TLS_AES_128_GCM_SHA256",
		"links:\n  browser: {suites: [TLS_CHACHA20_POLY1305_SHA256]}\n":      "TLS_CHACHA20_POLY1305_SHA256",
		"links:\n  strict: {tls: [\"1.3\", \"1.2\"]}\n":                      "1.2",
		"links:\n  outbound: {tls: [\"1.3\", \"1.1\"]}\n":                    "1.1",
		"links:\n  strict: {cert: [ECDSA-P256]}\n":                           "ECDSA-P256",
		"links:\n  browser: {cert: [ML-DSA-87]}\n":                           "ML-DSA-87",
		"links:\n  browser: {cert: [RSA-2048]}\n":                            "RSA-2048",
		"links:\n  outbound: {groups: [X25519]}\n":                           "outbound",
		"links:\n  strict: {groups: []}\n":                                   "empty",
		"signatures: {sign: [ML-DSA-65]}\n":                                  "ML-DSA-65",
		"signatures: {verify: [ML-DSA-87, ML-DSA-44]}\n":                     "ML-DSA-44",
		"signatures: {verify: [ML-DSA-65]}\n":                                "ML-DSA-87",
		"signatures: {accept_mldsa65_until: 2028-01-01}\n":                   "2027-12-31",
		"signatures: {accept_mldsa65_until: tomorrow}\n":                     "accept_mldsa65_until",
		"thresholds: {key_max_age: {root_password: 9d}}\n":                   "root_password",
		"thresholds: {key_max_age: {wireguard_psk: 0d}}\n":                   "wireguard_psk",
		"thresholds: {key_max_age: {wireguard_psk: 8}}\n":                    "wireguard_psk",
		"thresholds: {cert_expiring_warn: 3d, cert_expiring_urgent: 7d}\n":   "cert_expiring_urgent",
		"thresholds: {cert_expiring_warn: 9999d}\n":                          "cert_expiring_warn",
	} {
		refused(t, head+doc, name)
	}
}

func TestALooserThresholdIsAllowedAndReported(t *testing.T) {
	// Thresholds are the adopter's (the floor is algorithms): a longer key
	// age loads, and every reader is told.
	p := mustParse(t, head+"thresholds:\n  cert_expiring_warn: 14d\n  key_max_age: {wireguard_psk: 30d}\n")
	if p.Thresholds.KeyMaxAge["wireguard_psk"] != 30 || p.Thresholds.CertExpiringWarn != 14 {
		t.Fatalf("thresholds %+v", p.Thresholds)
	}
	if strings.Join(p.Loosened, "; ") != "cert_expiring_warn 14d (shipped 30d); key_max_age.wireguard_psk 30d (shipped 8d)" {
		t.Fatalf("loosened = %q", p.Loosened)
	}
}

// Parse is Load for a document already in memory: the same defaults under
// it, the same refusals, the same size limit, and the source in the error.
func TestParse(t *testing.T) {
	p, err := Parse([]byte(head+"thresholds: {cert_expiring_urgent: 3d}\n"), "a host's file")
	if err != nil {
		t.Fatal(err)
	}
	if p.Thresholds.CertExpiringUrgent != 3 || p.Thresholds.KeyMaxAge["wireguard_psk"] != 8 || p.Source != "a host's file" {
		t.Fatalf("thresholds %+v from %q: want the document's value over the shipped ones", p.Thresholds, p.Source)
	}
	for doc, want := range map[string]string{
		head + "links: {strict: {groups: [X25519]}}\n": "outside the floor",
		head + "thresholdz: {}\n":                      "thresholdz",
		"":                                             "no policy in the file",
		head + strings.Repeat("# filler\n", maxFileBytes/8): "larger than",
	} {
		if _, err := Parse([]byte(doc), "a host's file"); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "a host's file") {
			t.Errorf("Parse(%.40q) = %v, want an error naming the source and %q", doc, err, want)
		}
	}
}

func TestExceptions(t *testing.T) {
	ok := head + `exceptions:
  - {what: X25519, link: browser, until: 2027-03-01, reason: "Vector 0.43.1 links OpenSSL 3.0"}
  - {what: ECDSA-P256, link: strict, until: 2026-12-01, reason: "old certificates"}
`
	p := mustParse(t, ok)
	if len(p.Exceptions) != 1 || len(p.Expired) != 1 || p.Expired[0].What != "ECDSA-P256" {
		t.Fatalf("active %v, expired %v", p.Exceptions, p.Expired)
	}
	if e, found := p.Exception("X25519", LinkBrowser, testNow); !found || e.Reason == "" {
		t.Fatal("the dated exception is not found")
	}
	if _, found := p.Exception("X25519", LinkStrict, testNow); found {
		t.Fatal("an exception for browser links answers for strict ones")
	}
	if e, found := p.Exception("X25519MLKEM768", LinkBrowser, testNow); found {
		t.Fatalf("the exception for %s answers for another group", e.What)
	}
	if _, found := p.Exception("ECDSA-P256", LinkStrict, testNow); found {
		t.Fatal("an expired exception is honoured")
	}
	// The day after its date an exception is over, whenever the file was read.
	if _, found := p.Exception("X25519", LinkBrowser, time.Date(2027, 3, 2, 0, 0, 1, 0, time.UTC)); found {
		t.Fatal("an exception outlived its date")
	}
	if _, found := p.Exception("X25519", LinkBrowser, time.Date(2027, 3, 1, 23, 59, 0, 0, time.UTC)); !found {
		t.Fatal("an exception ended before its last day was over")
	}
	// An exception never makes Allows say yes: it is a dated allowance the
	// caller reports as such, not a change of the policy.
	if allowed, _ := p.Allows(LinkBrowser, "1.3", "X25519", "", ""); allowed {
		t.Fatal("an exception changed what the policy allows")
	}

	for doc, name := range map[string]string{
		"exceptions:\n  - {what: X25519, link: browser, until: 2027-03-01}\n":                       "reason",
		"exceptions:\n  - {what: X25519, link: browser, reason: r}\n":                               "until",
		"exceptions:\n  - {link: browser, until: 2027-03-01, reason: r}\n":                          "what",
		"exceptions:\n  - {what: X25519, until: 2027-03-01, reason: r}\n":                           "link",
		"exceptions:\n  - {what: X25519, link: everywhere, until: 2027-03-01, reason: r}\n":         "everywhere",
		"exceptions:\n  - {what: X25519, link: browser, until: 2027-06-13, reason: r}\n":            "180 days",
		"exceptions:\n  - {what: X25519, link: browser, until: 2027-12-14, reason: r}\n":            "180 days",
		"exceptions:\n  - {what: X25519, link: browser, until: soon, reason: r}\n":                  "until",
		"exceptions:\n  - {what: \"a b\", link: browser, until: 2027-03-01, reason: r}\n":           "what",
		"exceptions:\n  - {what: X25519, link: browser, until: 2027-03-01, reason: r, owner: me}\n": "owner",
	} {
		refused(t, head+doc, name)
	}
	// Exactly 180 days ahead is the last day allowed.
	mustParse(t, head+"exceptions:\n  - {what: X25519, link: browser, until: 2027-06-12, reason: r}\n")
}

func TestAllows(t *testing.T) {
	p := Default()
	type c struct {
		link, version, group, suite, cert string
		ok                                bool
	}
	for _, tc := range []c{
		{LinkStrict, "1.3", "SecP384r1MLKEM1024", "TLS_AES_256_GCM_SHA384", "ML-DSA-87", true},
		{LinkStrict, "1.3", "MLKEM1024", "TLS_AES_256_GCM_SHA384", "ECDSA-P384", true},
		{LinkStrict, "1.3", "X25519MLKEM768", "TLS_AES_256_GCM_SHA384", "ML-DSA-87", false},
		{LinkStrict, "1.3", "SecP384r1MLKEM1024", "TLS_AES_128_GCM_SHA256", "ML-DSA-87", false},
		{LinkStrict, "1.3", "SecP384r1MLKEM1024", "TLS_AES_256_GCM_SHA384", "ECDSA-P256", false},
		{LinkStrict, "1.2", "", "", "", false},
		{LinkBrowser, "1.3", "X25519MLKEM768", "TLS_AES_256_GCM_SHA384", "ECDSA-P384", true},
		{LinkBrowser, "1.3", "X25519", "TLS_AES_256_GCM_SHA384", "ECDSA-P384", false},
		{LinkBrowser, "1.3", "MLKEM1024", "TLS_AES_256_GCM_SHA384", "ML-DSA-87", false},
		{LinkOutbound, "1.2", "X25519", "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256", "RSA-2048", true},
		{LinkOutbound, "1.1", "", "", "", false},
		{LinkOutbound, "1.0", "", "", "", false},
		{"nowhere", "1.3", "", "", "", false},
		{"nowhere", "", "", "", "", false},
		// What the caller does not know is not judged.
		{LinkStrict, "1.3", "", "", "", true},
		{LinkStrict, "", "MLKEM1024", "", "", true},
	} {
		got, why := p.Allows(tc.link, tc.version, tc.group, tc.suite, tc.cert)
		if got != tc.ok {
			t.Errorf("Allows(%+v) = %v (%s)", tc, got, why)
		}
		if !got && why == "" {
			t.Errorf("Allows(%+v) refuses without saying why", tc)
		}
	}
	if !p.MaySign("ML-DSA-87") || p.MaySign("ML-DSA-65") {
		t.Error("signing: 87 only")
	}
	before := time.Date(2027, 6, 30, 23, 0, 0, 0, time.UTC)
	after := time.Date(2027, 7, 1, 0, 0, 1, 0, time.UTC)
	if !p.MayVerify("ML-DSA-87", after) || !p.MayVerify("ML-DSA-65", before) || p.MayVerify("ML-DSA-65", after) || p.MayVerify("ML-DSA-44", before) {
		t.Error("verifying: 87 always, 65 until its date, 44 never")
	}
}

func TestFromEnv(t *testing.T) {
	dir := t.TempDir()
	// The default path absent: the embedded policy.
	p, err := fromEnv("", filepath.Join(dir, "absent.yaml"))
	if err != nil || p.Source != SourceEmbedded {
		t.Fatalf("default path absent: %+v %v", p, err)
	}
	// A file named on purpose that is not there stops the binary.
	if _, err := fromEnv(filepath.Join(dir, "named.yaml"), filepath.Join(dir, "absent.yaml")); err == nil {
		t.Fatal("UNHEADED_CRYPTO_POLICY names a missing file and the embedded policy was used")
	}
	good := filepath.Join(dir, "good.yaml")
	if err := os.WriteFile(good, []byte(head+"links:\n  strict: {groups: [MLKEM1024]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err = fromEnv(good, "")
	if err != nil || p.Source != good || len(p.Links[LinkStrict].Groups) != 1 {
		t.Fatalf("a named file: %+v %v", p, err)
	}
	// A file that does not load is an error, never the default.
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte(head+"links:\n  strict: {groups: [X25519]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fromEnv("", bad); err == nil || !strings.Contains(err.Error(), "X25519") {
		t.Fatalf("a bad file at the default path: %v", err)
	}
	big := filepath.Join(dir, "big.yaml")
	if err := os.WriteFile(big, append([]byte(head), bytes.Repeat([]byte("# x\n"), 20000)...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(big); err == nil {
		t.Fatal("a file over the size limit loaded")
	}
}

func TestDefaultIsACopy(t *testing.T) {
	a := Default()
	a.Links[LinkStrict] = LinkPolicy{Groups: []string{"X25519"}}
	a.Signatures.Verify[0] = "ML-DSA-44"
	b := Default()
	if b.Links[LinkStrict].Groups[0] != "SecP384r1MLKEM1024" || b.Signatures.Verify[0] != "ML-DSA-87" {
		t.Fatal("a caller's change reached the next Default()")
	}
}

// outsideFloor are names no policy may ever allow on the link beside them.
var outsideFloor = []struct{ link, version, group, suite, cert string }{
	{LinkStrict, "1.2", "", "", ""}, {LinkStrict, "", "X25519MLKEM768", "", ""}, {LinkStrict, "", "X25519", "", ""},
	{LinkStrict, "", "", "TLS_AES_128_GCM_SHA256", ""}, {LinkStrict, "", "", "", "ECDSA-P256"}, {LinkStrict, "", "", "", "RSA-2048"},
	{LinkBrowser, "1.2", "", "", ""}, {LinkBrowser, "", "X25519", "", ""}, {LinkBrowser, "", "P-256", "", ""},
	{LinkBrowser, "", "", "TLS_AES_128_GCM_SHA256", ""}, {LinkBrowser, "", "", "", "ECDSA-P256"}, {LinkBrowser, "", "", "", "ML-DSA-87"},
	{LinkOutbound, "1.1", "", "", ""}, {LinkOutbound, "1.0", "", "", ""},
}

func checkWithinFloor(t *testing.T, p *Policy) {
	t.Helper()
	for _, o := range outsideFloor {
		if ok, _ := p.Allows(o.link, o.version, o.group, o.suite, o.cert); ok {
			t.Fatalf("a loaded policy allows %+v", o)
		}
	}
	if p.MaySign("ML-DSA-65") || p.MaySign("ML-DSA-44") || p.MayVerify("ML-DSA-44", testNow) {
		t.Fatal("a loaded policy signs below ML-DSA-87 or verifies ML-DSA-44")
	}
	if p.MayVerify("ML-DSA-65", time.Date(2028, 1, 1, 0, 0, 1, 0, time.UTC)) {
		t.Fatal("a loaded policy verifies ML-DSA-65 in 2028")
	}
	for _, e := range p.Exceptions {
		if e.Until.Time().After(testNow.AddDate(0, 0, 181)) {
			t.Fatalf("an exception runs to %s", e.Until)
		}
	}
}

func TestDefaultIsWithinFloor(t *testing.T) { checkWithinFloor(t, Default()) }

func FuzzPolicy(f *testing.F) {
	f.Add(embedded)
	f.Add([]byte(head + "links:\n  strict: {groups: [X25519]}\n"))
	f.Add([]byte(head + "exceptions:\n  - {what: X25519, link: browser, until: 2027-03-01, reason: r}\n"))
	f.Add([]byte(head + "signatures: {sign: [ML-DSA-87], verify: [ML-DSA-87], accept_mldsa65_until: 2026-12-31}\n"))
	f.Add([]byte(head + "thresholds: {cert_expiring_warn: 60d, cert_expiring_urgent: 10d, key_max_age: {signing_key: 100d}}\n"))
	f.Add([]byte("version: 1\nprofile: cnsa2\nlinks: {strict: {tls: [\"1.3\"], groups: &a [MLKEM1024], suites: [TLS_AES_256_GCM_SHA384]}, browser: {groups: *a}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := parse(data, "fuzz", testNow)
		if err != nil {
			return
		}
		checkWithinFloor(t, p)
	})
}

// The exceptions a rollout of ADR-159 needs, as the plan's Step 185 and the
// wiki write them: they load, and each is found under the name a reader asks
// for.
func TestTheRolloutsExceptionsLoad(t *testing.T) {
	now := time.Now().UTC()
	day := func(n int) string { return now.AddDate(0, 0, n).Format("2006-01-02") }
	path := filepath.Join(t.TempDir(), "crypto-policy.yaml")
	text := "version: 1\nprofile: cnsa2\nexceptions:\n" +
		"  - {what: TLS_AES_128_GCM_SHA256, link: strict, until: " + day(7) + ", reason: \"rollout, servers before clients\"}\n" +
		"  - {what: ECDSA-P256, link: strict, until: " + day(90) + ", reason: \"certificates reissued at the sitting\"}\n" +
		"  - {what: ECDSA-P256, link: browser, until: " + day(90) + ", reason: \"certificates reissued at the sitting\"}\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range [][2]string{{"TLS_AES_128_GCM_SHA256", "strict"}, {"ECDSA-P256", "strict"}, {"ECDSA-P256", "browser"}} {
		if _, ok := p.Exception(e[0], e[1], now); !ok {
			t.Errorf("no running exception for %v", e)
		}
	}
}

// On a host with a policy file of its own (west, since 2026-12-15) tests run
// under the shipped policy all the same.
func TestAHostsFileIsNotReadInTests(t *testing.T) {
	t.Setenv(EnvPath, "")
	p, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != SourceEmbedded {
		t.Errorf("the policy of this test came from %s", p.Source)
	}
}

func TestParseDays(t *testing.T) {
	for v, want := range map[string]Days{"1d": 1, "30d": 30, "3650d": maxDays} {
		if d, err := parseDays("k", v); err != nil || d != want {
			t.Errorf("%q = %d, %v", v, d, err)
		}
	}
	for _, v := range []string{"", "d", "30", "0d", "-1d", "3651d", "030d", "+30d", "1.5d", "30 d", "30D"} {
		if d, err := parseDays("k", v); err == nil {
			t.Errorf("%q taken as %s", v, d)
		}
	}
}
