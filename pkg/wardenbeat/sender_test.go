// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package wardenbeat

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/expectations"
)

const boot = "0f3c9f0e-7b1a-4c56-9d1e-2a4b6c8d0e1f"

var noon = time.Date(2026, 12, 26, 18, 0, 0, 0, time.UTC)

func found() expectations.Beat {
	return expectations.Beat{Host: "west", BootID: boot, Checked: 10}
}

// rig is a sender with two mailers a test answers for.
type rig struct {
	t       *testing.T
	s       *Sender
	now     time.Time
	own     []Reply // the own mailer's next answers; the last one stays
	got     map[string][]expectations.Beat
	order   []string
	waits   int
	saved   []Memory
	receipt string
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, now: noon, got: map[string][]expectations.Beat{}}
	r.s = &Sender{Own: &Target{"west", "a"}, Peers: []Target{{"east", "b"}},
		Now: func() time.Time { return r.now }, Wait: func(context.Context) { r.waits++ }, Receipt: func() string { return r.receipt },
		Save: func(m Memory) { r.saved = append(r.saved, m) }}
	r.s.Post = func(_ context.Context, to Target, body []byte) Reply {
		b, err := expectations.DecodeBeat(strings.NewReader(string(body)))
		if err != nil {
			t.Fatalf("a body that is no beat: %v", err)
		}
		r.got[to.Host] = append(r.got[to.Host], b)
		r.order = append(r.order, to.Host)
		if to.Host != "west" {
			return Reply{Outcome: Taken}
		}
		a := r.own[0]
		if len(r.own) > 1 {
			r.own = r.own[1:]
		}
		return a
	}
	return r
}

func (r *rig) round(leaving bool) expectations.Beat {
	r.t.Helper()
	if _, err := r.s.Round(r.t.Context(), found(), leaving); err != nil {
		r.t.Fatal(err)
	}
	r.now = r.now.Add(2 * time.Minute)
	east := r.got["east"]
	return east[len(east)-1]
}

func primary(day string) Reply {
	return Reply{Outcome: Taken, Answer: &expectations.BeatAnswer{DigestDay: day,
		Path: expectations.AlertPath{State: expectations.PathNoRelay, Since: 77, Owed: 2, Open: 5, LastReceipt: 70, Role: expectations.RolePrimary}}}
}

// The own mailer is asked first, and what it says goes to the other host in
// the same round, as it stands: since, owed and open among it.
func TestTheOwnMailersWordIsCarriedAsItIs(t *testing.T) {
	r := newRig(t)
	r.own = []Reply{primary("2026-12-25")}
	b := r.round(false)
	if !slices.Equal(r.order, []string{"west", "east"}) {
		t.Fatalf("asked in the order %v", r.order)
	}
	if b.Path != primary("").Answer.Path || b.DigestDay != "2026-12-25" {
		t.Errorf("east was told %+v, day %q", b.Path, b.DigestDay)
	}
	if first := r.got["west"][0]; first.Path.State != expectations.PathUnknown || first.Path.Role != "" {
		t.Errorf("before the first ask the word is unknown with no role, not %+v", first.Path)
	}
}

// "no-answer" only when nothing answered, twice. The role and the day stay.
func TestNoAnswerIsSaidOnlyOfSilence(t *testing.T) {
	r := newRig(t)
	r.own = []Reply{primary("2026-12-26")}
	r.round(false)

	// Silent once, then there: a mailer that was being restarted.
	r.own = []Reply{{Outcome: Silent}, primary("2026-12-26")}
	if b := r.round(false); r.waits != 1 || b.Path.State != expectations.PathNoRelay {
		t.Errorf("after one silent ask: %d waits, %+v", r.waits, b.Path)
	}
	r.own = []Reply{{Outcome: Silent}}
	b := r.round(false)
	if b.Path != (expectations.AlertPath{State: expectations.PathNoAnswer, Role: expectations.RolePrimary}) || b.DigestDay != "2026-12-26" {
		t.Errorf("after two silent asks: %+v, day %q", b.Path, b.DigestDay)
	}
	// It answers and refuses: it runs. No role, on which the standby holds.
	for _, refusal := range []Reply{{Outcome: Refused, Why: "status 401"}, {Outcome: Taken}} {
		r.own = []Reply{refusal}
		waits := r.waits
		if b = r.round(false); b.Path != (expectations.AlertPath{State: expectations.PathUnknown}) || b.DigestDay != "2026-12-26" || r.waits != waits {
			t.Errorf("after %+v: %+v, day %q", refusal, b.Path, b.DigestDay)
		}
	}
	// Silent after a refusal: the role is remembered all the same.
	r.own = []Reply{{Outcome: Silent}}
	if b = r.round(false); b.Path.Role != expectations.RolePrimary {
		t.Errorf("the role is lost across a refusal: %+v", b.Path)
	}
}

// The day never goes back, and the mailer's own receipts move it on.
func TestTheDigestDay(t *testing.T) {
	r := newRig(t)
	r.own = []Reply{primary("2026-12-26")}
	r.round(false)
	r.own = []Reply{primary("2026-12-24")}
	if b := r.round(false); b.DigestDay != "2026-12-26" {
		t.Errorf("the day went back to %q", b.DigestDay)
	}
	// The mailer sent the next day's digest and stopped before it was asked.
	r.now = noon.Add(24 * time.Hour)
	r.own, r.receipt = []Reply{{Outcome: Silent}}, "2026-12-27"
	if b := r.round(false); b.Path.State != expectations.PathNoAnswer || b.DigestDay != "2026-12-27" {
		t.Errorf("a receipt of today and no answer: %+v, day %q", b.Path, b.DigestDay)
	}
	// A receipt of a day to come would make the other mailer refuse the beat.
	r.receipt = "2027-03-01"
	if b := r.round(false); b.DigestDay != "2026-12-27" {
		t.Errorf("a day to come is carried: %q", b.DigestDay)
	}
	r.s.Mem.DigestDay = "2027-03-01"
	r.receipt = ""
	if b := r.round(false); b.DigestDay != "" {
		t.Errorf("a remembered day to come is carried: %q", b.DigestDay)
	}
}

// A day heard under a clock that was ahead is forgotten when the clock is right
// again: kept, it would hide the true days, and the other host would send too.
func TestADayToComeHidesNoTrueOne(t *testing.T) {
	r := newRig(t)
	r.now = noon.Add(60 * 24 * time.Hour)
	r.own = []Reply{primary("2027-02-24")}
	if b := r.round(false); b.DigestDay != "2027-02-24" {
		t.Fatalf("under the clock of that day: %q", b.DigestDay)
	}
	r.now = noon
	r.own = []Reply{primary("2026-12-26")}
	if b := r.round(false); b.DigestDay != "2026-12-26" {
		t.Errorf("after the clock was set back: %q", b.DigestDay)
	}
	r.own = []Reply{primary("2027-02-24")}
	if b := r.round(false); b.DigestDay != "2026-12-26" {
		t.Errorf("a day to come took the true one's place: %q", b.DigestDay)
	}
}

// The sequence begins at the clock, moves on across a restart with and without
// the file, and does not go back with the clock.
func TestTheSequence(t *testing.T) {
	r := newRig(t)
	r.own = []Reply{primary("")}
	first := r.round(false).Sequence
	if first != uint64(noon.Unix()) {
		t.Errorf("the sequence begins at %d, not at the clock", first)
	}
	if second := r.round(false).Sequence; second <= first {
		t.Errorf("%d after %d", second, first)
	}
	last := r.saved[len(r.saved)-1]
	if last.Seq != r.s.Mem.Seq || r.saved[0].Seq != first {
		t.Errorf("saved %+v", r.saved)
	}
	r.s.Mem = Memory{} // a warden that lost its file
	if again := r.round(false).Sequence; again <= last.Seq {
		t.Errorf("%d after a lost file, %d before", again, last.Seq)
	}
	high := r.s.Mem.Seq
	r.now = noon.Add(-24 * time.Hour)
	if back := r.round(false).Sequence; back != high+1 {
		t.Errorf("%d after %d with the clock set back", back, high)
	}
}

// A clock that was set back leaves nothing in a beat that lies ahead of it.
func TestNoTimeInABeatIsAheadOfTheClock(t *testing.T) {
	r := newRig(t)
	ahead := noon.Add(20 * time.Hour).Unix()
	a := primary("")
	a.Answer.Path.LastReceipt, a.Answer.Path.Since = ahead, ahead
	r.own = []Reply{a}
	b := found()
	b.Missing, b.Findings = 1, []expectations.BeatFinding{{Signal: "west/unit/app", Since: ahead}}
	if _, err := r.s.Round(t.Context(), b, false); err != nil {
		t.Fatal(err)
	}
	got, now := r.got["east"][0], noon.Unix()
	if got.Path.LastReceipt != now || got.Path.Since != now || got.Findings[0].Since != now || b.Findings[0].Since != ahead {
		t.Errorf("sent at %d: %+v; the cycle's own list %+v", now, got, b.Findings)
	}
}

// The goodbye: the own mailer is asked once, both are told that the host
// leaves, and one silent ask is no word that would make the other mailer send.
func TestTheGoodbye(t *testing.T) {
	r := newRig(t)
	r.own = []Reply{primary("2026-12-25")}
	r.round(false)
	r.own = []Reply{primary("2026-12-26")}
	b := r.round(true)
	if !b.Leaving || !r.got["west"][1].Leaving || b.DigestDay != "2026-12-26" || b.Path.State != expectations.PathNoRelay {
		t.Errorf("the goodbye: %+v", b)
	}
	r.own = []Reply{{Outcome: Silent}}
	if b = r.round(true); r.waits != 0 || b.Path != (expectations.AlertPath{State: expectations.PathUnknown}) || b.DigestDay != "2026-12-26" {
		t.Errorf("a goodbye with a silent mailer: %d waits, %+v, day %q", r.waits, b.Path, b.DigestDay)
	}
	// Known to be gone before: it still is.
	r.own = []Reply{{Outcome: Silent}}
	r.round(false)
	if b = r.round(true); b.Path.State != expectations.PathNoAnswer {
		t.Errorf("known to be silent before the goodbye: %+v", b.Path)
	}
}

// A round that is cut short says nothing it does not know.
func TestACutRoundChangesNothing(t *testing.T) {
	r := newRig(t)
	r.own = []Reply{primary("2026-12-26")}
	r.round(false)
	ctx, cancel := context.WithCancel(t.Context())
	r.own = []Reply{{Outcome: Silent}}
	r.s.Wait = func(context.Context) { cancel() }
	res, err := r.s.Round(ctx, found(), false)
	if err != nil || len(res) != 1 || res[0].Reply.Outcome != Canceled || len(r.got["east"]) != 1 {
		t.Fatalf("%v %+v, east has %d beats", err, res, len(r.got["east"]))
	}
	r.own = []Reply{primary("2026-12-26")}
	r.s.Wait = func(context.Context) {}
	r.round(false)
	if w := r.got["west"]; w[len(w)-1].Path.State != expectations.PathNoRelay {
		t.Errorf("a cut round was taken for silence: %+v", w[len(w)-1].Path)
	}
}

// A peer that does not answer is in the results and in no beat.
func TestAFailedPeerIsNotReported(t *testing.T) {
	r := newRig(t)
	r.own = []Reply{primary("")}
	post := r.s.Post
	r.s.Post = func(ctx context.Context, to Target, body []byte) Reply {
		if rep := post(ctx, to, body); to.Host == "west" {
			return rep
		}
		return Reply{Outcome: Silent, Why: "nothing listens there"}
	}
	res, err := r.s.Round(t.Context(), found(), false)
	if err != nil || len(res) != 2 || res[1].Own || res[1].Reply.Outcome != Silent || r.waits != 0 {
		t.Fatalf("%v %+v, %d waits", err, res, r.waits)
	}
	r.round(false)
	if w := r.got["west"]; w[len(w)-1].Path != primary("").Answer.Path {
		t.Errorf("a silent peer changed the beat: %+v", w[len(w)-1])
	}
}

// A digest that goes while the mailer is asked, by a mailer that then stops:
// the receipts are looked at again after the ask, so the other host is told in
// this round and not in the next.
func TestAReceiptWrittenDuringTheAsk(t *testing.T) {
	r := newRig(t)
	r.own = []Reply{{Outcome: Silent}}
	r.s.Wait = func(context.Context) { r.receipt = "2026-12-26" }
	if b := r.round(false); b.DigestDay != "2026-12-26" {
		t.Errorf("east was told day %q", b.DigestDay)
	}
}
