// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package logsource

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPlacementsAsksOneFixedStatement(t *testing.T) {
	f := &fake{}
	c := f.reader(t)
	since := now.Add(-15 * time.Minute)
	if _, err := c.Placements(t.Context(), since, 500); err != nil {
		t.Fatal(err)
	}
	if f.body != queryPlacements {
		t.Errorf("the statement is not the fixed one:\n%s", f.body)
	}
	for _, word := range []string{"INSERT", "ALTER", "CREATE", "DROP", "message"} {
		if strings.Contains(strings.ToUpper(queryPlacements), strings.ToUpper(word)) {
			t.Errorf("the statement has %q: it reads which unit logged where, no line and nothing else", word)
		}
	}
	q := f.request.URL.Query()
	if q.Get("param_from") != strconv.FormatInt(since.UnixMilli(), 10) || q.Get("param_limit") != "500" || len(q) != 2 {
		t.Errorf("parameters: %v", q)
	}
	if f.request.Method != http.MethodPost || f.request.Header.Get("X-ClickHouse-User") != "dashboard_logs" {
		t.Errorf("%s %v", f.request.Method, f.request.Header)
	}
}

// The reader's ClickHouse profile refuses a result over 1000 rows, so no
// caller can ask for more, or for none.
func TestPlacementsLimitStaysInsideTheProfile(t *testing.T) {
	for asked, want := range map[int]string{0: "1", -5: "1", 1: "1", 1000: "1000", 1001: "1000", 1 << 30: "1000"} {
		f := &fake{}
		if _, err := f.reader(t).Placements(t.Context(), now, asked); err != nil {
			t.Fatal(err)
		}
		if got := f.request.URL.Query().Get("param_limit"); got != want {
			t.Errorf("limit %d was sent as %s, want %s", asked, got, want)
		}
	}
	if MaxPlacements != 1000 {
		t.Errorf("MaxPlacements = %d: config/clickhouse/dashboard-logs-user.sh sets max_result_rows = 1000", MaxPlacements)
	}
}

func TestPlacementsReadsRows(t *testing.T) {
	f := &fake{answer: `{"host":"west","unit":"unheaded-wotan","lines":"120","last":"1797368399000"}
{"host":"east","unit":"unheaded-dashboard.service","lines":"7","last":"1797368000000"}
{"host":"","unit":"orphan","lines":"1","last":"1797368000000"}
{"host":"east","unit":"","lines":"1","last":"1797368000000"}
`}
	got, err := f.reader(t).Placements(t.Context(), now.Add(-time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []Placement{
		{Host: "west", Unit: "unheaded-wotan", Lines: 120, Last: time.UnixMilli(1797368399000).UTC()},
		{Host: "east", Unit: "unheaded-dashboard.service", Lines: 7, Last: time.UnixMilli(1797368000000).UTC()},
	}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestPlacementsFromAStoreThatFails(t *testing.T) {
	for name, f := range map[string]*fake{
		"a refusal":            {status: 500, header: http.Header{"X-Clickhouse-Exception-Code": {"396"}}, answer: "Code: 396. DB::Exception: secret statement text"},
		"text behind the rows": {answer: `{"host":"west","unit":"a","lines":"1","last":"1"}` + "\nCode: 159. DB::Exception: Timeout exceeded"},
		"a count not a number": {answer: `{"host":"west","unit":"a","lines":"many","last":"1"}`},
		"a time not a number":  {answer: `{"host":"west","unit":"a","lines":"1","last":"now"}`},
	} {
		got, err := f.reader(t).Placements(t.Context(), now, 10)
		if !errors.Is(err, ErrUnavailable) || got != nil {
			t.Errorf("%s: %+v %v", name, got, err)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the store's text is in the error: %v", name, err)
		}
	}
}

// The store of today can say it; the interface the log viewer reads is not
// widened for it.
func TestClickHousePlaces(t *testing.T) {
	var src Source = (&fake{}).reader(t)
	if _, ok := src.(Placer); !ok {
		t.Fatal("ClickHouse is no Placer")
	}
}
