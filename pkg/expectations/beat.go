// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package expectations

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"
)

// The bounds of a beat. A reader takes MaxBeatBytes at most and refuses more;
// the largest beat Validate accepts fits (TestLargestBeatFits).
const (
	MaxBeatBytes    = 16 << 10
	MaxBeatFindings = 50
	maxSignals      = 100_000
)

// The states of the sender's alert path, as its warden sees it.
const (
	PathOK        = "ok"         // the mailer answered and has a recent pipeline receipt
	PathNoReceipt = "no-receipt" // the mailer answered; Alertmanager has gone silent
	PathNoAnswer  = "no-answer"  // the mailer did not answer its own host's warden
	PathUnknown   = "unknown"    // not asked yet
)

// Beat is what a host's warden tells both mailers every beat interval. It
// carries counts, signal ids and times: no log text, no address, no reason in
// free words. The receiver judges silence by its own clock; the times in here
// are for people.
type Beat struct {
	Host     string `json:"host"`
	BootID   string `json:"boot_id"`
	Sequence uint64 `json:"seq"` // from 1, moves forward within a boot
	Checked  int    `json:"checked"`
	Missing  int    `json:"missing"`
	Unknown  int    `json:"unknown"` // could not be read: never counted as present
	// Findings are the missing signals, the longest missing first, at most
	// MaxBeatFindings; Missing is the true number.
	Findings []BeatFinding `json:"findings,omitempty"`
	// Manual are the rows with boot: manual that are not started, at most
	// MaxBeatFindings.
	Manual []string  `json:"manual,omitempty"`
	Path   AlertPath `json:"alert_path"`
	// DigestDay is the UTC day of the last digest the relay accepted from the
	// sender's mailer, YYYY-MM-DD, or empty.
	DigestDay string `json:"digest_day,omitempty"`
}

// BeatFinding is one missing signal.
type BeatFinding struct {
	Signal string `json:"signal"`
	Since  int64  `json:"since"` // Unix seconds, the sender's clock
}

// AlertPath is the state of the sender's own road to a mail.
type AlertPath struct {
	State       string `json:"state"`
	LastReceipt int64  `json:"last_receipt,omitempty"` // Unix seconds; 0 is never
}

var bootIDRe = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// maxUnix is 9999-12-31T23:59:59Z: a later time prints as nonsense.
const maxUnix = 253402300799

// Validate checks every bound. A beat that contradicts itself is refused: one
// that says nothing is missing and names a finding must not read as good news.
func (b Beat) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if !hostRe.MatchString(b.Host) {
		bad("host is not a host name")
	}
	if !bootIDRe.MatchString(b.BootID) {
		bad("boot_id is not a boot id")
	}
	if b.Sequence == 0 {
		bad("seq is 0")
	}
	if b.Checked < 0 || b.Checked > maxSignals || b.Missing < 0 || b.Unknown < 0 ||
		b.Missing > b.Checked || b.Unknown > b.Checked-b.Missing {
		bad("counts do not add up: checked %d, missing %d, unknown %d", b.Checked, b.Missing, b.Unknown)
	}
	if want := min(b.Missing, MaxBeatFindings); len(b.Findings) != want {
		bad("%d findings for %d missing, want %d", len(b.Findings), b.Missing, want)
	}
	if len(b.Manual) > MaxBeatFindings {
		bad("%d manual rows, at most %d", len(b.Manual), MaxBeatFindings)
	}
	seen := map[string]bool{}
	id := func(s string) {
		switch {
		case !ValidSignal(s):
			bad("a signal id is malformed")
		case seen[s]:
			bad("signal %s is named twice", s)
		}
		seen[s] = true
	}
	for _, f := range b.Findings {
		id(f.Signal)
		if f.Since <= 0 || f.Since > maxUnix {
			bad("a finding has no since time")
		}
	}
	for _, s := range b.Manual {
		id(s)
	}
	switch b.Path.State {
	case PathOK:
		if b.Path.LastReceipt == 0 {
			bad("alert_path ok without a receipt")
		}
	case PathNoReceipt, PathNoAnswer, PathUnknown:
	default:
		bad("alert_path state is not known")
	}
	if b.Path.LastReceipt < 0 || b.Path.LastReceipt > maxUnix {
		bad("last_receipt is not a time")
	}
	if b.DigestDay != "" {
		if _, err := time.Parse(time.DateOnly, b.DigestDay); err != nil {
			bad("digest_day is not a day")
		}
	}
	return errors.Join(errs...)
}

// Encode validates and marshals a beat.
func (b Beat) Encode() ([]byte, error) {
	if err := b.Validate(); err != nil {
		return nil, fmt.Errorf("beat: %w", err)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxBeatBytes {
		return nil, fmt.Errorf("beat: %d bytes, at most %d", len(raw), MaxBeatBytes)
	}
	return raw, nil
}

// DecodeBeat reads one beat from r: never more than the bound, no unknown
// field, nothing after the object. Its errors carry no text of the sender's.
func DecodeBeat(r io.Reader) (Beat, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxBeatBytes+1))
	if err != nil {
		return Beat{}, fmt.Errorf("beat: %w", err)
	}
	if len(raw) > MaxBeatBytes {
		return Beat{}, fmt.Errorf("beat: larger than %d bytes", MaxBeatBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var b Beat
	if err := dec.Decode(&b); err != nil {
		return Beat{}, errors.New("beat: not a beat in JSON")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Beat{}, errors.New("beat: something follows the object")
	}
	if err := b.Validate(); err != nil {
		return Beat{}, fmt.Errorf("beat: %w", err)
	}
	return b, nil
}
