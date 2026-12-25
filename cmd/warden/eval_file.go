// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"unheaded/pkg/expectations"
)

// The series the warden takes from other writers' textfiles, by name.
const (
	seriesContainerRunning = "unheaded_container_running"
	seriesContainerExit    = "unheaded_container_exit_code"
	seriesDockerOK         = "unheaded_host_state_docker_ok"
	seriesUserFailed       = "unheaded_user_unit_failed"
	seriesUserActive       = "unheaded_user_unit_active"
	seriesUserTrigger      = "unheaded_user_timer_last_trigger_timestamp_seconds"
	seriesModuleEnabled    = "unheaded_module_enabled"
)

var (
	hostStateSeries = map[string]bool{seriesContainerRunning: true, seriesContainerExit: true, seriesDockerOK: true}
	userUnitSeries  = map[string]bool{seriesUserFailed: true, seriesUserActive: true, seriesUserTrigger: true}
)

// textfile is another writer's .prom file as one cycle read it.
type textfile struct {
	samples []sample
	// err is why nothing in it can be trusted in this cycle: not there, too
	// large, older than it may be, or with lines that are no samples.
	err string
}

// ownedBy reports whether a file belongs to the account that is meant to
// write it. Every writer of the textfile directory may replace any file in
// it, and none of them can give a file to another account: the owner is what
// tells the collector's own file from one put in its place.
func ownedBy(info fs.FileInfo, uid uint32) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uid
}

// textfile reads one file of the textfile directory. A file older than
// maxAge says what was true then, so every row read from it is unknown; one
// with a malformed line may have lost the very line a row needs, and one that
// its writer's account does not own was written by somebody else, so those
// are unknown too.
func (w *warden) textfile(name string, maxAge time.Duration, now int64, want map[string]bool, uid uint32) textfile {
	raw, info, err := readCapped(w.cfg.textfileDir, name, w.cfg.maxTextfile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return textfile{err: name + " is not there"}
	case errors.Is(err, errTooLarge):
		return textfile{err: fmt.Sprintf("%s is larger than %d bytes", name, w.cfg.maxTextfile)}
	case err != nil:
		return textfile{err: name + " cannot be read"}
	case !ownedBy(info, uid):
		return textfile{err: fmt.Sprintf("%s is not owned by uid %d: its own writer did not write it", name, uid)}
	}
	age := time.Duration(now-info.ModTime().Unix()) * time.Second
	if age > maxAge || age < -w.cfg.clockSkew {
		return textfile{err: fmt.Sprintf("%s was written %s ago, and may be %s old", name, ago(int64(age/time.Second)), maxAge)}
	}
	samples, rejected := parseProm(raw, want)
	if rejected > 0 {
		return textfile{err: fmt.Sprintf("%s has %d lines that are no samples", name, rejected)}
	}
	return textfile{samples: samples}
}

// one returns the value of the one sample with these labels: ok is false when
// there is none. Where a file says the same thing twice and differently, the
// smaller value wins: a gauge of 1 for "runs" and 0 for "does not" then reads
// as "does not".
func (t textfile) one(name string, pairs ...string) (v float64, ok bool) {
	for i, s := range find(t.samples, name, pairs...) {
		if i == 0 || s.value < v || s.value != s.value {
			v = s.value
		}
		ok = true
	}
	return v, ok
}

// container judges a Docker container from host_state.prom, which root's
// timer writes: the warden never opens the Docker socket.
func (w *warden) container(wd *world, r expectations.Row) verdict {
	t := wd.hostState
	if t.err != "" {
		return unknownf("%s", t.err)
	}
	if ok, there := t.one(seriesDockerOK); there && ok != 1 {
		return unknownf("docker did not answer the collector of %s", w.cfg.hostState)
	}
	running, there := t.one(seriesContainerRunning, "name", r.Match)
	if there && running == 1 {
		return present("")
	}
	if code, exited := t.one(seriesContainerExit, "name", r.Match); r.Boot == expectations.BootManual && (!there || (exited && code == 0)) {
		return manual("started by hand, not started")
	}
	if !there {
		return missingf("no such container")
	}
	return missingf("not running")
}

// lxd judges an LXD container by its cgroup: it is there while the container
// runs. LXD's socket is not opened.
func (w *warden) lxd(r expectations.Row) verdict {
	root, err := os.OpenRoot(w.cfg.lxdRoot)
	if err != nil {
		return unknownf("the cgroup tree cannot be read")
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat("lxc.payload." + r.Match)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return missingf("not running: it has no cgroup")
	case err != nil:
		return unknownf("its cgroup cannot be read")
	case !info.IsDir():
		return missingf("not running: its cgroup is no directory")
	}
	return present("")
}

// fileRow judges a file by stat alone: there, a regular file, large enough,
// young enough. It is opened through its root, so a link that was put there
// since the start and leads out of the root is not followed.
func (w *warden) fileRow(wd *world, it item, rec *record) verdict {
	r := it.row
	if r.Clock == expectations.ClockHostUp && wd.bootErr != "" {
		return unknownf("%s", wd.bootErr)
	}
	root, err := os.OpenRoot(it.root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return missingf("not there: neither is its directory")
		}
		return unknownf("its directory cannot be read")
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(it.rel)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return missingf("not there")
	case err != nil:
		return unknownf("cannot be read")
	case !info.Mode().IsRegular():
		return missingf("not a regular file")
	case float64(info.Size()) < r.MinVolume:
		return missingf("%d bytes, fewer than %s", info.Size(), strconv.FormatFloat(r.MinVolume, 'f', -1, 64))
	}
	written := info.ModTime().Unix()
	if time.Duration(written-wd.now)*time.Second > w.cfg.clockSkew {
		return unknownf("written in time to come: its age cannot be told")
	}
	if w.late(wd, r, rec, written) {
		return missingf("written %s ago; it may be %s old", ago(wd.now-written), r.MaxSilence)
	}
	return present("")
}

// userUnit judges a unit of the operator's own manager from the user-units
// textfile. Whether it is enabled is not in the file, and is not judged.
func (w *warden) userUnit(wd *world, r expectations.Row) verdict {
	t := wd.userUnits
	if t.err != "" {
		return unknownf("%s", t.err)
	}
	failed, hasFailed := t.one(seriesUserFailed, "unit", r.Match)
	active, hasActive := t.one(seriesUserActive, "unit", r.Match)
	switch {
	case !hasFailed && !hasActive:
		if r.Boot == expectations.BootManual {
			return manual("started by hand, not loaded")
		}
		return missingf("the operator's manager has no such unit loaded")
	case hasFailed && failed != 0:
		return missingf("failed")
	case !hasActive:
		return unknownf("%s does not say whether it is active", w.cfg.userUnits)
	case active == 1:
		return present("")
	case r.Boot == expectations.BootManual:
		return manual("started by hand, not started")
	}
	return missingf("not active")
}

// userTimer judges a timer of the operator's own manager the same way.
func (w *warden) userTimer(wd *world, r expectations.Row, rec *record) verdict {
	t := wd.userUnits
	switch {
	case t.err != "":
		return unknownf("%s", t.err)
	case wd.bootErr != "":
		return unknownf("%s", wd.bootErr)
	}
	failed, hasFailed := t.one(seriesUserFailed, "unit", r.Match)
	active, hasActive := t.one(seriesUserActive, "unit", r.Match)
	trigger, hasTrigger := t.one(seriesUserTrigger, "unit", r.Match)
	run := int64(0)
	if hasTrigger && trigger > 0 && trigger < 1e11 {
		run = int64(trigger)
	}
	late := w.late(wd, r, rec, run)
	service := strings.TrimSuffix(r.Match, ".timer") + ".service"
	switch {
	case !hasFailed && !hasActive && !hasTrigger:
		return missingf("the operator's manager has no such timer loaded")
	case hasFailed && failed != 0:
		return missingf("the timer failed")
	case !hasActive || !hasTrigger:
		return unknownf("%s does not say whether it is active and when it last fired", w.cfg.userUnits)
	case active != 1:
		return missingf("the timer is not active")
	}
	if f, ok := t.one(seriesUserFailed, "unit", service); ok && f != 0 {
		return missingf("its last run failed")
	}
	return w.fired(wd, r, rec, run, late)
}

var moduleName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// moduleOn reports whether a module's rows are owed. Only a switch that says
// off takes them away: a file that is not there, cannot be read, says nothing
// or is not the switch's own account's leaves them owed, since silence must
// not excuse an absence and a forged switch must not either.
func (w *warden) moduleOn(module string) bool {
	if !moduleName.MatchString(module) {
		return true
	}
	raw, info, err := readCapped(w.cfg.textfileDir, "module_"+module+".prom", w.cfg.maxTextfile)
	if err != nil || !ownedBy(info, w.cfg.modulesUID) {
		return true
	}
	samples, _ := parseProm(raw, map[string]bool{seriesModuleEnabled: true})
	v, ok := textfile{samples: samples}.one(seriesModuleEnabled, "module", module)
	return !ok || v != 0
}

var bootIDRe = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// procBoot reads this boot's id and the time it began from a proc tree.
func procBoot(proc string) (id string, booted int64, err error) {
	raw, _, err := readCapped(proc, "sys/kernel/random/boot_id", 256)
	if err != nil {
		return "", 0, err
	}
	if id = strings.TrimSpace(string(raw)); !bootIDRe.MatchString(id) {
		return "", 0, errors.New("boot_id is no boot id")
	}
	stat, _, err := readCapped(proc, "stat", 4<<20)
	if err != nil {
		return "", 0, err
	}
	for _, line := range bytes.Split(stat, []byte("\n")) {
		if v, ok := strings.CutPrefix(string(line), "btime "); ok {
			if booted, err = strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && booted > 0 {
				return id, booted, nil
			}
		}
	}
	return "", 0, errors.New("no btime in stat")
}
