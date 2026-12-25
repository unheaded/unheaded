// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import "time"

// Seen is what an evaluator keeps of one signal on disk, across restarts and
// boots: when it last ran or was last seen, and how long its host has been up
// since. systemd forgets the last run of a timer with Persistent=false at every
// boot, so nothing on the host has it but this record. Times are Unix seconds.
type Seen struct {
	Last int64  `json:"last"` // the last run, or the first look when none is known
	Up   int64  `json:"up"`   // seconds the host was up since Last
	At   int64  `json:"at"`   // the cycle that last added to Up
	Boot string `json:"boot"` // the boot that cycle was in
}

// Next returns the record after a cycle at now, in boot, which began at booted.
// run is the last run the host itself can name, 0 when it names none: the
// stored one then stands, as it does when run is still to come: that is a clock
// that was wrong, and a run a cycle would start the count again and again. The time between the last cycle before a shutdown and
// the shutdown is not counted; it is one cycle at most.
func (s Seen) Next(now, run int64, boot string, booted int64) Seen {
	if run > now {
		run = 0
	}
	if s.Last == 0 && run <= 0 {
		return Seen{Last: now, At: now, Boot: boot}
	}
	s.Last, s.At = min(s.Last, now), min(s.At, now) // a clock set back
	from := s.At
	if boot != s.Boot {
		from = max(booted, s.At)
	}
	if run > s.Last {
		s.Last, s.Up = run, 0
		from = max(booted, run)
	}
	s.Up += max(0, now-from)
	s.At, s.Boot = now, boot
	return s
}

// HostUpLimit is where a window that counts host-up hours ends by the wall
// clock: defaults.host_up_limit, or twice the row's own window when that is
// longer. Without it a host that is up for an hour a day hides a dead timer for
// months.
func (f *File) HostUpLimit(r Row) time.Duration {
	return max(f.Defaults.HostUpLimit.Duration(), 2*r.MaxSilence.Duration())
}

// Late reports whether a row has been silent for longer than it may, at now.
func (f *File) Late(r Row, s Seen, now int64) bool {
	since, window := time.Duration(now-s.Last)*time.Second, r.MaxSilence.Duration()
	if r.Clock != ClockHostUp {
		return since > window
	}
	return time.Duration(s.Up)*time.Second > window || since > f.HostUpLimit(r)
}

// ClockHost is the host whose hours a row with clock: host-up counts: its own,
// or for a host with no warden the one that watches it. The Pi-hole's hours
// are west's: sources that fall silent together do not stop their own clock.
func (f *File) ClockHost(r Row) string { return f.watcher(r.Host) }

// NotStarted reports whether a unit started by hand waits for that hand:
// systemd's ActiveState is inactive and its Result success. One that failed was
// started and is missing.
func NotStarted(active, result string) bool {
	return active == "inactive" && result == "success"
}

// Hand is the signal of the unit or container a person has to start for this
// row, itself or the one it hangs on, or empty. While that one is not started
// (NotStarted), the row waits: the beat counts it and names it under its own
// signal. A page waits only while its front answers.
func (r Row) Hand() string {
	switch {
	case r.Boot == BootManual:
		return r.Signal
	case r.DependsOn != "":
		return r.DependsOn
	}
	return r.Behind
}
