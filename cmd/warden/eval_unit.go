// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/expectations"
)

// systemctlFunc runs systemctl with an argv and returns what it printed.
type systemctlFunc func(ctx context.Context, argv []string) ([]byte, error)

// Everything the warden asks of systemd, word for word: four fixed lists, each
// "show" and nothing else. The unit names follow "--", so none of them can be
// read as an option. There is no shell.
//
//	unitArgv     every unit row (S-MONITOR-MONITORS Step 90, to the letter)
//	timerArgv    every timer row: what it starts and when it last fired
//	serviceArgv  the services the timers start: did the last start run at all
//	pulledArgv   units with a static unit file: does anything pull them in
var (
	unitArgv    = []string{"show", "--no-pager", "--property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,NRestarts", "--"}
	timerArgv   = []string{"show", "--no-pager", "--timestamp=unix", "--property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,Unit,LastTriggerUSec", "--"}
	serviceArgv = []string{"show", "--no-pager", "--timestamp=unix", "--property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,ConditionResult,AssertResult,ConditionTimestamp,InactiveExitTimestamp", "--"}
	pulledArgv  = []string{"show", "--no-pager", "--property=Id,WantedBy,RequiredBy,TriggeredBy,BoundBy,UpheldBy", "--"}
)

// maxShow bounds what is read of systemctl's answer: about a kilobyte a unit
// would already be ten times what it prints.
const maxShow = 1 << 20

// capped keeps the first max bytes written to it and says whether more came.
// The buffer is a field and not embedded: an embedded one would lend its
// ReadFrom, io.Copy would use that, and nothing would be capped.
type capped struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	room := c.max - c.buf.Len()
	if len(p) > room {
		c.over = true
	}
	if room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// realSystemctl runs the program at path. It changes nothing: the argv is
// one of the four above or runningArgv (beat.go), and both verbs only read.
// What was printed is returned beside an exit code that is not 0. When the time is up the
// child is killed and waited for: no process of the warden's outlives its
// call.
func realSystemctl(path string, timeout time.Duration) systemctlFunc {
	return func(ctx context.Context, argv []string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		out := &capped{max: maxShow}
		// #nosec G204 -- the program is the absolute path of the --systemctl setting, never looked up in PATH; argv is one of the four fixed lists of this file, "show" only, or beat.go's "is-system-running"; the unit names after "--" are the registry's, held to unitName in show() before this line
		cmd := exec.CommandContext(ctx, path, argv...)
		cmd.Env = []string{"LC_ALL=C"}
		cmd.Stdout = out
		cmd.WaitDelay = time.Second
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return out.buf.Bytes(), err
		}
		if out.over {
			return nil, errTooLarge
		}
		return out.buf.Bytes(), nil
	}
}

// unitState is one unit as systemd shows it.
type unitState struct {
	load, active, sub, file, result string
	restarts                        int64  // NRestarts
	unit                            string // a timer: the unit it starts
	trigger                         int64  // a timer: when it last fired, 0 for never in this boot
	cond, assert                    string // a service: whether its conditions held at the last start
	condAt, left                    int64  // ... when that start was tried, and when it last left "inactive"
	pulled                          bool   // something wants, requires, triggers, binds or upholds it
	err                             string // why this one unit could not be read
}

var (
	stateWord = regexp.MustCompile(`^[a-z0-9-]{0,32}$`)
	unixStamp = regexp.MustCompile(`^@([0-9]{1,12})$`)
	// unitList is a list of unit names as systemd prints one. Only whether it
	// is empty is used; a name in it may hold an escape (\x2d).
	unitList = regexp.MustCompile(`^[A-Za-z0-9@:._\\ -]*$`)
)

// asked returns the properties an argv asks for.
func asked(argv []string) []string {
	for _, a := range argv {
		if p, ok := strings.CutPrefix(a, "--property="); ok {
			return strings.Split(p, ",")
		}
	}
	return nil
}

// parseShow reads the answer for the units named: one block a unit, in the
// order asked, each under the name it was asked by. It is strict: a line that
// is no property of the argv, a state that is no state word, a block too many
// or too few or of another unit, and the whole answer is refused. What
// systemd says is never passed on, only compared.
func parseShow(out []byte, names, props []string) ([]unitState, error) {
	blocks := strings.Split(strings.TrimRight(string(out), "\n"), "\n\n")
	if len(blocks) != len(names) {
		return nil, fmt.Errorf("%d units in the answer, %d asked", len(blocks), len(names))
	}
	states := make([]unitState, 0, len(names))
	// One block a name, in step: the counts were compared above.
	rest := names
	for _, b := range blocks {
		if len(rest) == 0 {
			return nil, errors.New("more units in the answer than asked")
		}
		var name string
		name, rest = rest[0], rest[1:]
		var u unitState
		seen := map[string]bool{}
		for _, line := range strings.Split(b, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok || seen[k] {
				return nil, errors.New("a line that is no property, or one given twice")
			}
			if !slices.Contains(props, k) {
				return nil, errors.New("a property that was not asked for")
			}
			seen[k] = true
			word := func(dst *string) error {
				if !stateWord.MatchString(v) {
					return fmt.Errorf("%s is no state word", k)
				}
				*dst = v
				return nil
			}
			stamp := func(dst *int64) error {
				if m := unixStamp.FindStringSubmatch(v); m != nil {
					*dst, _ = strconv.ParseInt(m[1], 10, 64)
				} else if v != "" {
					return fmt.Errorf("%s is no Unix time", k)
				}
				return nil
			}
			var err error
			switch k {
			case "Id":
				if v != name {
					err = errAnotherName
				}
			case "LoadState":
				err = word(&u.load)
			case "ActiveState":
				err = word(&u.active)
			case "SubState":
				err = word(&u.sub)
			case "UnitFileState":
				err = word(&u.file)
			case "Result":
				err = word(&u.result)
			case "ConditionResult":
				err = word(&u.cond)
			case "AssertResult":
				err = word(&u.assert)
			case "NRestarts":
				if u.restarts, err = strconv.ParseInt(v, 10, 32); err != nil || u.restarts < 0 {
					err = errors.New("the count of restarts is no number")
				}
			case "Unit":
				if v != "" && !unitName.MatchString(v) {
					err = errors.New("the unit a timer starts is no unit name")
				}
				u.unit = v
			case "LastTriggerUSec":
				err = stamp(&u.trigger)
			case "ConditionTimestamp":
				err = stamp(&u.condAt)
			case "InactiveExitTimestamp":
				err = stamp(&u.left)
			case "WantedBy", "RequiredBy", "TriggeredBy", "BoundBy", "UpheldBy":
				if !unitList.MatchString(v) {
					err = fmt.Errorf("%s is no list of units", k)
				}
				u.pulled = u.pulled || strings.TrimSpace(v) != ""
			default:
				err = errors.New("a property this warden cannot read")
			}
			if err != nil {
				return nil, err
			}
		}
		if !seen["Id"] || (slices.Contains(props, "LoadState") && (!seen["LoadState"] || !seen["ActiveState"])) {
			return nil, errors.New("a unit without Id, LoadState or ActiveState")
		}
		states = append(states, u)
	}
	return states, nil
}

var errAnotherName = errors.New("systemd answers under another name than the one asked")

// show asks systemd for a list of units in one call. When it does not answer
// in time, every unit of the list is unknown for this cycle. When the call
// fails or its answer cannot be read, the units are asked one by one: a
// single name that systemd refuses fails the whole call, and must cost its
// own row only, not every row's.
func (w *warden) show(ctx context.Context, argv, units []string) (map[string]unitState, string) {
	units = slices.Compact(slices.Sorted(slices.Values(units)))
	for _, u := range units {
		if !unitName.MatchString(u) {
			return nil, "a unit name that is none was about to be asked"
		}
	}
	props := asked(argv)
	slow := fmt.Sprintf("systemctl did not answer in %s", w.cfg.systemctlTimeout)
	m := make(map[string]unitState, len(units))
	out, err := w.systemctl(ctx, append(slices.Clone(argv), units...))
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, slow
	}
	if err == nil {
		if states, err := parseShow(out, units, props); err == nil {
			for i, u := range units {
				m[u] = states[i]
			}
			return m, ""
		}
	}
	for _, u := range units {
		out, err := w.systemctl(ctx, append(slices.Clone(argv), u))
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return nil, slow
		case err != nil:
			m[u] = unitState{err: "systemctl could not be run, or does not take its name"}
			continue
		}
		states, err := parseShow(out, []string{u}, props)
		switch {
		case errors.Is(err, errAnotherName):
			m[u] = unitState{err: "systemd knows it under another name: an alias is not judged, name the unit itself"}
		case err != nil:
			m[u] = unitState{err: "the answer of systemctl could not be read: " + err.Error()}
		default:
			m[u] = states[0]
		}
	}
	return m, ""
}

// shown returns one unit of a call, or why it is not known.
func shown(m map[string]unitState, callErr, name string) (unitState, string) {
	if callErr != "" {
		return unitState{}, callErr
	}
	u, ok := m[name]
	switch {
	case !ok:
		return unitState{}, "systemctl was not asked for it"
	case u.err != "":
		return unitState{}, u.err
	}
	return u, ""
}

// comesBack reports whether a unit file state means the unit is started
// again after a boot without a person. A generated one is made at every
// boot. A static one has nothing to enable: for a unit row that is asked
// apart (pulledArgv); a static timer is one of the distribution's.
func comesBack(fileState string) bool {
	return fileState == "enabled" || fileState == "generated"
}

// rose reports by how much a count of restarts went up since the last look,
// and keeps the new count. The first look has nothing to compare; a count
// that fell began again (a boot, a container made anew).
func rose(rec *record, now int64) int64 {
	prev := rec.Restarts
	rec.Restarts = &now
	if prev == nil || now <= *prev {
		return 0
	}
	return now - *prev
}

// unit judges a system unit. Not active is missing, with the state as the
// reason, and so is a unit that runs now and will not after a boot, and one
// that was started again since the last look: it is active at both looks and
// was down between them. A unit started by hand waits only while it is
// cleanly inactive: one that failed was started.
func (w *warden) unit(wd *world, r expectations.Row, rec *record) verdict {
	u, why := shown(wd.units, wd.unitsErr, r.Match)
	switch {
	case why != "":
		return unknownf("%s", why)
	case u.load != "loaded":
		return missingf("not installed: load state %s", u.load)
	case r.Boot == expectations.BootManual && expectations.NotStarted(u.active, u.result):
		return manual("started by hand, not started")
	case u.active != "active":
		return missingf("%s %s, result %s", u.active, u.sub, u.result)
	}
	restarts := rose(rec, u.restarts)
	if r.Boot == expectations.BootEnabled {
		switch {
		case u.file == "static":
			p, why := shown(wd.pulls, wd.pullsErr, r.Match)
			if why != "" {
				return unknownf("static, and what pulls it in could not be read: %s", why)
			}
			if !p.pulled {
				return missingf("active, but static and nothing pulls it in: will not come back after a boot")
			}
		case !comesBack(u.file):
			return missingf("active, but %s: will not come back after a boot", u.file)
		}
	}
	if restarts > 0 {
		return missingf("restarted %d times since the last look", restarts)
	}
	return present("")
}

// waits says whether a row hangs on a unit that a person has not started:
// 1 it waits, 0 the unit is started (or failed, which is started), -1 not
// known.
func (w *warden) waits(wd *world, r expectations.Row) int {
	hand, ok := w.file.Row(r.Hand())
	if !ok || hand.Kind != expectations.KindUnit || hand.Scope == "user" {
		return -1
	}
	u, why := shown(wd.units, wd.unitsErr, hand.Match)
	switch {
	case why != "":
		return -1
	case u.load == "loaded" && expectations.NotStarted(u.active, u.result):
		return 1
	}
	return 0
}

// timer judges a system timer and the service it starts. systemd moves a
// timer's last trigger when it queues the start, so the service is asked
// whether that start ran: one that a Condition= skipped, or that has been
// "activating" for longer than the row's window, did not.
func (w *warden) timer(wd *world, r expectations.Row, rec *record) verdict {
	t, why := shown(wd.timers, wd.timersErr, r.Match)
	switch {
	case why != "":
		return unknownf("%s", why)
	case wd.bootErr != "":
		return unknownf("%s", wd.bootErr)
	}
	late, ahead := w.late(wd, r, rec, t.trigger) // every cycle, so the hours up are counted whatever follows
	switch {
	case t.load != "loaded":
		return missingf("not installed: load state %s", t.load)
	case t.active != "active":
		return missingf("the timer is %s %s", t.active, t.sub)
	case !comesBack(t.file) && t.file != "static":
		return missingf("the timer is %s: it will not fire after a boot", t.file)
	case t.result != "success":
		return missingf("the timer's result is %s", t.result)
	case t.unit == "":
		return missingf("the timer starts no unit")
	}
	s, why := shown(wd.services, wd.servicesErr, t.unit)
	window := int64(r.MaxSilence.Duration() / time.Second)
	switch {
	case why != "":
		return unknownf("its service: %s", why)
	case s.load != "loaded":
		return missingf("its service is not installed: load state %s", s.load)
	case s.result != "success" || s.active == "failed":
		return missingf("its last run failed: %s, result %s", s.active, s.result)
	case s.condAt > 0 && (s.cond == "no" || s.assert == "no"):
		return missingf("a condition of its service did not hold at the last start: it fired and nothing ran")
	case s.active == "activating" && s.left > 0 && wd.now-s.left > window:
		return missingf("its service has been starting for %s; it may be silent for %s", ago(wd.now-s.left), r.MaxSilence)
	}
	return w.fired(wd, r, rec, t.trigger, late, ahead)
}

// fired is the last part of a timer's judgement, the same for a system timer
// and a user's. A last run in time to come is not believed. A timer the host
// has never named a run for is not known, and says since when. Inside the
// boot grace a timer that has not fired since the boot, and that nothing is
// held against, is not missing; after it the window decides.
func (w *warden) fired(wd *world, r expectations.Row, rec *record, trigger int64, late, ahead bool) verdict {
	if ahead {
		return unknownf("its last run lies in time to come, or is no time: not believed")
	}
	s := *rec.Seen
	silent := fmt.Sprintf("no run for %s; it may be silent for %s", ago(wd.now-s.Last), r.MaxSilence)
	if r.Clock == expectations.ClockHostUp {
		silent = fmt.Sprintf("no run for %s of host up, %s by the clock; it may be silent for %s", ago(s.Up), ago(wd.now-s.Last), r.MaxSilence)
	}
	switch {
	case !rec.Named && late:
		return missingf("never seen running: %s", silent)
	case !rec.Named:
		return unknownf("never seen running: counted from the first look, %s ago", ago(wd.now-s.Last))
	case trigger < wd.booted && time.Duration(wd.now-wd.booted)*time.Second < w.cfg.bootGrace && rec.Since == 0:
		return present("not fired since the boot yet, inside the boot grace")
	case late:
		return missingf("%s", silent)
	}
	return present("")
}
