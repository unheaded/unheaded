// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chain

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/audit"
)

// table is a Source over rows in memory, with the database's rules off: what
// the table's owner can make of it.
type table []Row

type memRows struct {
	rows []Row
}

func (m *memRows) Next(context.Context) (*Row, error) {
	if len(m.rows) == 0 {
		return nil, nil
	}
	r := m.rows[0]
	m.rows = m.rows[1:]
	return &r, nil
}

func value(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func (t table) Legacy(context.Context) (Rows, error) {
	rows := slices.DeleteFunc(slices.Clone(t), func(r Row) bool { return r.Seq != nil })
	slices.SortFunc(rows, func(a, b Row) int {
		return cmp.Or(cmp.Compare(value(a.OccurredAt), value(b.OccurredAt)), strings.Compare(a.ID, b.ID))
	})
	return &memRows{rows: rows}, nil
}

func (t table) Chained(context.Context) (Rows, error) {
	rows := slices.DeleteFunc(slices.Clone(t), func(r Row) bool { return r.Seq == nil })
	slices.SortFunc(rows, func(a, b Row) int { return cmp.Or(cmp.Compare(*a.Seq, *b.Seq), strings.Compare(a.ID, b.ID)) })
	return &memRows{rows: rows}, nil
}

func (t table) First(ctx context.Context) (*Row, error) {
	rows, _ := t.Chained(ctx)
	return rows.Next(ctx)
}

func (t table) ByHash(_ context.Context, hash string) (*Row, error) {
	for _, r := range t {
		if r.Hash == hash || text(r.ChainHash) == hash {
			return &r, nil
		}
	}
	return nil, nil
}

func (t table) Followers(_ context.Context, hash string) (int, error) {
	n := 0
	for _, r := range t {
		if r.PreviousHash == hash {
			n++
		}
	}
	return min(n, 2), nil
}

const start = int64(1_766_000_000_000_000)

// legacyRow is a row as a version 1 program writes it.
func legacyRow(id string, at int64, prev string) Row {
	r := Row{ID: id, OccurredAt: ptr(at), RecordedAt: ptr(at + 10), Type: "system", Severity: "info", Action: "act", Outcome: "success",
		ActorID: ptr("alice"), ActorType: ptr("human"), Details: `{"n": 1}`, PreviousHash: prev}
	r.Hash = audit.HashV1(r.ID, time.UnixMicro(at), audit.EventType(r.Type), r.Action, audit.Outcome(r.Outcome), prev, `{"n":1}`)
	return r
}

// seal gives a version 2 row its hashes, whatever it now says.
func seal(t *testing.T, r *Row) {
	t.Helper()
	r.Hash = audit.HashV1(r.ID, time.UnixMicro(*r.OccurredAt), audit.EventType(r.Type), r.Action, audit.Outcome(r.Outcome), r.PreviousHash, `{"n":1}`)
	r.ChainHash = ptr(mustHash(t, *r))
}

func chainedRow(t *testing.T, id string, seq int64, prev string) Row {
	t.Helper()
	r := legacyRow(id, start+seq*1000, prev)
	r.Version, r.Seq = ptr(int64(Version2)), ptr(seq)
	seal(t, &r)
	return r
}

// build is a chain of old version 1 rows and n version 2 rows after them.
func build(t *testing.T, old, n int) table {
	t.Helper()
	var out table
	prev := ""
	for i := range old {
		r := legacyRow(fmt.Sprintf("old-%d", i+1), start-1_000_000+int64(i)*1000, prev)
		out, prev = append(out, r), r.Hash
	}
	for i := range n {
		r := chainedRow(t, fmt.Sprintf("new-%d", i+1), int64(i+1), prev)
		out, prev = append(out, r), *r.ChainHash
	}
	return out
}

func check(t *testing.T, tb table, opt Options) *Report {
	t.Helper()
	rep, err := Verify(context.Background(), tb, opt)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestVerify_Whole(t *testing.T) {
	for name, c := range map[string]struct{ old, n int }{"empty": {0, 0}, "old only": {3, 0}, "new only": {0, 4}, "both": {3, 4}} {
		rep := check(t, build(t, c.old, c.n), Options{})
		if !rep.Whole() || rep.LegacyRows != int64(c.old) || rep.Rows != int64(c.n) || rep.LastSeq != int64(c.n) {
			t.Errorf("%s: %+v", name, rep)
		}
	}
	tb := build(t, 2, 3)
	if rep := check(t, tb, Options{}); rep.Head != *tb[4].ChainHash || rep.FirstSeq != 1 {
		t.Errorf("head %q, first %d", rep.Head, rep.FirstSeq)
	}
}

// Each way to spoil a chain of three old rows (0 to 2) and six new ones (3 to
// 8), the first break the check must name, and how.
func TestVerify_NamesTheFirstBreak(t *testing.T) {
	at := func(tb table, seq int) *Row { return &tb[2+seq] }
	cases := map[string]struct {
		spoil func(t *testing.T, tb table) table
		kind  Kind
		id    string
		only  bool // and nothing else is broken
	}{
		"who acted":          {func(_ *testing.T, tb table) table { at(tb, 3).ActorID = ptr("mallory"); return tb }, Changed, "new-3", true},
		"an actor taken out": {func(_ *testing.T, tb table) table { at(tb, 3).ActorID = nil; return tb }, Changed, "new-3", true},
		"the hash itself":    {func(_ *testing.T, tb table) table { at(tb, 3).ChainHash = ptr(strings.Repeat("0", 96)); return tb }, Changed, "new-3", true},
		"the hash taken out": {func(_ *testing.T, tb table) table { at(tb, 3).ChainHash = nil; return tb }, Changed, "new-3", true},
		"the version 1 hash": {func(_ *testing.T, tb table) table { at(tb, 3).Hash = strings.Repeat("0", 64); return tb }, Changed, "new-3", true},
		"the row it follows": {func(_ *testing.T, tb table) table { at(tb, 4).PreviousHash = *at(tb, 1).ChainHash; return tb }, Changed, "new-4", true},
		"changed and hashed again": {func(t *testing.T, tb table) table {
			at(tb, 3).ActorID = ptr("mallory")
			seal(t, at(tb, 3))
			return tb
		}, Changed, "new-3", true},
		"a row gone":        {func(_ *testing.T, tb table) table { return slices.Delete(tb, 5, 6) }, Missing, "new-4", true},
		"three rows gone":   {func(_ *testing.T, tb table) table { return slices.Delete(tb, 5, 8) }, Missing, "new-6", true},
		"the first new one": {func(_ *testing.T, tb table) table { return slices.Delete(tb, 3, 4) }, Missing, "new-2", true},
		"the beginning":     {func(_ *testing.T, tb table) table { return slices.Delete(tb, 0, 5) }, Missing, "new-3", true},
		"every old row":     {func(_ *testing.T, tb table) table { return slices.Delete(tb, 0, 3) }, Missing, "new-1", true},
		"the last old row":  {func(_ *testing.T, tb table) table { return slices.Delete(tb, 2, 3) }, Missing, "new-1", true},
		"an old row":        {func(_ *testing.T, tb table) table { return slices.Delete(tb, 1, 2) }, Missing, "old-3", true},
		"a row with no place in it": {func(t *testing.T, tb table) table {
			r := chainedRow(t, "intruder", 3, strings.Repeat("f", 96))
			return append(tb, r)
		}, Inserted, "intruder", true},
		"a row beside another, badly hashed": {func(t *testing.T, tb table) table {
			r := chainedRow(t, "a-intruder", 3, *at(tb, 2).ChainHash)
			r.ActorID = ptr("mallory")
			return append(tb, r)
		}, Inserted, "a-intruder", true},
		"an old row put in": {func(_ *testing.T, tb table) table {
			return append(tb, legacyRow("intruder", start-999_500, strings.Repeat("f", 64)))
		}, Inserted, "intruder", true},
		"an old row that follows none": {func(_ *testing.T, tb table) table {
			return append(tb[1:], legacyRow("intruder", start-999_500, strings.Repeat("f", 64)))
		}, Missing, "intruder", false},
		"two rows after one": {func(t *testing.T, tb table) table {
			return append(tb, chainedRow(t, "z-second", 3, *at(tb, 2).ChainHash))
		}, Fork, "z-second", true},
		"a second end": {func(t *testing.T, tb table) table {
			return append(tb, chainedRow(t, "z-second", 7, *at(tb, 5).ChainHash))
		}, Fork, "z-second", true},
		"two old rows after one": {func(_ *testing.T, tb table) table {
			// What two version 1 writers left when both had read the same last row.
			b := legacyRow("old-2b", start-998_500, tb[0].Hash)
			tb[2] = legacyRow("old-3", start-998_000, b.Hash)
			tb = slices.Insert(tb, 2, b)
			return tb[:4]
		}, Fork, "old-2b", true},
		"a second beginning": {func(_ *testing.T, tb table) table {
			b := legacyRow("old-2b", start-998_500, "")
			tb[2] = legacyRow("old-3", start-998_000, b.Hash)
			tb = slices.Insert(tb, 2, b)
			return tb[:4]
		}, Fork, "old-2b", true},
		"two rows changed places": {func(_ *testing.T, tb table) table {
			at(tb, 3).Seq, at(tb, 4).Seq = at(tb, 4).Seq, at(tb, 3).Seq
			return tb
		}, Order, "new-4", false},
		"an old row by a clock gone back": {func(_ *testing.T, tb table) table {
			// old-3 was written after old-2 and says it happened before old-1.
			tb[2] = legacyRow("old-3", start-1_000_500, tb[1].Hash)
			return tb[:3]
		}, Order, "old-3", false},
		"a version from tomorrow": {func(t *testing.T, tb table) table {
			at(tb, 3).Version = ptr(int64(3))
			return tb
		}, Version, "new-3", true},
		"a row back to version 1 in its place": {func(_ *testing.T, tb table) table { at(tb, 3).Version = nil; return tb }, Version, "new-3", true},
		"a row back to version 1": {func(_ *testing.T, tb table) table {
			r := legacyRow("late", start+3500, *at(tb, 3).ChainHash)
			return append(tb, r)
		}, Version, "late", true},
		"a version from tomorrow beside a good row": {func(t *testing.T, tb table) table {
			r := chainedRow(t, "a-new", 3, *at(tb, 2).ChainHash)
			r.Version = ptr(int64(3))
			seal(t, &r)
			return append(tb, r)
		}, Version, "a-new", true},
		"the first new row's place taken away": {func(_ *testing.T, tb table) table { at(tb, 1).Seq = nil; return tb }, Version, "new-1", false},
		"a place taken away":                   {func(_ *testing.T, tb table) table { at(tb, 6).Seq = nil; return tb }, Version, "new-6", true},
		"an old row's action":                  {func(_ *testing.T, tb table) table { tb[1].Action = "x"; return tb }, Changed, "old-2", true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rep := check(t, c.spoil(t, build(t, 3, 6)), Options{})
			f := rep.Broken()
			if f == nil {
				t.Fatal("the check found a whole chain")
			}
			if f.Kind != c.kind || f.ID != c.id {
				t.Errorf("first break: %s at %q (%s), want %s at %q", f.Kind, f.ID, f.How, c.kind, c.id)
			}
			if c.only && len(rep.Findings) != 1 {
				t.Errorf("one thing was done and %d breaks were named: %+v", len(rep.Findings), rep.Findings)
			}
			if len(f.Mark) != 32 || f.How == "" {
				t.Errorf("finding without a mark or a reason: %+v", f)
			}
		})
	}
}

// What the chain cannot show by itself, and an anchor can.
func TestVerify_Anchor(t *testing.T) {
	whole := build(t, 3, 6)
	now := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)
	rep := check(t, whole, Options{})
	anchor := rep.Anchor(now)
	if anchor.Seq != 6 || anchor.Rows != 6 || anchor.LegacyRows != 3 || anchor.Hash != *whole[8].ChainHash {
		t.Fatalf("anchor %+v", anchor)
	}
	rewritten := func(t *testing.T, from int) table {
		tb := build(t, 3, 6)
		for i := 2 + from; i < len(tb); i++ {
			tb[i].ActorID = ptr("mallory")
			if i > 2+from {
				tb[i].PreviousHash = *tb[i-1].ChainHash
			}
			seal(t, &tb[i])
		}
		return tb
	}
	for name, c := range map[string]struct {
		tb   table
		kind Kind // "" for whole
	}{
		"nothing done":               {whole, ""},
		"rows added since":           {build(t, 3, 9), ""},
		"the tail cut":               {build(t, 3, 4), Cut},
		"every new row gone":         {build(t, 3, 0), Cut},
		"every row gone":             {table{}, Cut},
		"written again from row 4":   {rewritten(t, 4), Rewritten},
		"written again from row 1":   {rewritten(t, 1), Rewritten},
		"cut and grown past the end": {append(rewritten(t, 5), chainedRow(t, "new-7", 7, *rewritten(t, 5)[8].ChainHash)), Rewritten},
		"who acted in an old row":    {func() table { tb := build(t, 3, 6); tb[1].ActorID = ptr("mallory"); return tb }(), LegacyChanged},
	} {
		if c.kind != "" && c.kind != LegacyChanged || name == "who acted in an old row" {
			if rep := check(t, c.tb, Options{}); !rep.Whole() {
				t.Errorf("%s: seen without an anchor (%+v): the test shows nothing", name, rep.Broken())
			}
		}
		rep := check(t, c.tb, Options{Anchor: &anchor})
		f := rep.Broken()
		switch {
		case c.kind == "" && f != nil:
			t.Errorf("%s: %+v", name, f)
		case c.kind != "" && (f == nil || f.Kind != c.kind):
			t.Errorf("%s: %+v, want %s", name, f, c.kind)
		}
	}
	// Before version 2 an anchor holds the count, and lets old writers add.
	early := check(t, build(t, 3, 0), Options{}).Anchor(now)
	if rep := check(t, build(t, 5, 0), Options{Anchor: &early}); !rep.Whole() {
		t.Errorf("two more version 1 rows before version 2: %+v", rep.Broken())
	}
	if f := check(t, build(t, 2, 0), Options{Anchor: &early}).Broken(); f == nil || f.Kind != LegacyChanged {
		t.Errorf("a version 1 row cut off: %+v", f)
	}
}

// A stream checked as it comes: each part after the end of the one before.
func TestVerify_After(t *testing.T) {
	tb := build(t, 3, 9)
	now := time.Now()
	first := check(t, tb[:7], Options{}) // the old rows and places 1 to 4
	end := first.Anchor(now)
	rest := check(t, tb[7:], Options{After: &end})
	if !rest.Whole() || rest.Rows != 5 || rest.FirstSeq != 5 || rest.LastSeq != 9 || rest.Head != *tb[11].ChainHash {
		t.Fatalf("%+v; %+v", rest, rest.Broken())
	}
	if nothing := check(t, nil, Options{After: &end}); !nothing.Whole() || nothing.LastSeq != 4 || nothing.Head != end.Hash {
		t.Errorf("no row since: %+v", nothing)
	}
	if rep := check(t, tb, Options{After: &Anchor{}}); !rep.Whole() || rep.LegacyRows != 3 {
		t.Errorf("after nothing: %+v", rep)
	}
	if f := check(t, tb[1:], Options{After: &Anchor{}}).Broken(); f == nil || f.How != check(t, tb[1:], Options{}).Broken().How {
		t.Errorf("after nothing, the first row gone: %+v", f)
	}
	other := end
	other.Hash = strings.Repeat("0", 96)
	for name, c := range map[string]struct {
		rows  table
		after Anchor
		kind  Kind
		id    string
	}{
		"one lost between":      {tb[8:], end, Missing, "new-6"},
		"one given again":       {tb[6:], end, Order, "new-4"},
		"another chain":         {tb[7:], other, Changed, ""},
		"an old row in between": {append(slices.Clone(tb[7:]), legacyRow("late", start, "")), end, Version, "late"},
	} {
		if f := check(t, c.rows, Options{After: &c.after}).Broken(); f == nil || f.Kind != c.kind || f.ID != c.id {
			t.Errorf("%s: %+v, want %s at %q", name, f, c.kind, c.id)
		}
	}
}

// A break a person has accepted is still named and no longer breaks the
// chain; another break of the same row does.
func TestVerify_Accepted(t *testing.T) {
	tb := build(t, 0, 5)
	tb[2].ActorID = ptr("mallory")
	mark := check(t, tb, Options{}).Broken().Mark
	accepted := map[string]string{mark: "drill"}
	rep := check(t, tb, Options{Accepted: accepted})
	if !rep.Whole() || len(rep.Findings) != 1 || !rep.Findings[0].Accepted {
		t.Fatalf("accepted: %+v", rep)
	}
	tb[2].ActorID = ptr("eve")
	if check(t, tb, Options{Accepted: accepted}).Whole() {
		t.Error("the same row changed again passes on the old mark")
	}
	tb[2].ActorID = ptr("mallory")
	tb[4].Action = "x"
	rep = check(t, tb, Options{Accepted: accepted})
	if f := rep.Broken(); f == nil || f.ID != "new-5" {
		t.Errorf("a second break behind an accepted one: %+v", f)
	}
}

// The check reads to the end however many breaks there are, names the first of
// those nobody accepted and counts them all.
func TestVerify_CountsOn(t *testing.T) {
	tb := build(t, 0, 160)
	for i := range 150 {
		tb[i].Action = "x"
	}
	rep := check(t, tb, Options{})
	if len(rep.Findings) != 100 || !rep.More || rep.Breaks != 150 || rep.Open != 150 || rep.Rows != 160 || rep.LastSeq != 160 || rep.Whole() {
		t.Errorf("%d named, more %v, %d breaks, %d open, %d rows", len(rep.Findings), rep.More, rep.Breaks, rep.Open, rep.Rows)
	}
	all := map[string]string{}
	for _, f := range check(t, tb, Options{MaxFindings: 1000}).Findings {
		all[f.Mark] = "all of them"
	}
	rep = check(t, tb, Options{Accepted: all})
	if !rep.Whole() || rep.Breaks != 150 || rep.Open != 0 || !rep.More || rep.Broken() != nil {
		t.Errorf("150 accepted: %d breaks, %d open, first %+v", rep.Breaks, rep.Open, rep.Broken())
	}
	tb[155].Action = "x"
	rep = check(t, tb, Options{Accepted: all})
	if f := rep.Broken(); rep.Whole() || rep.Open != 1 || f == nil || f.ID != "new-156" {
		t.Errorf("a new one behind 150 accepted: %d open, %+v", rep.Open, f)
	}
}

// A row the check cannot read is a break with its number, and the check goes
// on behind it.
func TestVerify_Unreadable(t *testing.T) {
	deep := strings.Repeat("[", 20_000) + strings.Repeat("]", 20_000)
	for name, spoil := range map[string]func(*Row){
		"too deep":          func(r *Row) { r.Details = deep },
		"not JSON":          func(r *Row) { r.Details = "{" },
		"said by the store": func(r *Row) { r.Unreadable = "a time that is none" },
	} {
		tb := build(t, 3, 6)
		spoil(&tb[5])
		tb[7].Action = "x"
		rep := check(t, tb, Options{})
		if len(rep.Findings) != 2 || rep.Findings[0].Kind != Unreadable || rep.Findings[0].Seq != 3 || rep.Findings[1].ID != "new-5" || rep.Rows != 6 {
			t.Fatalf("%s: %+v", name, rep.Findings)
		}
		accepted := map[string]string{rep.Findings[0].Mark: "x"}
		if f := check(t, tb, Options{Accepted: accepted}).Broken(); f == nil || f.ID != "new-5" {
			t.Errorf("%s: accepted: %+v", name, f)
		}
		tb[5].ActorID = ptr("eve")
		if f := check(t, tb, Options{Accepted: accepted}).Broken(); f == nil || f.Kind != Unreadable {
			t.Errorf("%s: changed after it was accepted: %+v", name, f)
		}
		old := build(t, 3, 2)
		spoil(&old[1])
		rep = check(t, old, Options{})
		if f := rep.Broken(); f == nil || f.Kind != Unreadable || f.ID != "old-2" || len(rep.Findings) != 1 || rep.Rows != 2 {
			t.Errorf("%s: a version 1 row: %+v", name, rep.Findings)
		}
	}
}

// Behind an accepted break nothing before it can be written again: the mark
// holds the row before, and that one's hash holds all the others.
func TestVerify_AcceptedBreakHidesNoRewrite(t *testing.T) {
	again := func(tb table, from, to int) {
		for i := from; i < to; i++ {
			tb[i].ActorID = ptr("mallory")
			if i > 0 {
				tb[i].PreviousHash = *tb[i-1].ChainHash
			}
			seal(t, &tb[i])
		}
	}
	second := func(tb table) table { // another row after the fifth
		return append(tb, chainedRow(t, "z", 6, *tb[4].ChainHash))
	}
	for name, breakIt := range map[string]func(table) table{
		"changed":    func(tb table) table { tb[5].Action = "x"; return tb },
		"unreadable": func(tb table) table { tb[5].Details = "{"; return tb },
		"missing":    func(tb table) table { return slices.Delete(tb, 5, 6) },
		"version":    func(tb table) table { tb[5].Version = ptr(int64(3)); return tb },
		"fork":       second,
		"link": func(tb table) table { // the fifth hashed again: the sixth names another
			tb[4].ActorID = ptr("eve")
			seal(t, &tb[4])
			return tb
		},
	} {
		tb := breakIt(build(t, 0, 12))
		anchor := check(t, tb, Options{}).Anchor(time.Now())
		accepted := map[string]string{}
		for _, f := range check(t, tb, Options{Anchor: &anchor}).Findings {
			accepted[f.Mark] = "drill"
		}
		if !check(t, tb, Options{Anchor: &anchor, Accepted: accepted}).Whole() || len(accepted) != 1 {
			t.Fatalf("%s: %d marks", name, len(accepted))
		}
		again(tb, 0, 5)
		if name == "fork" {
			// The second row follows the rewritten fifth; the first one is broken.
			tb = second(tb[:12])
		}
		if check(t, tb, Options{Anchor: &anchor, Accepted: accepted}).Whole() {
			t.Errorf("%s: rows 1 to 5 written again pass behind it", name)
		}
	}
	// The other row at a place is in the mark of a fork: another there is new.
	tb := second(build(t, 0, 5))
	tb = append(tb, chainedRow(t, "a", 6, *tb[4].ChainHash))
	mark := check(t, tb, Options{}).Broken().Mark
	tb[len(tb)-1].ActorID = ptr("eve")
	seal(t, &tb[len(tb)-1])
	if f := check(t, tb, Options{}).Broken(); f.Kind != Fork || f.Mark == mark {
		t.Errorf("a fork beside another row has the same mark: %+v", f)
	}
}

// Many breaks of one kind hide none of another.
func TestVerify_EachKindIsNamed(t *testing.T) {
	tb := build(t, 0, 10)
	for i := range 150 {
		tb = append(tb, legacyRow(fmt.Sprintf("late-%d", i), start+1_000_000+int64(i), ""))
	}
	tb[4].ActorID = ptr("mallory")
	tb[7].Version = ptr(int64(3))
	rep := check(t, tb, Options{MaxFindings: 20})
	named := map[string]Kind{}
	for _, f := range rep.Findings {
		if !strings.HasPrefix(f.ID, "late") {
			named[f.ID] = f.Kind
		}
	}
	if len(named) != 1 || named["new-5"] != Changed || rep.Kinds[Version] != 151 || rep.Kinds[Changed] != 1 || rep.Breaks != 152 || !rep.More {
		t.Errorf("%v, %v", named, rep.Kinds)
	}
	for i := range tb[:10] {
		tb[i].Action = "x"
	}
	if rep = check(t, tb, Options{MaxFindings: 3}); rep.Kinds[Changed] != 9 || len(rep.Findings) != 6 {
		t.Errorf("past the named ones: %v, %d named", rep.Kinds, len(rep.Findings))
	}
}

// A mark is of what was seen, the depth of a cut too.
func TestVerify_AcceptedCutIsThatCut(t *testing.T) {
	tb := build(t, 3, 20)
	anchor := check(t, tb, Options{}).Anchor(time.Now())
	accept := func(tb table) map[string]string {
		out := map[string]string{}
		for _, f := range check(t, tb, Options{Anchor: &anchor}).Findings {
			out[f.Mark] = "drill"
		}
		return out
	}
	two := accept(tb[:21])
	if len(two) != 1 || !check(t, tb[:21], Options{Anchor: &anchor, Accepted: two}).Whole() {
		t.Fatalf("%v", two)
	}
	if check(t, tb[:6], Options{Anchor: &anchor, Accepted: two}).Whole() {
		t.Error("seventeen rows cut pass on the mark of two")
	}
	// Rows an old program wrote late are in what the anchor holds too.
	late := slices.Clone(tb)
	for i := range 3 {
		late = append(late, legacyRow("late-"+string(rune('a'+i)), start+900_000+int64(i), ""))
	}
	marks := accept(late)
	rep := check(t, late, Options{Accepted: marks})
	anchor = rep.Anchor(time.Now())
	for k := range accept(late[:len(late)-1]) {
		marks[k] = "one lost"
	}
	if !check(t, late[:len(late)-1], Options{Anchor: &anchor, Accepted: marks}).Whole() {
		t.Error("the loss that was accepted is not")
	}
	if check(t, tb, Options{Anchor: &anchor, Accepted: marks}).Whole() {
		t.Error("the loss of three passes on the mark of one")
	}
	swapped := slices.Clone(late)
	swapped[len(swapped)-1].ActorID = ptr("eve")
	if f := check(t, swapped, Options{Anchor: &anchor}).Findings; f[len(f)-1].Kind != LegacyChanged {
		t.Errorf("who acted in a late row: %+v", f[len(f)-1])
	}
}

// broken is a Source that fails.
type brokenSource struct {
	table
	at string
}

var errGone = errors.New("the server is gone")

type failing struct{ Rows }

func (f failing) Next(ctx context.Context) (*Row, error) {
	r, err := f.Rows.Next(ctx)
	if r == nil && err == nil {
		return nil, errGone
	}
	return r, err
}

func (b brokenSource) Legacy(ctx context.Context) (Rows, error) {
	r, err := b.table.Legacy(ctx)
	if b.at == "legacy" {
		return failing{r}, err
	}
	return r, err
}

func (b brokenSource) Chained(ctx context.Context) (Rows, error) {
	r, err := b.table.Chained(ctx)
	if b.at == "chained" {
		return failing{r}, err
	}
	return r, err
}

func (b brokenSource) First(ctx context.Context) (*Row, error) {
	if b.at == "first" {
		return nil, errGone
	}
	return b.table.First(ctx)
}

// A server that stops answering is an error, never a whole chain nor a broken
// one.
func TestVerify_CouldNotRead(t *testing.T) {
	for _, at := range []string{"first", "legacy", "chained"} {
		if rep, err := Verify(context.Background(), brokenSource{build(t, 2, 2), at}, Options{}); !errors.Is(err, errGone) || rep != nil {
			t.Errorf("%s: %+v, %v", at, rep, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tb := range []table{build(t, 2, 0), build(t, 0, 2)} {
		if _, err := Verify(ctx, tb, Options{}); !errors.Is(err, context.Canceled) {
			t.Errorf("stopped: %v", err)
		}
	}
}

func TestAnchorFile(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	a := check(t, build(t, 1, 2), Options{}).Anchor(time.Date(2026, 12, 25, 6, 0, 0, 5, time.UTC))
	b := check(t, build(t, 1, 3), Options{}).Anchor(time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC))
	for _, x := range []Anchor{a, b} {
		if err := WriteAnchor(dir, "anchor", x); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir.Name(), "anchor"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ReadAnchor(bytes.NewReader(data)); err != nil || *got != b {
		t.Fatalf("%+v, %v: want the newest", got, err)
	}
	if fi, err := dir.Stat("anchor"); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", fi, err)
	}
	if strings.Contains(string(data), "alice") || strings.Contains(string(data), "new-3") {
		t.Error("an anchor holds a row's contents")
	}
	if err := WriteAnchor(dir, "anchor", Anchor{At: a.At, Seq: 3}); err == nil {
		t.Error("an anchor without its hash was written")
	}
	for name, bad := range map[string]string{
		"empty": "", "cut short": string(data[:len(data)-20]), "not JSON": "x\n", "two": string(data) + string(data),
		"a field too many": strings.Replace(string(data), "{", `{"who":"x",`, 1), "another field": `{"at":"2026-12-25T06:00:00Z","who":"x"}`, "no hash": `{"at":"2026-12-25T06:00:00Z","seq":4,"rows":4}`,
	} {
		if _, err := ReadAnchor(strings.NewReader(bad)); err == nil {
			t.Errorf("%s: read as an anchor", name)
		}
	}
}

// A reader far away has the events and nothing else: the same check, with the
// same answer, over their JSON lines.
func TestEvents(t *testing.T) {
	lines := func(tb table) Events {
		var b bytes.Buffer
		for _, r := range tb {
			line, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			b.Write(append(line, '\n'))
		}
		return Events{Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b.Bytes())), nil }}
	}
	whole := build(t, 3, 6)
	rep, err := Verify(context.Background(), lines(whole), Options{})
	if err != nil || !rep.Whole() || rep.Rows != 6 || rep.LegacyRows != 3 || rep.Head != *whole[8].ChainHash {
		t.Fatalf("%+v, %v", rep, err)
	}
	for name, c := range map[string]struct {
		spoil func(table) table
		kind  Kind
		id    string
	}{
		"changed on the way": {func(tb table) table { tb[5].ActorID = nil; return tb }, Changed, "new-3"},
		"one not sent":       {func(tb table) table { return slices.Delete(tb, 5, 6) }, Missing, "new-4"},
		"one sent twice":     {func(tb table) table { return slices.Insert(tb, 6, tb[5]) }, Fork, "new-3"},
		"an old one lost":    {func(tb table) table { return slices.Delete(tb, 1, 2) }, Missing, "old-3"},
		"one sent again":     {func(tb table) table { return slices.Insert(tb, 7, tb[5]) }, Order, "new-3"},
		"one named twice":    {func(tb table) table { return slices.Insert(tb, 6, chainedRow(t, "z", 3, *tb[4].ChainHash)) }, Fork, "z"},
	} {
		rep, err := Verify(context.Background(), lines(c.spoil(build(t, 3, 6))), Options{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if f := rep.Broken(); f == nil || f.Kind != c.kind || f.ID != c.id || len(rep.Findings) != 1 {
			t.Errorf("%s: %+v, want %s at %s and no more", name, rep.Findings, c.kind, c.id)
		}
	}
	whole[0].ID = "a"
	line, err := json.Marshal(whole[0])
	if err != nil {
		t.Fatal(err)
	}
	more := strings.TrimSuffix(string(line), "}") + `,"who":"b"}`
	for name, spoiled := range map[string]string{
		"a field it does not know": more,
		"a key twice":              strings.Replace(string(line), `"id":"a"`, `"id":"evil","id":"a"`, 1),
		"a key in capitals":        strings.Replace(string(line), `{"id":"a"`, `{"ID":"evil","id":"a"`, 1),
		"half a surrogate pair":    strings.Replace(string(line), `"id":"a"`, `"id":"\ud800"`, 1),
		"no UTF-8":                 strings.Replace(string(line), `"id":"a"`, "\"id\":\"\xff\"", 1),
	} {
		src := Events{Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(spoiled)), nil }}
		rep, err := Verify(context.Background(), src, Options{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if f := rep.Broken(); f == nil || f.Kind != Unreadable {
			t.Errorf("%s: %+v", name, f)
		}
	}
	for name, text := range map[string]string{"not JSON": "x\n", "half a line": `{"id":"a","occ`} {
		src := Events{Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(text)), nil }}
		if rep, err := Verify(context.Background(), src, Options{}); err == nil {
			t.Errorf("%s: %+v", name, rep)
		}
	}
}

func TestReadAccepted(t *testing.T) {
	mark := strings.Repeat("ab", 16)
	got, err := ReadAccepted(strings.NewReader("# why\n\n" + mark + "  a drill on 2026-12-25\n"))
	if err != nil || got[mark] != "a drill on 2026-12-25" || len(got) != 1 {
		t.Fatalf("%v, %v", got, err)
	}
	for _, bad := range []string{mark, mark + " ", "all of them", strings.ToUpper(mark) + " x", mark[:31] + " x"} {
		if _, err := ReadAccepted(strings.NewReader(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
