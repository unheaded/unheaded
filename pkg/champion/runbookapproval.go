// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package champion

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// ------------------------------------------------------------------
// The approval rule (ADR-024 "Authorship and approval"; ADR-165: this is
// its one home).
//
// A runbook runs live through the Champion, and may be put on
// zhen-agentd's schedule, only when its author approved it:
//
//	metadata:
//	  status: approved
//	  approved_by: <a name>
//	  approved_at: "YYYY-MM-DD"   (not after today, UTC)
//
// RunbookApproval decides it. verifyRunbookForExec calls it on the bytes
// the manifest check hashed; cmd/zhen-agentd's scheduler calls it when a
// job is loaded or added and before every run. Nothing else in Go reads
// metadata.status to allow a run. scripts/run-runbook.py, run by hand or by
// a platform timer, is outside this gate: it refuses a draft and runs the
// rest, unless it is started with --require-approved (or
// RUNBOOK_REQUIRE_APPROVED=1), which applies a copy of this rule in Python.
// The two are held together by testdata/runbook-approval-states.json: this
// package and tests/runbooks/test_draft_status.py judge the same rows.
//
// The file is read as YAML nodes, not into a struct, so that what counts
// is what is written: one document, one metadata mapping, each of the
// three keys once, each a string. A value that arrives through an alias,
// a merge key, a second document, a duplicated key (PyYAML keeps the last
// one, yaml.v3 refuses it) or another type is not an approval. Nor is one
// in a file where any other mapping writes a key twice: what was approved
// would not be what runs.
// ------------------------------------------------------------------

// ErrRunbookStatusNotApproved means the runbook's metadata does not carry
// the author's approval. (ErrRunbookUnapproved is the manifest's refusal:
// the bytes are not the committed ones.)
var ErrRunbookStatusNotApproved = errors.New("is not approved")

// RunbookStatusApproved is the one value of metadata.status that passes.
const RunbookStatusApproved = "approved"

// RunbookApproval returns nil when body, the bytes of runbooks/<file>, is
// an approved runbook at now, and otherwise one sentence naming the file
// and the state found, which Is ErrRunbookStatusNotApproved. approved_at
// is a UTC day, whatever zone now is in.
func RunbookApproval(file string, body []byte, now time.Time) error {
	state := runbookApprovalState(body, now)
	if state == "" {
		return nil
	}
	return fmt.Errorf("runbooks/%s %w: %s (a live run or a schedule needs metadata.status approved, approved_by and approved_at: ADR-024)",
		file, ErrRunbookStatusNotApproved, state)
}

// MaxRunbookNesting is how deep a runbook's YAML may nest. runbook/v1 needs
// five levels; the cap keeps the two readers of the rule (this one and
// run-runbook.py's) at the same answer for a file built to exhaust one.
const MaxRunbookNesting = 64

// approverRE is what approved_by may be: a name or an address that YAML 1.1
// (PyYAML, the runner) and YAML 1.2 (yaml.v3, here) both read as a string
// whether or not it is quoted. It starts with a letter, so no number, time
// or sign; notApprovers are the words one of the two reads as a boolean or
// null. Letters are those of any script: ASCII, U+00C0-U+1FFF and
// U+3040-U+D7FF, which leaves out the blocks of invisible, spacing and
// direction characters.
var (
	approverRE   = regexp.MustCompile(`^[A-Za-z\x{C0}-\x{1FFF}\x{3040}-\x{D7FF}][A-Za-z0-9._@\x{C0}-\x{1FFF}\x{3040}-\x{D7FF}-]*( [A-Za-z0-9._@\x{C0}-\x{1FFF}\x{3040}-\x{D7FF}-]+)*$`)
	notApprovers = map[string]bool{"y": true, "n": true, "yes": true, "no": true, "on": true, "off": true, "true": true, "false": true, "null": true}
)

const maxApproverBytes = 64

// runbookApprovalState is "" for an approved runbook, else what is wrong.
// A value is judged by its text before its type, so the sentence does not
// depend on which YAML version resolved the scalar.
func runbookApprovalState(body []byte, now time.Time) string {
	if state := runbookBytesState(body); state != "" {
		return state
	}
	dec := yaml.NewDecoder(bytes.NewReader(body))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return "the file is empty"
		}
		return "the file is not valid YAML (" + oneLine(err.Error()) + ")"
	}
	var second yaml.Node
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		return "the file holds more than one YAML document"
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || !plainMapping(doc.Content[0]) {
		return "the document is not a mapping"
	}
	root := doc.Content[0]
	if nestsDeeper(root, MaxRunbookNesting) {
		return fmt.Sprintf("the file nests deeper than %d levels", MaxRunbookNesting)
	}
	if !plainKeys(root) {
		return "the document holds a key that is not a plain string"
	}
	meta, n := mappingValue(root, "metadata")
	switch {
	case n == 0:
		return "metadata is missing"
	case n > 1:
		return "metadata is given twice"
	case !plainMapping(meta):
		return "metadata is not a mapping"
	case !plainKeys(meta):
		return "metadata holds a key that is not a plain string"
	}
	status, by, at := metaScalar(meta, "status"), metaScalar(meta, "approved_by"), metaScalar(meta, "approved_at")
	switch {
	case status.problem != "":
		return status.problem
	case status.value != RunbookStatusApproved:
		return fmt.Sprintf("metadata.status is %q", status.value)
	case !status.isString:
		return "metadata.status is not a string"
	case by.problem != "":
		return "metadata.status is approved but " + by.problem
	case strings.Trim(by.value, " \t\r\n") == "":
		return "metadata.status is approved but metadata.approved_by is empty"
	case len(by.value) > maxApproverBytes || !approverRE.MatchString(by.value) || notApprovers[strings.ToLower(by.value)]:
		return fmt.Sprintf("metadata.status is approved but metadata.approved_by %q is not a name", by.value)
	case !by.isString:
		return "metadata.status is approved but metadata.approved_by is not a string"
	case at.problem != "":
		return "metadata.status is approved but " + strings.Replace(at.problem, "is not a string", "is not a quoted ISO date (YYYY-MM-DD)", 1)
	}
	// The layout takes exactly YYYY-MM-DD: four, two and two digits, a real
	// day, nothing before or after (scripts/check-runbooks.py asks the same).
	// The day is a UTC day, on every host: time.Parse reads it as midnight
	// UTC, so the comparison is between two instants and no zone enters.
	day, err := time.Parse("2006-01-02", at.value)
	if err != nil || day.Year() < 1 {
		return fmt.Sprintf("metadata.status is approved but metadata.approved_at %q is not an ISO date (YYYY-MM-DD)", at.value)
	}
	if !at.isString {
		return "metadata.status is approved but metadata.approved_at is not a quoted ISO date (YYYY-MM-DD)"
	}
	if day.After(now) {
		return fmt.Sprintf("metadata.status is approved but metadata.approved_at %s is in the future (today is %s, UTC)", at.value, now.UTC().Format("2006-01-02"))
	}
	return keysState(root)
}

// runbookBytesState refuses bytes a person reading the file, a diff or a
// grep would not read the way a YAML parser does: another encoding, a
// byte-order mark, a line break that is not LF or CRLF (YAML also breaks a
// line at NEL, LS, PS and a bare CR, so text after one of them in a comment
// is a key), and a directive.
func runbookBytesState(body []byte) string {
	switch {
	case !utf8.Valid(body):
		return "the file is not UTF-8"
	case bytes.HasPrefix(body, []byte("\xef\xbb\xbf")):
		return "the file starts with a byte-order mark"
	case bytes.ContainsAny(body, "\u0085\u2028\u2029") || bareCR(body):
		return "the file holds a line break other than LF or CRLF"
	case bytes.HasPrefix(body, []byte("%")) || bytes.Contains(body, []byte("\n%")):
		return "the file holds a YAML directive"
	}
	return ""
}

func bareCR(body []byte) bool {
	for i, c := range body {
		if c == '\r' && (i+1 == len(body) || body[i+1] != '\n') {
			return true
		}
	}
	return false
}

func plainMapping(n *yaml.Node) bool {
	return n.Kind == yaml.MappingNode && n.ShortTag() == "!!map"
}

// plainKeys reports whether every key of m is a string scalar. An alias
// key, a merge key or a key tagged as something else is a key the runner's
// yaml.safe_load may read as another name, or as status a second time.
func plainKeys(m *yaml.Node) bool {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i]; k.Kind != yaml.ScalarNode || k.ShortTag() != "!!str" {
			return false
		}
	}
	return true
}

// keysState refuses a mapping, at any depth, in which a key is written
// twice or is an alias. PyYAML keeps the last of two keys and runs it, so
// the command that runs is not the one a reader meets first.
func keysState(n *yaml.Node) string {
	if n.Kind == yaml.MappingNode {
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			switch {
			case k.Kind == yaml.AliasNode:
				return "the file writes a key through an alias"
			case k.Kind == yaml.ScalarNode && seen[k.Value]:
				return fmt.Sprintf("the key %q is given twice in one mapping", k.Value)
			case k.Kind == yaml.ScalarNode:
				seen[k.Value] = true
			}
		}
	}
	for _, c := range n.Content {
		if state := keysState(c); state != "" {
			return state
		}
	}
	return ""
}

func nestsDeeper(n *yaml.Node, left int) bool {
	if left < 0 {
		return true
	}
	for _, c := range n.Content {
		if nestsDeeper(c, left-1) {
			return true
		}
	}
	return false
}

// metaField is one metadata key read as a scalar, or why it is not one.
type metaField struct {
	value    string
	isString bool
	problem  string
}

func metaScalar(meta *yaml.Node, key string) metaField {
	v, n := mappingValue(meta, key)
	switch {
	case n == 0:
		return metaField{problem: "metadata." + key + " is missing"}
	case n > 1:
		return metaField{problem: "metadata." + key + " is given twice"}
	case v.Kind != yaml.ScalarNode:
		return metaField{problem: "metadata." + key + " is not a string"}
	}
	return metaField{value: v.Value, isString: v.ShortTag() == "!!str"}
}

// mappingValue returns the value written under key in m and how many
// times the key is written. Only a plain key counts: yaml.v3 does not
// refuse a duplicated key when it decodes into a Node, so this does.
func mappingValue(m *yaml.Node, key string) (*yaml.Node, int) {
	var v *yaml.Node
	n := 0
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key {
			if n == 0 {
				v = m.Content[i+1]
			}
			n++
		}
	}
	return v, n
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}
