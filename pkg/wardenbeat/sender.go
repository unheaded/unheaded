// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package wardenbeat is the sender of a warden's beats (ADR-116 R3,
// S-MONITOR-MONITORS Step 133): one expectations.Beat every beat interval to
// the own host's mailer and to the other host's. It is a package of its own so
// that the mailer's tests, which hold two mailers to one digest a day over
// every order of a minute, run the sender the warden runs (cmd/warden) and
// not a stand-in for it.
//
// What a beat says of the own mailer is what decides whether the other one
// sends a digest too, so the words are kept apart:
//
//   - "no-answer" is said only when nothing answered, twice, five seconds
//     apart: a refused connection, or no reply in time. The other mailer reads
//     it as the last word of a mailer that sent nothing;
//   - a refusal (any status but 200), a TLS failure or an answer that is none
//     is a mailer that runs and does not take this warden's beat: "unknown",
//     with no role, on which the other mailer holds;
//   - the role and the last digest day heard are kept across a failed ask, a
//     restart and a boot, and the day is read from the mailer's own receipts
//     too, so a mailer that sent and then stopped is not one that did not send.
package wardenbeat

import (
	"context"
	"slices"
	"time"

	"unheaded/pkg/expectations"
)

// Target is one mailer.
type Target struct {
	Host string // the mailer's host: the token is minted for the mailer on it
	Addr string // address and port
}

// Outcome is what became of one post.
type Outcome int

// The outcomes. The zero value is the most careful one.
const (
	Refused  Outcome = iota // something answered, and it was not a beat taken
	Silent                  // nothing answered: a refused connection, or no reply in time
	Taken                   // the beat was taken
	Canceled                // this side stopped waiting: nothing is known
)

// Reply is an outcome, and the own mailer's answer when it gave one.
type Reply struct {
	Outcome Outcome
	Answer  *expectations.BeatAnswer
	Why     string // for the journal: this package's words, never the other side's
}

// Memory is what a sender keeps across restarts and boots.
type Memory struct {
	Seq       uint64 `json:"seq"`
	Role      string `json:"role,omitempty"`
	DigestDay string `json:"digest_day,omitempty"`
}

// Sender sends the beats of one host. Its methods are called by one
// goroutine at a time.
type Sender struct {
	Own   *Target  // the own host's mailer; nil: this host has none
	Peers []Target // the other hosts' mailers

	Post func(ctx context.Context, to Target, body []byte) Reply
	Now  func() time.Time
	// Wait is the pause before the second ask, or less when ctx ends.
	Wait func(ctx context.Context)
	// Receipt is the newest day the own mailer has a receipt for, or "".
	Receipt func() string
	// Save writes the memory down before a beat with its sequence goes.
	Save func(Memory)

	Mem  Memory
	path expectations.AlertPath // what the own mailer last said, or the word for its silence
}

// Result is what became of one target's beat in a round.
type Result struct {
	Target Target
	Own    bool
	Reply  Reply
}

// Round sends one beat to every mailer: the own one first, so that what the
// others are told is as new as it can be. b's sequence, path, digest day and
// goodbye are set here. A failed post to another host's mailer is in the
// results and in no beat: it says nothing of that host.
//
// leaving marks the goodbye of a host that is being shut down. There is no
// second ask then, and so no "no-answer" that was not known before: the time
// is short, and the word would make the other mailer send.
func (s *Sender) Round(ctx context.Context, b expectations.Beat, leaving bool) ([]Result, error) {
	now := s.Now()
	// From the clock and never backwards: a warden that lost its file within a
	// boot is ahead of what it sent before, and one whose clock was set back
	// goes on from where it was.
	s.Mem.Seq = max(s.Mem.Seq+1, uint64(max(now.Unix(), 1)))
	b.Sequence, b.Leaving = s.Mem.Seq, leaving
	if !Plausible(s.Mem.DigestDay, now) {
		// Heard under a clock that was ahead: kept, it would hide every true day
		// until its own has come.
		s.Mem.DigestDay = ""
	}
	s.receipt(now)
	if s.path.State == "" {
		s.path.State = expectations.PathUnknown
	}
	if s.Save != nil {
		s.Save(s.Mem)
	}
	// A clock that was set back leaves times ahead of it in what the cycle and
	// the mailer remember. A beat that carries one is refused whole, and this
	// host would read as silent for as long as the step.
	b.Findings = slices.Clone(b.Findings)
	for i := range b.Findings {
		b.Findings[i].Since = min(b.Findings[i].Since, now.Unix())
	}
	var out []Result
	send := func(t Target, own bool) (Reply, error) {
		b.Path, b.DigestDay = s.path, s.day(now)
		b.Path.LastReceipt, b.Path.Since = min(b.Path.LastReceipt, now.Unix()), min(b.Path.Since, now.Unix())
		body, err := b.Encode()
		if err != nil {
			return Reply{}, err
		}
		return s.Post(ctx, t, body), nil
	}
	if s.Own != nil {
		r, err := send(*s.Own, true)
		if err != nil {
			return nil, err
		}
		if r.Outcome == Silent && !leaving {
			s.Wait(ctx)
			if again, err := send(*s.Own, true); err == nil {
				r = again
			}
		}
		if ctx.Err() != nil {
			r = Reply{Outcome: Canceled}
		}
		s.heard(r, leaving, now)
		s.receipt(now) // a digest may have gone while the mailer was asked
		out = append(out, Result{*s.Own, true, r})
		if s.Save != nil {
			s.Save(s.Mem)
		}
	}
	for _, t := range s.Peers {
		if ctx.Err() != nil {
			break
		}
		r, err := send(t, false)
		if err != nil {
			return out, err
		}
		out = append(out, Result{t, false, r})
	}
	return out, nil
}

// heard takes up what became of the ask of the own mailer.
func (s *Sender) heard(r Reply, leaving bool, now time.Time) {
	switch {
	case r.Outcome == Canceled:
	case r.Outcome == Taken && r.Answer != nil:
		s.path = r.Answer.Path
		s.Mem.Role = r.Answer.Path.Role
		if d := r.Answer.DigestDay; d > s.Mem.DigestDay && Plausible(d, now) {
			s.Mem.DigestDay = d
		}
	case r.Outcome == Silent && (!leaving || s.path.State == expectations.PathNoAnswer):
		s.path = expectations.AlertPath{State: expectations.PathNoAnswer, Role: s.Mem.Role}
	default:
		s.path = expectations.AlertPath{State: expectations.PathUnknown}
	}
}

// receipt moves the digest day on to the newest receipt's.
func (s *Sender) receipt(now time.Time) {
	if s.Receipt == nil {
		return
	}
	if d := s.Receipt(); d > s.Mem.DigestDay && Plausible(d, now) {
		s.Mem.DigestDay = d
	}
}

// day is the digest day a beat carries: none that the receiver would refuse
// the whole beat for.
func (s *Sender) day(now time.Time) string {
	if !Plausible(s.Mem.DigestDay, now) {
		return ""
	}
	return s.Mem.DigestDay
}

// Plausible reports whether d is a day that has begun somewhere on earth.
func Plausible(d string, now time.Time) bool {
	t, err := time.Parse(time.DateOnly, d)
	return err == nil && !t.After(now.Add(24*time.Hour))
}
