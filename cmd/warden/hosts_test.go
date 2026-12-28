// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/pkg/expectations"
)

// The tracked registry is one that each host's warden starts with, under the
// settings of its tracked unit and drop-in. On 2026-12-28 a row on west's
// overlay address passed every check of the registry, and the warden of west
// refused to start with it: nothing had asked the two files together.
func TestTheTrackedRegistryIsOneTheHostsWardensStartWith(t *testing.T) {
	const units = "deploy/systemd/unheaded-warden.service"
	t.Chdir("../..")
	f, err := expectations.Load("config/monitoring/expectations.yaml", expectations.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"west", "east"} {
		t.Run(host, func(t *testing.T) {
			for _, s := range settings() {
				t.Setenv(s.env, "") // put back at the end
				_ = os.Unsetenv(s.env)
			}
			for _, file := range []string{units, filepath.Join(units+".d", host+".conf")} {
				raw, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				for line := range strings.Lines(string(raw)) {
					if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Environment="); ok && strings.HasPrefix(v, "WARDEN_") {
						name, value, _ := strings.Cut(v, "=")
						t.Setenv(name, value)
					}
				}
			}
			var errout strings.Builder
			cfg, _, exit := parseRun(nil, io.Discard, &errout)
			if exit || cfg.host != host {
				t.Fatalf("the settings of %s: host %q, %s", host, cfg.host, errout.String())
			}
			judged := 0
			for _, r := range f.WatchedFrom(host) {
				if !r.Owed() || !f.ForWarden(r) {
					continue
				}
				judged++
				// The accounts of a file row are the host's own, not this one's.
				r.Account = ""
				if err := route(&item{row: r}, cfg); err != nil {
					t.Errorf("the warden of %s refuses to start: %s: %v", host, r.Signal, err)
				}
			}
			if judged < 20 {
				t.Errorf("%d rows judged: the registry was not read as the host reads it", judged)
			}
		})
	}
}
