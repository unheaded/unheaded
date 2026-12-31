// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package record joins what was counted with what was written.
package record

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"unheaded/cmd/chronicle/internal/content"
	"unheaded/cmd/chronicle/internal/mirror"
	"unheaded/cmd/chronicle/internal/source"
)

// Paths in the repository.
const (
	adrDir     = "docs/adr/"
	adrIndex   = adrDir + "ADR-INDEX.md"
	register   = "compliance/findings/register.yaml"
	timeMD     = "references/timeline.md"
	timeJSON   = "references/timeline.json"
	rollCall   = "docs/battle-plans/S-ROLL-CALL-battle-plan.md"
	westPlan   = "docs/battle-plans/S-WEST-GROUND-battle-plan.md"
	seriesDoc  = "docs/battle-plans/SPRINT-SERIES-2026-11-15-ADR-147.md"
	bench      = "docs/BENCHMARKS.md"
	roadmap    = "wiki/Roadmap.md"
	currentAge = 3
	quietDays  = 12
)

// Record is everything the page shows.
type Record struct {
	Schema     int               `json:"schema"`
	Commit     string            `json:"commit"`
	CommitDate string            `json:"commit_date"`
	Built      string            `json:"built"`
	Days       map[string]int    `json:"days"`
	Quiet      []Quiet           `json:"quiet"`
	ADRs       []ADR             `json:"adrs"`
	Closed     int               `json:"closed"`
	Mirror     []mirror.Row      `json:"mirror"`
	Content    content.Content   `json:"content"`
	Left       []string          `json:"left,omitempty"`
	NotRead    []string          `json:"not_read,omitempty"`
	Progress   string            `json:"progress,omitempty"`
	Branches   []Branch          `json:"branches,omitempty"`
	Plans      []PlanCount       `json:"plan_counts,omitempty"`
	SatDone    int               `json:"sittings_done,omitempty"`
	OpenAsks   []string          `json:"open_asks,omitempty"`
	Findings   map[string]Counts `json:"findings,omitempty"`
	Trend      []Trend           `json:"trend,omitempty"`
	High       []High            `json:"high,omitempty"`
	Expiry     []Expiry          `json:"expiry,omitempty"`
	Problems   []string          `json:"problems,omitempty"`
	AllPlans   []source.PlanDoc  `json:"all_plans"`
	Merges     []source.Merge    `json:"merges"`
	Unmerged   []source.Branch   `json:"unmerged"`
	Unpushed   int               `json:"unpushed"` // -1: not read
	Register   []Entry           `json:"register"`
	Milestones []source.Mile     `json:"milestones"`
	Evidence   *source.Evidence  `json:"evidence,omitempty"` // nil: not read
}

// Entry is one finding that is not resolved.
type Entry struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Severity string `json:"severity"`
	State    string `json:"state"`
	Until    string `json:"until,omitempty"`
}

type Quiet struct {
	From string `json:"from"`
	To   string `json:"to"`
}
type ADR struct {
	Num    string `json:"num"`
	Title  string `json:"title"`
	Class  string `json:"class"`
	Status string `json:"status,omitempty"`
	Date   string `json:"date"`
}
type Branch struct {
	Name   string `json:"name"`
	Behind int    `json:"behind"`
	Moved  string `json:"moved"`
}
type PlanCount struct {
	Name string `json:"name"`
	Done int    `json:"done"`
	All  int    `json:"all"`
	Open string `json:"open"`
}
type Counts struct {
	Open     int `json:"open"`
	Accepted int `json:"accepted"`
	Resolved int `json:"resolved"`
}
type Trend struct {
	Date     string `json:"date"`
	Open     int    `json:"open"`
	Accepted int    `json:"accepted"`
}
type High struct {
	Host  string `json:"host"`
	Text  string `json:"text"`
	Stale bool   `json:"stale"`
}
type Expiry struct {
	Date string `json:"date"`
	N    int    `json:"n"`
}

// Build reads ref in repo and joins it with c and ev; ev is nil when no
// evidence was read.
func Build(g source.Git, ref string, c *content.Content, ev *source.Evidence, now time.Time) (*Record, error) {
	head, err := g.Commit(ref)
	if err != nil {
		return nil, err
	}
	r := &Record{Schema: 1, Commit: head.Hash, CommitDate: head.Date,
		Built: now.UTC().Format(time.RFC3339), Content: *c,
		NotRead: []string{"the Kanban board (its own page)"}}
	if r.Days, err = g.Days(head.Hash); err != nil {
		return nil, err
	}
	r.Quiet = quiet(r.Days)
	at := func(p string) string { return head.Hash + ":" + p }
	want := []string{adrIndex, register, timeMD, timeJSON, rollCall, westPlan, seriesDoc, bench, roadmap}
	for _, p := range c.Plans {
		want = append(want, planPath(p.Name))
	}
	for _, s := range sources(c) {
		if p, _, ok := fileSource(s.src); ok {
			want = append(want, p)
		}
	}
	specs := make([]string, len(want))
	for i, p := range want {
		specs[i] = at(p)
	}
	files, err := g.Files(specs)
	if err != nil {
		return nil, err
	}
	file := func(p string) []byte { return files[at(p)] }
	for _, p := range want[:9] {
		if file(p) == nil {
			r.Problems = append(r.Problems, p+": not read, it is not in this commit")
		}
	}

	// ADRs
	rows, header, probs := source.ADRIndex(file(adrIndex))
	r.Problems = append(r.Problems, probs...)
	specs = specs[:0]
	for _, a := range rows {
		specs = append(specs, at(adrDir+a.File))
	}
	docs, err := g.Files(specs)
	if err != nil {
		return nil, err
	}
	class := map[string]string{}
	count := map[string]int{}
	for _, a := range rows {
		k, err := source.ADRClass(a.Status)
		if err != nil {
			r.Problems = append(r.Problems, "ADR-"+a.Num+": "+err.Error())
			k = "unknown"
		}
		title := source.ADRTitle(docs[at(adrDir+a.File)])
		if title == "" {
			r.Problems = append(r.Problems, "ADR-"+a.Num+": no title read")
		}
		class[a.Num] = k
		count[k]++
		r.ADRs = append(r.ADRs, ADR{a.Num, title, k, short(a.Status, 140), a.Date})
	}

	// timeline and queue
	r.Progress = source.AgeProgress(file(timeMD), currentAge)
	var tl source.Timeline
	if b := file(timeJSON); b != nil {
		if tl, err = source.ReadTimeline(b, currentAge); err != nil {
			r.Problems = append(r.Problems, err.Error())
		}
	}
	r.Left = tl.Pending
	for _, q := range c.Queue {
		if q.Closed {
			r.Closed++
		}
	}

	// plans
	for _, p := range c.Plans {
		b := file(planPath(p.Name))
		if b == nil {
			r.Problems = append(r.Problems, "plan "+p.Name+": not read")
			continue
		}
		x := source.ReadPlan(b)
		r.Plans = append(r.Plans, PlanCount{p.Name, x.Done, x.Done + x.Open, p.Open})
	}
	rc := source.ReadPlan(file(rollCall))
	r.OpenAsks = rc.Asks
	for _, s := range c.Sittings {
		if b, ok := rc.Phases[s.Phase]; ok && b.Open == 0 {
			r.SatDone++
		} else if !ok {
			r.Problems = append(r.Problems, fmt.Sprintf("S-ROLL-CALL phase %d (%s): no steps found", s.Phase, s.Name))
		}
	}

	// branches
	behind := map[string]Branch{}
	for _, b := range []string{"staging", "main"} {
		n, err := g.Behind("origin/"+b, head.Hash)
		var last source.Commit
		if err == nil {
			last, err = g.Commit("origin/" + b)
		}
		if err != nil {
			r.Problems = append(r.Problems, "branch "+b+": not read")
			continue
		}
		behind[b] = Branch{b, n, last.Date}
		r.Branches = append(r.Branches, behind[b])
	}

	// every plan, what was merged, what was not
	if r.AllPlans, err = g.Plans(head.Hash, "docs/battle-plans/"); err != nil {
		return nil, err
	}
	if r.Merges, err = g.Merges(head.Hash, 60); err != nil {
		return nil, err
	}
	if r.Unmerged, err = g.Unmerged(head.Hash); err != nil {
		return nil, err
	}
	if r.Unpushed, err = g.Behind("origin/develop", head.Hash); err != nil {
		r.Unpushed = -1
		r.Problems = append(r.Problems, "origin/develop: not read")
	}
	r.Milestones = tl.All
	r.Evidence = ev
	if ev == nil {
		r.NotRead = append(r.NotRead, "the compliance evidence")
	}

	// findings
	fs, probs := source.Findings(file(register))
	r.Problems = append(r.Problems, probs...)
	r.findings(fs)
	if err := r.trend(g, head.Hash); err != nil {
		return nil, err
	}

	// the Mirror
	in := mirror.Input{ADRHeader: header, ADRRows: len(rows), AgeMD: r.Progress, Overall: tl.Overall, Findings: fs,
		TimelineMD: string(file(timeMD)), Roadmap: string(file(roadmap)), Bench: string(file(bench)), Evidence: ev,
		West: source.ReadPlan(file(westPlan)).Boxes, Series: string(file(seriesDoc))}
	for _, b := range c.Built {
		if class[b.Num] == "proposed" {
			in.BuiltProposed = append(in.BuiltProposed, b.Num)
		}
	}
	var keep []content.BuiltADR
	for _, b := range c.Built {
		if class[b.Num] == "proposed" {
			keep = append(keep, b)
		}
	}
	r.Content.Built = keep
	r.Mirror = mirror.Rows(in)
	r.high(fs)

	// placeholders in the hand-written words
	num := func(n int) string { return thousands(n) }
	vals := map[string]string{"adrs": num(len(rows)), "proposed": num(count["proposed"]), "age_progress": strings.Trim(r.Progress, "~ "),
		"staging_behind": num(behind["staging"].Behind), "main_behind": num(behind["main"].Behind),
		"staging_date": md(behind["staging"].Moved), "main_date": md(behind["main"].Moved)}
	r.Content.Places = append([]content.Place(nil), c.Places...)
	for i := range r.Content.Places {
		p := &r.Content.Places[i]
		for _, s := range []*string{&p.Sub, &p.Say} {
			if *s, err = expand(*s, vals); err != nil {
				return nil, fmt.Errorf("place %s: %w", p.Name, err)
			}
		}
	}
	probs, err = verify(g, c, func(p string) []byte { return file(p) })
	if err != nil {
		return nil, err
	}
	r.Problems = append(r.Problems, probs...)
	return r, nil
}

func planPath(name string) string { return "docs/battle-plans/" + name + "-battle-plan.md" }

func (r *Record) findings(fs []source.Finding) {
	r.Findings = map[string]Counts{}
	r.Register = []Entry{}
	ends := map[string]int{}
	for _, f := range fs {
		if f.State() != "resolved" {
			r.Register = append(r.Register, Entry{f.Key, short(f.Fields["title"], 200), f.Severity(), f.State(), f.Until()})
		}
		c := r.Findings[f.Severity()]
		switch f.State() {
		case "open":
			c.Open++
		case "accepted":
			c.Accepted++
			if u := f.Until(); u != "" {
				ends[u]++
			} else {
				r.Problems = append(r.Problems, "finding "+f.Key+": accepted with no end date")
			}
		case "resolved":
			c.Resolved++
		}
		r.Findings[f.Severity()] = c
	}
	for d, n := range ends {
		r.Expiry = append(r.Expiry, Expiry{d, n})
	}
	sort.Slice(r.Expiry, func(i, j int) bool { return r.Expiry[i].Date < r.Expiry[j].Date })
}

func (r *Record) high(fs []source.Finding) {
	stale := map[string]bool{}
	for _, m := range r.Mirror {
		for _, k := range m.Findings {
			stale[k] = true
		}
	}
	label := map[string]content.Label{}
	for _, l := range r.Content.Labels {
		label[l.Key] = l
	}
	at := map[string]int{}
	for _, f := range fs {
		if (f.Severity() != "high" && f.Severity() != "critical") || f.State() != "open" {
			continue
		}
		l, ok := label[f.Key]
		if !ok {
			l = content.Label{Host: "", Text: f.Key + " " + short(f.Fields["title"], 90)}
		}
		k := l.Text
		if i, seen := at[k]; seen {
			r.High[i].Host = "Both"
			continue
		}
		at[k] = len(r.High)
		r.High = append(r.High, High{l.Host, l.Text, stale[f.Key]})
	}
}

// trend reads the register as it stood at the end of each day it changed.
func (r *Record) trend(g source.Git, ref string) error {
	hist, err := g.History(ref, register)
	if err != nil {
		return err
	}
	last := map[string]string{}
	var days, specs []string
	for _, c := range hist {
		if last[c.Date] == "" {
			days = append(days, c.Date)
		}
		last[c.Date] = c.Hash
	}
	sort.Strings(days)
	for _, d := range days {
		specs = append(specs, last[d]+":"+register)
	}
	files, err := g.Files(specs)
	if err != nil {
		return err
	}
	for i, d := range days {
		fs, probs := source.Findings(files[specs[i]])
		if len(probs) > 0 {
			r.Problems = append(r.Problems, fmt.Sprintf("findings on %s: %d lines not understood, day left out", d, len(probs)))
			continue
		}
		t := Trend{Date: d}
		for _, f := range fs {
			switch f.State() {
			case "open":
				t.Open++
			case "accepted":
				t.Accepted++
			}
		}
		r.Trend = append(r.Trend, t)
	}
	return nil
}

// ---- hand-written entries must name something real ----

type sourced struct{ what, src, date string }

func sources(c *content.Content) (out []sourced) {
	for _, t := range c.Tracks {
		for _, m := range t.Items {
			out = append(out, sourced{m.Label, m.Src, m.Date})
		}
	}
	for _, s := range c.Series {
		out = append(out, sourced{s.Label, s.Src, ""}) // a span, not a day
	}
	for _, p := range c.Places {
		out = append(out, sourced{p.Name, p.Src, p.Date})
	}
	for _, l := range c.LetGo {
		out = append(out, sourced{l.What, l.Src, l.When})
	}
	return out
}

func fileSource(s string) (path, needle string, ok bool) {
	rest, ok := strings.CutPrefix(s, "file:")
	if !ok {
		return "", "", false
	}
	path, needle, _ = strings.Cut(rest, "#")
	return path, needle, true
}

func verify(g source.Git, c *content.Content, file func(string) []byte) (problems []string, err error) {
	for _, s := range sources(c) {
		if p, needle, ok := fileSource(s.src); ok {
			b := file(p)
			switch {
			case b == nil:
				problems = append(problems, fmt.Sprintf("%q: source file %s is not in this commit", s.what, p))
			case !strings.Contains(string(b), needle):
				problems = append(problems, fmt.Sprintf("%q: %s no longer says %q", s.what, p, needle))
			}
			continue
		}
		h, ok := strings.CutPrefix(s.src, "commit:")
		if !ok {
			return nil, fmt.Errorf("%q: source %q is neither commit: nor file:", s.what, s.src)
		}
		k, err := g.Commit(h)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%q: commit %s not found", s.what, h))
		} else if s.date != "" && k.Date != s.date {
			problems = append(problems, fmt.Sprintf("%q: dated %s, commit %s is from %s", s.what, s.date, h, k.Date))
		}
	}
	return problems, nil
}

// ---- small things ----

func quiet(days map[string]int) (out []Quiet) {
	keys := make([]string, 0, len(days))
	for d := range days {
		keys = append(keys, d)
	}
	sort.Strings(keys)
	for i := 1; i < len(keys); i++ {
		a, e1 := time.Parse(time.DateOnly, keys[i-1])
		b, e2 := time.Parse(time.DateOnly, keys[i])
		if errors.Join(e1, e2) == nil && b.Sub(a) >= quietDays*24*time.Hour {
			out = append(out, Quiet{keys[i-1], keys[i]})
		}
	}
	return out
}

var holder = regexp.MustCompile(`\{(\w+)\}`)

func expand(s string, vals map[string]string) (string, error) {
	var err error
	out := holder.ReplaceAllStringFunc(s, func(m string) string {
		v, ok := vals[m[1:len(m)-1]]
		if !ok {
			err = fmt.Errorf("unknown placeholder %s", m)
		}
		if v == "" {
			v = "not read"
		}
		return v
	})
	return out, err
}

func md(iso string) string {
	if len(iso) == 10 {
		return iso[5:]
	}
	return iso
}

func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func short(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n])
	if i := strings.LastIndex(cut, " "); i > 0 {
		cut = cut[:i]
	}
	return cut + " …"
}
