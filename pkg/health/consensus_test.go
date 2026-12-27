// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package health

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The bands are CLAUDE.md's (Cross-Service Health Monitoring).
func TestSeverityFor(t *testing.T) {
	for _, tc := range []struct {
		rate float64
		want Severity
	}{
		{0, SeverityOK}, {0.1249, SeverityOK},
		{0.125, SeverityWarn}, {0.3749, SeverityWarn},
		{0.375, SeverityError}, {0.6249, SeverityError},
		{0.625, SeverityCritical}, {0.8749, SeverityCritical},
		{0.875, SeverityPanic}, {1, SeverityPanic},
	} {
		if got := SeverityFor(tc.rate); got != tc.want {
			t.Errorf("SeverityFor(%v) = %s, want %s", tc.rate, got, tc.want)
		}
	}
}

func report(svc, reporter string, healthy bool, at time.Time) HealthReport {
	return HealthReport{Service: svc, Reporter: reporter, Healthy: healthy, Timestamp: at}
}

// Consensus is the share of distinct reporters whose latest fresh report
// says failing, not the share of one reporter's recent checks (which is what
// Akira computed and called TotalReporters).
func TestBallot_TallyIsAShareOfReporters(t *testing.T) {
	now := time.Now()
	b := NewBallot()
	// Three reporters on "wotan": two see it failing.
	b.Record(report("wotan", "west", false, now))
	b.Record(report("wotan", "east", false, now))
	b.Record(report("wotan", "north", true, now))
	// One reporter repeating itself does not become three votes.
	for i := 0; i < 5; i++ {
		b.Record(report("kanban", "west", false, now.Add(-time.Duration(i)*time.Second)))
	}
	b.Record(report("kanban", "east", true, now))

	got := map[string]Verdict{}
	for _, v := range b.Tally(now) {
		got[v.Service] = v
	}
	w := got["wotan"]
	if w.Reporters != 3 || w.Failing != 2 || w.Severity != SeverityCritical || !w.Remediate {
		t.Errorf("wotan = %+v, want 2 of 3 failing, CRITICAL, remediate (2/3 >= threshold)", w)
	}
	if fmt.Sprint(w.FailingReporters) != "[east west]" {
		t.Errorf("wotan failing reporters = %v, want [east west]", w.FailingReporters)
	}
	k := got["kanban"]
	if k.Reporters != 2 || k.Failing != 1 || k.Severity != SeverityError || k.Remediate {
		t.Errorf("kanban = %+v, want 1 of 2 failing, ERROR, no remediation", k)
	}
}

// A reporter's latest report is its vote; an older one arriving late does
// not overwrite it, and a vote expires after ReportFreshness.
func TestBallot_LatestFreshReportCounts(t *testing.T) {
	now := time.Now()
	b := NewBallot()
	b.Record(report("sophia", "west", true, now))
	b.Record(report("sophia", "west", false, now.Add(-time.Minute))) // late, older
	b.Record(report("sophia", "east", false, now.Add(-ReportFreshness-time.Second)))
	vs := b.Tally(now)
	if len(vs) != 1 || vs[0].Reporters != 1 || vs[0].Failing != 0 || vs[0].Severity != SeverityOK {
		t.Fatalf("sophia = %+v, want 1 fresh healthy reporter", vs)
	}
	// Once every vote is stale the service has no verdict at all.
	if vs := b.Tally(now.Add(ReportFreshness + time.Second)); len(vs) != 0 {
		t.Errorf("all stale: %+v, want no verdicts", vs)
	}
	// Reports without a service or reporter are not votes.
	b.Record(report("y", "west", true, now))
	b.Record(report("", "west", false, now))
	b.Record(report("x", "", false, now))
	if vs := b.Tally(now); len(vs) != 1 || vs[0].Service != "y" {
		t.Errorf("anonymous reports counted: %+v", vs)
	}
}

// A vote counts from when it arrived if its timestamp is later than that: a
// reporter whose clock runs an hour ahead (or a report dated anywhere) gets
// three sweeps like everyone else, not an hour more, and does not shut out
// its own later reports.
func TestBallot_FutureDatedReportGetsThreeSweeps(t *testing.T) {
	now := time.Now()
	b := NewBallot()
	b.now = func() time.Time { return now }
	b.Record(report("captain", "skewed", false, now.Add(time.Hour)))
	b.Record(report("captain", "west", true, now))

	vs := b.Tally(now.Add(ReportFreshness + time.Second))
	if len(vs) != 0 {
		t.Fatalf("after three sweeps of silence: %+v, want no verdict (the skewed reporter stopped reporting)", vs)
	}

	// While it is fresh, the reporter's next report (on our clock) replaces it.
	b.Record(report("captain", "skewed", false, now.Add(time.Hour)))
	b.now = func() time.Time { return now.Add(time.Minute) }
	b.Record(report("captain", "skewed", true, now.Add(time.Minute)))
	vs = b.Tally(now.Add(time.Minute))
	if len(vs) != 1 || vs[0].Failing != 0 {
		t.Errorf("verdict = %+v, want the newer healthy report as skewed's vote", vs)
	}
}

func TestBallot_RecordPeerCapsNames(t *testing.T) {
	now := time.Now()
	b := NewBallot()
	for i := range MaxPeerServices {
		if !b.RecordPeer(report(fmt.Sprintf("svc-%d", i), "east", true, now)) {
			t.Fatalf("service %d refused below the cap", i)
		}
	}
	if b.RecordPeer(report("one-too-many", "east", true, now)) {
		t.Fatal("a service past MaxPeerServices was taken")
	}
	// A name already on the ballot keeps voting at the cap.
	if !b.RecordPeer(report("svc-0", "east", false, now.Add(time.Second))) {
		t.Fatal("a known service refused at the cap")
	}
	if !b.RecordPeer(report("svc-0", "north", false, now.Add(time.Second))) {
		t.Fatal("a new reporter on a known service refused at the services cap")
	}

	b = NewBallot()
	for i := range MaxPeerReporters {
		if !b.RecordPeer(report("wotan", fmt.Sprintf("node-%d", i), true, now)) {
			t.Fatalf("reporter %d refused below the cap", i)
		}
	}
	if b.RecordPeer(report("wotan", "one-too-many", false, now)) {
		t.Fatal("a reporter past MaxPeerReporters was taken")
	}
	if !b.RecordPeer(report("wotan", "node-0", false, now.Add(time.Second))) {
		t.Fatal("a known reporter refused at the cap")
	}
}

func TestBallot_RecordPeerRefusesLongNamesAndCutsErrors(t *testing.T) {
	now := time.Now()
	b := NewBallot()
	long := strings.Repeat("n", MaxPeerNameBytes+1)
	if b.RecordPeer(report(long, "east", true, now)) || b.RecordPeer(report("wotan", long, true, now)) {
		t.Fatal("a name past MaxPeerNameBytes was taken")
	}
	r := report("wotan", "east", false, now)
	r.Error = strings.Repeat("é", MaxPeerErrorBytes)
	if !b.RecordPeer(r) {
		t.Fatal("report refused")
	}
	got := b.latest["wotan"]["east"].Error
	if len(got) > MaxPeerErrorBytes || !utf8.ValidString(got) {
		t.Fatalf("error kept %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
}

// Peers cannot crowd out this node: its own votes are not subject to the cap.
func TestBallot_OwnVotesPassTheCap(t *testing.T) {
	now := time.Now()
	b := NewBallot()
	for i := range MaxPeerServices {
		b.RecordPeer(report(fmt.Sprintf("svc-%d", i), "east", true, now))
	}
	b.Record(report("wotan", "west", false, now))
	found := false
	for _, v := range b.Tally(now) {
		found = found || v.Service == "wotan"
	}
	if !found {
		t.Fatal("this node's vote was lost to a full ballot")
	}
}

// A stale name gives its place back at the next tally.
func TestBallot_StalePeerNamesFreeTheirPlace(t *testing.T) {
	now := time.Now()
	b := NewBallot()
	for i := range MaxPeerServices {
		b.RecordPeer(report(fmt.Sprintf("svc-%d", i), "east", true, now))
	}
	b.Tally(now.Add(ReportFreshness + time.Second))
	if !b.RecordPeer(report("later", "east", true, now)) {
		t.Fatal("expired names still hold the ballot")
	}
}

// Our clock is set back an hour: a peer's vote from before the step gets
// three sweeps from now, not an hour, and does not shut out its later votes.
func TestBallot_AClockSetBackDoesNotKeepAVoteFresh(t *testing.T) {
	b := NewBallot()
	before := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	after := before.Add(-time.Hour)
	b.now = func() time.Time { return before }
	b.Record(HealthReport{Service: "wotan", Reporter: "east", Healthy: true, Timestamp: before})
	b.Tally(after)
	b.now = func() time.Time { return after.Add(30 * time.Second) }
	b.Record(HealthReport{Service: "wotan", Reporter: "east", Healthy: false, Timestamp: after.Add(30 * time.Second)})
	if v := b.Tally(after.Add(30 * time.Second)); len(v) != 1 || v[0].Failing != 1 {
		t.Fatalf("verdicts %+v, want the vote cast after the step", v)
	}

	b = NewBallot()
	b.now = func() time.Time { return before }
	b.Record(HealthReport{Service: "wotan", Reporter: "east", Healthy: true, Timestamp: before})
	b.Tally(after)
	if v := b.Tally(after.Add(ReportFreshness + time.Second)); len(v) != 0 {
		t.Fatalf("verdicts %+v, want none: the reporter went quiet", v)
	}
}
