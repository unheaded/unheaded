// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package hub

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk/memdisk"
	"unheaded/pkg/auditstream/spool"
)

func TestFilter(t *testing.T) {
	f := Filter{Sources: []string{"audit_events"}, Units: []string{"zhen-agentd.service"}}
	for name, c := range map[string]struct {
		r    auditstream.Record
		want bool
	}{
		"a source":               {auditstream.Record{Source: "audit_events", Data: []byte(`{}`)}, true},
		"another":                {auditstream.Record{Source: "exec", Data: []byte(`{}`)}, false},
		"a decision":             {auditstream.Record{Source: "journal", Data: []byte(`{"unit":"zhen-agentd.service","auth":{"result":"allowed"}}`)}, true},
		"of another unit":        {auditstream.Record{Source: "journal", Data: []byte(`{"unit":"unheaded-tyrin.service","auth":{"result":"allowed"}}`)}, false},
		"sudo":                   {auditstream.Record{Source: "journal", Data: []byte(`{"id":"sudo","msg":"x"}`)}, false},
		"what a source lost":     {auditstream.Own{Kind: auditstream.KindLost, Source: "audit_events"}.Record(time.Now()), true},
		"what another lost":      {auditstream.Own{Kind: auditstream.KindLost, Source: "exec"}.Record(time.Now()), false},
		"the program's own beat": {auditstream.Own{Kind: auditstream.KindBeat}.Record(time.Now()), false},
	} {
		if got := f.takes(&auditstream.Line{Record: c.r}); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func testHub(t *testing.T) *Hub {
	t.Helper()
	open := func(stream, placeOf string) *spool.Spool {
		s, err := spool.Open(memdisk.New(), spool.Options{Stream: stream, Max: 1 << 20, PlaceOf: placeOf})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	return &Hub{Sender: "west", Full: Road{Spool: open("west/full", "")}, Part: &Road{Spool: open("west/zhen", "full")}, Filter: Filter{Sources: []string{"a"}},
		Log: func(string) {}, Now: time.Now, Pause: time.Millisecond,
		places: map[string]string{}, waiting: map[string]time.Time{}, told: map[string]time.Time{}, failing: map[string]string{}, read: map[string]int64{}, lost: map[string]int64{}}
}

func places(t *testing.T, s *spool.Spool) (out []string) {
	t.Helper()
	for c := s.Oldest(); ; {
		got, err := c.Next(1 << 20)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) == 0 {
			return out
		}
		for _, r := range got {
			if r.Source == "a" {
				out = append(out, string(r.Data))
			}
		}
	}
}

// The program ended after full began a new life. Whether the old one had been
// passed on to its end decides what is brought over: never too little.
func TestHub_FindInANewLife(t *testing.T) {
	for _, passed := range []bool{true, false} {
		h := testHub(t)
		var want []string
		add := func(i int) {
			t.Helper()
			want = append(want, fmt.Sprintf(`{"i":%d}`, i))
			if err := h.Full.Spool.Append(true, auditstream.Record{Source: "a", Place: fmt.Sprint(i), Data: []byte(want[len(want)-1])}); err != nil {
				t.Fatal(err)
			}
		}
		bring := func() {
			t.Helper()
			if err := h.find(); err != nil {
				t.Fatal(err)
			}
			if err := h.drain(); err != nil {
				t.Fatal(err)
			}
		}
		add(1)
		add(2)
		bring()
		if !passed {
			add(3)
		}
		if err := h.Full.Spool.Renew("test", nil); err != nil {
			t.Fatal(err)
		}
		h.made = auditstream.Head{}
		add(4)
		bring()
		if !passed {
			want = slices.Concat(want[:2], want) // twice rather than not at all
		}
		if got := places(t, h.Part.Spool); !slices.Equal(got, want) {
			t.Errorf("passed on %v: %v, want %v", passed, got, want)
		}
	}
}

// What no line can hold is said, and what stands beside it is kept.
func TestHub_ARecordNoLineHolds(t *testing.T) {
	h := testHub(t)
	rec := func(d string) auditstream.Record {
		return auditstream.Record{Source: "a", Place: "p", Data: []byte(d)}
	}
	if err := h.put("a")(context.Background(), []auditstream.Record{rec(`{"i":1}`), rec(`{"i":`), rec(`{"i":3}`)}, "q"); err != nil {
		t.Fatal(err)
	}
	if got := places(t, h.Full.Spool); !slices.Equal(got, []string{`{"i":1}`, `{"i":3}`}) || h.lost["a"] != 1 || h.places["a"] != "q" {
		t.Errorf("%v, lost %v, places %v", got, h.lost, h.places)
	}
}
