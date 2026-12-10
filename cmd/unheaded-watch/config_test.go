// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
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
