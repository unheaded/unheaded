// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/compliance/crosswalk"
	"unheaded/pkg/compliance/crosswalk/collect"
	"unheaded/pkg/compliance/well"
)

type fakeRecorder struct {
	seen []well.ExpectationsSeen
	err  error
}

func (f *fakeRecorder) RecordExpectations(_ context.Context, s well.ExpectationsSeen) (well.ExpectationsRecorded, error) {
	f.seen = append(f.seen, s)
	if f.err != nil {
		return well.ExpectationsRecorded{}, f.err
	}
	return well.ExpectationsRecorded{Lasting: len(s.Lasting)}, nil
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func reading(host string, lasting ...string) *collect.ExpectationsReading {
	t0 := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
	r := &collect.ExpectationsReading{Host: host, SeenAt: t0.Add(time.Hour), States: map[string]string{host + "/unit/fine": "present"}, SinceKnown: true}
	for _, s := range lasting {
		r.States[s] = "missing"
		r.Lasting = append(r.Lasting, collect.LastingFinding{Signal: s, Kind: "unit", FirstSeen: t0, Window: 5 * time.Minute, Absence: "the application is down and nobody can log in"})
	}
	return r
}

func TestRecordExpectations(t *testing.T) {
	probes := func() *collect.HostProbes {
		return &collect.HostProbes{
			NoVerdict: []string{"east: expectations-present: no status file"},
			Readings: map[string]any{
				"west:expectations-present": reading("west", "west/unit/app"),
				"west:another-probe":        "not a reading",
				"east:other":                reading("east", "east/unit/app"),
			},
		}
	}
	// With a writer: the reading goes to the Well as it was read, and only
	// this probe's.
	var errOut bytes.Buffer
	rec := &fakeRecorder{}
	closed := 0
	open := func(context.Context) (expectationsRecorder, func(), error) { return rec, func() { closed++ }, nil }
	recordExpectations(context.Background(), probes(), env(map[string]string{"WELL_OPS_PASSWORD": "x"}), &errOut, open)
	if len(rec.seen) != 1 || closed != 1 {
		t.Fatalf("%d readings recorded, %d connections closed", len(rec.seen), closed)
	}
	got := rec.seen[0]
	want := reading("west", "west/unit/app")
	if got.Host != "west" || !got.SeenAt.Equal(want.SeenAt) || got.States["west/unit/app"] != "missing" || len(got.Lasting) != 1 {
		t.Fatalf("recorded %+v", got)
	}
	if l := got.Lasting[0]; l.Signal != "west/unit/app" || l.Kind != "unit" || !l.FirstSeen.Equal(want.Lasting[0].FirstSeen) || l.Window != 5*time.Minute || l.Absence != want.Lasting[0].Absence {
		t.Errorf("finding %+v", l)
	}
	for _, w := range []string{"no verdict: east: expectations-present: no status file", "west: recorded in The Well: 1 lasting, 0 cleared, 0 withdrawn"} {
		if !strings.Contains(errOut.String(), w) {
			t.Errorf("stderr does not say %q:\n%s", w, errOut.String())
		}
	}

	// Without one: no connection is asked for, and that the findings are in
	// the evidence only is said.
	errOut.Reset()
	opened := 0
	recordExpectations(context.Background(), probes(), env(nil), &errOut, func(context.Context) (expectationsRecorder, func(), error) {
		opened++
		return nil, nil, errors.New("must not be called")
	})
	if opened != 0 || !strings.Contains(errOut.String(), "west: 1 past their window, in the evidence only") {
		t.Errorf("opened %d times; stderr:\n%s", opened, errOut.String())
	}

	// A Well that does not answer, and one that refuses the reading: said,
	// and nothing else stops.
	errOut.Reset()
	recordExpectations(context.Background(), probes(), env(map[string]string{"WELL_OPS_PASSWORD": "x"}), &errOut,
		func(context.Context) (expectationsRecorder, func(), error) { return nil, nil, errors.New("no route") })
	if !strings.Contains(errOut.String(), "not recorded in The Well: no route") {
		t.Errorf("stderr:\n%s", errOut.String())
	}
	errOut.Reset()
	recordExpectations(context.Background(), probes(), env(map[string]string{"WELL_OPS_PASSWORD": "x"}), &errOut,
		func(context.Context) (expectationsRecorder, func(), error) {
			return &fakeRecorder{err: errors.New("refused")}, func() {}, nil
		})
	if !strings.Contains(errOut.String(), "west NOT recorded: refused") {
		t.Errorf("stderr:\n%s", errOut.String())
	}

	// No reading at all: nothing is opened even with a writer.
	opened = 0
	recordExpectations(context.Background(), &collect.HostProbes{}, env(map[string]string{"WELL_OPS_PASSWORD": "x"}), &errOut,
		func(context.Context) (expectationsRecorder, func(), error) { opened++; return rec, func() {}, nil })
	if opened != 0 {
		t.Error("a connection was opened for nothing")
	}
}

func TestStatusMaxAge(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"": 3 * time.Minute, "6m": 6 * time.Minute, "1m": time.Minute, "1h": time.Hour,
		"59s": 3 * time.Minute, "61m": 3 * time.Minute, "soon": 3 * time.Minute, "-5m": 3 * time.Minute, "0": 3 * time.Minute,
	} {
		var errOut bytes.Buffer
		got := statusMaxAge(env(map[string]string{statusMaxAgeEnv: v}), &errOut)
		if got != want {
			t.Errorf("%q: %s, want %s", v, got, want)
		}
		if refused := v != "" && want == 3*time.Minute && v != "3m"; refused != (errOut.Len() > 0) {
			t.Errorf("%q: said %q", v, errOut.String())
		}
	}
}

// The registry is read only when the catalog names the probe, and the
// repository's own loads with a warden's rows for west.
func TestExpectedSignals(t *testing.T) {
	var errOut bytes.Buffer
	other := []crosswalk.Source{{Kind: crosswalk.KindHostProbe, Ref: "west:auditd-running"}, {Kind: crosswalk.KindGateScript, Ref: "expectations-present"}}
	if e := expectedSignals("/nonexistent", other, env(nil), &errOut); e != nil || errOut.Len() != 0 {
		t.Errorf("a catalog without the probe read the registry: %v %q", e, errOut.String())
	}
	named := []crosswalk.Source{{Kind: crosswalk.KindHostProbe, Ref: "west:" + expectationsProbe}}
	if e := expectedSignals("/nonexistent", named, env(nil), &errOut); e != nil || !strings.Contains(errOut.String(), "no host can pass") {
		t.Errorf("a registry that is not there: %v %q", e, errOut.String())
	}
	errOut.Reset()
	e := expectedSignals("../..", []crosswalk.Source{{Kind: crosswalk.KindHostProbe, Ref: expectationsProbe}}, env(map[string]string{statusMaxAgeEnv: "9m"}), &errOut)
	if e == nil {
		t.Fatalf("the repository's registry: %s", errOut.String())
	}
	if e.MaxAge != 9*time.Minute {
		t.Errorf("max age %s", e.MaxAge)
	}
	west := e.Hosts["west"]
	unit, ok := west["west/unit/unheaded-warden"]
	if !ok || !unit.Judged || unit.Kind != "unit" || unit.Window <= 0 || len(unit.Absence) < 20 {
		t.Errorf("west/unit/unheaded-warden: %+v (%v)", unit, ok)
	}
	if a, ok := west["west/artifact/sbom"]; !ok || a.Judged {
		t.Errorf("an artifact row is CI's, not the warden's: %+v (%v)", a, ok)
	}
	if _, ok := e.Hosts["pihole"]; ok {
		t.Error("the Pi-hole has no warden, and got rows of its own")
	}
	// West's warden answers for the hosts that have none: their rows are
	// among west's.
	watched := 0
	for signal := range west {
		if strings.HasPrefix(signal, "pihole/") || strings.HasPrefix(signal, "lan/") {
			watched++
		}
	}
	if watched == 0 {
		t.Error("no row of the Pi-hole or the LAN among west's: only a host's own rows were taken")
	}
	// A row that is planned is owed by nobody yet, whatever could judge it.
	planned, ok := e.Hosts["east"]["east/unit/unheaded-warden"]
	if !ok || planned.Judged {
		t.Errorf("east/unit/unheaded-warden is planned: %+v (%v)", planned, ok)
	}
	judged := 0
	for _, s := range west {
		if s.Judged {
			judged++
		}
	}
	if judged < 50 {
		t.Errorf("%d rows for west's warden to judge", judged)
	}
}
