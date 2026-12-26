// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	seriesContainerState   = "unheaded_container_state"
	seriesContainerRestart = "unheaded_container_restart_count"
	seriesDockerOK         = "unheaded_host_state_docker_ok"
	seriesUserFailed       = "unheaded_user_unit_failed"
	seriesUserActive       = "unheaded_user_unit_active"
	seriesUserTrigger      = "unheaded_user_timer_last_trigger_timestamp_seconds"
	seriesModuleEnabled    = "unheaded_module_enabled"
)

var (
	hostStateSeries = map[string]bool{seriesContainerRunning: true, seriesContainerExit: true, seriesContainerState: true, seriesContainerRestart: true, seriesDockerOK: true}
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
	raw, info, err := w.readText(w.cfg.textfileDir, name, w.cfg.maxTextfile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return textfile{err: name + " is not there"}
	case errors.Is(err, errNotRegular):
		return textfile{err: name + " is not a regular file: a link, a pipe or a directory is not read"}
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

// dockerStates are the states Docker itself names (.State.Status). Only
// "running" is present: Docker's older boolean is true for a container that
// restarts in a loop as well.
var dockerStates = []string{"created", "running", "paused", "restarting", "removing", "exited", "dead"}

// container judges a Docker container from host_state.prom, which root's
// timer writes: the warden never opens the Docker socket. Present is the
// state Docker calls running, and no restart since the last look: a
// container that dies and comes back between two looks is running at both.
func (w *warden) container(wd *world, r expectations.Row, rec *record) verdict {
	t := wd.hostState
	if t.err != "" {
		return unknownf("%s", t.err)
	}
	if ok, there := t.one(seriesDockerOK); there && ok != 1 {
		return unknownf("docker did not answer the collector of %s", w.cfg.hostState)
	}
	states := find(t.samples, seriesContainerState, "name", r.Match)
	_, listed := t.one(seriesContainerRunning, "name", r.Match)
	exit, exited := t.one(seriesContainerExit, "name", r.Match)
	byHand := r.Boot == expectations.BootManual
	switch {
	case len(states) == 0 && !listed && byHand:
		return manual("started by hand, not started")
	case len(states) == 0 && !listed:
		return missingf("no such container")
	case len(states) == 0:
		return unknownf("%s does not say its state: the collector is older than this warden", w.cfg.hostState)
	}
	// Said twice and differently, the worse one holds; a word Docker does not
	// name, or a value that is neither 0 nor 1, is no state at all.
	state := ""
	for _, s := range states {
		word := s.labels["state"]
		switch {
		case s.value == 0:
			continue
		case s.value != 1 || !slices.Contains(dockerStates, word):
			word = "a state docker does not name"
		}
		if state == "" || state == "running" {
			state = word
		}
	}
	switch {
	case state == "":
		return missingf("in no state the collector names")
	case state != "running" && byHand && (state == "created" || (state == "exited" && exited && exit == 0)):
		return manual("started by hand, not started")
	case state != "running":
		return missingf("%s", state)
	}
	if n, ok := t.most(seriesContainerRestart, "name", r.Match); ok {
		if up := rose(rec, n); up > 0 {
			return missingf("restarted %d times since the last look", up)
		}
	}
	return present("")
}

// most returns the largest whole value of the samples with these labels: a
// count said twice is the larger one.
func (t textfile) most(name string, pairs ...string) (n int64, ok bool) {
	for _, s := range find(t.samples, name, pairs...) {
		if s.value >= 0 && s.value < 1e12 && (!ok || int64(s.value) > n) {
			n, ok = int64(s.value), true
		}
	}
	return n, ok
}

// lxd judges an LXD container by its cgroup, without LXD's socket. The cgroup
// is there while the container exists; it runs while the cgroup holds a
// process and is not frozen (cgroup.events).
func (w *warden) lxd(ctx context.Context, r expectations.Row) verdict {
	v, ok := bounded(ctx, w, "cgroup "+r.Match, func() verdict { return w.lxdLook(r) })
	if !ok {
		return unknownf("%s", w.cut("its cgroup"))
	}
	return v
}

func (w *warden) lxdLook(r expectations.Row) verdict {
	cgroup := "lxc.payload." + r.Match
	info, err := w.stat(w.cfg.lxdRoot, cgroup)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return missingf("not running: it has no cgroup")
	case err != nil:
		return unknownf("its cgroup cannot be read")
	case !info.IsDir():
		return missingf("not running: its cgroup is no directory")
	}
	raw, _, err := w.readText(filepath.Join(w.cfg.lxdRoot, cgroup), "cgroup.events", 4096)
	if err != nil {
		return unknownf("cgroup.events of its cgroup cannot be read")
	}
	events := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if k, v, ok := strings.Cut(line, " "); ok {
			events[k] = strings.TrimSpace(v)
		}
	}
	switch {
	case events["populated"] == "0":
		return missingf("stopped: its cgroup holds no process")
	case events["populated"] != "1" || (events["frozen"] != "0" && events["frozen"] != "1"):
		return unknownf("cgroup.events of its cgroup says nothing this warden reads")
	case events["frozen"] == "1":
		return missingf("frozen")
	}
	return present("")
}

// statIn is the real stat of a file under a root: through os.Root, so a link
// that was put there since the start and leads out of the root is not
// followed. It opens nothing.
func statIn(root, rel string) (fs.FileInfo, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.Stat(rel)
}

// fileRow judges a file by stat alone: there, a regular file, not empty,
// large enough, its own account's where the row names one, young enough.
func (w *warden) fileRow(ctx context.Context, wd *world, it item, rec *record) verdict {
	r := it.row
	if r.Clock == expectations.ClockHostUp && wd.bootErr != "" {
		return unknownf("%s", wd.bootErr)
	}
	type result struct {
		info fs.FileInfo
		err  error
	}
	// One hung read under a root cuts every row under it, each at once.
	st, ok := bounded(ctx, w, "files under "+it.root, func() result { info, err := w.stat(it.root, it.rel); return result{info, err} })
	if !ok {
		return unknownf("%s", w.cut("the file"))
	}
	info, err := st.info, st.err
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return missingf("not there")
	case err != nil:
		return unknownf("cannot be read")
	case !info.Mode().IsRegular():
		return missingf("not a regular file")
	case info.Size() == 0:
		return missingf("empty: written, and nothing in it")
	case float64(info.Size()) < r.MinVolume:
		return missingf("%d bytes, fewer than %s", info.Size(), strconv.FormatFloat(r.MinVolume, 'f', -1, 64))
	case it.uid != nil && !ownedBy(info, *it.uid):
		return missingf("not written by its own account, %s: somebody else put it there", r.Account)
	}
	written := info.ModTime().Unix()
	late, ahead := w.late(wd, r, rec, written)
	switch {
	case ahead:
		return unknownf("written in time to come: its age cannot be told")
	case late:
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
	if hasTrigger {
		run = asTime(trigger)
	}
	late, ahead := w.late(wd, r, rec, run)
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
	return w.fired(wd, r, rec, run, late, ahead)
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
	raw, info, err := w.readText(w.cfg.textfileDir, "module_"+module+".prom", w.cfg.maxTextfile)
	if err != nil || !ownedBy(info, w.cfg.modulesUID) {
		return true
	}
	samples, _ := parseProm(raw, map[string]bool{seriesModuleEnabled: true})
	said := find(samples, seriesModuleEnabled, "module", module)
	for _, s := range said {
		if s.value != 0 { // on, or said twice and differently, or no number: owed
			return true
		}
	}
	return len(said) == 0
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
