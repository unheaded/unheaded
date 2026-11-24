// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

const shipped = "../../deploy/honeypot/honeypot.yaml"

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
	if len(c.active()) != 8 || c.Limits.MaxConns != 64 {
		t.Fatalf("%+v", c)
	}
}

func TestConfigAccepts(t *testing.T) {
	c, err := parseConfig(strings.NewReader(`
listen: []
metrics_listen: ""
decoys:
  - {name: a, kind: banner, port: 23, banner: "login: "}
  - {name: b, kind: silent, port: 2323, enabled: false}
  - {name: c, kind: http, port: 8081, enabled: true}
`))
	if err != nil {
		t.Fatal(err)
	}
	act := c.active()
	if len(act) != 2 || act[0].Name != "a" || act[1].Port != 8081 {
		t.Fatalf("active %+v", act)
	}
	if c.bindPort(23) != 42023 || c.bindPort(8081) != 8081 {
		t.Fatal("bind ports")
	}
	if len(c.Listen) != 0 || c.MetricsListen != "" || c.Limits.ReadBytes != 4096 {
		t.Fatalf("%+v", c)
	}
}

func TestConfigRefuses(t *testing.T) {
	d := func(s string) string { return "decoys:\n  - " + s + "\n" }
	for name, src := range map[string]string{
		"unknown key":          "colour: red",
		"unknown limit":        "limits: {max_con: 1}",
		"unknown decoy key":    d("{name: a, kind: silent, port: 1, exec: /bin/sh}"),
		"two documents":        "listen: []\n---\nlisten: []",
		"duplicate name":       d("{name: a, kind: silent, port: 1}") + "  - {name: a, kind: silent, port: 2}",
		"duplicate port":       d("{name: a, kind: silent, port: 1}") + "  - {name: b, kind: silent, port: 1}",
		"same bound port":      d("{name: a, kind: silent, port: 23}") + "  - {name: b, kind: silent, port: 42023}",
		"no name":              d("{kind: silent, port: 1}"),
		"bad name":             d(`{name: "a b", kind: silent, port: 1}`),
		"port 0":               d("{name: a, kind: silent, port: 0}"),
		"port 65536":           d("{name: a, kind: silent, port: 65536}"),
		"kind rce":             d("{name: a, kind: rce, port: 1}"),
		"long banner":          d("{name: a, kind: banner, port: 1, banner: " + strings.Repeat("x", 513) + "}"),
		"banner on silent":     d("{name: a, kind: silent, port: 1, banner: x}"),
		"ssh banner":           d("{name: a, kind: ssh, port: 1, banner: hello}"),
		"ssh banner newline":   d(`{name: a, kind: ssh, port: 1, banner: "SSH-2.0-x\r\ny"}`),
		"metrics port a decoy": "metrics_listen: \"127.0.0.1:2222\"\n" + d("{name: a, kind: silent, port: 2222}"),
		"metrics everywhere":   `metrics_listen: ":19150"`,
		"read_bytes huge":      "limits: {read_bytes: 1048577}",
		"read_bytes zero":      "limits: {read_bytes: 0}",
		"log over read":        "limits: {read_bytes: 100, log_bytes: 101}",
		"source over all":      "limits: {max_conns: 2, max_conns_per_source: 3}",
		"conns zero":           "limits: {max_conns: 0}",
		"conns huge":           "limits: {max_conns: 100000}",
		"rate zero":            "limits: {new_conns_per_second: 0}",
		"timeout short":        "limits: {read_timeout: 1ms}",
		"timeout long":         "limits: {read_timeout: 2h}",
		"base high":            "internal_port_base: 64513",
		"base low":             "internal_port_base: 80",
		"bad address":          `listen: ["east"]`,
		"address twice":        `listen: ["10.0.0.1", "10.0.0.1"]`,
		"zone":                 `listen: ["fe80::1%eth0"]`,
		"relative state":       "state_dir: var/lib",
	} {
		if _, err := parseConfig(strings.NewReader(src)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := parseConfig(strings.NewReader("#" + strings.Repeat("x", maxConfig))); err == nil {
		t.Error("a huge file: accepted")
	}
}

func TestConfigHTTPAndSSHWithoutBanner(t *testing.T) {
	c, err := parseConfig(strings.NewReader("decoys:\n  - {name: s, kind: ssh, port: 2022}\n"))
	if err != nil || c.active()[0].Banner != defaultSSHBanner {
		t.Fatalf("%+v %v", c, err)
	}
}

func FuzzLoadConfig(f *testing.F) {
	if b, err := os.ReadFile(shipped); err == nil {
		f.Add(string(b))
	}
	f.Add("limits: {read_bytes: 100, log_bytes: 101}")
	f.Add("decoys:\n  - &a {name: a, kind: ssh, port: 1}\n  - *a\n")
	f.Fuzz(func(t *testing.T, s string) {
		c, err := parseConfig(strings.NewReader(s))
		if err != nil {
			return
		}
		seen := map[int]bool{}
		for _, d := range c.active() {
			p := c.bindPort(d.Port)
			if p < 1024 || p > 65535 || seen[p] || !kinds[d.Kind] || len(d.Banner) > maxBanner || !nameRE.MatchString(d.Name) {
				t.Fatalf("accepted %+v", d)
			}
			seen[p] = true
		}
		if c.Limits.MaxConnsPerSource > c.Limits.MaxConns || c.Limits.LogBytes > c.Limits.ReadBytes {
			t.Fatalf("accepted %+v", c.Limits)
		}
	})
}
