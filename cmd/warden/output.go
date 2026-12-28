// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"unheaded/pkg/expectations"
	"unheaded/pkg/statefile"
)

// The files a cycle leaves.
const (
	promName   = "warden.prom"
	statusName = "status.json"
)

// judged reports whether a state is one of a row the warden looked at.
func judged(state string) bool {
	return state == statePresent || state == stateMissing || state == stateUnknown || state == stateManual
}

// renderProm writes the cycle for huginn's textfile collector, which adds the
// host label. Every label value is a signal id or a kind of the registry, or
// one of this file's own state words: nothing a unit, a file or a service
// said is in here.
//
//	unheaded_expectation_missing{signal,kind}   1 missing, 0 not; one a row the warden judges
//	unheaded_warden_signals{state}              rows by state; all of them add up to the rows of the host
//	unheaded_warden_last_cycle_timestamp_seconds
//	unheaded_warden_cycle_duration_seconds
//	unheaded_warden_state_refused               1 when the state file found at the start was not trusted
//	unheaded_warden_state_found                 1 when a state file was found at the start and taken
//	unheaded_warden_textfile_rows_left_out      rows with no line here because of the size bound
//
// huginn forwards a bounded part of a file, so this one is bounded too:
// the missing rows are written first, then the others while they fit, and
// the number left out is said. The counts are always whole.
func renderProm(s snapshot, limit int) []byte {
	var head, tail strings.Builder
	head.WriteString("# HELP unheaded_warden_signals Rows of the registry this host's warden answers for, by state (cmd/warden).\n# TYPE unheaded_warden_signals gauge\n")
	for _, st := range states {
		fmt.Fprintf(&head, "unheaded_warden_signals{state=%q} %d\n", st, s.Counts[st])
	}
	refused := 0
	if s.StateRefused {
		refused = 1
	}
	fmt.Fprintf(&head, "# HELP unheaded_warden_last_cycle_timestamp_seconds When the warden last finished looking at every row.\n# TYPE unheaded_warden_last_cycle_timestamp_seconds gauge\nunheaded_warden_last_cycle_timestamp_seconds %d\n", s.Ended)
	fmt.Fprintf(&head, "# HELP unheaded_warden_cycle_duration_seconds How long that took.\n# TYPE unheaded_warden_cycle_duration_seconds gauge\nunheaded_warden_cycle_duration_seconds %d\n", max(s.Ended-s.Started, 0))
	fmt.Fprintf(&head, "# HELP unheaded_warden_state_refused 1 when the state file found at the start was not trusted: first-seen times and hours up began anew.\n# TYPE unheaded_warden_state_refused gauge\nunheaded_warden_state_refused %d\n", refused)
	found := 0
	if s.StateFound {
		found = 1
	}
	fmt.Fprintf(&head, "# HELP unheaded_warden_state_found 1 when a state file was found at the start and taken; 0 after a first start, a deleted file or a refused one.\n# TYPE unheaded_warden_state_found gauge\nunheaded_warden_state_found %d\n", found)
	head.WriteString("# HELP unheaded_expectation_missing 1 while an expected signal is missing on this host, 0 while it is not (cmd/warden).\n# TYPE unheaded_expectation_missing gauge\n")
	const leftOut = "# HELP unheaded_warden_textfile_rows_left_out Rows with no unheaded_expectation_missing line because the file would pass its size bound.\n# TYPE unheaded_warden_textfile_rows_left_out gauge\nunheaded_warden_textfile_rows_left_out %d\n"

	room := limit - head.Len() - len(leftOut) - 8
	left := 0
	write := func(o outcome, v int) {
		line := fmt.Sprintf("unheaded_expectation_missing{signal=%q,kind=%q} %d\n", o.Signal, o.Kind, v)
		if !expectations.ValidSignal(o.Signal) || !slices.Contains(expectations.Kinds, o.Kind) || len(line) > room {
			left++
			return
		}
		room -= len(line)
		tail.WriteString(line)
	}
	for _, o := range s.Rows {
		if o.State == stateMissing {
			write(o, 1)
		}
	}
	for _, o := range s.Rows {
		if judged(o.State) && o.State != stateMissing {
			write(o, 0)
		}
	}
	return []byte(head.String() + tail.String() + fmt.Sprintf(leftOut, left))
}

// publish writes what a cycle found: the textfile for huginn, 0644 like its
// neighbours, and the status file for people and for the host's mailer,
// 0640. Each is replaced whole or not at all.
func (w *warden) publish(s snapshot) error {
	if err := statefile.WriteShared(filepath.Join(w.cfg.textfileDir, promName), renderProm(s, int(w.cfg.maxOut)), 0o644); err != nil {
		return fmt.Errorf("%s: %w", promName, err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := statefile.WriteFile(w.cfg.statusFile, append(raw, '\n'), 0o640); err != nil {
		return fmt.Errorf("%s: %w", statusName, err)
	}
	return nil
}

// printSnapshot writes a cycle for a person: one line a row, then the
// counts. It is what --dry-run shows.
func printSnapshot(out io.Writer, s snapshot) {
	t := tabwriter.NewWriter(out, 0, 8, 2, ' ', 0)
	_, _ = fmt.Fprintln(t, "STATE\tSIGNAL\tSINCE\tWHY")
	for _, o := range s.Rows {
		since := ""
		if o.Since != 0 {
			since = ago(s.Ended-o.Since) + " ago"
		}
		_, _ = fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", o.State, o.Signal, since, o.Reason)
	}
	_ = t.Flush()
	var parts []string
	checked := 0
	for _, st := range states {
		if judged(st) {
			checked += s.Counts[st]
		}
		parts = append(parts, fmt.Sprintf("%s %d", st, s.Counts[st]))
	}
	_, _ = fmt.Fprintf(out, "%s: %d rows, %d checked: %s\n", s.Host, len(s.Rows), checked, strings.Join(parts, ", "))
}

// beatSender takes what a cycle found to the mailers. It must not wait: the
// cycle is still running.
type beatSender interface {
	Tell(s snapshot)
}

// beat is the cycle as a host tells it: counts, and the ids of what is
// missing, the longest missing first, and of what waits for a hand, the pages
// first. No reason and no text travels. The sequence, the alert path, the
// digest day and the goodbye are the sender's to give (pkg/wardenbeat).
func (s snapshot) beat() expectations.Beat {
	b := expectations.Beat{Host: s.Host, BootID: s.BootID, Rows: s.registry}
	var missing []expectations.BeatFinding
	var pages, others []string
	for _, o := range s.Rows {
		switch o.State {
		case statePresent:
		case stateMissing:
			b.Missing++
			missing = append(missing, expectations.BeatFinding{Signal: o.Signal, Since: o.Since})
		case stateUnknown:
			b.Unknown++
		case stateManual:
			b.Waiting++
			if o.Kind == expectations.KindPage {
				pages = append(pages, o.Signal)
			} else {
				others = append(others, o.Signal)
			}
		case stateOff:
			b.Off++
			continue
		default:
			continue
		}
		b.Checked++
	}
	slices.SortStableFunc(missing, func(x, y expectations.BeatFinding) int { return int(x.Since - y.Since) })
	b.Findings = missing[:min(len(missing), expectations.MaxBeatFindings)]
	b.Manual = append(pages, others...)
	b.Manual = b.Manual[:min(len(b.Manual), expectations.MaxBeatFindings)]
	return b
}
