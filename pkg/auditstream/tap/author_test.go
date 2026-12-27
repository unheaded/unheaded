// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Whatever the author's table says of a program, a place of a password in the
// built-in rules stays shut.
func TestAuthor_OpensNoPlace(t *testing.T) {
	defer UseBuiltin()
	zero := 0
	one := 1
	lines := []string{
		"docker login -u bob -p @", "docker login -p@", "docker login @", "docker login --name @", "docker login --name=@", "docker login -c @", "docker login -x @", "docker login x=@",
		"vault login @", "vault login -c @", "openssl passwd @", "nmcli dev wifi connect home password @", "foo --password @", "foo --password=@", "foo password @", "foo login @", "foo password=@", "foo -x password=@",
		"mysql -p@", "mysql -p @", "passwd @", "setpassword bob @", "setpassword --name @", "echo @", "foo --set token=@", "foo TOKEN=@", "TOKEN=@ foo", "wg set wg0 preshared-key @", "foo x passwd @", "gpg --list-secret-keys @",
	}
	programs := []string{"docker", "vault", "openssl", "nmcli", "foo", "mysql", "passwd", "setpassword", "echo", "wg", "gpg", "login", "password", "*"}
	words := []string{"login", "passwd", "password", "bob", "home", "token", "TOKEN", "preshared-key", "x"}
	options := []string{"--password", "-p", "--name", "-c", "-x", "--set", "-u", "login", "password", "passwd"}
	alone := []Program{
		{Names: "all"}, {Names: "first"}, {Files: true}, {Runs: &zero}, {Runs: &one}, {Carries: true}, {Shell: true}, {Remote: true}, {Script: "-c --password -x"}, {Hex: true, Numbers: true, Hosts: true},
		{Words: words}, {Words: options}, {Switches: options}, {Values: options}, {Shown: options}, {Letters: "pcxu0123456789swordfih"}, {Pairs: true, Words: words}, {SetFlag: "--set", Settings: "t p"},
	}
	// The hash of a hidden word is random: now and then one holds "4711".
	hash := regexp.MustCompile(`bytes: [0-9a-f]{32}\]`)
	holds := func(got, secret string) bool { return strings.Contains(hash.ReplaceAllString(got, "]"), secret) }
	try := func(p Program) {
		t.Helper()
		table := Table{Env: words, Programs: map[string]*Program{}}
		for _, n := range programs {
			table.Programs[n] = &p
		}
		b, err := json.Marshal(table)
		if err != nil {
			t.Fatal(err)
		}
		if err := UseTable(b); err != nil {
			t.Fatal(err)
		}
		for _, l := range lines {
			for _, s := range []string{"4711", "swordfish"} {
				args := strings.Fields(strings.ReplaceAll(l, "@", s))
				if got := Args(args); holds(strings.Join(got, " "), s) {
					one, _ := json.Marshal(p)
					t.Errorf("with %s: %q", one, got)
				}
				if got := Line(strings.Join(args, " ")); holds(got, s) {
					one, _ := json.Marshal(p)
					t.Errorf("with %s, in one line: %q", one, got)
				}
			}
		}
	}
	try(Program{})
	for _, p := range alone {
		try(p)
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 100 {
		if t.Failed() {
			return
		}
		var p Program
		for _, q := range alone {
			if r.IntN(3) > 0 {
				continue
			}
			p.Words, p.Switches, p.Values, p.Shown = append(p.Words, q.Words...), append(p.Switches, q.Switches...), append(p.Values, q.Values...), append(p.Shown, q.Shown...)
			p.Letters += q.Letters
			p.Names += q.Names
			if p.Names == "allfirst" {
				p.Names = "all"
			}
			p.Script += q.Script
			p.SetFlag += q.SetFlag
			p.Settings += q.Settings
			if q.Runs != nil {
				p.Runs = q.Runs
			}
			p.Files, p.Carries, p.Shell, p.Remote = p.Files || q.Files, p.Carries || q.Carries, p.Shell || q.Shell, p.Remote || q.Remote
			p.Hex, p.Numbers, p.Hosts, p.Pairs = p.Hex || q.Hex, p.Numbers || q.Numbers, p.Hosts || q.Hosts, p.Pairs || q.Pairs
		}
		try(p)
	}
}

// A word the author calls secret is one, though the program runs others.
func TestAuthor_SecretWord(t *testing.T) {
	defer UseBuiltin()
	for _, how := range []string{`"runs": 0`, `"runs": 1`, `"carries": true`, `"remote": true`, `"names": "all"`, `"files": true`} {
		if err := UseTable([]byte(`{"programs": {"foo": {"secret": ["door"], ` + how + `}, "door": {"names": "all"}}}`)); err != nil {
			t.Fatal(err)
		}
		lines := []string{"foo door swordfish", "foo door 4711"}
		if strings.Contains(how, "carries") {
			lines = append(lines, "foo x door swordfish")
		}
		for _, l := range lines {
			got := Args(strings.Fields(l))
			if w := got[len(got)-1]; strings.HasSuffix(l, w) {
				t.Errorf("%s: %q", how, got)
			}
		}
	}
}

// Elsewhere it opens what it names.
func TestAuthor_Opens(t *testing.T) {
	defer UseBuiltin()
	if err := UseTable([]byte(`{"programs": {"foo": {"names": "all"}, "bar": {"runs": 0}, "baz": {"files": true}, "docker": {"names": "all"}, "ssh-keygen": {"words": ["swordfish"]}}}`)); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"foo swordfish bob", "bar ls /x", "bar docker exec x ls", "docker swordfish", "ssh-keygen swordfish"} {
		if got := Args(strings.Fields(l)); !slices.Equal(got, strings.Fields(l)) {
			t.Errorf("%q", got)
		}
	}
}

func sum384(s string) string { h := sha512.Sum384([]byte(s)); return hex.EncodeToString(h[:]) }

// The sum in the start line is over both tables, as the wiki has it.
func TestTableSum(t *testing.T) {
	defer UseBuiltin()
	const more = `{"programs": {}}`
	UseBuiltin()
	alone := TableSum()
	if err := UseTable([]byte(more)); err != nil {
		t.Fatal(err)
	}
	if got := TableSum(); got == alone || got != sum384(string(defaultTable)+more) || alone != sum384(string(defaultTable)) {
		t.Errorf("%s with a table, %s without", got, alone)
	}
}
