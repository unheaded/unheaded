// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package verdict keeps the Kingdom's third-party inventory, the trust
// recommendation for each entry, and an append-only log of verdicts: the core
// of Tyrin (ADR-113). It ports the "Unheaded Third-Party Verdicts" page.
package verdict

import (
	"errors"
	"fmt"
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

// Limits on user input. Hostile by default.
const (
	MaxNoteRunes = 1000
	MaxByRunes   = 255 // OIDC sub may be up to 255
	MaxIDBytes   = 200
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
