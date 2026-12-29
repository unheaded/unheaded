// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"unheaded/pkg/auth/authtest"
)

// The wiki wrote no line about a request. Every one has one now, a refused
// one too, and none says what was in the query.
func TestAccessLog(t *testing.T) {
	f := authtest.New(t, "wiki-server", "unheaded-cli")
	for k, v := range map[string]string{
		"AUTH_ENABLED": "true", "AUTH_TRUST_DIR": f.Trust, "AUTH_KEY_FILE": filepath.Join(f.Keys, "wiki-server.key"),
		"AUTH_ALLOW_CALLERS": "unheaded-cli", "AUTH_ISSUER_URL": "", envOpenReads: "true",
		"AUTH_ANONYMOUS_FROM": "127.0.0.0/8", "HTTP_TRUSTED_PROXIES": "172.28.1.200",
	} {
		t.Setenv(k, v)
	}
	var buf bytes.Buffer
	prev := wlog
	wlog = zerolog.New(&buf)
	t.Cleanup(func() { wlog = prev })
	h, err := buildHandler(setupTestWiki(t).wikiDir, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		target, remote string
		want           map[string]any
	}{
		{"/wiki/test-page?token=hunter2", "172.28.1.200:1", map[string]any{"level": "info", "status": 200.0, "status_class": "2xx",
			"path": "/wiki/test-page", "remote_addr": "172.28.1.200:1", "client": "203.0.113.9", "via": "trusted"}},
		{"/health", "127.0.0.1:1", map[string]any{"level": "debug", "status": 200.0}},
		{"/metrics?token=hunter2", "192.0.2.1:1", map[string]any{"level": "warn", "status": 401.0, "status_class": "4xx", "client": "192.0.2.1", "via": "direct"}},
		{"/wiki/none", "127.0.0.1:1", map[string]any{"level": "warn", "status": 404.0, "status_class": "4xx"}},
	} {
		buf.Reset()
		r := httptest.NewRequest(http.MethodGet, c.target, nil)
		r.RemoteAddr = c.remote
		if strings.HasPrefix(c.remote, "172.28.1.200:") {
			r.Header.Set("X-Forwarded-For", "203.0.113.9")
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		var got map[string]any
		if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
			t.Errorf("%s: want one line: %v in %q", c.target, err, buf.String())
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s: %s = %v, want %v", c.target, k, got[k], v)
			}
		}
		if strings.Contains(buf.String(), "hunter2") {
			t.Errorf("%s: the query is in the line: %s", c.target, buf.String())
		}
	}
}
