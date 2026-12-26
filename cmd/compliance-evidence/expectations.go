// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"unheaded/pkg/compliance/crosswalk"
	"unheaded/pkg/compliance/crosswalk/collect"
	"unheaded/pkg/compliance/well"
	"unheaded/pkg/database"
)

// The probe expectations-present (ADR-116 R9) and the record it leaves.
//
// The collector reads the registry of expected signals from the repository
// and each host's warden status through the probe, with no privilege: its
// account is in the warden's group. What the probe read goes two ways: a
// pass or a fail into the evidence file, as every probe's, and, when
// EXPECTATION_RECORDER_PASSWORD is set, the findings that have outlived
// their windows into unheaded_ops.expectation_findings (migration 077) as
// the record's own login, expectation_recorder. The ops writer's login,
// which six programs share, is not asked for and does not open the record.
// Without the login the evidence is all there is, and that is said.

const expectationsProbe = "expectations-present"

// statusMaxAgeEnv: how old a warden's status file may be, three of its
// intervals. A host whose warden runs at another WARDEN_INTERVAL sets it.
const statusMaxAgeEnv = "EXPECTATIONS_STATUS_MAX_AGE"

// statusFileEnv and wardenAccountEnv: where a host's warden keeps its status
// file and the account that must own it, when they are not the unit's own.
const (
	statusFileEnv    = "EXPECTATIONS_STATUS_FILE"
	wardenAccountEnv = "EXPECTATIONS_WARDEN_ACCOUNT"
)

// The bounds of EXPECTATIONS_STATUS_MAX_AGE: under a minute no file is ever
// fresh, past an hour a stopped warden reads as running.
const (
	statusMaxAgeLow  = time.Minute
	statusMaxAgeHigh = time.Hour
)

// statusMaxAge reads the setting; a value that does not hold is said and
// the default stands.
func statusMaxAge(getenv func(string) string, stderr io.Writer) time.Duration {
	v := strings.TrimSpace(getenv(statusMaxAgeEnv))
	if v == "" {
		return collect.DefaultWardenStatusMaxAge
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < statusMaxAgeLow || d > statusMaxAgeHigh {
		_, _ = fmt.Fprintf(stderr, "%s=%q is not a duration from %s to %s: %s stands\n", statusMaxAgeEnv, v, statusMaxAgeLow, statusMaxAgeHigh, collect.DefaultWardenStatusMaxAge)
		return collect.DefaultWardenStatusMaxAge
	}
	return d
}

// wantsExpectations reports whether the catalog names the probe at all.
func wantsExpectations(sources []crosswalk.Source) bool {
	for _, s := range sources {
		if s.Kind != crosswalk.KindHostProbe {
			continue
		}
		if _, probe, ok := strings.Cut(s.Ref, ":"); (ok && probe == expectationsProbe) || s.Ref == expectationsProbe {
			return true
		}
	}
	return false
}

// expectedSignals reads the registry for the probe. Without it the probe
// never passes (it fails on any finding and gives no record otherwise), so a
// registry that does not load is said and is not the end of the collection.
func expectedSignals(repoDir string, sources []crosswalk.Source, getenv func(string) string, stderr io.Writer) *collect.ExpectedSignals {
	if !wantsExpectations(sources) {
		return nil
	}
	e, err := collect.LoadExpectedSignals(repoDir, collect.StatusSettings{
		MaxAge:  statusMaxAge(getenv, stderr),
		File:    strings.TrimSpace(getenv(statusFileEnv)),
		Account: strings.TrimSpace(getenv(wardenAccountEnv)),
	})
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "expected signals: the registry or a setting does not hold, so no host can pass:", err)
		return nil
	}
	return e
}

// expectationsRecorder is the Well as this file needs it.
type expectationsRecorder interface {
	RecordExpectations(ctx context.Context, seen well.ExpectationsSeen) (well.ExpectationsRecorded, error)
}

// recorderPasswordEnv switches the record on: the password of
// expectation_recorder, from the collector's own environment file.
const recorderPasswordEnv = "EXPECTATION_RECORDER_PASSWORD"

// openRecorder connects to unheaded_ops as the record's own login.
func openRecorder(ctx context.Context) (expectationsRecorder, func(), error) {
	db, err := database.Connect(ctx, jobLimit(well.RecorderConfigFromEnv()))
	if err != nil {
		return nil, nil, err
	}
	return well.NewOpsStore(db), func() { _ = db.Close() }, nil
}

// recordExpectations says which probes gave no verdict and why, and records
// what the others read. Nothing here fails the collection: the evidence
// stands by itself, and a reading that was not recorded is read again at
// the next run while its findings last.
func recordExpectations(ctx context.Context, probes *collect.HostProbes, getenv func(string) string, stderr io.Writer,
	open func(context.Context) (expectationsRecorder, func(), error)) {
	for _, line := range probes.NoVerdict {
		_, _ = fmt.Fprintln(stderr, "no verdict:", line)
	}
	var readings []*collect.ExpectationsReading
	for key, v := range probes.Readings {
		if r, ok := v.(*collect.ExpectationsReading); ok && strings.HasSuffix(key, ":"+expectationsProbe) {
			readings = append(readings, r)
		}
	}
	if len(readings) == 0 {
		return
	}
	sort.Slice(readings, func(i, j int) bool { return readings[i].Host < readings[j].Host })
	for _, r := range readings {
		if r.UnknownLeftOut > 0 {
			_, _ = fmt.Fprintf(stderr, "expected signals: %s: %d missing signals the registry does not hold were counted and not recorded\n", r.Host, r.UnknownLeftOut)
		}
	}
	if getenv(recorderPasswordEnv) == "" {
		for _, r := range readings {
			if n := len(r.Lasting); n > 0 {
				_, _ = fmt.Fprintf(stderr, "expected signals: %s: %d past their window, in the evidence only: not recorded in The Well (no %s)\n", r.Host, n, recorderPasswordEnv)
			}
		}
		return
	}
	store, done, err := open(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "expected signals: not recorded in The Well:", err)
		return
	}
	defer done()
	for _, r := range readings {
		seen := well.ExpectationsSeen{Host: r.Host, SeenAt: r.SeenAt, States: r.States, SinceKnown: r.SinceKnown}
		for _, l := range r.Lasting {
			seen.Lasting = append(seen.Lasting, well.ExpectationFinding{Signal: l.Signal, Kind: l.Kind, FirstSeen: l.FirstSeen, Window: l.Window, Absence: l.Absence})
		}
		got, err := store.RecordExpectations(ctx, seen)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "expected signals: %s NOT recorded: %v\n", r.Host, err)
			continue
		}
		if got.Total() > 0 {
			_, _ = fmt.Fprintf(stderr, "expected signals: %s: recorded in The Well: %d lasting, %d cleared, %d withdrawn\n", r.Host, got.Lasting, got.Cleared, got.Withdrawn)
		}
	}
}
