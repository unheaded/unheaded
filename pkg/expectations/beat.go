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
	"slices"
	"strings"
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
	PathOK          = "ok"           // the mailer answered and has a recent pipeline receipt
	PathNoReceipt   = "no-receipt"   // the mailer answered; Alertmanager has gone silent
	PathNoRelay     = "no-relay"     // the mailer answered; its relay refused its last mail and mail is owed
	PathRelaySilent = "relay-silent" // the mailer answered; its relay takes mail whole and does not answer, twice in a row or more: what it was given may not have arrived
	PathNoAnswer    = "no-answer"    // the mailer did not answer its own host's warden
	PathUnknown     = "unknown"      // not asked yet
)

// What a mailer is to the day's digest. Two mailers must not both be the
// primary: each learns the other's word from the other host's beat.
const (
	RolePrimary = "primary" // takes the alerts and sends the day's digest
	RoleStandby = "standby" // sends the day's digest only when the primary's host says the primary did not
)

// MaxBeatAnswerBytes bounds a mailer's answer to a beat.
const MaxBeatAnswerBytes = 512

// Beat is what a host's warden tells both mailers every beat interval. It
// carries counts, signal ids and times: no log text, no address, no reason in
// free words. The receiver judges silence by its own clock; the times in here
// are for people.
//
// Validate knows only what is in the beat. Two things are the receiver's to
// hold: that Host and the signals' hosts are the sender its token names (and
// those it watches), and that Checked is what its own registry says that host
// has to check.
type Beat struct {
	Host     string `json:"host"`
	BootID   string `json:"boot_id"`
	Sequence uint64 `json:"seq"` // from 1, moves forward within a boot
	// Checked is every row the warden went through: those present, and the
	// Missing, Unknown and Waiting ones. A beat that checked nothing is refused.
	Checked int `json:"checked"`
	Missing int `json:"missing"`
	Unknown int `json:"unknown"` // could not be read: never counted as present
	// Waiting are rows whose unit or container is started by hand and is not
	// (Row.Hand, NotStarted): the unit's own, a ready row that depends on it, a
	// page that has it behind. Neither present nor missing. A failed unit is
	// missing, and so is what hangs on it.
	Waiting int `json:"waiting"`
	// Off are the rows that were not looked at because their module's switch is
	// off (ADR-149): not among Checked. With them the receiver can tell a
	// warden that looked at everything from one that looked at too little.
	Off int `json:"off,omitempty"`
	// Rows says which rows Checked and Off are about (File.WardenHash): two
	// copies of the registry may differ and hold as many.
	Rows string `json:"rows,omitempty"`
	// Findings are the missing signals, the longest missing first, at most
	// MaxBeatFindings; Missing is the true number.
	Findings []BeatFinding `json:"findings,omitempty"`
	// Manual are the waiting rows, the pages first, at most MaxBeatFindings;
	// Waiting is the true number. The daily line names a page every day it waits, the others once a
	// boot.
	Manual []string  `json:"manual,omitempty"`
	Path   AlertPath `json:"alert_path"`
	// DigestDay is the last day whose digest the sender's mailer has dealt
	// with, YYYY-MM-DD as that mailer counts days (mailer.timezone of its
	// policy), or empty: the mailer's own word (BeatAnswer), carried on. Dealt
	// with is sent, or nothing to send, or held back by its cap; a day the
	// mailer gave up to the standby is not. Both mailers of a deployment read
	// one policy, so both count the same days.
	DigestDay string `json:"digest_day,omitempty"`
	// Leaving is a goodbye: the host is being shut down (or rebooted) in order
	// and this is its warden's last beat of the boot. A host that says it is
	// away and not silent, so a planned night is no mail at once; a host that
	// died said nothing. The warden says it only when the system itself is
	// stopping (systemd's state is "stopping"), never when only the warden is
	// stopped or restarted: that silence is a silence. The receiver bounds how
	// long it believes it (beat.planned_max).
	Leaving bool `json:"leaving,omitempty"`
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
	// Role is what the sender's mailer last said it is, RolePrimary or
	// RoleStandby; empty while it has never answered.
	Role string `json:"role,omitempty"`
	// Since and Owed go with PathNoRelay and PathRelaySilent and with no other
	// state: since when the relay has refused or not answered (Unix seconds,
	// the mailer's clock), and how many
	// mails that go at once (an intrusion page) wait for it. "ok" is about
	// mail that went out, not about a mailer that runs.
	Since int64 `json:"since,omitempty"`
	Owed  int   `json:"owed,omitempty"`
	// Open is how many alerts the sender's mailer holds open, whatever the
	// state: a digest of the other mailer has them not, and says how many.
	Open int `json:"open,omitempty"`
}

// BeatAnswer is what a mailer answers its own host's warden for a beat it
// took: the road to a mail as the mailer itself knows it. The warden carries
// it in its next beat (Beat.Path, Beat.DigestDay), which is how the other
// host's mailer learns what this one did. The state is never PathNoAnswer:
// that is the warden's word for a mailer that gave no answer at all, which
// the other mailer reads as the primary's final word that it sent nothing.
// So the warden says it only when nothing answered (refused connection, no
// reply in time). A reply that is a refusal (401, 403, 409, 429) or a TLS
// failure is a mailer that runs and does not take this warden's beat: that
// is PathUnknown with no role, on which the other mailer holds. A mailer
// answers the other host's warden with no body.
type BeatAnswer struct {
	Path      AlertPath `json:"alert_path"`
	DigestDay string    `json:"digest_day,omitempty"`
}

// Validate checks an answer as a beat's own fields are checked.
func (a BeatAnswer) Validate() error {
	var errs []error
	if err := a.Path.validate(); err != nil {
		errs = append(errs, err)
	}
	if a.Path.State == PathNoAnswer {
		errs = append(errs, errors.New("an answer cannot say that there was no answer"))
	}
	if a.Path.Role == "" {
		errs = append(errs, errors.New("an answer names the mailer's role"))
	}
	if err := validDigestDay(a.DigestDay); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Encode validates and marshals an answer.
func (a BeatAnswer) Encode() ([]byte, error) {
	if err := a.Validate(); err != nil {
		return nil, fmt.Errorf("beat answer: %w", err)
	}
	return json.Marshal(a)
}

// DecodeBeatAnswer reads one answer from r under DecodeBeat's rules: never
// more than the bound, no unknown field, nothing after the object, the form
// Encode writes. Its errors carry no text of the sender's.
func DecodeBeatAnswer(r io.Reader) (BeatAnswer, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxBeatAnswerBytes+1))
	if err != nil {
		return BeatAnswer{}, fmt.Errorf("beat answer: %w", err)
	}
	if len(raw) > MaxBeatAnswerBytes {
		return BeatAnswer{}, fmt.Errorf("beat answer: larger than %d bytes", MaxBeatAnswerBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var a BeatAnswer
	if err := dec.Decode(&a); err != nil {
		return BeatAnswer{}, errors.New("beat answer: not an answer in JSON")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return BeatAnswer{}, errors.New("beat answer: something follows the object")
	}
	if err := a.Validate(); err != nil {
		return BeatAnswer{}, fmt.Errorf("beat answer: %w", err)
	}
	if want, err := json.Marshal(a); err != nil || !bytes.Equal(bytes.TrimSpace(raw), want) {
		return BeatAnswer{}, errors.New("beat answer: not in the form Encode writes")
	}
	return a, nil
}

// validate checks the state, the receipt time and the role.
func (p AlertPath) validate() error {
	var errs []error
	switch p.State {
	case PathOK:
		if p.LastReceipt == 0 {
			errs = append(errs, errors.New("alert_path ok without a receipt"))
		}
	case PathNoReceipt, PathNoAnswer, PathUnknown:
	case PathNoRelay, PathRelaySilent:
		if p.Since <= 0 {
			errs = append(errs, errors.New("alert_path no-relay or relay-silent without a since time"))
		}
	default:
		errs = append(errs, errors.New("alert_path state is not known"))
	}
	if p.State != PathNoRelay && p.State != PathRelaySilent && (p.Since != 0 || p.Owed != 0) {
		errs = append(errs, errors.New("alert_path since and owed go with no-relay and relay-silent only"))
	}
	if p.Since < 0 || p.Since > maxUnix {
		errs = append(errs, errors.New("alert_path since is not a time"))
	}
	if min(p.Owed, p.Open) < 0 || max(p.Owed, p.Open) > maxSignals {
		errs = append(errs, errors.New("alert_path owed or open is not a count"))
	}
	if p.LastReceipt < 0 || p.LastReceipt > maxUnix {
		errs = append(errs, errors.New("last_receipt is not a time"))
	}
	switch p.Role {
	case "", RolePrimary, RoleStandby:
	default:
		errs = append(errs, errors.New("alert_path role is not known"))
	}
	return errors.Join(errs...)
}

// validDigestDay takes the empty string or a day as time.DateOnly writes it.
func validDigestDay(d string) error {
	if d == "" {
		return nil
	}
	if t, err := time.Parse(time.DateOnly, d); err != nil || t.Format(time.DateOnly) != d {
		return errors.New("digest_day is not a day")
	}
	return nil
}

var bootIDRe = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

var rowsRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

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
	if b.Checked == 0 {
		bad("nothing was checked: that is no good news")
	}
	if b.Checked < 0 || b.Checked > maxSignals || min(b.Missing, b.Unknown, b.Waiting) < 0 ||
		max(b.Missing, b.Unknown, b.Waiting) > maxSignals || b.Missing+b.Unknown+b.Waiting > b.Checked {
		bad("counts do not add up: checked %d, missing %d, unknown %d, waiting %d", b.Checked, b.Missing, b.Unknown, b.Waiting)
	}
	if b.Rows != "" && !rowsRe.MatchString(b.Rows) {
		bad("rows is not a hash of rows")
	}
	if b.Off < 0 || b.Off > maxSignals {
		bad("off is not a count")
	}
	if want := min(b.Missing, MaxBeatFindings); len(b.Findings) != want {
		bad("%d findings for %d missing, want %d", len(b.Findings), b.Missing, want)
	}
	if want := min(b.Waiting, MaxBeatFindings); len(b.Manual) != want {
		bad("%d manual rows for %d waiting, want %d", len(b.Manual), b.Waiting, want)
	}
	seen := map[string]bool{}
	id := func(s string) {
		switch {
		case !ValidSignal(s):
			bad("a signal id is malformed")
		case !slices.Contains(Kinds, strings.Split(s, "/")[1]):
			bad("a signal id has a kind that is none")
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
	if err := b.Path.validate(); err != nil {
		errs = append(errs, err)
	}
	if err := validDigestDay(b.DigestDay); err != nil {
		errs = append(errs, err)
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
// field, nothing after the object, every count there and once. Its errors carry no text of the sender's.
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
	// A count left out reads as 0 and a field given twice as its last value:
	// only what Encode writes is a beat.
	if want, err := json.Marshal(b); err != nil || !bytes.Equal(raw, want) {
		return Beat{}, errors.New("beat: not in the form Encode writes: a field is left out, given twice or out of order")
	}
	return b, nil
}
