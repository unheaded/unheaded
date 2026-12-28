// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package privacy

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The addresses here are documentation ranges (RFC 3849, RFC 5737) and made-up
// locally administered MACs.
func TestRedactAddresses(t *testing.T) {
	const v4, v6, mac = "[REDACTED:ipv4#1]", "[REDACTED:ipv6#1]", "[REDACTED:mac#1]"
	for in, want := range map[string]string{
		// An IPv4 address inside an IPv6 one.
		"from ::ffff:192.0.2.17 ok":     "from " + v4 + " ok",
		"::FFFF:192.0.2.17":             v4,
		"::ffff:c000:0211":              v4,
		"0:0:0:0:0:ffff:192.0.2.17":     v4,
		"[::ffff:192.0.2.17]:443":       "[" + v4 + "]:443",
		"::ffff:192.0.2.17:443":         v4 + ":443",
		"::ffff:192.0.2.17.443 >":       v4 + ".443 >",
		"::ffff:192.0.2.17%eth0 up":     v4 + " up",
		"64:ff9b::192.0.2.17.":          v6 + ".",
		"::192.0.2.17":                  v6,
		"64:ff9b:1:2:3:4:192.0.2.17/96": v6 + "/96",
		"client:::ffff:192.0.2.17,":     "client:" + v4 + ",",
		// Zones, brackets, ports, text in front.
		"fe80::1%eth0":                  v6,
		"fe80::1%enx020000000001 x":     v6 + " x",
		"http://[fe80::1%25br-lan]:80/": "http://[" + v6 + "]:80/",
		"by fe80::1%eth0.":              "by " + v6 + ".",
		"[2001:db8::5]:443":             "[" + v6 + "]:443",
		"client:2001:db8::5":            "client:" + v6,
		"peer...2001:db8::5":            "peer..." + v6,
		"2001:db8:0:0:0:0:0:5:443":      v6 + ":443",
		"2001:db8:11:22:33:44:55:66":    v6,
		"addr_2001:db8::5_x":            "addr_" + v6 + "_x",
		"192.0.2.17:2001:db8::5":        v4 + ":" + v6,
		"ip_192.0.2.17 192.0.2.17:80":   "ip_" + v4 + " " + v4 + ":80",
		"192.0.2.17.":                   v4 + ".",
		// An escape, or a word, right in front.
		`{"m":"a\n192.0.2.17"}`:                                            `{"m":"a\n` + v4 + `"}`,
		`\t192.0.2.17\r192.0.2.17\\n192.0.2.17`:                            `\t` + v4 + `\r` + v4 + `\\n` + v4,
		`\v192.0.2.17 \x20192.0.2.17`:                                      `\v` + v4 + ` \x20` + v4,
		`\u003c192.0.2.17\u003e`:                                           `\u003c` + v4 + `\u003e`,
		`\u0020192.0.2.17 \u002010.0.0.1`:                                  `\u0020` + v4 + ` \u0020[REDACTED:ipv4#2]`,
		"ip=%20192.0.2.17&a%3A192.0.2.17":                                  "ip=%20" + v4 + "&a%3A" + v4,
		"ip192.0.2.17 srv192.0.2.17":                                       "ip" + v4 + " srv" + v4,
		"eth0192.0.2.17 port80192.0.2.17":                                  "eth0" + v4 + " port80" + v4,
		`\n2001:db8::5 \u003c2001:db8::5`:                                  `\n` + v6 + ` \u003c` + v6,
		`%5B2001:db8::5 eth02001:db8::5`:                                   `%5B` + v6 + ` eth0` + v6,
		`\n02:00:00:ab:cd:01 mac02:00:00:ab:cd:01 \u002002:00:00:ab:cd:01`: `\n` + mac + ` mac` + mac + ` \u0020` + mac,
		// Other spellings of an IPv4 address, and more numbers around it.
		"192.0.2.017 192.000.002.017":       v4 + " " + v4,
		"::ffff:192.0.2.017 x":              v4 + " x",
		"::ffff:192.0.02.17 x":              v6 + " x",
		"ip-192-0-2-17.ec2 ip_192_0_2_17":   "ip-" + v4 + ".ec2 ip_" + v4,
		"192-0-2-17.example ec2-192-0-2-17": v4 + ".example ec2-" + v4,
		"1.192.0.2.17 to":                   v4 + " to",
		"1.1.192.0.2.17.443":                v4 + ".443",
		"1-192-0-2-17":                      v4,
		// A MAC behind a word, and before one.
		"mac02-00-00-ab-cd-01 nic02-00-00-ab-cd-01":         "mac" + mac + " nic" + mac,
		"cafe02-00-00-ab-cd-01 eth002.00.00.ab.cd.01":       "cafe" + mac + " eth0" + mac,
		"mac0200.00ab.cd01 face0200.00ab.cd01":              "mac" + mac + " face" + mac,
		"nic0200-00ab-cd01 mac020000-abcd01":                "nic" + mac + " mac" + mac,
		`\u002002-00-00-ab-cd-01 %3A0200-00ab-cd01`:         `\u0020` + mac + ` %3A` + mac,
		"02_00_00_ab_cd_01 dev_02_00_00_ab_cd_01":           mac + " dev_" + mac,
		"wlx020000abcd01: ENX020000abcd01 -wwx020000abcd01": mac + ": " + mac + " -" + mac,
		"02-00-00-ab-cd-01dropped 02:00:00:ab:cd:01down":    mac + "dropped " + mac + "down",
		"0200.00ab.cd01down":                                mac + "down",
		// MACs in every common spelling.
		"02:00:00:aB:cd:01":                mac,
		"02-00-00-AB-CD-01.":               mac + ".",
		"02.00.00.ab.cd.01":                mac,
		"2:0:0:ab:cd:1":                    mac,
		"0200.00ab.cd01":                   mac,
		"0200-00ab-cd01":                   mac,
		"020000-abcd01":                    mac,
		"enx020000abcd01: up":              mac + ": up",
		"02:00:00:ab:cd:01: dropped":       mac + ": dropped",
		"02:00:00:ab:cd:01:443":            mac + ":443",
		"port-02-00-00-ab-cd-01-x":         "port-" + mac + "-x",
		"dev_02:00:00:ab:cd:01":            "dev_" + mac,
		"02-00-00-ff-fe-ab-cd-01":          mac,
		"02:00:00:ff:fe:ab:cd:01":          v6,
		"02:00:00:ab:cd:01 0200.00ab.cd01": mac + " " + mac,
	} {
		if got := redactAddresses(in, newTagger()); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestRedactAddresses_LeavesTheRest(t *testing.T) {
	for _, in := range []string{
		"", ":", "::x"[2:], "10:20:30", "2026-12-28T10:20:30Z", "2026-12-28", "v1.2.3.4", "V10.1.2.3", `a\nv1.2.3.4`, "-v1.2.3.4", "1.2.3", "20261.2.3.4",
		"2026-12-28-10-20-30", "2026_12_28_10_20", "x-12-28-2026-1", "020000abcd01", "123e4567-e89b-12d3", "br-020000abcd01", "300.1.1.1",
		"123e4567-e89b-12d3-a456-426614174000", "f31e299c2 deadbeef", "sha256:0011223344556677",
		"key: value: other", "4111-1111-1111-1111", "a.b.c.d", "é:é:é",
	} {
		if got := redactAddresses(in, newTagger()); got != in {
			t.Errorf("%q became %q", in, got)
		}
	}
}

// A long run must not be read again from each of its places: four times the
// text is four times the work. The work is counted, not timed.
func TestRedactAddresses_LongRun(t *testing.T) {
	cost := func(in string) int {
		w := &work{}
		if got := w.redact(in, newTagger()); strings.Contains(got, "1:1:1:1:1:1:1:1") {
			t.Errorf("an address survived in %.40q", in)
		}
		return w.steps
	}
	if got := redactAddresses(strings.Repeat("1:", 100)+"1::1", newTagger()); got != "[REDACTED:mac#1][REDACTED:ipv6#1]" {
		t.Errorf("a run is not taken as a whole: %q", got)
	}
	const n = 2_000
	for _, end := range []string{"", "1::", "::1", ":::", "12345", "-", "%3A1", "3A", "#58;"} {
		for _, unit := range []string{"1:", "11:", "11-", "11.", "11_", "1111.", "1111-", "111111-", "x1-", "1-", "1.", "1::", "fe80::1 ", "11",
			"1%3A", "1%253A", "%25", "25", "%", "%3A", `1\u003a`, `\\`, `1\\x3a`, "1&#58;", "&amp;", "&", "&#0", "02%2D", "1[.]", "11[:]", "[."} {
			short, long := cost(strings.Repeat(unit, n)+end), cost(strings.Repeat(unit, 4*n)+end)
			if long > 5*short+100 {
				t.Errorf("%q and %q: %d steps, and %d for four times the text", unit, end, short, long)
			}
		}
	}
}

// An escape inside an address is read as its character, and all of it goes.
func TestRedactAddresses_EscapedInside(t *testing.T) {
	const v4, v6, mac = "[REDACTED:ipv4#1]", "[REDACTED:ipv6#1]", "[REDACTED:mac#1]"
	for in, want := range map[string]string{
		"q=2001%3Adb8%3A%3a5&x=%41%3A":       "q=" + v6 + "&x=%41%3A",
		"2001%253Adb8%25253a%3A5 a%253Ab":    v6 + " a%253Ab",
		"192%2E0%2e2%2E17%20ok":              v4 + "%20ok",
		"02%3A00%3A00%3Aab%3Acd%3A01":        mac,
		"02%2D00%2D00%2Dab%2Dcd%2D01":        mac,
		"0200%2E00ab%2Ecd01":                 mac,
		"%5B2001%3Adb8%3A%3A5%5D%3A443":      "%5B" + v6 + "%5D%3A443",
		"%5Bfe80%3A%3A1%25eth0%5D%3A443":     "%5B" + v6 + "%5D%3A443",
		"%5Bfe80%3A%3A1%2525eth0%5D":         "%5B" + v6 + "%5D",
		"[fe80::1%25eth0%5D":                 "[" + v6 + "%5D",
		"%3A%3Affff%3A192%2E0%2E2%2E17":      v4,
		`"2001\u003adb8\u003A\u003a5\u0022`:  `"` + v6 + `\u0022`,
		`192\u002e0\u002E2.17 \u003c`:        v4 + ` \u003c`,
		`02\x3a00\x3A00\x3aab\x3acd\x3a01\n`: mac + `\n`,
		`192\\u002e0\\x2e2.17\\n`:            v4 + `\\n`,
		"2001&#58;db8&#x3a;&#X3A;5&#59;":     v6 + "&#59;",
		"192&#46;0&#046;2&period;17&lt;":     v4 + "&lt;",
		"2001&colon;db8&amp;#58;:5 &amp;":    v6 + " &amp;",
		"2001&#58&#59;db8::5":                v6,
		"::ffff:192.0.2%2E17":                v4,
		"fe80::1%5D%3A443":                   v6 + "%5D%3A443",
		"fe80::1%25eth0 x":                   v6 + " x",
		// The same address has the same placeholder in either spelling.
		"192.0.2.17 192%2E0%2E2%2E17": v4 + " " + v4,
		// What reads as an escape may be a piece of the text.
		"load 50%10.0.0.1":                         "load 50%[REDACTED:ipv4#1]",
		"%2E192.0.2.17%2E":                         "%2E" + v4 + "%2E",
		"fe80::1%eth0 x%3A":                        v6 + " x%3A",
		"192.0.2.17%2E5 a":                         v4 + " a",
		"[2001:db8::5]%3A443":                      "[" + v6 + "]%3A443",
		"v1%2E2%2E3%2E4":                           "v1%2E2%2E3%2E4",
		"100%, a\\b &#58; &;%":                     "100%, a\\b &#58; &;%",
		"%zz%3 \\u00 \\x3 &#; &#999999; &#x; &#58": "%zz%3 \\u00 \\x3 &#; &#999999; &#x; &#58",
		"\xff%3A\xc3é%2E":                          "\xff%3A\xc3é%2E",
	} {
		if got := redactAddresses(in, newTagger()); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestRedactAddresses_Defanged(t *testing.T) {
	const v4, v6 = "[REDACTED:ipv4#1]", "[REDACTED:ipv6#1]"
	for in, want := range map[string]string{
		"192[.]0[.]2[.]17 seen":          v4 + " seen",
		"hxxp://192[.]0[.]2[.]17[:]80/a": "hxxp://" + v4 + "[:]80/a",
		"hxxps[:]//192.0.2[.]17/":        "hxxps[:]//" + v4 + "/",
		"192%5B.%5D0[%2E]2.17":           v4,
		"2001[:]db8[:][:]5":              v6,
		"a[.]b x[.] [:] list[:]":         "a[.]b x[.] [:] list[:]",
	} {
		if got := redactAddresses(in, newTagger()); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
}

// The wiki names what is not removed. Each example there must be true.
func TestRedactAddresses_WikiSaysWhatStays(t *testing.T) {
	page, err := os.ReadFile("../../../wiki/Zhen-Privacy-Tiers.md")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(page), "These reach Claude at T1 as they are:")
	list, _, ok := strings.Cut(list, "In part only:")
	if !ok {
		t.Fatal("the wiki has no list of what stays")
	}
	examples := regexp.MustCompile("`[^`]+`").FindAllString(list, -1)
	if len(examples) < 20 {
		t.Errorf("%d examples", len(examples))
	}
	for _, e := range examples {
		// enx020000abcd01 is there as the one that goes.
		if got := redactAddresses(e, newTagger()); (got != e) != (e == "`enx020000abcd01`") {
			t.Errorf("the wiki has %s, and it becomes %s", e, got)
		}
	}
	for in, want := range map[string]string{
		"%31%39%32.0.2.17": "%31%39%[REDACTED:ipv4#1]", "fe80::1%12": "[REDACTED:ipv6#1]%12", "1.2.3.4": "[REDACTED:ipv4#1]",
	} {
		if got := redactAddresses(in, newTagger()); got != want || !strings.Contains(string(page), "`"+in) {
			t.Errorf("%s becomes %s, or is not in the wiki", in, got)
		}
	}
}

// spellings are the ways the character c is written inside an address.
func spellings(c byte) []string {
	return []string{
		string(c), fmt.Sprintf("%%%02X", c), fmt.Sprintf("%%%02x", c), fmt.Sprintf("%%25%02X", c), fmt.Sprintf("%%2525%02x", c),
		fmt.Sprintf(`\u%04x`, c), fmt.Sprintf(`\u%04X`, c), fmt.Sprintf(`\x%02x`, c), fmt.Sprintf(`\\u%04x`, c),
		fmt.Sprintf("&#%d;", c), fmt.Sprintf("&#x%x;", c), fmt.Sprintf("&amp;#%d;", c),
		strings.NewReplacer("[-]", "-", "[%]", "%").Replace("[" + string(c) + "]"),
	}
}

func FuzzRedactAddresses(f *testing.F) {
	f.Add("a", "b")
	f.Add("1", ":80")
	f.Add("[", "]:443")
	f.Add("x.", ".1")
	f.Fuzz(func(t *testing.T, before, after string) {
		for _, esc := range []string{`\n`, `\u0020`, "%3A", "ip"} {
			if got := redactAddresses(before+esc+"192.0.2.217 "+after, newTagger()); strings.Contains(got, "0.2.217 ") {
				t.Fatalf("an address survived %s: %q", esc, got)
			}
		}
		for _, addr := range []string{"192.0.2.217", "2001:db8::217", "fe80::217%eth0", "02:00:00:ab:cd:01", "02-00-00-ab-cd-01", "0200.00ab.cd01"} {
			for n := range spellings(':') {
				var in strings.Builder
				for i := range len(addr) {
					if isAlnum(addr[i]) {
						in.WriteByte(addr[i])
					} else {
						in.WriteString(spellings(addr[i])[(n+i*len(before))%len(spellings(':'))])
					}
				}
				text := before + " " + in.String() + " " + after
				got := redactAddresses(text, newTagger())
				if strings.Contains(got, in.String()) || !changesOnlySpans(text, got) {
					t.Fatalf("%q became %q", text, got)
				}
			}
		}
		if text := before + after; !changesOnlySpans(text, redactAddresses(text, newTagger())) {
			t.Fatalf("%q was changed outside an address", text)
		}
		got := redactAddresses(before+" ::ffff:192.0.2.217 02-00-00-ab-cd-01 nic02-00-00-ab-cd-01 mac0200.00ab.cd01 ip-192-0-2-217 "+after, newTagger())
		if strings.Contains(got, "192.0.2.217 ") || strings.Contains(got, "ab-cd-01 ") || strings.Contains(got, "ab.cd01 ") || strings.Contains(got, "2-217 ") {
			t.Fatalf("an address survived: %q", got)
		}
	})
}

var addressTag = regexp.MustCompile(`\[REDACTED:(?:mac|ipv4|ipv6)#\d+\]`)

// changesOnlySpans reports whether got is text with pieces taken out for tags
// and nothing else changed.
func changesOnlySpans(text, got string) bool {
	if addressTag.MatchString(text) {
		return true // it cannot be told which tags are new
	}
	kept := addressTag.Split(got, -1)
	if len(kept) == 1 {
		return got == text
	}
	rest, ok := strings.CutPrefix(text, kept[0])
	if !ok || !strings.HasSuffix(rest, kept[len(kept)-1]) {
		return false
	}
	rest = strings.TrimSuffix(rest, kept[len(kept)-1])
	for _, piece := range kept[1 : len(kept)-1] {
		i := strings.Index(rest[min(1, len(rest)):], piece)
		if i < 0 {
			return false
		}
		rest = rest[min(1, len(rest))+i+len(piece):]
	}
	return rest != ""
}

func TestRedact_OpsTierTakesEveryAddressForm(t *testing.T) {
	r := scannerSaying(t, "[]")
	got, _, err := r.Redact(context.Background(), "::ffff:192.0.2.17 02-00-00-ab-cd-01 fe80::1%enx020000abcd01", TierOps)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"0.2.17", "ab-cd", "abcd"} {
		if strings.Contains(got, leak) {
			t.Errorf("%q survived: %s", leak, got)
		}
	}
}
