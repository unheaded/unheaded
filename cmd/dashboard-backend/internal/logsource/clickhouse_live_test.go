// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package logsource

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// The statements against a real ClickHouse, as the viewer's own user, on the
// rows scripts/test-dashboard-logs-user.sh put there.
func TestAgainstAClickHouse(t *testing.T) {
	addr := os.Getenv("DASHBOARD_LOGS_TEST_URL")
	if addr == "" {
		t.Skip("DASHBOARD_LOGS_TEST_URL is unset; scripts/test-dashboard-logs-user.sh sets it")
	}
	c, err := NewClickHouse(addr, defaultUser, os.Getenv("DASHBOARD_LOGS_TEST_PASSWORD"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	ids := func(f Filter) string {
		t.Helper()
		if f.To.IsZero() {
			f.From, f.To = at.Add(-time.Hour), at.Add(time.Minute)
		}
		if f.Limit == 0 {
			f.Limit = 100
		}
		es, err := c.Query(t.Context(), f)
		if err != nil {
			t.Fatalf("%+v: %v", f, err)
		}
		out := make([]string, 0, len(es))
		for _, e := range es {
			out = append(out, e.ID)
		}
		return strings.Join(out, " ")
	}
	for name, tc := range map[string]struct {
		f    Filter
		want string
	}{
		"the last hour, oldest first":   {Filter{}, "e7 e6 e5 e4 e3 e2 e1"},
		"the newest three":              {Filter{Limit: 3}, "e3 e2 e1"},
		"a range":                       {Filter{From: at.Add(-150 * time.Minute), To: at.Add(-time.Hour)}, "e8"},
		"a service by its unit":         {Filter{Service: "unheaded-wotan"}, "e1"},
		"a service by its name":         {Filter{Service: "wotan"}, "e1"},
		"a host unit by its name":       {Filter{Service: "kev-poller"}, "e6"},
		"a unit without its suffix":     {Filter{Service: "huginn"}, "e5"},
		"a service nobody has":          {Filter{Service: "wota"}, ""},
		"warn, the program's own":       {Filter{Level: "warn"}, "e6 e1"},
		"info, the program's own":       {Filter{Level: "info"}, "e7 e5 e3 e2"},
		"fatal, the journal's":          {Filter{Level: "fatal"}, "e4"},
		"error: stderr alone is none":   {Filter{Level: "error"}, ""},
		"a search, case and all":        {Filter{Search: "HEALTH CHECK"}, "e2"},
		"a search beyond ASCII":         {Filter{Search: "ärger"}, "e6"},
		"a search with a backslash":     {Filter{Search: `C:\temp`}, "e5"},
		"a search with quotes":          {Filter{Search: `'quoted'`}, "e5"},
		"a search that is a wildcard":   {Filter{Search: "50%"}, "e5"},
		"a search that is a parameter":  {Filter{Search: "{search:String}"}, "e5"},
		"a search that would be SQL":    {Filter{Search: "' OR 1=1 --"}, ""},
		"a service that would be SQL":   {Filter{Service: "x') OR (1=1"}, ""},
		"a backslash and a t is no tab": {Filter{Search: `C:\\temp`}, ""},
	} {
		if got := ids(tc.f); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	// The search finds what the page shows (the review's R3), and the level is
	// the program's own only where the line says it (R10).
	for name, tc := range map[string]struct {
		f    Filter
		want string
	}{
		"across a colour":            {Filter{Search: "service=x"}, "f1"},
		"a quote in a JSON message":  {Filter{Search: `user "bob"`}, "f2"},
		"a colour in a JSON message": {Filter{Search: `left early`}, "f2"},
		"a field of a JSON line":     {Filter{Search: `"level":"odd"`}, "f3"},
		"error":                      {Filter{Level: "error"}, "f1"},
		"fatal":                      {Filter{Level: "fatal"}, "f4 f2"},
		"an unknown level":           {Filter{Level: "warn"}, "f3"},
		"a sentence is no level":     {Filter{Level: "info"}, "f5"},
	} {
		tc.f.From, tc.f.To = at.Add(-190*time.Minute), at.Add(-170*time.Minute)
		if got := ids(tc.f); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	// 1,500 lines of one time, the worst there is for the body: page by page,
	// each once, cut and said so.
	f := Filter{From: at.Add(-250 * time.Minute), To: at.Add(-230 * time.Minute), Limit: MaxLimit}
	first, err := c.Query(t.Context(), f)
	if err != nil || len(first) != MaxLimit || first[0].ID != "g0500" || first[0].Message != strings.Repeat(`"`, maxMessage)+" ... (cut at 4096 bytes)" {
		t.Fatalf("the first page: %d lines, %v", len(first), err)
	}
	f.To, f.Before = first[0].Timestamp, first[0].ID
	second, err := c.Query(t.Context(), f)
	if err != nil || len(second) != 500 || second[0].ID != "g0000" || second[499].ID != "g0499" {
		t.Errorf("the second page: %d lines, %v", len(second), err)
	}
	es, err := c.Query(t.Context(), Filter{Service: "wotan", From: at.Add(-time.Hour), To: at.Add(time.Minute), Limit: 1})
	if err != nil || len(es) != 1 || es[0].Host != "west" || es[0].Service != "unheaded-wotan" || es[0].Level != "warn" ||
		es[0].Message != "http_request_failed" || es[0].Fields["status_code"] != json.Number("403") || at.Sub(es[0].Timestamp) > 5*time.Minute || es[0].Timestamp.After(at) {
		t.Errorf("a whole line: %+v %v", es, err)
	}
	if s, err := c.Services(t.Context(), at.Add(-time.Hour)); err != nil || strings.Join(s, " ") != "huginn.service kernel sudo unheaded-akira unheaded-dashboard unheaded-kev-poller.service unheaded-wotan" {
		t.Errorf("services: %v %v", s, err)
	}
	wrong, err := NewClickHouse(addr, defaultUser, "not the password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrong.Query(t.Context(), Filter{From: at, To: at, Limit: 1}); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "516") {
		t.Errorf("a wrong password: %v", err)
	}
}
