// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chain

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"slices"
	"strconv"
	"time"
)

// Kind is how the chain breaks at a row.
type Kind string

const (
	// Changed: the row's contents do not give its hash, or a row was written
	// again with a hash of its own and the row after it still names the old one.
	Changed Kind = "changed"
	// Missing: rows the chain had are gone.
	Missing Kind = "missing"
	// Inserted: a row that follows no row, or stands where another one does.
	Inserted Kind = "inserted"
	// Fork: two rows follow the same one. Two writers without the lock leave
	// this, and so does a row put in with a hash made for the place.
	Fork Kind = "fork"
	// Order: a row stands somewhere else than it was written.
	Order Kind = "order"
	// Version: a row under a hash version this program does not know, or one
	// that went back to version 1 after version 2 began.
	Version Kind = "version"
	// Unreadable: a row whose contents the check cannot read, so nothing is
	// known of them. A program of ours writes none.
	Unreadable Kind = "unreadable"
	// Cut: an anchor saw more rows than there are now.
	Cut Kind = "cut"
	// Rewritten: an anchor saw another hash at a row, so the chain from there
	// back was written again.
	Rewritten Kind = "rewritten"
	// LegacyChanged: the version 1 rows are not the ones an anchor saw.
	LegacyChanged Kind = "legacy-changed"
)

// Finding is one break.
type Finding struct {
	Kind Kind   `json:"kind" yaml:"kind"`
	ID   string `json:"id,omitempty" yaml:"id,omitempty"`   // the row's id; "" where no row is left to name
	Seq  int64  `json:"seq,omitempty" yaml:"seq,omitempty"` // its place in the chain; 0 for a version 1 row
	At   string `json:"at,omitempty" yaml:"at,omitempty"`   // when it says it happened
	How  string `json:"how" yaml:"how"`
	// Mark names this break and no other: the same row broken in another way
	// has another. A person who has looked into it puts it in the accept file.
	Mark     string `json:"mark" yaml:"mark"`
	Accepted bool   `json:"accepted,omitempty" yaml:"accepted,omitempty"`
}

// Report is what one check saw.
type Report struct {
	LegacyRows   int64  `json:"legacy_rows" yaml:"legacy_rows"` // rows under version 1
	Rows         int64  `json:"rows" yaml:"rows"`               // rows under version 2
	FirstSeq     int64  `json:"first_seq,omitempty" yaml:"first_seq,omitempty"`
	LastSeq      int64  `json:"last_seq,omitempty" yaml:"last_seq,omitempty"`
	Head         string `json:"head,omitempty" yaml:"head,omitempty"` // the newest row's hash
	LegacyDigest string `json:"legacy_digest" yaml:"legacy_digest"`   // SHA-384 over every column of every version 1 row
	Anchored     bool   `json:"anchored" yaml:"anchored"`             // an anchor was compared
	// Kinds is how many there are of each kind. One past those that are named is
	// counted as what is wrong with it, without looking up how it came about:
	// changed, where its contents or the row before it are not what they were.
	Kinds map[Kind]int64 `json:"kinds,omitempty" yaml:"kinds,omitempty"`
	// Breaks is how many there are, Open how many of them nobody has accepted.
	// The check always reads to the end.
	Breaks int64 `json:"breaks" yaml:"breaks"`
	Open   int64 `json:"open" yaml:"open"`
	// Findings names them in the order of the chain: the first MaxFindings of
	// the open ones of each kind, so that many of one kind hide none of another,
	// and as many of the accepted. More says there are others.
	Findings []Finding `json:"findings" yaml:"findings"`
	More     bool      `json:"more,omitempty" yaml:"more,omitempty"`
}

// Broken is the first break nobody has accepted, nil when the chain is whole.
func (r *Report) Broken() *Finding {
	for i := range r.Findings {
		if !r.Findings[i].Accepted {
			return &r.Findings[i]
		}
	}
	return nil
}

// Whole reports whether no break is left unaccepted. Every row was read.
func (r *Report) Whole() bool { return r.Open == 0 }

// Anchor is the anchor to keep of a whole chain.
func (r *Report) Anchor(at time.Time) Anchor {
	return Anchor{At: at.UTC().Truncate(time.Second), Seq: r.LastSeq, Rows: r.Rows, Hash: r.Head, LegacyRows: r.LegacyRows, LegacyDigest: r.LegacyDigest}
}

// Source gives the rows of one moment: every call of one check answers from
// the same snapshot.
type Source interface {
	// Legacy is the rows with no place in the version 2 chain, by the time
	// they happened and then by id: the order version 1 writers followed.
	Legacy(ctx context.Context) (Rows, error)
	// Chained is the rows with one, by place and then by id. It is not called
	// before Legacy is read to its end.
	Chained(ctx context.Context) (Rows, error)
	// First is the version 2 row with the lowest place, nil for none.
	First(ctx context.Context) (*Row, error)
	// ByHash finds a row whose hash, of either version, is hash; nil for none.
	ByHash(ctx context.Context, hash string) (*Row, error)
	// Followers counts the rows whose previous_hash is hash, up to 2.
	Followers(ctx context.Context, hash string) (int, error)
}

// Rows is a stream: Next is nil at its end.
type Rows interface {
	Next(ctx context.Context) (*Row, error)
}

// Options of a check.
type Options struct {
	Anchor *Anchor // what the last whole check saw; nil for none
	// After is the end of what was checked before and is not given again: the
	// first row has to stand after its place and follow its hash. It is how a
	// reader checks a stream as it comes, or one day's file after another. Nil,
	// or a place of 0, is the beginning.
	After       *Anchor
	Accepted    map[string]string // marks of breaks a person has accepted, with the reason
	MaxFindings int               // how many breaks of a kind to name; 0 is DefaultMaxFindings
}

// DefaultMaxFindings bounds the breaks a report names. The rest are counted.
const DefaultMaxFindings = 100

// Verify reads the whole chain once and says where it breaks. The error is
// for a chain it could not read; a broken one is a Report.
//
// It keeps a few rows in memory, never the table.
func Verify(ctx context.Context, src Source, opt Options) (*Report, error) {
	if opt.MaxFindings <= 0 {
		opt.MaxFindings = DefaultMaxFindings
	}
	v := &verifier{src: src, opt: opt, rep: &Report{Findings: []Finding{}, Kinds: map[Kind]int64{}}, named: map[class]int{}, legacy: sha512.New384()}
	v.rep.Anchored = opt.Anchor != nil
	if err := v.run(ctx); err != nil {
		return nil, err
	}
	v.rep.More = v.rep.Breaks > int64(len(v.rep.Findings))
	return v.rep, nil
}

type verifier struct {
	src    Source
	opt    Options
	rep    *Report
	legacy hash.Hash

	// The row the next one has to follow. before holds every hash that names
	// it: one, or two where its hash was changed and its contents were not.
	prev   *Row
	before []string
	// follow is the hash the row before is stored with, "" for none.
	follow string

	named map[class]int // breaks named
}

// class is what breaks are named by, each up to MaxFindings.
type class struct {
	kind     Kind // before a lookup
	link     bool
	accepted bool
}

func (v *verifier) run(ctx context.Context) error {
	first, err := v.src.First(ctx)
	if err != nil {
		return err
	}
	if a := v.opt.After; a != nil && a.Seq > 0 {
		v.rep.LastSeq, v.rep.Head = a.Seq, a.Hash
		v.prev, v.before = &Row{Seq: &a.Seq, ChainHash: &a.Hash}, []string{a.Hash}
		v.follow = a.Hash
	}
	if err := v.legacyRows(ctx, first); err != nil {
		return err
	}
	if err := v.chained(ctx); err != nil {
		return err
	}
	return v.compareAnchor()
}

// naming is how a break is called: its kind, the row it is said of and why. To
// find that out may take lookups over the whole table.
type naming func() (kind Kind, at *Row, how string, err error)

// add records a break whose kind is known.
func (v *verifier) add(kind Kind, r *Row, how string, evidence ...string) error {
	return v.found(class{kind: kind}, r, evidence, func() (Kind, *Row, string, error) { return kind, r, how, nil })
}

// found records a break. Its mark is made of what is wrong, everything the row
// holds and the evidence, and not of its name: a break past the ones to be named
// is counted, open or accepted, and costs no lookup.
//
// The row before is in the mark too: its hash stands for all of them, so
// nothing before an accepted break can be written again behind it.
func (v *verifier) found(c class, r *Row, evidence []string, call naming) error {
	parts := append([]string{string(c.kind), strconv.FormatBool(c.link)}, evidence...)
	if r != nil {
		parts = append(parts, r.identity(), text(r.ChainHash))
	}
	parts = append(parts, v.follow)
	h := sha512.New384()
	for _, p := range parts {
		writeText(h, p)
	}
	mark := hex.EncodeToString(h.Sum(nil))[:32]
	_, c.accepted = v.opt.Accepted[mark]
	v.rep.Breaks++
	if !c.accepted {
		v.rep.Open++
	}
	if v.named[c] >= v.opt.MaxFindings {
		v.rep.Kinds[c.kind]++
		return nil
	}
	v.named[c]++
	kind, at, how, err := call()
	if err != nil {
		return err
	}
	f := Finding{Kind: kind, How: how, Mark: mark, Accepted: c.accepted}
	v.rep.Kinds[kind]++
	if at != nil {
		f.ID, f.At = at.ID, instant(at.OccurredAt)
		if at.Seq != nil {
			f.Seq = *at.Seq
		}
	}
	v.rep.Findings = append(v.rep.Findings, f)
	return nil
}

func instant(us *int64) string {
	if us == nil {
		return "no time"
	}
	return time.UnixMicro(*us).UTC().Format(time.RFC3339Nano)
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// name is how a finding speaks of a row.
func name(r *Row) string {
	if r.Seq != nil {
		return fmt.Sprintf("row %d (%q)", *r.Seq, r.ID)
	}
	return fmt.Sprintf("the version 1 row %q", r.ID)
}

// legacyRows checks the rows from before version 2.
func (v *verifier) legacyRows(ctx context.Context, first *Row) error {
	rows, err := v.src.Legacy(ctx)
	if err != nil {
		return err
	}
	cur, err := rows.Next(ctx)
	for ; err == nil && cur != nil; cur, err = rows.Next(ctx) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		v.rep.LegacyRows++
		// Every one of them, the late ones too: the digest is what an anchor
		// has of them, who acted with it.
		writeText(v.legacy, cur.identity())
		switch {
		case cur.Version != nil && *cur.Version != Version1, cur.ChainHash != nil:
			if err := v.add(Version, cur, fmt.Sprintf("it says hash version %s and has no place in the chain", number(cur.Version))); err != nil {
				return err
			}
			continue
		case v.rep.LastSeq > 0, first != nil && (cur.RecordedAt == nil || first.RecordedAt == nil || *cur.RecordedAt > *first.RecordedAt):
			if err := v.add(Version, cur, "written under version 1 after version 2 began: by a program from before it, or by someone who wants the actor left out of the hash"); err != nil {
				return err
			}
			continue
		}
		if err := v.legacyRow(ctx, cur); err != nil {
			return err
		}
	}
	v.rep.LegacyDigest = hex.EncodeToString(v.legacy.Sum(nil))
	return err
}

func (v *verifier) legacyRow(ctx context.Context, cur *Row) error {
	if _, err := cur.ComputeV2(); err != nil {
		if err := v.add(Unreadable, cur, err.Error()); err != nil {
			return err
		}
	} else if !cur.ValidV1() {
		if err := v.add(Changed, cur, "its contents do not give its hash"); err != nil {
			return err
		}
	} else if !v.follows(cur) {
		kind, how, err := v.misplaced(ctx, cur)
		if err != nil {
			return err
		}
		if err := v.add(kind, cur, how); err != nil {
			return err
		}
		if kind == Inserted {
			return nil // the next row follows the one before this
		}
	}
	v.prev, v.before, v.follow = cur, []string{cur.Hash}, cur.Hash
	return nil
}

func number(n *int64) string {
	if n == nil {
		return "1 (none given)"
	}
	return strconv.FormatInt(*n, 10)
}

// follows reports whether cur names the row before it.
func (v *verifier) follows(cur *Row) bool {
	if v.prev == nil {
		return cur.PreviousHash == ""
	}
	return slices.Contains(v.before, cur.PreviousHash)
}

// misplaced says how a row whose own hash holds comes not to follow the row
// before it.
func (v *verifier) misplaced(ctx context.Context, cur *Row) (Kind, string, error) {
	n, err := v.src.Followers(ctx, cur.PreviousHash)
	if err != nil {
		return "", "", err
	}
	if cur.PreviousHash == "" {
		if n > 1 {
			return Fork, "it begins a chain of its own", nil
		}
		return Inserted, "it follows no row, and there are rows before it", nil
	}
	named, err := v.src.ByHash(ctx, cur.PreviousHash)
	if err != nil {
		return "", "", err
	}
	switch {
	case named != nil && n > 1:
		return Fork, fmt.Sprintf("it follows %s, and so does another row", name(named)), nil
	case named != nil:
		return Order, fmt.Sprintf("it follows %s, which is not the row before it", name(named)), nil
	case v.prev == nil:
		return Missing, "the rows before it are gone: it follows one that is not there", nil
	}
	// The row it names is gone, or never was. If another row follows the one
	// before this, this one was put between them.
	for _, h := range v.before {
		n, err := v.src.Followers(ctx, h)
		if err != nil {
			return "", "", err
		}
		if n > 0 {
			return Inserted, fmt.Sprintf("it names a row that is not there, and another row follows %s", name(v.prev)), nil
		}
	}
	return Missing, fmt.Sprintf("the row it follows is not there: gone from between it and %s, or that one was written again", name(v.prev)), nil
}

// chained checks the version 2 rows, place by place.
func (v *verifier) chained(ctx context.Context) error {
	rows, err := v.src.Chained(ctx)
	if err != nil {
		return err
	}
	next, err := rows.Next(ctx)
	for err == nil && next != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		place := []*Row{next}
		for {
			if next, err = rows.Next(ctx); err != nil {
				return err
			}
			if next == nil || next.Seq == nil || *next.Seq != *place[0].Seq {
				break
			}
			if len(place) < maxAtOnePlace {
				place = append(place, next)
				continue
			}
			v.rep.Rows++
			if err := v.add(Inserted, next, "other rows stand at its place"); err != nil {
				return err
			}
		}
		if err := v.place(ctx, place); err != nil {
			return err
		}
	}
	return err
}

// maxAtOnePlace bounds the rows held at once. The database allows one.
const maxAtOnePlace = 16

// place checks the rows at one place: one, in a chain nobody has touched.
func (v *verifier) place(ctx context.Context, rows []*Row) error {
	v.rep.Rows += int64(len(rows))
	seq := *rows[0].Seq
	want := v.rep.LastSeq + 1
	if seq < want {
		// Only events can come so: the database gives its rows by place.
		for _, r := range rows {
			if err := v.add(Order, r, fmt.Sprintf("it comes after row %d: given a second time, or out of its order", v.rep.LastSeq)); err != nil {
				return err
			}
		}
		return nil
	}
	if v.rep.FirstSeq == 0 {
		v.rep.FirstSeq = seq
	}
	gap := seq > want
	if gap {
		how := fmt.Sprintf("rows %d to %d are gone", want, seq-1)
		if want == seq-1 {
			how = fmt.Sprintf("row %d is gone", want)
		}
		if err := v.add(Missing, rows[0], how+" from before it", strconv.FormatInt(want, 10)); err != nil {
			return err
		}
	}
	good := v.pick(rows, gap)
	for i, r := range rows {
		if i == good && len(rows) > 1 {
			continue
		}
		if err := v.chainedRow(ctx, r, rows[good], gap); err != nil {
			return err
		}
	}
	r := rows[good]
	v.rep.LastSeq, v.rep.Head = seq, text(r.ChainHash)
	v.prev, v.before, v.follow = r, nil, text(r.ChainHash)
	for _, r := range rows {
		if contents, err := r.ComputeV2(); err == nil {
			v.before = append(v.before, contents)
		}
		if r.ChainHash != nil {
			v.before = append(v.before, *r.ChainHash)
		}
	}
	return v.anchorAt(rows)
}

// pick is the row that belongs at a place where several stand: the one that
// holds and follows, or the first.
func (v *verifier) pick(rows []*Row, gap bool) int {
	for i, r := range rows {
		if holds(r) && (gap || v.follows(r)) {
			return i
		}
	}
	return 0
}

// holds reports whether a version 2 row's contents give its hash.
func holds(r *Row) bool {
	if r.Version == nil || *r.Version != Version2 {
		return false
	}
	want, err := r.ComputeV2()
	return err == nil && text(r.ChainHash) == want
}

func (v *verifier) chainedRow(ctx context.Context, r, good *Row, gap bool) error {
	if r.Version == nil || *r.Version != Version2 {
		return v.add(Version, r, fmt.Sprintf("it says hash version %s, which has no place in this chain", number(r.Version)))
	}
	if _, err := r.ComputeV2(); err != nil {
		return v.add(Unreadable, r, err.Error())
	}
	ok := holds(r)
	switch {
	case !ok && r != good:
		return v.add(Inserted, r, fmt.Sprintf("%s stands at its place too, and its contents do not give its hash", name(good)))
	case !ok:
		return v.found(class{kind: Changed}, r, nil, func() (Kind, *Row, string, error) { return v.broken(ctx, r) })
	case r != good && v.follows(r):
		return v.add(Fork, r, fmt.Sprintf("it and %s follow the same row", name(good)), text(good.ChainHash))
	case r != good:
		return v.add(Inserted, r, fmt.Sprintf("%s stands at its place too, and it does not follow the row before", name(good)))
	case gap || v.follows(r):
		return nil
	}
	return v.found(class{kind: Changed, link: true}, r, nil, func() (Kind, *Row, string, error) { return v.unlinked(ctx, r) })
}

// unlinked says how a row that is as it was written comes to stand after another
// than the one it was written after.
func (v *verifier) unlinked(ctx context.Context, r *Row) (Kind, *Row, string, error) {
	if v.prev != nil && v.prev.Seq != nil {
		named, err := v.src.ByHash(ctx, r.PreviousHash)
		if err != nil {
			return "", nil, "", err
		}
		if named == nil {
			return Changed, v.prev, fmt.Sprintf("it was written again with a hash of its own: %s names another", name(r)), nil
		}
	}
	kind, how, err := v.misplaced(ctx, r)
	return kind, r, how, err
}

// broken says how a row whose contents do not give its hash was changed: it
// may have been moved as it was.
func (v *verifier) broken(ctx context.Context, r *Row) (Kind, *Row, string, error) {
	named, err := v.src.ByHash(ctx, r.PreviousHash)
	if err != nil {
		return "", nil, "", err
	}
	if named != nil && named.Seq != nil {
		// The row it follows may have been moved too, so its place is tried
		// from both: after that row, and where this one's hash holds.
		for _, seq := range []int64{*named.Seq + 1, *named.Seq, *r.Seq + 1, *r.Seq - 1} {
			moved := *r
			moved.Seq = &seq
			if holds(&moved) {
				return Order, r, fmt.Sprintf("it was written as row %d", seq), nil
			}
		}
	}
	return Changed, r, "its contents do not give its hash", nil
}

// anchorAt compares the rows at the anchor's place with what it saw there. Its
// hash covers every row before it, so one anchor stands for all earlier ones.
func (v *verifier) anchorAt(rows []*Row) error {
	a := v.opt.Anchor
	if a == nil || a.Seq != *rows[0].Seq || slices.ContainsFunc(rows, func(r *Row) bool { return text(r.ChainHash) == a.Hash }) {
		return nil
	}
	return v.add(Rewritten, rows[0], fmt.Sprintf("the anchor of %s saw another hash here: this row, and maybe the ones before it, were written again", a.when()), a.Hash)
}

// compareAnchor looks at what the anchor saw and the rows no longer show.
func (v *verifier) compareAnchor() error {
	a := v.opt.Anchor
	if a == nil {
		return nil
	}
	if a.Seq > v.rep.LastSeq {
		if err := v.add(Cut, nil, fmt.Sprintf("the anchor of %s saw %d rows, up to row %d; the chain ends at row %d", a.when(), a.Rows, a.Seq, v.rep.LastSeq),
			a.Hash, strconv.FormatInt(v.rep.LastSeq, 10), v.rep.Head); err != nil {
			return err
		}
	}
	// Rows under version 1 may still be added while no version 2 row is there;
	// from the first one on they are closed.
	if a.LegacyRows > v.rep.LegacyRows || a.Seq > 0 && a.LegacyDigest != v.rep.LegacyDigest {
		return v.add(LegacyChanged, nil, fmt.Sprintf("the anchor of %s saw %d version 1 rows; now there are %d, or a field of one is another: the anchor covers who acted, their own hash does not", a.when(), a.LegacyRows, v.rep.LegacyRows),
			a.LegacyDigest, v.rep.LegacyDigest, strconv.FormatInt(v.rep.LegacyRows, 10))
	}
	return nil
}
