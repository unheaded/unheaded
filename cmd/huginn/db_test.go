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
