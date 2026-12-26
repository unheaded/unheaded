// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

// The simulation over every state the two mailers are held to (review of
// Phase 5, 2026-12-25): each scenario in both orders of start and in orders
// of what happens within a minute, and for each the mails that went
// out, the most digests on one day, and the longest time an intrusion page
// was owed. The table is logged, and written to $MAILER_SIM_TABLE when that
// names a file. A plain run samples the orders; MAILER_SIM_ALL=1 runs them.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/expectations"
	"unheaded/pkg/wardenbeat"
)

// simRow is what one world came to.
type simRow struct {
	westDigests, westPages int
	eastDigests, eastPages int
	perDay                 int           // the most digests on one day, both mailers together
	owed                   time.Duration // the longest time from an intrusion firing to a mail that tells of it; -1: no intrusion
	never                  bool          // an intrusion no mail told of by the end
}

func (r simRow) counts() string {
	return fmt.Sprintf("west %d digest(s) %d page(s), east %d digest(s) %d page(s); %d a day at most", r.westDigests, r.westPages, r.eastDigests, r.eastPages, r.perDay)
}

type simScenario struct {
	name  string
	end   time.Time
	alone bool // west is the only mailer
	setup func(w *world)
	want  simRow // owed: the bound the longest wait must stay under
	// bySetting: more than one digest a day is what the settings ask for,
	// and the mail says so.
	bySetting bool
	// maybeEastPage: in some orders of a minute east's mail goes in the very
	// minute west is back, in the others west's beat comes first and the
	// outage is over; the digest-less standby keeps the line.
	maybeEastPage bool
}

// both sets the policy's beat.immediate on both hosts, as the repository's
// policy has it.
func both(w *world) { w.west.immediate, w.east.immediate = true, true }

// every is both with the digest every day, as the repository's policy has it.
func every(w *world) { both(w); w.west.daily, w.east.daily = lineAlways, lineAlways }

func hostDown(w *world, s *side) func() { return func() { w.stop(s); s.wardenUp = false } }
func hostUp(w *world, s *side) func()   { return func() { w.start(s); s.wardenUp = true } }

const noIntrusion = time.Duration(-1)

// simScenarios are the states the review added to the day's.
func simScenarios() []simScenario {
	return []simScenario{
		{name: "the digest every day, nothing wrong: three days, west shut down in order each night", end: at(66, 0), setup: func(w *world) {
			every(w)
			for d := range 2 {
				w.on(at(24*d+23, 10), w.shutdown(w.west))
				w.on(at(24*d+32, 0), w.boot(w.west))
			}
		}, want: simRow{westDigests: 3, perDay: 1, owed: noIntrusion}},
		{name: "the digest every day; west is off from 23:10 until 10:00, after its own time", end: at(42, 0), setup: func(w *world) {
			every(w)
			w.on(at(23, 10), w.shutdown(w.west))
			w.on(at(34, 0), w.boot(w.west))
		}, want: simRow{westDigests: 1, eastDigests: 1, perDay: 1, owed: noIntrusion}},
		{name: "the digest every day; west is off for the whole of the second day", end: at(66, 0), setup: func(w *world) {
			every(w)
			w.on(at(23, 10), w.shutdown(w.west))
			w.on(at(55, 0), w.boot(w.west))
		}, want: simRow{westDigests: 2, eastPages: 1, perDay: 1, owed: noIntrusion}}, // away for over beat.planned_max is one mail
		{name: "the digest every day; west's mailer sends it and stops within the minute: its receipt is its word", end: at(18, 0), setup: func(w *world) {
			every(w)
			w.on(at(9, 1), func() { w.stop(w.west) })
		}, want: simRow{westDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "the digest every day; west's relay refuses until noon on a quiet day", end: at(42, 0), setup: func(w *world) {
			every(w)
			w.on(at(8, 30), func() { refuse(w.west, true) })
			w.on(at(12, 0), func() { refuse(w.west, false) })
		}, want: simRow{westDigests: 1, eastDigests: 1, perDay: 1, owed: noIntrusion}},
		{name: "the digest every day; west's warden is restarted at 09:01 and at 14:00, once without its record", end: at(18, 0), setup: func(w *world) {
			every(w)
			w.on(at(9, 1), func() { w.west.sender = nil })
			w.on(at(14, 0), func() { w.west.sender, w.west.mem = nil, wardenbeat.Memory{} })
		}, want: simRow{westDigests: 1, perDay: 1, owed: noIntrusion}},
		{name: "the digest every day; a split from before it, both alive, mended in the afternoon", end: at(18, 0), setup: func(w *world) {
			every(w)
			w.on(at(8, 40), func() { w.link = false })
			w.on(at(15, 0), func() { w.link = true })
		}, want: simRow{westDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "the digest every day; west's whole host dies at 03:00 on the second day", end: at(42, 0), setup: func(w *world) {
			every(w)
			w.on(at(27, 0), hostDown(w, w.west))
		}, want: simRow{westDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "west's whole host dead from 03:00 on the second day, for two days; east stands", end: at(75, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(27, 0), hostDown(w, w.west))
		}, want: simRow{westDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "a planned night: west is shut down in order at 23:10 and is back at 08:00", end: at(34, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(23, 10), w.shutdown(w.west))
			w.on(at(32, 0), w.boot(w.west))
		}, want: simRow{westDigests: 2, perDay: 1, owed: noIntrusion}},
		{name: "the same night, west back at 10:00, after its own time for the digest", end: at(42, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(23, 10), w.shutdown(w.west))
			w.on(at(34, 0), w.boot(w.west))
		}, want: simRow{westDigests: 1, eastDigests: 1, perDay: 1, owed: noIntrusion}},
		{name: "the same night, and east's mailer is restarted at 02:00", end: at(34, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(23, 10), w.shutdown(w.west))
			w.on(at(26, 0), func() { w.stop(w.east); w.start(w.east) })
			w.on(at(32, 0), w.boot(w.west))
		}, want: simRow{westDigests: 2, perDay: 1, owed: noIntrusion}},
		{name: "a planned night, and west's stack is started by hand at 11:00", end: at(42, 0), setup: func(w *world) {
			both(w)
			w.west.pipeline = 20 * time.Minute
			w.stack(w.west, at(8, 0), at(23, 10))
			w.on(at(23, 10), w.shutdown(w.west))
			w.on(at(32, 0), w.boot(w.west))
			w.stack(w.west, at(35, 0), at(42, 1))
		}, want: simRow{westDigests: 1, perDay: 1, owed: noIntrusion}},
		{name: "west loses power at 23:10, is up again at 23:16, and its stack is not", end: at(42, 0), setup: func(w *world) {
			both(w)
			w.west.pipeline = 20 * time.Minute
			w.stack(w.west, at(8, 0), at(23, 10))
			w.on(at(23, 10), hostDown(w, w.west))
			w.on(at(23, 16), w.boot(w.west))
		}, want: simRow{westDigests: 1, westPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "west dies at 23:10 with no goodbye and is back at 08:00", end: at(34, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(23, 10), hostDown(w, w.west))
			w.on(at(32, 0), w.boot(w.west))
		}, want: simRow{westDigests: 2, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "west is shut down in order at 23:10 and never comes back: four days", end: at(120, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(23, 10), w.shutdown(w.west))
		}, want: simRow{westDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "west's relay refuses, a decoy on west is touched at 23:08, west is shut down in order at 23:09", end: at(34, 0), setup: func(w *world) {
			both(w)
			w.on(at(22, 0), func() { refuse(w.west, true) })
			w.intrude(w.west, at(23, 8), "bastion")
			w.on(at(23, 9), w.shutdown(w.west))
		}, want: simRow{eastPages: 1, owed: 2 * time.Minute}},
		{name: "west's relay refuses the digest and nothing else; west's host dies at 14:00", end: at(34, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
			w.on(at(14, 0), hostDown(w, w.west))
		}, want: simRow{eastDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "Alertmanager gone on west from 10:00; west's host dies at 14:00", end: at(34, 0), setup: func(w *world) {
			both(w)
			w.west.pipeline = 20 * time.Minute
			w.stack(w.west, at(8, 0), at(10, 0))
			w.on(at(14, 0), hostDown(w, w.west))
		}, want: simRow{westPages: 1, eastPages: 1, owed: noIntrusion}},
		{name: "west's relay refuses for good; decoys on west are touched at 10:00 and at 15:00", end: at(18, 0), setup: func(w *world) {
			both(w)
			refuse(w.west, true)
			w.intrude(w.west, at(10, 0), "bastion")
			w.intrude(w.west, at(15, 0), "router")
		}, want: simRow{eastPages: 2, owed: 5 * time.Minute}},
		{name: "west's relay takes every mail, loses it and never answers, for six days; a decoy on west is touched at 10:01", end: at(144, 0), setup: func(w *world) {
			both(w)
			w.west.mail.err = errUnconfirmed
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.intrude(w.west, at(10, 1), "bastion")
		}, want: simRow{eastDigests: 3, eastPages: 1, perDay: 1, owed: 5 * time.Minute}},
		{name: "west's relay delivers every mail and never answers, for six days: no day has two digests", end: at(144, 0), setup: func(w *world) {
			both(w)
			w.west.mail.mute = true
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		}, want: simRow{westDigests: 4, eastDigests: 2, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "a decoy on west is touched at 10:00 and again at 10:20", end: at(18, 0), setup: func(w *world) {
			both(w)
			w.intrude(w.west, at(10, 0), "bastion")
			w.intrude(w.west, at(10, 20), "bastion")
		}, want: simRow{westPages: 2, owed: 45 * time.Minute}},
		{name: "west alone: its relay refuses from 10:04 to 10:14, a decoy is touched at 10:05", end: at(18, 0), alone: true, setup: func(w *world) {
			both(w)
			w.on(at(10, 4), func() { refuse(w.west, true) })
			w.on(at(10, 14), func() { refuse(w.west, false) })
			w.intrude(w.west, at(10, 5), "bastion")
		}, want: simRow{westPages: 1, owed: 10 * time.Minute}},
		{name: "both relays refuse until noon; a decoy on west is touched at 10:00", end: at(18, 0), setup: func(w *world) {
			both(w)
			refuse(w.west, true)
			refuse(w.east, true)
			w.on(at(12, 0), func() { refuse(w.west, false); refuse(w.east, false) })
			w.intrude(w.west, at(10, 0), "bastion")
			// Where west's mail goes first in the minute, its warden tells east in
			// the same round that nothing is owed any more.
		}, want: simRow{westPages: 1, owed: 2*time.Hour + 2*time.Minute}, maybeEastPage: true},
		{name: "a decoy is touched at 22:58, west is shut down at 22:59 before the all-clear; touched again at 09:35", end: at(42, 0), setup: func(w *world) {
			both(w)
			w.intrude(w.west, at(22, 58), "bastion")
			w.on(at(22, 59), w.shutdown(w.west))
			w.on(at(32, 0), w.boot(w.west))
			w.on(at(32, 0), func() { w.over = nil })
			w.intrude(w.west, at(33, 35), "bastion")
		}, want: simRow{westPages: 2, owed: time.Minute}},
		{name: "a planned night; west's stack is started at 08:30 and its alert path does not come up", end: at(42, 0), setup: func(w *world) {
			both(w)
			w.west.pipeline = 20 * time.Minute
			w.stack(w.west, at(8, 0), at(23, 10))
			w.on(at(23, 10), w.shutdown(w.west))
			w.on(at(32, 0), w.boot(w.west))
			for min := range 9*60 + 30 {
				w.on(at(32, 30+min), func() {
					writeHostState(w.t, filepath.Join(w.west.dir, "host_state.prom"), w.now, at(32, 30), true, 10)
				})
			}
		}, want: simRow{westDigests: 1, westPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "east reaches its relay only through west; west's whole host dead from 03:00 for two days", end: at(82, 0), setup: func(w *world) {
			both(w)
			w.relayThroughWest()
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(27, 0), hostDown(w, w.west))
			w.on(at(75, 0), w.boot(w.west))
		}, want: simRow{westDigests: 2, perDay: 1, owed: noIntrusion}, maybeEastPage: true},
		{name: "the same, and west was shut down in order", end: at(82, 0), setup: func(w *world) {
			both(w)
			w.relayThroughWest()
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(27, 0), w.shutdown(w.west))
			w.on(at(75, 0), w.boot(w.west))
		}, want: simRow{westDigests: 2, perDay: 1, owed: noIntrusion}, maybeEastPage: true},
		{name: "west's relay refuses everything; a decoy on west is touched at 10:00", end: at(47, 0), setup: func(w *world) {
			both(w)
			refuse(w.west, true)
			w.intrude(w.west, at(10, 0), "bastion")
		}, want: simRow{eastDigests: 1, eastPages: 1, perDay: 1, owed: 5 * time.Minute}},
		{name: "west's relay refuses for an hour from 09:55; a decoy on west is touched at 10:00", end: at(21, 0), setup: func(w *world) {
			both(w)
			w.on(at(9, 55), func() { refuse(w.west, true) })
			w.on(at(10, 55), func() { refuse(w.west, false) })
			w.intrude(w.west, at(10, 0), "bastion")
		}, want: simRow{westPages: 1, eastPages: 1, owed: 5 * time.Minute}},
		{name: "east's relay refuses everything until 06:00 on the second day; west's whole host dies at 03:00", end: at(47, 0), setup: func(w *world) {
			both(w)
			refuse(w.east, true)
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(27, 0), hostDown(w, w.west))
			w.on(at(30, 0), func() { refuse(w.east, false) })
		}, want: simRow{westDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "one mailer alone: Alertmanager gone from 10:00 to 14:00", end: at(34, 0), alone: true, setup: func(w *world) {
			both(w)
			w.west.pipeline = 20 * time.Minute
			w.stack(w.west, at(8, 0), at(10, 0))
			w.stack(w.west, at(14, 0), at(34, 0))
		}, want: simRow{westDigests: 1, westPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "two mailers: Alertmanager gone on west from 10:00 to 14:00", end: at(34, 0), setup: func(w *world) {
			both(w)
			w.west.pipeline = 20 * time.Minute
			w.stack(w.west, at(8, 0), at(10, 0))
			w.stack(w.west, at(14, 0), at(34, 0))
		}, want: simRow{westDigests: 1, westPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "Alertmanager gone on west from 10:00 and west's relay refuses", end: at(47, 0), setup: func(w *world) {
			both(w)
			w.west.pipeline = 20 * time.Minute
			w.stack(w.west, at(8, 0), at(10, 0))
			w.on(at(10, 0), func() { refuse(w.west, true) })
		}, want: simRow{eastDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "west's host down at 10:20, back at 10:40, down for good at 10:50: four days", end: at(96, 0), setup: func(w *world) {
			both(w)
			w.on(at(10, 20), hostDown(w, w.west))
			w.on(at(10, 40), hostUp(w, w.west))
			w.on(at(10, 50), hostDown(w, w.west))
		}, want: simRow{eastPages: 2, owed: noIntrusion}},
		{name: "east's cap is spent when west's host dies at 10:20", end: at(47, 0), setup: func(w *world) {
			both(w)
			w.on(at(10, 0), func() { w.east.m.st.Day, w.east.m.st.Sent = w.east.m.today(), 6 })
			w.on(at(10, 20), hostDown(w, w.west))
		}, want: simRow{eastPages: 1, owed: noIntrusion}},
		{name: "east's clock twenty minutes ahead: no token of the other host is taken", end: at(18, 0), setup: func(w *world) {
			both(w)
			w.east.skew = 20 * time.Minute
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		}, want: simRow{westDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "east's clock twenty minutes behind", end: at(18, 0), setup: func(w *world) {
			both(w)
			w.east.skew = -20 * time.Minute
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		}, want: simRow{westDigests: 1, eastPages: 1, perDay: 1, owed: noIntrusion}},
		{name: "east's clock thirty-five minutes ahead, west's relay refusing until noon", end: at(18, 0), setup: func(w *world) {
			both(w)
			w.east.skew = 35 * time.Minute
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
			w.on(at(12, 0), func() { refuse(w.west, false) })
		}, want: simRow{eastPages: 1, owed: noIntrusion}},
		{name: "west's beats' listener refuses its own warden from 08:20", end: at(18, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 20), func() { w.west.doorShut = true })
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		}, want: simRow{westDigests: 1, perDay: 1, owed: noIntrusion}},
		{name: "the same, and west's relay refuses all day: nobody can tell, nobody doubles", end: at(18, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 20), func() { w.west.doorShut = true })
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
		}, want: simRow{owed: noIntrusion}},
		{name: "west names no other mailer (Step 242 not yet done) and its relay refuses until noon", end: at(18, 0), bySetting: true, setup: func(w *world) {
			both(w)
			w.west.peer = ""
			w.on(at(8, 30), func() { ticket(w.west, "overlay"); refuse(w.west, true) })
			w.on(at(12, 0), func() { refuse(w.west, false) })
		}, want: simRow{westDigests: 1, eastDigests: 1, perDay: 2, owed: noIntrusion}},
		{name: "both set primary", end: at(18, 0), bySetting: true, setup: func(w *world) {
			both(w)
			w.east.role = expectations.RolePrimary
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
		}, want: simRow{westDigests: 1, eastDigests: 1, perDay: 2, owed: noIntrusion}},
		{name: "west's state directory cannot be written from 08:31, two days", end: at(34, 0), setup: func(w *world) {
			both(w)
			w.on(at(8, 30), func() { ticket(w.west, "overlay") })
			w.on(at(8, 31), func() { blockState(w.t, w.west.m) })
		}, want: simRow{westDigests: 2, perDay: 1, owed: noIntrusion}},
		{name: "west's cap is spent by other mail at 09:50; a decoy is touched at 10:00", end: at(18, 0), setup: func(w *world) {
			both(w)
			w.on(at(9, 50), func() { w.west.m.st.Day, w.west.m.st.Sent = w.west.m.today(), 6 })
			w.intrude(w.west, at(10, 0), "bastion")
		}, want: simRow{westPages: 1, owed: time.Minute}},
		{name: "twelve decoys touched on west, one every four minutes from 11:00, and a true one at 13:30", end: at(34, 0), setup: func(w *world) {
			both(w)
			for i := range 12 {
				w.intrude(w.west, at(11, 4*i), fmt.Sprintf("decoy%02d", i))
			}
			w.intrude(w.west, at(13, 30), "true-one")
		}, want: simRow{westDigests: 1, westPages: 10, perDay: 1, owed: time.Hour + time.Minute}},
		{name: "west's relay refuses and the cable is cut from 09:50; a decoy is touched at 10:00; the relay takes mail at 13:00", end: at(18, 0), setup: func(w *world) {
			both(w)
			w.on(at(9, 50), func() { refuse(w.west, true); w.link = false })
			w.on(at(13, 0), func() { refuse(w.west, false) })
			w.intrude(w.west, at(10, 0), "bastion")
		}, want: simRow{westPages: 1, eastPages: 1, owed: 3*time.Hour + 2*time.Minute}},
		{name: "west's mailer stops at 09:50, its warden beats on; a decoy is touched at 10:00; the mailer is back at 12:00", end: at(18, 0), setup: func(w *world) {
			both(w)
			w.on(at(9, 50), func() { w.stop(w.west) })
			w.on(at(12, 0), func() { w.start(w.west) })
			w.intrude(w.west, at(10, 0), "bastion")
			w.on(at(10, 3), func() { w.over = nil }) // Alertmanager says nothing of an alert it could never hand over
			// East says at once that west's alert path is down; the touch itself
			// is nowhere but in Prometheus and the decoy's journal.
		}, want: simRow{eastPages: 1, owed: noIntrusion, never: true}},
	}
}

// simulate runs one world of a scenario.
func simulate(t *testing.T, sc simScenario, first string, order []int) (simRow, *world) {
	t.Helper()
	w := newWorld(t)
	if sc.alone {
		w.west.alone, w.east.wardenUp = true, false
	}
	sc.setup(w)
	switch {
	case sc.alone:
		w.start(w.west)
	default:
		a, b := w.west, w.east
		if first == "east" {
			a, b = b, a
		}
		// As in the day's worlds: the second host comes up whole five
		// minutes after the first.
		w.start(a)
		b.wardenUp = false
		w.on(at(8, 5), func() { w.start(b); b.wardenUp = true })
	}
	w.run(sc.end, order)
	row := simRow{owed: noIntrusion}
	days := map[string]int{}
	for _, s := range []*side{w.west, w.east} {
		s.mail.mu.Lock()
		for i, m := range s.mail.sent {
			digest := m.Urgency == "ticket"
			switch {
			case strings.HasPrefix(m.Subject, "[resolved]"):
				t.Fatalf("an all-clear by mail: %q", m.Subject)
			case s == w.west && digest:
				row.westDigests++
			case s == w.west:
				row.westPages++
			case digest:
				row.eastDigests++
			default:
				row.eastPages++
			}
			if digest {
				days[s.sentAt[i].In(chicago).Format("2006-01-02")]++
			}
		}
		s.mail.mu.Unlock()
	}
	for _, n := range days {
		row.perDay = max(row.perDay, n)
	}
	for _, in := range w.intrusions {
		if in.told.IsZero() {
			row.never = true
			continue
		}
		row.owed = max(row.owed, in.told.Sub(in.fired))
	}
	return row, w
}

// simulated says whether an order of a minute is run: a sample of four with
// west first and two with east, because the days' own test runs them all and
// a world of four days is a hundred times a page's test. MAILER_SIM_ALL=1
// runs every order with west first and four with east: the table of a review.
// Under the race detector one order is enough: its worlds keep their own
// clock, and CI runs the sample without it (ci.yml, ci-local.sh).
func simulated(first string, order int) bool {
	if os.Getenv("MAILER_SIM_ALL") != "" {
		return first == "west" || order%7 == 0
	}
	if raceDetector {
		return first == "west" && order == 0
	}
	return order%7 == 0 && (first == "west" || order%14 == 0)
}

func TestTheSimulationOverAllStates(t *testing.T) {
	var all []simScenario
	for _, d := range dayScenarios {
		all = append(all, simScenario{name: d.name, end: at(18, 0), setup: d.setup,
			want: simRow{westDigests: d.want.west, eastDigests: d.want.east, eastPages: d.want.eastPages, perDay: d.want.west + d.want.east, owed: noIntrusion}})
	}
	all = append(all, simScenarios()...)

	var mu sync.Mutex
	longest := map[string]time.Duration{}
	worlds := map[string]int{}
	t.Run("worlds", func(t *testing.T) {
		for _, sc := range all {
			for _, first := range []string{"west", "east"} {
				if sc.alone && first == "east" {
					continue
				}
				for i, order := range orders() {
					if !simulated(first, i) {
						continue
					}
					t.Run(fmt.Sprintf("%s/%s starts first/order %d", sc.name, first, i), func(t *testing.T) {
						t.Parallel()
						got, w := simulate(t, sc, first, order)
						bound := sc.want.owed
						if sc.maybeEastPage && got.eastPages == 1 {
							got.eastPages = 0
						}
						if got.counts() != sc.want.counts() || got.never != sc.want.never || (bound == noIntrusion) != (got.owed == noIntrusion) || got.owed > bound {
							t.Fatalf("got  %s, intrusion owed %s (never told: %t)\nwant %s, owed at most %s\nwest: %q\neast: %q",
								got.counts(), got.owed, got.never, sc.want.counts(), bound, subjects(w.west.mail), subjects(w.east.mail))
						}
						if got.perDay > 1 && !sc.bySetting {
							t.Fatalf("%d digests on one day", got.perDay)
						}
						mu.Lock()
						longest[sc.name] = max(longest[sc.name], got.owed)
						worlds[sc.name]++
						mu.Unlock()
					})
				}
			}
		}
	})
	if t.Failed() {
		return
	}
	var b strings.Builder
	b.WriteString("| Scenario | Worlds | West: digests, pages | East: digests, pages | Mails | Most digests on one day | Longest an intrusion page was owed |\n|---|---|---|---|---|---|---|\n")
	total := 0
	for _, sc := range all {
		r := sc.want
		owed := "no intrusion"
		if r.owed != noIntrusion {
			owed = longest[sc.name].String()
		}
		if r.never {
			owed = "the touch never, the lost path at once"
		}
		day := fmt.Sprint(r.perDay)
		if sc.bySetting {
			day += " (the settings ask for it; the mail says so)"
		}
		name := sc.name
		if sc.maybeEastPage {
			name += " (in some orders one page of east's more, in the minute west is back)"
		}
		fmt.Fprintf(&b, "| %s | %d | %d, %d | %d, %d | %d | %s | %s |\n", name, worlds[sc.name], r.westDigests, r.westPages, r.eastDigests, r.eastPages,
			r.westDigests+r.westPages+r.eastDigests+r.eastPages, day, owed)
		total += worlds[sc.name]
	}
	fmt.Fprintf(&b, "\n%d scenarios, %d worlds.\n", len(all), total)
	if len(worlds) != len(all) {
		t.Errorf("%d scenarios, %d ran: two share a name, or one ran in no world", len(all), len(worlds))
	}
	t.Log("\n" + b.String())
	if path := os.Getenv("MAILER_SIM_TABLE"); path != "" {
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
