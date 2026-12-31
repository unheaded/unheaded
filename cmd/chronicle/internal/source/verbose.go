// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package source

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// PlanDoc is one battle plan with its steps counted, whole and by phase.
type PlanDoc struct {
	Name    string  `json:"name"`
	Changed string  `json:"changed"` // the last commit's day
	Done    int     `json:"done"`
	All     int     `json:"all"`
	Phases  []Phase `json:"phases,omitempty"`
}

// Phase is one phase of a plan.
type Phase struct {
	N    int    `json:"n"`
	Name string `json:"name"`
	Done int    `json:"done"`
	All  int    `json:"all"`
}

// Plans reads every plan under dir that has steps to tick, the last changed first.
func (g Git) Plans(ref, dir string) ([]PlanDoc, error) {
	if err := checkRef(ref); err != nil {
		return nil, err
	}
	b, err := g.run(nil, "ls-tree", "--name-only", ref, dir)
	if err != nil {
		return nil, err
	}
	var paths, specs []string
	for _, p := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.HasSuffix(p, ".md") {
			paths, specs = append(paths, p), append(specs, ref+":"+p)
		}
	}
	files, err := g.Files(specs)
	if err != nil {
		return nil, err
	}
	// One walk of the history, newest first: a path's first line is its last change.
	b, err = g.run(nil, "log", "--format=@%ad", "--date=short", "--name-only", ref, "--", dir)
	if err != nil {
		return nil, err
	}
	changed, day := map[string]string{}, ""
	for _, l := range strings.Split(string(b), "\n") {
		if d, ok := strings.CutPrefix(l, "@"); ok {
			day = d
		} else if l != "" && changed[l] == "" {
			changed[l] = day
		}
	}
	out := []PlanDoc{}
	for i, p := range paths {
		x := ReadPlan(files[specs[i]])
		if x.Done+x.Open == 0 {
			continue
		}
		d := PlanDoc{Name: strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(p, dir), ".md"), "-battle-plan"),
			Changed: changed[p], Done: x.Done, All: x.Done + x.Open}
		for n, c := range x.Phases {
			d.Phases = append(d.Phases, Phase{n, x.Names[n], c.Done, c.Done + c.Open})
		}
		sort.Slice(d.Phases, func(i, j int) bool { return d.Phases[i].N < d.Phases[j].N })
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Changed > out[j].Changed })
	return out, nil
}

// Merge is one merge on the branch itself.
type Merge struct {
	Hash    string `json:"hash"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
}

// Merges lists the last n merges along ref's own line, newest first.
func (g Git) Merges(ref string, n int) ([]Merge, error) {
	if err := checkRef(ref); err != nil {
		return nil, err
	}
	b, err := g.run(nil, "log", "--first-parent", "--merges", "-"+strconv.Itoa(n), "--format=%h%x09%ad%x09%s", "--date=short", ref, "--")
	if err != nil {
		return nil, err
	}
	out := []Merge{}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.SplitN(l, "\t", 3); len(f) == 3 {
			out = append(out, Merge{f[0], f[1], f[2]})
		}
	}
	return out, nil
}

// Branch is a local branch with work ref lacks.
type Branch struct {
	Name  string `json:"name"`
	Moved string `json:"moved"`
	Ahead int    `json:"ahead"`
}

// Unmerged lists them, the last moved first.
func (g Git) Unmerged(ref string) ([]Branch, error) {
	if err := checkRef(ref); err != nil {
		return nil, err
	}
	b, err := g.run(nil, "for-each-ref", "--no-merged="+ref, "--sort=-committerdate", "--format=%(refname) %(committerdate:short)", "refs/heads")
	if err != nil {
		return nil, err
	}
	out := []Branch{}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		n, err := g.Behind(ref, f[0])
		if err != nil {
			return nil, err
		}
		out = append(out, Branch{strings.TrimPrefix(f[0], "refs/heads/"), f[1], n})
	}
	return out, nil
}

// Seen is the last observation of one source of evidence.
type Seen struct {
	Key     string `json:"key"`
	Verdict string `json:"verdict"`
	At      string `json:"at"`
	Detail  string `json:"detail"`
}

// Evidence is what cmd/compliance-evidence last saw of each source.
type Evidence struct {
	At     string          `json:"at"` // the newest observation
	Counts map[string]int  `json:"counts"`
	Not    []Seen          `json:"not_passing"`
	Last   map[string]Seen `json:"-"`
}

const maxFile = 64 << 20

// ReadAll reads one file the operator named. A link that leaves the file's own
// directory is refused, and so is a file larger than any of these ever is.
func ReadAll(path string) ([]byte, error) {
	f, err := os.OpenInRoot(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(b) > maxFile {
		err = fmt.Errorf("%s: larger than %d bytes", path, maxFile)
	}
	return b, err
}

// ReadEvidence reads the collector's file. A source is named kind:ref, as in
// the findings register.
func ReadEvidence(path string) (*Evidence, error) {
	b, err := ReadAll(path)
	if err != nil {
		return nil, err
	}
	var d struct {
		Records []struct {
			Source  struct{ Kind, Ref string }
			Verdict string
			Detail  string
			At      string `json:"observed_at"`
		}
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(d.Records) == 0 {
		return nil, fmt.Errorf("%s: no records", path)
	}
	e := &Evidence{Counts: map[string]int{}, Not: []Seen{}, Last: map[string]Seen{}}
	for _, r := range d.Records {
		k := r.Source.Kind + ":" + r.Source.Ref
		if r.At >= e.Last[k].At {
			e.Last[k] = Seen{k, r.Verdict, r.At, clip(r.Detail, 240)}
		}
		e.At = max(e.At, r.At)
	}
	for _, s := range e.Last {
		e.Counts[s.Verdict]++
		if s.Verdict != "pass" {
			e.Not = append(e.Not, s)
		}
	}
	sort.Slice(e.Not, func(i, j int) bool { return e.Not[i].Key < e.Not[j].Key })
	return e, nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + " …"
	}
	return s
}
