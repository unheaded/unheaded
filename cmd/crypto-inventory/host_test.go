// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeRunner answers fixed commands; anything else fails. No SSH in tests.
type fakeRunner struct {
	out   map[string]string
	fail  map[string]bool
	calls []string
}

func (f *fakeRunner) Run(_ context.Context, cmd string) (string, error) {
	f.calls = append(f.calls, cmd)
	if f.fail[cmd] {
		return "", errors.New("exit status 1")
	}
	if o, ok := f.out[cmd]; ok {
		return o, nil
	}
	return "", errors.New("unexpected command")
}

// A real-looking WireGuard key (random base64, 32 bytes): the shape the
// guard must catch. Not a key anyone uses.
const fakePSK = "q3mJ0n4kYpVxB8sT2wLz7cR1uE5hG9aD6fK0iN3oP+Q="
const fakePeer = "Zx9vW2bN7mQ4tR8yU1pL6kJ3hG5fD0sA9qE2wC7xV+M="

func eastRunner() *fakeRunner {
	return &fakeRunner{out: map[string]string{
		hostCommands.sshV:     "OpenSSH_10.0p2 Ubuntu-5ubuntu5.4, OpenSSL 3.5.3 16 Sep 2025\n",
		hostCommands.sshdT:    "kexalgorithms mlkem768x25519-sha256,sntrup761x25519-sha512,curve25519-sha256\nciphers chacha20-poly1305@openssh.com,aes256-gcm@openssh.com\n",
		hostCommands.openssl:  "OpenSSL 3.5.3 16 Sep 2025 (Library: OpenSSL 3.5.3 16 Sep 2025)\n",
		hostCommands.wgIfaces: "wg0\n",
		hostCommands.wgPSK:    "wg0 set\n",
		hostCommands.pskDates: "2026-03-25\n",
		hostCommands.postgres: "",
	}}
}

func TestCollectHost_East(t *testing.T) {
	f, err := collectHost(context.Background(), "east", eastRunner())
	if err != nil {
		t.Fatal(err)
	}
	if f.Unreachable || f.SSHD == nil || f.SSHD.Kex[0] != "mlkem768x25519-sha256" {
		t.Fatalf("facts = %+v", f)
	}
	if f.WireGuard == nil || len(f.WireGuard.Peers) != 1 || f.WireGuard.Peers[0] != (WGPeer{"wg0", "set"}) {
		t.Fatalf("wireguard = %+v", f.WireGuard)
	}
	if got := f.WireGuard.PSKFileDates; len(got) != 1 || got[0] != "2026-03-25" {
		t.Errorf("psk dates = %v", got)
	}
}

func TestCollectHost_RunsOnlyReadOnlyCommands(t *testing.T) {
	r := eastRunner()
	if _, err := collectHost(context.Background(), "east", r); err != nil {
		t.Fatal(err)
	}
	mutating := regexp.MustCompile(`\b(set|rm|mv|tee|chmod|chown|systemctl|reload|restart|genkey|genpsk)\b|>`)
	for _, c := range r.calls {
		// "wg show" and awk's "set" literal are fine; anything writing is not.
		probe := strings.ReplaceAll(c, `"set"`, "")
		probe = strings.ReplaceAll(probe, "2>/dev/null", "")
		probe = strings.ReplaceAll(probe, "2>&1", "")
		if mutating.MatchString(probe) {
			t.Errorf("collect-host ran a command that is not read-only: %q", c)
		}
	}
}

func TestCollectHost_Unreachable(t *testing.T) {
	r := &fakeRunner{fail: map[string]bool{hostCommands.sshV: true, hostCommands.sshdT: true}}
	f, err := collectHost(context.Background(), "east", r)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Unreachable || f.SSHD != nil {
		t.Errorf("want unreachable with no facts, got %+v", f)
	}
}

func TestCollectHost_RejectsBadHostName(t *testing.T) {
	for _, h := range []string{"", "East", "east;rm -rf /", "192.168.13.2", "a/b", strings.Repeat("a", 64)} {
		if _, err := collectHost(context.Background(), h, eastRunner()); err == nil {
			t.Errorf("host %q accepted", h)
		}
	}
}

// Step 65: raw `wg show all preshared-keys` output (as if the host-side awk
// were bypassed) must reduce to set/none with no key surviving.
func TestCollectHostNoKeyMaterial(t *testing.T) {
	r := eastRunner()
	r.out[hostCommands.wgPSK] = "wg0\t" + fakePeer + "\t" + fakePSK + "\nwg1\t" + fakePeer + "\t(none)\n"
	r.out[hostCommands.wgIfaces] = "wg0 wg1\n"
	f, err := collectHost(context.Background(), "east", r)
	if err != nil {
		t.Fatal(err)
	}
	b, err := encodeHostFacts(f)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if regexp.MustCompile(`[A-Za-z0-9+/]{43}=`).Match(b) {
		t.Fatalf("host facts contain a 44-char base64 string:\n%s", b)
	}
	if strings.Contains(string(b), fakePSK[:10]) || strings.Contains(string(b), fakePeer[:10]) {
		t.Fatalf("key material survived:\n%s", b)
	}
	want := []WGPeer{{"wg0", "set"}, {"wg1", "none"}}
	if len(f.WireGuard.Peers) != 2 || f.WireGuard.Peers[0] != want[0] || f.WireGuard.Peers[1] != want[1] {
		t.Errorf("peers = %+v, want %+v", f.WireGuard.Peers, want)
	}
}

func TestEncodeHostFacts_RefusesKeysAndAddresses(t *testing.T) {
	tests := map[string]*HostFacts{
		"key in version": {Host: "east", OpenSSL: "x " + fakePSK},
		"ipv4":           {Host: "east", Postgres: "listening on 192.168.13.2"},
		"ula ipv6":       {Host: "east", Postgres: "fd00:dead:beef::1"},
	}
	for name, f := range tests {
		if _, err := encodeHostFacts(f); !errors.Is(err, errLeak) {
			t.Errorf("%s: err = %v, want errLeak", name, err)
		}
	}
	if _, err := encodeHostFacts(&HostFacts{Host: "east", OpenSSL: "OpenSSL 3.5.3 16 Sep 2025"}); err != nil {
		t.Errorf("clean facts refused: %v", err)
	}
}

// The refusal holds on the way to the file, not only in the encoder.
func TestWriteHostFacts_WritesNoAddress(t *testing.T) {
	top := t.TempDir()
	r := eastRunner()
	if err := writeHostFacts("east", r, top, "east.json"); err != nil {
		t.Fatal(err)
	}
	r.out[hostCommands.postgres] = "listening on 192.0.2.2"
	if err := writeHostFacts("east", r, top, "leak.json"); !errors.Is(err, errLeak) {
		t.Errorf("err = %v, want errLeak", err)
	}
	if _, err := os.Stat(filepath.Join(top, "leak.json")); !os.IsNotExist(err) {
		t.Errorf("a refused file was written: %v", err)
	}
}

func TestParseWG_HostileLines(t *testing.T) {
	w := parseWG("wg0 ../../etc bad;name\n", "wg0 maybe\nwg0\n\n;;; set\nwg0 set extra junk here\n", "garbage 2026-03-25T10:00 x")
	if w == nil || len(w.Interfaces) != 1 || w.Interfaces[0] != "wg0" {
		t.Fatalf("interfaces = %+v", w)
	}
	if len(w.Peers) != 0 {
		t.Errorf("hostile peer lines accepted: %+v", w.Peers)
	}
	if len(w.PSKFileDates) != 1 || w.PSKFileDates[0] != "2026-03-25" {
		t.Errorf("dates = %v", w.PSKFileDates)
	}
}

func TestSSHTargetValidation(t *testing.T) {
	for _, ok := range []string{"govan@east", "east", "a.b-c@h_1"} {
		if !reSSHTarget.MatchString(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"-oProxyCommand=x", "a b@c", "a@b;c", "", "@east"} {
		if reSSHTarget.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestScanHosts(t *testing.T) {
	assets, err := scanHosts(fixtureTree(t, "config"))
	if err != nil {
		t.Fatal(err)
	}
	sshd := one(t, assets, "compliance/crypto/hosts/east.json", 0, kindHostSSHD)
	if sshd.PQStatus != pqHybridOpp {
		t.Errorf("east sshd = %q, want %q", sshd.PQStatus, pqHybridOpp)
	}
	wg := one(t, assets, "compliance/crypto/hosts/east.json", 0, kindHostWG)
	if wg.PQStatus != pqPSKStatic || !strings.Contains(wg.Detail, "2026-03-25") {
		t.Errorf("east wg = %+v", wg)
	}
	// Facts about a host are not repository configuration: no lint rule.
	for _, a := range assets {
		if r := rulesFor(a); len(r) != 0 {
			t.Errorf("%s breaks %v", a.Ref(), r)
		}
	}
	a := sshd
	a.PQStatus = pqClassical
	a.Kind = kindSSHDKex
	if r := rulesFor(a); len(r) != 0 {
		t.Errorf("a classical host breaks %v", r)
	}
	if u := one(t, assets, "compliance/crypto/hosts/north.json", 0, kindHostUnreachable); u.PQStatus != pqUnknown {
		t.Errorf("unreachable host = %q, want unknown", u.PQStatus)
	}
}

func TestScanHosts_RejectsUnknownFields(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "compliance/crypto/hosts/x.json", `{"host":"x","psk":"`+fakePSK+`"}`)
	tr, err := dirTree(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scanHosts(tr); err == nil {
		t.Error("an unknown field (here a psk) must fail the scan")
	}
}

// S-CNSA-NOW Step 142: where unheaded-crypto-facts runs, its file answers for
// sshd and sshd -T is not run; a file that is old, cut short or not there
// sends collect-host back to asking.
func TestCollectHost_ReadsTheFactsFile(t *testing.T) {
	golden, err := os.ReadFile("../unheaded-crypto-facts/testdata/west.prom")
	if err != nil {
		t.Fatal(err)
	}
	sshd, err := os.ReadFile("../unheaded-crypto-facts/testdata/sshd-T.west.txt")
	if err != nil {
		t.Fatal(err)
	}
	ran := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) // the golden file's last run
	want := parseSSHD("v", string(sshd))
	text, ok := sshdFromFacts(string(golden), ran.Add(10*time.Minute))
	if got := parseSSHD("v", text); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("from the file: %v %+v\nfrom sshd:     %+v", ok, got, want)
	}
	for name, tc := range map[string]struct {
		prom string
		now  time.Time
	}{
		"absent":           {"", ran},
		"two hours old":    {string(golden), ran.Add(2 * time.Hour)},
		"from the future":  {string(golden), ran.Add(-2 * time.Hour)},
		"a list missing":   {regexp.MustCompile(`(?m)^unheaded_sshd_cipher_info.*\n`).ReplaceAllString(string(golden), ""), ran},
		"a hole in a list": {regexp.MustCompile(`(?m)^unheaded_sshd_kex_info\{.*position="2"\} 1\n`).ReplaceAllString(string(golden), ""), ran},
		"a position twice": {string(golden) + "unheaded_sshd_kex_info{algorithm=\"x\",position=\"1\"} 1\n", ran},
	} {
		if text, ok := sshdFromFacts(tc.prom, tc.now); ok {
			t.Errorf("%s: used: %s", name, text)
		}
	}
	// The file reports 32 of a list: one that long may go on.
	var full strings.Builder
	for i := 1; i <= 32; i++ {
		fmt.Fprintf(&full, "unheaded_sshd_kex_info{algorithm=\"k%d\",position=\"%d\"} 1\n", i, i)
	}
	long := regexp.MustCompile(`(?m)^unheaded_sshd_kex_info.*\n`).ReplaceAllString(string(golden), "") + full.String()
	if _, ok := sshdFromFacts(long, ran); ok {
		t.Error("a list of 32 was taken as whole")
	}
	// End to end: with a fresh file sshd -T is not among the commands run.
	r := eastRunner()
	r.out[hostCommands.facts] = strings.Replace(string(golden), fmt.Sprintf("_last_run_seconds %d", ran.Unix()), fmt.Sprintf("_last_run_seconds %d", time.Now().Unix()), 1)
	f, err := collectHost(context.Background(), "west", r)
	if err != nil || f.SSHD == nil || len(f.SSHD.Kex) != len(want.Kex) {
		t.Fatalf("%+v, %v", f, err)
	}
	if slices.Contains(r.calls, hostCommands.sshdT) {
		t.Error("sshd -T was run although the facts file answers")
	}
}

// Every collector may write in the directory the facts lie in: a pipe there
// must not hold collect-host, nor a link answer for the file.
func TestFactsCommandReadsOnlyItsWritersFile(t *testing.T) {
	dir := t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	if err := errors.Join(os.WriteFile(at("own"), []byte("x 1\n"), 0o600), os.Symlink("own", at("link")), syscall.Mkfifo(at("pipe"), 0o600)); err != nil {
		t.Fatal(err)
	}
	me := os.Getuid()
	for _, tc := range []struct {
		name string
		uid  int
		want string
	}{{"own", me, "x 1\n"}, {"own", me + 1, ""}, {"link", me, ""}, {"pipe", me, ""}, {"none", me, ""}} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, _ := localRunner{}.Run(ctx, factsCommand(at(tc.name), tc.uid))
		if out != tc.want || ctx.Err() != nil {
			t.Errorf("%s for uid %d: %q, %v", tc.name, tc.uid, out, ctx.Err())
		}
		cancel()
	}
	if want := factsCommand("/var/lib/unheaded/textfile/crypto_facts.prom", 0); hostCommands.facts != want {
		t.Errorf("collect-host runs %s", hostCommands.facts)
	}
}
