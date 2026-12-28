// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package receive

import (
	"strings"
	"testing"
	"time"

	"unheaded/pkg/auditstream"
	"unheaded/pkg/auditstream/disk/memdisk"
)

// restarted is a receiver that is stopped and started over the same disks.
// Hours pass by moving what it remembers back, not by waiting.
type restarted struct {
	t           *testing.T
	key         *auditstream.Key
	data, state *memdisk.Disk
	wall        time.Time
	s           *Server
}

func newRestarted(t *testing.T) *restarted {
	t.Helper()
	keyPEM, certPEM, err := auditstream.NewKey("k")
	if err != nil {
		t.Fatal(err)
	}
	k, err := auditstream.ParseKey(keyPEM, certPEM)
	if err != nil {
		t.Fatal(err)
	}
	r := &restarted{t: t, key: k, data: memdisk.New(), state: memdisk.New(), wall: time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)}
	r.up()
	return r
}

func (r *restarted) st() *stream { return r.s.streams["west/full"] }

func (r *restarted) up() {
	r.t.Helper()
	s, err := New(Options{Name: "box", Data: r.data, State: r.state, Key: r.key, Limits: DefaultLimits(), Now: func() time.Time { return r.wall },
		Senders: []Sender{{"west", r.key.Cert(), []string{"west/full"}}}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.s = s
}

// listens lets d pass while the receiver runs, looking every minute.
func (r *restarted) listens(d time.Duration) {
	for ; d > 0; d -= time.Minute {
		step := min(d, time.Minute)
		r.wall = r.wall.Add(step)
		r.s.start = r.s.start.Add(-step)
		st := r.st()
		st.last, st.savedAt, st.markedAt = st.last.Add(-step), st.savedAt.Add(-step), st.markedAt.Add(-step)
		r.s.look()
	}
}

func (r *restarted) silent() bool { return r.s.alarms.Lasts(classSilent, "west/full") }

// line brings one line, and the goodbye's mode after it.
func (r *restarted) line(m mode) {
	r.t.Helper()
	h := r.st().st.kept.Head
	if h.Life == "" {
		h.Life = auditstream.NewLife()
	}
	ls, _ := lines(r.t, h, 1)
	if _, no := r.s.append(r.st(), ls); no != "" {
		r.t.Fatal(no)
	}
	r.st().st.kept.Mode = m
}

// A host said goodbye and never comes back; the receiver is restarted every few
// hours, sometimes without a stop.
func TestSilence_ManyRestartsStillReportIt(t *testing.T) {
	r := newRestarted(t)
	r.line(away)
	for range 5 {
		r.listens(4 * time.Hour)
		r.wall = r.wall.Add(2 * time.Minute)
		r.up()
		r.st().st.kept.Mode = away // the line a test makes carries no signed goodbye
	}
	if r.silent() {
		t.Fatal("silent after 20 hours of 24")
	}
	r.listens(4 * time.Hour)
	if !r.silent() {
		t.Fatal("24 hours over 5 restarts, and no alarm")
	}
}

// Restarts closer together than the time a live stream has.
func TestSilence_ARestartEveryTwoMinutes(t *testing.T) {
	r := newRestarted(t)
	r.line(live)
	for range 4 {
		r.listens(2 * time.Minute)
		r.up()
	}
	if !r.silent() {
		t.Fatal("eight minutes over four restarts, and no alarm")
	}
}

// While the receiver was away no line could come: the sender gets its time to
// come back, and then the time away counts.
func TestSilence_TheReceiversOwnAbsence(t *testing.T) {
	r := newRestarted(t)
	r.line(away)
	r.listens(time.Minute)
	r.wall = r.wall.Add(48 * time.Hour)
	r.up()
	r.st().st.kept.Mode = away
	r.listens(4 * time.Minute)
	if r.silent() {
		t.Fatal("an alarm before the sender could come back")
	}
	r.listens(2 * time.Minute)
	if !r.silent() {
		t.Fatal("two days, and no alarm")
	}
	if q := r.st().quiet(); q < 48*time.Hour || q > 49*time.Hour {
		t.Errorf("quiet = %s", q)
	}
}

func TestSilence_AClockThatWentBackHidesNothing(t *testing.T) {
	r := newRestarted(t)
	r.line(away)
	r.listens(23 * time.Hour)
	r.wall = r.wall.AddDate(-1, 0, 0)
	r.up()
	if q := r.st().quiet(); q < 23*time.Hour {
		t.Errorf("quiet = %s", q)
	}
	r.st().st.kept.Mode = away
	r.listens(30 * time.Minute)
	if r.silent() {
		t.Fatal("silent before its time")
	}
	r.listens(time.Hour)
	if !r.silent() {
		t.Fatal("a clock that went back hides a silence")
	}
}

func TestSilence_ALineEndsIt(t *testing.T) {
	r := newRestarted(t)
	r.line(away)
	r.listens(23 * time.Hour)
	r.up()
	r.line(away)
	r.listens(2 * time.Minute)
	r.up()
	r.st().st.kept.Mode = away
	r.listens(6 * time.Hour)
	if r.silent() {
		t.Fatalf("the silence before the line still counts: %+v", r.s.alarms.q.Urgent)
	}
}

// A state file of the program before this one has no silence in it.
func TestSilence_AnOlderSeen(t *testing.T) {
	r := newRestarted(t)
	r.line(live)
	r.listens(time.Minute)
	b := string(r.state.Read("west_full.seen.json"))
	i := strings.Index(b, `,"silent"`)
	if i < 0 {
		t.Fatal(b)
	}
	r.state.Write("west_full.seen.json", []byte(b[:i]+"}\n"))
	r.up()
	r.listens(4 * time.Minute)
	if r.silent() || len(r.s.alarms.q.Urgent) != 0 {
		t.Errorf("%+v", r.s.alarms.q)
	}
}

// The receiver loses power after a line and before the next mark: the silence
// that is written down was over.
func TestSilence_ALineAfterTheLastMark(t *testing.T) {
	r := newRestarted(t)
	r.line(away)
	r.listens(23 * time.Hour)
	r.line(away)
	r.up()
	r.st().st.kept.Mode = away
	r.listens(6 * time.Hour)
	if r.silent() {
		t.Fatal("a silence that a line had ended still counts")
	}
}
