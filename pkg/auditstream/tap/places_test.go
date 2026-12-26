// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"slices"
	"strings"
	"testing"
)

// secondList is what the second review wrote before it read the table: @ stands
// for the secret, @@ for the secret before an @, | is between two words.
func secondList(t *testing.T, s string) (out [][]string) {
	t.Helper()
	b, err := os.ReadFile("testdata/second-list.txt")
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		if strings.HasPrefix(l, "#") {
			continue
		}
		l = strings.NewReplacer("bob@db1|", "bob@db1|", "@@", s+"@", "@", s, " | ", " \x00 ").Replace(l)
		args := strings.Split(l, "|")
		for i := range args {
			args[i] = strings.ReplaceAll(args[i], "\x00", "|")
		}
		out = append(out, args)
	}
	return out
}

// Secrets that look like something harmless. What is left is where nothing says
// that a word is a secret: the name of a file, a user, a program.
func TestPlaces_SecondList(t *testing.T) {
	for s, most := range map[string]int{secret: 1, "Summer2026!": 0, weak: 9, "blue-fish-42": 9, "9f3a61c07be2": 9, "483920": 9, "blue.fish.tank": 8, "k3/Lw9+x": 8} {
		for road, blank := range map[string]func([]string) string{"exec": byExec, "sudo in the journal": bySudo, "sudo in auditd": byAuditdsSudo} {
			cases := secondList(t, s)
			if len(cases) != 106 {
				t.Fatalf("%d lines", len(cases))
			}
			m := misses(cases, s, blank)
			t.Logf("%s, %s: %d of %d", road, s, len(m), len(cases))
			if len(m) > most {
				for _, a := range m {
					t.Errorf("%s: %q becomes %q", road, a, blank(slices.Clone(a)))
				}
			}
		}
	}
}

// Where a password belongs, nothing is shown, whatever it looks like.
func TestPlaces_OfASecret(t *testing.T) {
	for _, s := range []string{"4839", "7", "483920", "blue.fish.tank", "k3/Lw9+x", "/etc/passwd", "a.go", "10.0.0.1", "x.service", "exec", "root", "2026-12-26"} {
		for _, c := range [][]string{
			{"mytool", "--password", s}, {"mytool", "--password=" + s}, {"mytool", "--token", s}, {"mytool", "--api-secret", s}, {"mytool", "--key", s}, {"mytool", "-p", s}, {"mytool", "-p" + s},
			{"curl", "--key", s}, {"docker", "login", "-u", "bob", "-p", s, "reg"}, {"docker", "login", "-p" + s}, {"docker", "login", "--name", s}, {"docker", "login", "--name=" + s}, {"docker", "login", s},
			{"vault", "login", s}, {"vault", "login", "-method", "x", s}, {"openssl", "passwd", "-6", s}, {"nmcli", "dev", "wifi", "connect", "home", "password", s},
			{"wg", "set", "wg0", "preshared-key", s}, {"aws", "configure", "set", "aws_secret_access_key", s}, {"setpassword", "bob", s}, {"/opt/set-token", s},
			{"mysql", "-p" + s, "shop"}, {"echo", s}, {"printf", "%s", s}, {"bash", "-c", "echo " + s + " | sudo -S reboot"},
			{"git", "-c", "core.token=" + s, "log"}, {"mytool", "x", "--no-such-switch", "--password-stdin", s}, {"mytool", "--no-such-switch", "-p", s},
			{"pg_dump", "--dbname=postgres://bob:" + s + "@db1/shop"},
		} {
			got := Args(slices.Clone(c))
			for i, w := range got {
				if w != c[i] && !strings.Contains(w, " bytes: ") {
					t.Errorf("%q is written as %q", c, got)
				}
			}
			last := c[len(c)-1]
			if c[0] == "docker" && last == "reg" {
				last, got = s, got[:len(got)-1]
			}
			if c[0] == "mysql" || strings.HasPrefix(last, "core.token") || last == "log" {
				if strings.Contains(strings.Join(got, "\x00"), s+"\x00") {
					t.Errorf("%q is written as %q", c, got)
				}
				continue
			}
			if got[len(got)-1] == last {
				t.Errorf("%q is written as %q", c, got)
			}
		}
	}
	// The author's file cannot open such a place, only name one more.
	defer UseBuiltin()
	if err := UseTable([]byte(`{"env": ["MY_TOKEN"], "programs": {"mytool": {"words": ["7"], "values": ["--password", "--door"], "shown": ["--token"], "switches": ["--secret"], "secret": ["--door", "door"], "hosts": true, "numbers": true, "settings": "my."}, "echo": {"words": ["7"]}, "git": {"secret": ["door"]}}}`)); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][]string{{"mytool", "--password", "7"}, {"mytool", "--token", "7"}, {"mytool", "--secret", "7"}, {"mytool", "--door", "7"}, {"mytool", "door", "7"}, {"git", "door", "7"}, {"echo", "7"}, {"MY_TOKEN=7", "7"}} {
		if got := Args(slices.Clone(c)); got[len(got)-1] == "7" && c[0] != "MY_TOKEN=7" || got[0] == "MY_TOKEN=7" {
			t.Errorf("%q is written as %q", c, got)
		}
	}
	if got := Args([]string{"mytool", "483920", "blue.fish.tank", "7"}); !slices.Equal(got, []string{"mytool", "483920", "blue.fish.tank", "7"}) {
		t.Errorf("a place the table trusts: %q", got)
	}
}

// Long numbers, dotted names and paths that begin nowhere, where nobody vouches
// for them.
func TestPlaces_Shapes(t *testing.T) {
	for w, shown := range map[string]bool{
		"4839": true, "48392": false, "483920": false, "-483920": false, "48-39-20": false, "4839,2012": true, "4839,2012p": true, "4839-2012": false, "2026-12-26": true, "12:30:55": true, "1.27.5": true, "1.234.567": false,
		"blue.fish.tank": false, "example.org": false, "example.org:443": false, "localhost:8080": true, "localhost": true, "https://example.org/": true, "https://example.org:19160/": true, "10.10.20.252": true, "x.service": true, "a.go": true,
		"k3/Lw9+x": false, "k3/Lw9x": false, "AB/CD3": false, "Ab/cd": false, "Ab/cd.tank": false, "pkg/tap": true, "docs/ADR-167-x.md": true, "wiki/Audit-Stream.md": true, "a+b/c.md": false, "./K3/lw9+x": true, "../Ab": true, "~/Ab": true,
		"/Lw9/xk3": false, "//Lw9/x": false, "/usr/lib/libstdc++.so.6": true, "/home/x/Ab1": true, "/x/y": true, "/": true, "/etc": true, "s/old/new/": false, "y/ab/cd/": false,
		"/usr/x:/K3/x": true, "/K3/x:/usr/x": false, "$HOME/Ab1/c": true,
	} {
		if got := Args([]string{"mytool", w}); (got[1] == w) != shown {
			t.Errorf("%q is written as %q", w, got[1])
		}
	}
	for _, c := range [][]string{{"kill", "483920"}, {"sed", "-n", "12000,12100p", "a.go"}, {"ping", "blue.fish.tank"}, {"docker", "run", "-p", "20110:20110", "/x"}, {"curl", "https://example.org/"}, {"mytool", "--port", "20110"},
		{"ls", "token", "docs/a.md"}, {"export", "TOKEN", "PATH"}, {"docker", "ps", "a1b2c3d4e5f6"}, {"echo", "$HOME"}, {"nmcli", "password", "$PW"}, {"psql", "--no-password", "-h", "/x"}, {"env", "GOFLAGS=/x", "ls"}} {
		got := Args(slices.Clone(c))
		if got[len(got)-1] != c[len(c)-1] {
			t.Errorf("%q is written as %q", c, got)
		}
	}
	if got := Script("ls > 483920"); strings.Contains(got, "483920") {
		t.Errorf("a file of a long number: %q", got)
	}
	if got := Args([]string{"docker", "ps", "4839201"}); got[2] == "4839201" {
		t.Error("a long number is no container")
	}
}

// What openssl rand -base64 prints hardly ever looks like a path.
func TestPlaces_Random(t *testing.T) {
	n, share := 20000, 1
	if raceDetector { // ten times slower, and nothing here runs beside anything
		n, share = 4000, 5
	}
	for size, most := range map[int]int{6: 120, 12: 20, 24: 20, 30: 20} {
		most = most/share + 5*(share-1)/2 // a small sample scatters more
		place, bare := 0, 0
		for range n {
			b := make([]byte, size)
			_, _ = rand.Read(b)
			s := base64.StdEncoding.EncodeToString(b)
			if strings.Contains(byExec([]string{"/opt/door", s}), s) {
				bare++
			}
			for _, c := range [][]string{{"vault", "login", s}, {"x", "--token", s}, {"x", "password", s}, {"x", "-p" + s}} {
				if strings.Contains(byExec(c), s) {
					place++
				}
			}
		}
		t.Logf("%d bytes: %.2f %% of a word nothing says anything of", size, 100*float64(bare)/float64(n))
		if place > 0 || bare > most {
			t.Errorf("%d bytes: %d and %d of %d", size, place, bare, n)
		}
	}
}
