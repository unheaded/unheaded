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

// The two things the warden asks of systemd, word for word. The unit names
// follow "--", so none of them can be read as an option. There is no shell.
var (
	unitArgv  = []string{"show", "--no-pager", "--property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,NRestarts", "--"}
	timerArgv = []string{"show", "--no-pager", "--timestamp=unix", "--property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,Unit,LastTriggerUSec", "--"}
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
// one of the two above, and "show" only reads. The path is the absolute one
// of the setting, run as it stands: nothing is looked up in PATH, there is no
// shell, the environment is one fixed variable, and standard input is closed.
func realSystemctl(path string, timeout time.Duration) systemctlFunc {
	return func(ctx context.Context, argv []string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		out := &capped{max: maxShow}
		cmd := &exec.Cmd{Path: path, Args: append([]string{path}, argv...), Env: []string{"LC_ALL=C"}, Stdout: out, WaitDelay: time.Second}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				return nil, err
			}
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			<-done
			return nil, ctx.Err()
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
	unit                            string // a timer: the unit it starts
	trigger                         int64  // a timer: when it last fired, 0 for never in this boot
	err                             string // why this one unit could not be read
}

var (
	stateWord = regexp.MustCompile(`^[a-z0-9-]{0,32}$`)
	unixStamp = regexp.MustCompile(`^@([0-9]{1,12})$`)
)

// parseShow reads the answer for n units: one block a unit, in the order
// asked. It is strict: a line that is no property asked for, a state that is
// no state word, a block too many or too few, and the whole answer is
// refused. What systemd says is never passed on, only compared.
func parseShow(out []byte, n int, timer bool) ([]unitState, error) {
	blocks := strings.Split(strings.TrimRight(string(out), "\n"), "\n\n")
	if len(blocks) != n {
		return nil, fmt.Errorf("%d units in the answer, %d asked", len(blocks), n)
	}
	states := make([]unitState, 0, n)
	for _, b := range blocks {
		var u unitState
		seen := map[string]bool{}
		for _, line := range strings.Split(b, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok || seen[k] {
				return nil, errors.New("a line that is no property, or one given twice")
			}
			seen[k] = true
			word := func(dst *string) error {
				if !stateWord.MatchString(v) {
					return fmt.Errorf("%s is no state word", k)
				}
				*dst = v
				return nil
			}
			var err error
			switch {
			case k == "Id":
				if !unitName.MatchString(v) {
					err = errors.New("the Id is no unit name")
				}
			case k == "LoadState":
				err = word(&u.load)
			case k == "ActiveState":
				err = word(&u.active)
			case k == "SubState":
				err = word(&u.sub)
			case k == "UnitFileState":
				err = word(&u.file)
			case k == "Result":
				err = word(&u.result)
			case k == "NRestarts" && !timer:
				if _, e := strconv.ParseUint(v, 10, 32); e != nil {
					err = errors.New("the count of restarts is no number")
				}
			case k == "Unit" && timer:
				if v != "" && !unitName.MatchString(v) {
					err = errors.New("the unit a timer starts is no unit name")
				}
				u.unit = v
			case k == "LastTriggerUSec" && timer:
				if m := unixStamp.FindStringSubmatch(v); m != nil {
					u.trigger, _ = strconv.ParseInt(m[1], 10, 64)
				} else if v != "" {
					err = errors.New("the last trigger is no Unix time")
				}
			default:
				err = errors.New("a property that was not asked for")
			}
			if err != nil {
				return nil, err
			}
		}
		if !seen["Id"] || !seen["LoadState"] || !seen["ActiveState"] {
			return nil, errors.New("a unit without Id, LoadState or ActiveState")
		}
		states = append(states, u)
	}
	return states, nil
}

// show asks systemd for a list of units in one call. When it does not answer
// in time, every unit of the list is unknown for this cycle. When the call
// fails or its answer cannot be read, the units are asked one by one: a
// single name that systemd refuses fails the whole call, and must cost its
// own row only, not every row's.
func (w *warden) show(ctx context.Context, argv, units []string, timer bool) (map[string]unitState, string) {
	units = slices.Compact(slices.Sorted(slices.Values(units)))
	for _, u := range units {
		if !unitName.MatchString(u) {
			return nil, "a unit name that is none was about to be asked"
		}
	}
	slow := fmt.Sprintf("systemctl did not answer in %s", w.cfg.systemctlTimeout)
	m := make(map[string]unitState, len(units))
	out, err := w.systemctl(ctx, append(slices.Clone(argv), units...))
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, slow
	}
	if err == nil {
		if states, err := parseShow(out, len(units), timer); err == nil {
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
		states, err := parseShow(out, 1, timer)
		if err != nil {
			m[u] = unitState{err: "the answer of systemctl could not be read: " + err.Error()}
			continue
		}
		m[u] = states[0]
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
// again after a boot without a person. A static unit has nothing to enable
// and is pulled in by what needs it; a generated one is made at every boot.
func comesBack(fileState string) bool {
	return fileState == "enabled" || fileState == "static" || fileState == "generated"
}

// unit judges a system unit. Not active is missing, with the state as the
// reason, and so is a unit that runs now and will not after a boot. A unit
// started by hand waits only while it is cleanly inactive: one that failed
// was started.
func (w *warden) unit(wd *world, r expectations.Row) verdict {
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
	case r.Boot == expectations.BootEnabled && !comesBack(u.file):
		return missingf("active, but %s: will not come back after a boot", u.file)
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

// timer judges a system timer and the service it starts.
func (w *warden) timer(wd *world, r expectations.Row, rec *record) verdict {
	t, why := shown(wd.timers, wd.timersErr, r.Match)
	switch {
	case why != "":
		return unknownf("%s", why)
	case wd.bootErr != "":
		return unknownf("%s", wd.bootErr)
	}
	late := w.late(wd, r, rec, t.trigger) // every cycle, so the hours up are counted whatever follows
	switch {
	case t.load != "loaded":
		return missingf("not installed: load state %s", t.load)
	case t.active != "active":
		return missingf("the timer is %s %s", t.active, t.sub)
	case !comesBack(t.file):
		return missingf("the timer is %s: it will not fire after a boot", t.file)
	case t.result != "success":
		return missingf("the timer's result is %s", t.result)
	case t.unit == "":
		return missingf("the timer starts no unit")
	}
	s, why := shown(wd.services, wd.servicesErr, t.unit)
	switch {
	case why != "":
		return unknownf("its service: %s", why)
	case s.load != "loaded":
		return missingf("its service is not installed: load state %s", s.load)
	case s.result != "success" || s.active == "failed":
		return missingf("its last run failed: %s, result %s", s.active, s.result)
	}
	return w.fired(wd, r, rec, t.trigger, late)
}

// fired is the last part of a timer's judgement, the same for a system timer
// and a user's: inside the boot grace one that has not fired since the boot
// is not missing; after it the window decides.
func (w *warden) fired(wd *world, r expectations.Row, rec *record, trigger int64, late bool) verdict {
	if trigger < wd.booted && time.Duration(wd.now-wd.booted)*time.Second < w.cfg.bootGrace {
		return present("not fired since the boot yet, inside the boot grace")
	}
	if !late {
		return present("")
	}
	s := *rec.Seen
	if r.Clock == expectations.ClockHostUp {
		return missingf("no run for %s of host up, %s by the clock; it may be silent for %s", ago(s.Up), ago(wd.now-s.Last), r.MaxSilence)
	}
	return missingf("no run for %s; it may be silent for %s", ago(wd.now-s.Last), r.MaxSilence)
}
