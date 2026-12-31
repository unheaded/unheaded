// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package source

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// ---- ADRs ----

// ADR is one row of the index.
type ADR struct{ Num, File, Status, Date string }

var (
	adrRow    = regexp.MustCompile(`^\| \[(\w+)\]\(([^)/]+\.md)\) \|(.*)\|\s*$`)
	adrTotal  = regexp.MustCompile(`(?m)^\*\*Total:\*\* (\d+) entries`)
	isoDate   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	markup    = strings.NewReplacer("*", "", "`", "", "~", "")
	adrPrefix = regexp.MustCompile(`^#\s*(ADR[- ]?\w+)?[\s:—–-]*`)
)

// ADRIndex reads the table and the header's own total (-1 when it has none).
// A row that looks like an entry but cannot be read is a problem, not a skip.
func ADRIndex(b []byte) (rows []ADR, header int, problems []string) {
	header = -1
	if m := adrTotal.FindSubmatch(b); m != nil {
		header, _ = strconv.Atoi(string(m[1]))
	}
	for i, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, "| [") {
			continue
		}
		m := adrRow.FindStringSubmatch(l)
		var c []string
		if m != nil {
			c = strings.Split(m[3], "|") // titles may hold a bar; status and date are last
		}
		if len(c) < 3 || !isoDate.MatchString(strings.TrimSpace(c[len(c)-1])) {
			problems = append(problems, fmt.Sprintf("ADR index line %d: row not understood", i+1))
			continue
		}
		rows = append(rows, ADR{m[1], m[2], strings.TrimSpace(markup.Replace(c[len(c)-2])), strings.TrimSpace(c[len(c)-1])})
	}
	return rows, header, problems
}

// ADRTitle is the first heading without "ADR-NNN:".
func ADRTitle(b []byte) string {
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "# ") {
			return strings.ReplaceAll(markup.Replace(adrPrefix.ReplaceAllString(l, "")), " — ", ": ")
		}
	}
	return ""
}

// ADRClass sorts a status by its first word. An unknown word is an error, so a
// new status is noticed instead of being counted as "in force".
func ADRClass(status string) (string, error) {
	words := strings.FieldsFunc(status, func(r rune) bool { return strings.ContainsRune(" ,;:(.", r) })
	if len(words) == 0 {
		return "", errors.New("empty ADR status")
	}
	w := strings.ToLower(words[0])
	switch w {
	case "accepted", "active", "implemented", "shipped", "acknowledged", "partially":
		return "force", nil
	case "proposed":
		return "proposed", nil
	case "planned", "in":
		return "planned", nil
	case "deferred", "pipe", "poc", "research", "brainstorm":
		return "someday", nil
	case "superseded", "deprecated", "withdrawn":
		return "retired", nil
	}
	return "", fmt.Errorf("unknown ADR status %q", w)
}

// ---- battle plans ----

var (
	box     = regexp.MustCompile(`^\s*- \[([xX ])\]`)
	phaseRE = regexp.MustCompile(`^## (?:PHASE|Phase) (\d+)\b[:. ]*(.*)$`)
	askRE   = regexp.MustCompile(`^\| \d+ \| (Q\d+) \|`)
	settled = regexp.MustCompile(`\*\*(Answered|Taken)\b`)
)

// Boxes counts ticked and open steps.
type Boxes struct{ Done, Open int }

// Plan is what one battle plan file says about itself.
type Plan struct {
	Boxes
	Phases map[int]Boxes
	Names  map[int]string
	Asks   []string // questions with no answer written beside them
}

// ReadPlan counts boxes, per phase too, and lists open questions.
func ReadPlan(b []byte) Plan {
	p := Plan{Phases: map[int]Boxes{}, Names: map[int]string{}}
	phase := -1
	for _, l := range strings.Split(string(b), "\n") {
		if m := phaseRE.FindStringSubmatch(l); m != nil {
			phase, _ = strconv.Atoi(m[1])
			p.Names[phase] = strings.TrimSpace(markup.Replace(m[2]))
		} else if strings.HasPrefix(l, "## ") || strings.HasPrefix(l, "# ") {
			phase = -1
		}
		if m := askRE.FindStringSubmatch(l); m != nil && !settled.MatchString(l) {
			p.Asks = append(p.Asks, m[1])
		}
		m := box.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		q := p.Phases[phase]
		if m[1] == " " {
			p.Open++
			q.Open++
		} else {
			p.Done++
			q.Done++
		}
		if phase >= 0 {
			p.Phases[phase] = q
		}
	}
	return p
}

// ---- timeline ----

// Timeline holds the two progress claims and what is left for one Age.
type Timeline struct {
	Overall string   // timeline.json metadata
	Pending []string // milestones of the Age that are not completed
	All     []Mile
}

// Mile is one milestone as timeline.json has it, which Timeguru serves.
type Mile struct {
	Phase  string `json:"phase"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

var phaseID = regexp.MustCompile(`^phase-(\d+)-`)

// ReadTimeline reads references/timeline.json for the given phase number.
func ReadTimeline(b []byte, age int) (Timeline, error) {
	var d struct {
		Milestones []struct{ ID, Name, Status string }
		Metadata   map[string]string
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return Timeline{}, fmt.Errorf("timeline.json: %w", err)
	}
	t := Timeline{Overall: d.Metadata["overall_progress"]}
	for _, m := range d.Milestones {
		phase := ""
		if p := phaseID.FindStringSubmatch(m.ID); p != nil {
			phase = p[1]
		}
		t.All = append(t.All, Mile{phase, m.Name, m.Status})
		if strings.HasPrefix(m.ID, fmt.Sprintf("phase-%d-", age)) && m.Status != "completed" {
			t.Pending = append(t.Pending, m.Name)
		}
	}
	return t, nil
}

// AgeProgress is the figure written under "### Age N" in timeline.md.
func AgeProgress(b []byte, age int) string {
	in := false
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "### Age ") {
			in = strings.HasPrefix(l, fmt.Sprintf("### Age %d:", age))
		}
		if in && strings.HasPrefix(l, "**Progress:**") {
			return strings.TrimSpace(strings.TrimPrefix(l, "**Progress:**"))
		}
	}
	return ""
}

// ---- findings register ----

// Finding is one entry of compliance/findings/register.yaml. Fields holds each
// key's text, folded onto one line.
type Finding struct {
	Key    string // id, or source when it has no id
	Fields map[string]string
}

// Severity, State and Until read the fields the page needs.
func (f Finding) Severity() string { return f.Fields["severity"] }

// State is open, accepted or resolved. Resolved wins.
func (f Finding) State() string {
	if _, ok := f.Fields["resolved"]; ok {
		return "resolved"
	}
	if _, ok := f.Fields["accepted"]; ok {
		return "accepted"
	}
	return "open"
}

var untilRE = regexp.MustCompile(`\buntil: *"?(\d{4}-\d{2}-\d{2})`)

// Until is the day an acceptance ends, or "".
func (f Finding) Until() string {
	if m := untilRE.FindStringSubmatch(f.Fields["accepted"]); m != nil {
		return m[1]
	}
	return ""
}

var (
	entryRE = regexp.MustCompile(`^  - (\w+): *(.*)$`)
	fieldRE = regexp.MustCompile(`^    (\w+): *(.*)$`)
)

// Findings reads the register's own narrow layout: entries at two spaces, keys
// at four, everything deeper belongs to the key above. It is not a YAML parser
// and says so by reporting any line that does not fit.
func Findings(b []byte) (out []Finding, problems []string) {
	in, key := false, ""
	bad := func(i int, why string) {
		problems = append(problems, fmt.Sprintf("findings register line %d: %s", i+1, why))
	}
	put := func(k, v string) {
		f := &out[len(out)-1]
		if _, dup := f.Fields[k]; dup {
			problems = append(problems, fmt.Sprintf("findings register: %s has %q twice", f.Key, k))
		}
		key = k
		f.Fields[k] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	for i, l := range strings.Split(string(b), "\n") {
		l = strings.TrimRight(l, " \r")
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		indent := len(l) - len(strings.TrimLeft(l, " "))
		deep := in && len(out) > 0 && key != "" && indent > 4
		if strings.HasPrefix(t, "#") && !deep {
			continue
		}
		if !in {
			in = l == "findings:"
			continue
		}
		if m := entryRE.FindStringSubmatch(l); m != nil {
			out = append(out, Finding{Key: strings.Trim(m[2], `"'`), Fields: map[string]string{}})
			put(m[1], m[2])
		} else if m := fieldRE.FindStringSubmatch(l); m != nil && len(out) > 0 {
			put(m[1], m[2])
		} else if deep {
			f := out[len(out)-1].Fields
			f[key] = strings.TrimSpace(f[key] + " " + t)
		} else {
			bad(i, "not understood")
		}
	}
	for _, f := range out {
		switch f.Severity() {
		case "critical", "high", "medium", "low":
		default:
			problems = append(problems, fmt.Sprintf("findings register: %s has severity %q", f.Key, f.Severity()))
		}
	}
	if !in {
		problems = append(problems, "findings register: no findings: list")
	}
	return out, problems
}
