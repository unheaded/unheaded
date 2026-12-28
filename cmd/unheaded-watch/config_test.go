// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	shipped         = "../../deploy/watch/watch.yaml"
	shippedHoneypot = "../../deploy/honeypot/honeypot.yaml"
)

func TestConfigShippedFileIsTheDefaults(t *testing.T) {
	c, err := Load(shipped)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := parseConfig(strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, empty) {
		t.Fatalf("the shipped file and the defaults differ:\n%+v\n%+v", c, empty)
	}
	if c.Mode != "learn" || len(c.Peers) != 3 || len(c.Profiles) != 5 || len(c.Windows) != 2 || c.Every != 10*time.Second || !c.LogAllowed {
		t.Fatalf("%+v", c)
	}
	// Stevie 2026-11-26 (R5): apt's window is apt's own account, 10 minutes.
	if w, err := c.window("apt"); err != nil || w.Default != 10*time.Minute || len(w.Accounts) != 1 || w.Accounts[0] != "_apt" {
		t.Fatalf("apt window: %+v %v", w, err)
	}
}

func TestConfigRefuses(t *testing.T) {
	peer := func(s string) string { return "peers:\n  - " + s + "\n" }
	prof := func(s string) string { return "profiles:\n  - " + s + "\n" }
	win := func(s string) string { return "windows:\n  - " + s + "\n" }
	for name, src := range map[string]string{
		"unknown key":          "drop: true",
		"two documents":        "mode: learn\n---\nmode: alert",
		"mode":                 "mode: enforce",
		"every short":          "every: 1s",
		"every long":           "every: 10m",
		"log_rate":             "log_rate: lots",
		"log_rate injection":   `log_rate: "10/minute drop"`,
		"log_rate zero":        "log_rate: 0/minute",
		"textfile relative":    "textfile: watch.prom",
		"textfile name":        "textfile: /var/lib/x/watch.txt",
		"interface":            `interfaces: ["eth0 drop"]`,
		"interface twice":      "interfaces: [a, a]",
		"peer address":         peer("{name: a, address: east}"),
		"peer twice":           peer("{name: a, address: 10.0.0.1}") + "  - {name: a, address: 10.0.0.2}",
		"peer name":            peer(`{name: "a b", address: 10.0.0.1}`),
		"peer any":             peer(`{name: a, address: 0.0.0.0/0}`),
		"peer host bits":       peer(`{name: a, address: 10.0.0.1/8}`),
		"peer in to":           peer("{name: a, address: 10.0.0.1, in: [{proto: tcp, ports: [1], to: [10.0.0.2]}]}"),
		"proto":                prof("{name: a, out: [{proto: sctp, ports: [1]}]}"),
		"port 0":               prof("{name: a, out: [{proto: tcp, ports: [0]}]}"),
		"port 65536":           prof("{name: a, out: [{proto: tcp, ports: [65536]}]}"),
		"no ports":             prof("{name: a, out: [{proto: tcp}]}"),
		"icmp ports":           prof("{name: a, out: [{proto: icmp, ports: [1]}]}"),
		"no flows":             prof("{name: a}"),
		"to":                   prof("{name: a, out: [{proto: tcp, ports: [1], to: [example.com]}]}"),
		"profile twice":        prof("{name: a, out: [{proto: tcp, ports: [1]}]}") + "  - {name: a, out: [{proto: tcp, ports: [2]}]}",
		"profile named window": prof("{name: apt, out: [{proto: tcp, ports: [1]}]}"),
		"default over max":     win("{name: w, default: 2h, max: 1h, out: [{proto: tcp, ports: [1]}]}"),
		"max over a day":       win("{name: w, default: 1h, max: 25h, out: [{proto: tcp, ports: [1]}]}"),
		"no default":           win("{name: w, max: 1h, out: [{proto: tcp, ports: [1]}]}"),
		"trigger":              win("{name: w, default: 1h, max: 1h, open_on: [cron], out: [{proto: tcp, ports: [1]}]}"),
		"window icmp":          win("{name: w, default: 1h, max: 1h, out: [{proto: icmp}]}"),
		"window twice":         win("{name: w, default: 1h, max: 1h, out: [{proto: tcp, ports: [1]}]}") + "  - {name: w, default: 1h, max: 1h, out: [{proto: tcp, ports: [1]}]}",
		"window name":          win(`{name: "w;", default: 1h, max: 1h, out: [{proto: tcp, ports: [1]}]}`),
		"peer accounts":        peer("{name: a, address: 10.0.0.1, in: [{proto: tcp, ports: [1], accounts: [root]}]}"),
		"account name":         prof(`{name: a, out: [{proto: tcp, ports: [1], accounts: ["a b"]}]}`),
		"account injection":    prof(`{name: a, out: [{proto: tcp, ports: [1], accounts: ["root\" } drop"]}]}`),
		"account twice":        prof("{name: a, out: [{proto: tcp, ports: [1], accounts: [a, a]}]}"),
		"accounts many":        prof("{name: a, out: [{proto: tcp, ports: [1], accounts: [a1, a2, a3, a4, a5, a6, a7, a8, a9, b1, b2, b3, b4, b5, b6, b7, b8]}]}"),
		"window account":       win(`{name: w, default: 1h, max: 1h, accounts: ["x;y"], out: [{proto: tcp, ports: [1]}]}`),
		"window flow account":  win("{name: w, default: 1h, max: 1h, out: [{proto: tcp, ports: [1], accounts: [a]}]}"),
	} {
		if _, err := parseConfig(strings.NewReader(src)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := parseConfig(strings.NewReader("#" + strings.Repeat("x", maxConfig))); err == nil {
		t.Error("a huge file: accepted")
	}
}

func TestConfigEmptyLists(t *testing.T) {
	c, err := parseConfig(strings.NewReader("peers: []\nprofiles: []\nwindows: []\ninterfaces: [eth0, wg0]\n"))
	if err != nil || len(c.Peers)+len(c.Profiles)+len(c.Windows) != 0 || len(c.Interfaces) != 2 {
		t.Fatalf("%+v %v", c, err)
	}
}

func FuzzWatchConfig(f *testing.F) {
	if b, err := os.ReadFile(shipped); err == nil {
		f.Add(string(b))
	}
	f.Add("log_rate: \"1/second\"\ninterfaces: [a]\n")
	f.Fuzz(func(t *testing.T, s string) {
		c, err := parseConfig(strings.NewReader(s))
		if err != nil {
			return
		}
		checkRendered(t, render(c, []int{23, 2222}))
	})
}

// The watch learns the honeypot's ports from its file, or says that it cannot.
func TestLoadDecoys(t *testing.T) {
	for name, tc := range map[string]struct {
		src  string
		want []int
		err  string
	}{
		"on, off and unsaid": {src: "decoys: [{port: 23}, {port: 80, enabled: false}, {port: 2222, enabled: true}]", want: []int{23, 2222}},
		"all off":            {src: "decoys: [{port: 23, enabled: false}]", want: []int{}},
		"empty":              {src: "decoys: []", want: []int{}},
		"no key":             {src: "other: 1", err: "no decoys key"},
		"port 0":             {src: "decoys: [{port: 0}]", err: "port 0"},
		"port 65535":         {src: "decoys: [{port: 65535}]", want: []int{65535}},
		"port 65536, off":    {src: "decoys: [{port: 65536, enabled: false}]", err: "port 65536"},
		"not YAML":           {src: "decoys: [", err: "yaml"},
		"too large":          {src: "decoys: []\n#" + strings.Repeat("x", maxConfig), err: "larger than"},
	} {
		p := filepath.Join(t.TempDir(), "honeypot.yaml")
		if err := os.WriteFile(p, []byte(tc.src), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := loadDecoys(p)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: %v, %v", name, got, err)
			}
		} else if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, %v, want %v", name, got, err, tc.want)
		}
	}
	if _, err := loadDecoys(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a file that is not there: accepted")
	}
}

func TestConfigBounds(t *testing.T) {
	list := func(n int, item string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, item, i)
		}
		return b.String()
	}
	for name, tc := range map[string]struct {
		max int
		src func(n int) string
	}{
		"interfaces": {32, func(n int) string { return "interfaces: [" + list(n, "e%d, ") + "]" }},
		"peers":      {64, func(n int) string { return "peers:\n" + list(n, "  - {name: a%d, address: 10.0.0.1}\n") }},
		"profiles": {64, func(n int) string {
			return "profiles:\n" + list(n, "  - {name: p%d, out: [{proto: tcp, ports: [1]}]}\n")
		}},
		"windows": {32, func(n int) string {
			return "profiles: []\nwindows:\n" + list(n, "  - {name: w%d, default: 1h, max: 1h, out: [{proto: tcp, ports: [1]}]}\n")
		}},
		"flows": {64, func(n int) string {
			return "profiles: [{name: a, out: [" + list(n, "{proto: tcp, ports: [1%d]}, ") + "]}]"
		}},
		"ports": {64, func(n int) string {
			return "profiles: [{name: a, out: [{proto: udp, ports: [" + list(n, "1%d, ") + "]}]}]"
		}},
	} {
		if _, err := parseConfig(strings.NewReader(tc.src(tc.max))); err != nil {
			t.Errorf("%d %s: %v", tc.max, name, err)
		}
		if _, err := parseConfig(strings.NewReader(tc.src(tc.max + 1))); err == nil {
			t.Errorf("%d %s: accepted", tc.max+1, name)
		}
	}
	for src, ok := range map[string]bool{"every: 2s": true, "every: 5m": true, "every: 1999ms": false, "every: 5m1s": false} {
		if _, err := parseConfig(strings.NewReader(src)); (err == nil) != ok {
			t.Errorf("%s: %v", src, err)
		}
	}
}
