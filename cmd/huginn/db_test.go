// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"strings"
	"testing"
)

// S-CNSA-NOW Step 133: the TLS series are rendered with what they count and
// nothing about who connected; a server that is down has none.
func TestPromTextDBTLS(t *testing.T) {
	text := promTextDB("west", []DBSnapshot{
		{Name: "well-app", Up: 1, SSL: []SSLCount{{"TLSv1.3", "TLS_AES_256_GCM_SHA384", 7}, {"none", "none", 1}},
			Settings: []PGSetting{{"ssl_ecdh_curve", "prime256v1"}, {"ssl_ciphers", `HIGH:"x`}}},
		{Name: "well-ops", Up: 0, SSL: []SSLCount{{"TLSv1.3", "x", 1}}},
	})
	for _, want := range []string{
		`huginn_pg_ssl_connections{host="west",db="well-app",version="TLSv1.3",cipher="TLS_AES_256_GCM_SHA384"} 7`,
		`huginn_pg_ssl_connections{host="west",db="well-app",version="none",cipher="none"} 1`,
		`huginn_pg_setting_info{host="west",db="well-app",name="ssl_ecdh_curve",value="prime256v1"} 1`,
		`value="HIGH:\"x"} 1`,
	} {
		if !strings.Contains(text, want+"\n") && !strings.Contains(text, want) {
			t.Errorf("no %s in\n%s", want, text)
		}
	}
	if strings.Contains(text, `huginn_pg_ssl_connections{host="west",db="well-ops"`) {
		t.Error("a server that is down reports connections")
	}
}

// Zeros for a failed query read as a counter reset: the next good reading
// added the server's whole commit count to every rate.
func TestPromTextDB_AFailedQueryHasNoSeries(t *testing.T) {
	text := promTextDB("west", []DBSnapshot{{Name: "well-app", Up: 1}})
	for _, not := range []string{"commits_total", "size_bytes", "deadlocks_total", "pg_locks"} {
		if strings.Contains(text, not) {
			t.Errorf("%s reported for a query that failed:\n%s", not, text)
		}
	}
	text = promTextDB("west", []DBSnapshot{{Name: "well-app", Up: 1, StatsRead: true, Commits: 7, LocksRead: true, Locks: 2}})
	for _, want := range []string{`huginn_pg_commits_total{host="west",db="well-app"} 7`, `huginn_pg_locks{host="west",db="well-app"} 2`} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s in\n%s", want, text)
		}
	}
}
