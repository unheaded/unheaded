// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"unheaded/pkg/expectations"
	"unheaded/pkg/statefile"
)

// record is what the warden keeps of one signal between cycles, restarts and
// boots.
type record struct {
	// Since is when an open finding was first seen; 0 when none is open.
	Since int64 `json:"since,omitempty"`
	// Good counts the good cycles in a row while a finding is open.
	Good int `json:"good,omitempty"`
	// Unknown is since when the row could not be read.
	Unknown int64 `json:"unknown,omitempty"`
	// Streak counts a /ready's refusals in a row.
	Streak int `json:"streak,omitempty"`
	// Calm counts the looks in a row that could be read, while Unknown is
	// still set: it takes clearAfter of them to end the count.
	Calm int `json:"calm,omitempty"`
	// Restarts is the count of restarts at the last look (a unit's NRestarts,
	// a container's RestartCount); nil before the first.
	Restarts *int64 `json:"restarts,omitempty"`
	// Named says that the host has once named a run or a line for this row.
	// Until then Seen counts from the warden's first look, and the row is not
	// known: never seen is not present.
	Named bool `json:"named,omitempty"`
	// Seen is the last run and the hours up since. systemd forgets a timer's
	// last run at boot when Persistent= is off; this is where it is kept.
	Seen *expectations.Seen `json:"seen,omitempty"`
}

const (
	stateSchema = "unheaded.warden.state/v1"
	stateName   = "state.json"
	// maxState bounds what is read back. A record is under 200 bytes, and
	// there is one a judged row at most.
	maxState = 4 << 20
)

// stateDoc is the state file.
type stateDoc struct {
	Schema  string             `json:"schema"`
	Host    string             `json:"host"`
	Written int64              `json:"written"`
	Signals map[string]*record `json:"signals"`
}

// loadState reads the state file. One that is not there is an empty state.
// One that is torn, of another schema, from another host or from a time to
// come is refused: nothing in it is trusted, it is put aside under
// state.json.refused for a person, and the returned reason is said in the
// journal and on the textfile. Records of signals that are not in the plan
// are dropped, so the file is never larger than the plan.
func loadState(dir, host string, now int64, skew time.Duration, plan []item) (records map[string]*record, found bool, refused string) {
	records = map[string]*record{}
	raw, _, err := readCapped(dir, stateName, maxState)
	if errors.Is(err, fs.ErrNotExist) {
		return records, false, ""
	}
	doc, why := decodeState(raw, err, host, now, skew)
	if why != "" {
		if root, err := os.OpenRoot(dir); err == nil {
			_ = root.Rename(stateName, stateName+".refused")
			_ = root.Close()
		}
		return records, false, why
	}
	for _, it := range plan {
		if rec := doc.Signals[it.row.Signal]; rec != nil && it.via != "" {
			records[it.row.Signal] = rec
		}
	}
	return records, true, ""
}

func decodeState(raw []byte, err error, host string, now int64, skew time.Duration) (stateDoc, string) {
	var doc stateDoc
	if err != nil {
		return doc, "it cannot be read, or is larger than its bound"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return doc, "it is not whole: a torn write, or not the warden's"
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return doc, "something follows the state"
	}
	latest := now + int64(skew/time.Second)
	switch {
	case doc.Schema != stateSchema:
		return doc, "its schema is not this warden's"
	case doc.Host != host:
		return doc, "it is another host's"
	case doc.Written <= 0 || doc.Written > latest:
		return doc, "it was written in time to come: this host's clock went back, or the file is not this host's"
	}
	for _, rec := range doc.Signals {
		if rec == nil {
			return doc, "a record is empty"
		}
		times := []int64{rec.Since, rec.Unknown}
		if rec.Seen != nil {
			times = append(times, rec.Seen.Last, rec.Seen.At, rec.Seen.Up)
		}
		for _, t := range times {
			if t < 0 || t > latest {
				return doc, "a record holds a time that is none, or one to come"
			}
		}
		if rec.Good < 0 || rec.Streak < 0 || rec.Calm < 0 || (rec.Restarts != nil && *rec.Restarts < 0) {
			return doc, "a record holds a count below zero"
		}
	}
	return doc, ""
}

// saveState replaces the state file, all of it or nothing (statefile:
// a temporary file, fsync, rename, fsync of the directory).
func saveState(dir, host string, now int64, records map[string]*record) error {
	raw, err := json.Marshal(stateDoc{Schema: stateSchema, Host: host, Written: now, Signals: records})
	if err != nil {
		return err
	}
	if len(raw) > maxState {
		return fmt.Errorf("the state is %d bytes, more than %d", len(raw), maxState)
	}
	return statefile.WriteFile(filepath.Join(dir, stateName), raw, 0o600)
}
