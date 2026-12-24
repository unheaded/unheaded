// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package verdict keeps the Kingdom's third-party inventory, the trust
// recommendation for each entry, and an append-only log of verdicts: the core
// of Tyrin (ADR-113). It ports the "Unheaded Third-Party Verdicts" page.
package verdict

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Verdict is the decision on one inventory item.
type Verdict string

const (
	VerdictNone    Verdict = "" // cleared / undecided
	VerdictKeep    Verdict = "keep"
	VerdictReplace Verdict = "replace" // replace with our own code
	VerdictCut     Verdict = "cut"
)

// Valid reports whether v is a known verdict (including cleared).
func (v Verdict) Valid() bool {
	switch v {
	case VerdictNone, VerdictKeep, VerdictReplace, VerdictCut:
		return true
	}
	return false
}

// Tier is the trust tier from the rubric.
//
//	T1 platform: language, kernel, distro, database project
//	T2 consortium or crypto-specialist team
//	T3 named human team, wide use
//	T4 out: single author, redundant, or a short ADR
type Tier string

func (t Tier) Valid() bool {
	switch t {
	case "T1", "T2", "T3", "T4":
		return true
	}
	return false
}

// Commit is a git commit reference found by pickaxe.
type Commit struct {
	Commit string `json:"commit"`
	Date   string `json:"date"`
	By     string `json:"by"` // "assistant" when the commit carries a Claude Co-Authored-By trailer
	Subj   string `json:"subj"`
	Mod    string `json:"mod,omitempty"` // python import name
}

// Item is one third-party thing the repo uses.
type Item struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Ver    string  `json:"ver,omitempty"`
	Where  string  `json:"where"`
	Sec    string  `json:"sec"`
	Commit string  `json:"commit,omitempty"`
	Date   string  `json:"date,omitempty"`
	By     string  `json:"by,omitempty"`
	Subj   string  `json:"subj,omitempty"`
	Note   string  `json:"note,omitempty"` // fact from the inventory doc
	CN     string  `json:"cn,omitempty"`   // audit note (commentary, not a git fact)
	Imp    *Commit `json:"imp,omitempty"`  // python: first import commit (null in the source = no import found)
}

// Rec is the rubric recommendation for one item.
type Rec struct {
	Verdict Verdict `json:"verdict"`
	Tier    Tier    `json:"tier"`
	Reason  string  `json:"reason"`
}

// Event is one append-only verdict record. The latest event per ID wins.
type Event struct {
	ID   string    `json:"id"`
	V    Verdict   `json:"v"`
	Note string    `json:"note"`
	By   string    `json:"by"`
	At   time.Time `json:"at"`
}

// State is the current verdict for one item plus its decision history.
type State struct {
	V       Verdict   `json:"v"`
	Note    string    `json:"note"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
	History []Event   `json:"history"`
}

// Origin is what the service knows of the login behind a verdict besides its
// subject (Event.By): how the caller proved who they are and the roles that
// proof carried. It goes into the audit row of the verdict (ADR-113 R8), not
// into the verdict.
type Origin struct {
	Method string   // pkg/auth's auth_method: session, apikey, jwks; seed for the seed
	Roles  []string // the caller's roles
}

// OriginUnknown is the method recorded for a writer that names none.
const OriginUnknown = "unknown"

// Clean returns the origin as it is stored: the method when it is a short
// lowercase token and OriginUnknown otherwise, and the role names that are
// plain tokens, sorted and joined by commas, cut to MaxRolesRunes.
func (o Origin) Clean() (method, roles string) {
	method = o.Method
	if !token(method, 32, false) {
		method = OriginUnknown
	}
	var keep []string
	for _, r := range o.Roles {
		if token(r, 64, true) {
			keep = append(keep, r)
		}
	}
	sort.Strings(keep)
	roles = strings.Join(keep, ",")
	if len(roles) > MaxRolesRunes {
		roles = roles[:MaxRolesRunes] // ASCII by construction
	}
	return method, roles
}

// token reports whether s is 1 to max characters of a-z, 0-9, '_' and '-'
// (and, for a role, A-Z, '.' and ':').
func token(s string, max int, role bool) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '-':
		case role && (c >= 'A' && c <= 'Z' || c == '.' || c == ':'):
		default:
			return false
		}
	}
	return true
}

// AuditRow is one row of the audit table: who changed which verdict, and
// when. Old is nil when the item had no verdict row before.
type AuditRow struct {
	ID          int64     `json:"id"`
	At          time.Time `json:"at"` // the Well's clock
	VerdictID   int64     `json:"verdict_id"`
	Item        string    `json:"item"`
	Old         *Verdict  `json:"old"`
	New         Verdict   `json:"new"`
	NoteChanged bool      `json:"note_changed"`
	Actor       string    `json:"actor"`
	Method      string    `json:"auth_method"`
	Roles       string    `json:"actor_roles"`
	DBRole      string    `json:"db_role"`
}

// Limits on user input. Hostile by default.
const (
	MaxNoteRunes = 1000
	MaxByRunes   = 255 // OIDC sub may be up to 255
	MaxIDBytes   = 200
	// MaxRolesRunes is the audit table's bound on the joined role names.
	MaxRolesRunes = 255
)

var (
	ErrUnknownID = errors.New("unknown item id")
	ErrBadInput  = errors.New("bad input")
)

// Validate checks an event against the known item set.
func (e Event) Validate(known func(string) bool) error {
	if e.ID == "" || len(e.ID) > MaxIDBytes {
		return fmt.Errorf("%w: id length", ErrBadInput)
	}
	if !known(e.ID) {
		return ErrUnknownID
	}
	if !e.V.Valid() {
		return fmt.Errorf("%w: verdict %q", ErrBadInput, e.V)
	}
	if !utf8.ValidString(e.Note) || utf8.RuneCountInString(e.Note) > MaxNoteRunes {
		return fmt.Errorf("%w: note must be valid UTF-8, at most %d characters", ErrBadInput, MaxNoteRunes)
	}
	if strings.ContainsAny(e.Note, "\x00") {
		return fmt.Errorf("%w: note contains NUL", ErrBadInput)
	}
	if e.By == "" || !utf8.ValidString(e.By) || utf8.RuneCountInString(e.By) > MaxByRunes {
		return fmt.Errorf("%w: by", ErrBadInput)
	}
	if e.At.IsZero() {
		return fmt.Errorf("%w: at", ErrBadInput)
	}
	return nil
}
