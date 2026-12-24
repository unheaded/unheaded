// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package champion

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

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
//	  approved_by: <non-empty>
//	  approved_at: "YYYY-MM-DD"   (not after today)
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
// one, yaml.v3 refuses it) or another type is not an approval.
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
// is a calendar day in now's time zone.
func RunbookApproval(file string, body []byte, now time.Time) error {
	state := runbookApprovalState(body, now)
	if state == "" {
		return nil
	}
	return fmt.Errorf("runbooks/%s %w: %s (a live run or a schedule needs metadata.status approved, approved_by and approved_at: ADR-024)",
		file, ErrRunbookStatusNotApproved, state)
}

// runbookApprovalState is "" for an approved runbook, else what is wrong.
func runbookApprovalState(body []byte, now time.Time) string {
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
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return "the document is not a mapping"
	}
	meta, n := mappingValue(doc.Content[0], "metadata")
	switch {
	case n == 0:
		return "metadata is missing"
	case n > 1:
		return "metadata is given twice"
	case meta.Kind != yaml.MappingNode:
		return "metadata is not a mapping"
	}
	status, by, at := metaString(meta, "status"), metaString(meta, "approved_by"), metaString(meta, "approved_at")
	switch {
	case status.problem != "":
		return status.problem
	case status.value != RunbookStatusApproved:
		return fmt.Sprintf("metadata.status is %q", status.value)
	case by.problem != "":
		return "metadata.status is approved but " + by.problem
	case strings.TrimSpace(by.value) == "":
		return "metadata.status is approved but metadata.approved_by is empty"
	case at.problem != "":
		return "metadata.status is approved but " + strings.Replace(at.problem, "is not a string", "is not a quoted ISO date (YYYY-MM-DD)", 1)
	}
	// The layout takes exactly YYYY-MM-DD: four, two and two digits, a real
	// day, nothing before or after (scripts/check-runbooks.py asks the same).
	day, err := time.ParseInLocation("2006-01-02", at.value, now.Location())
	if err != nil {
		return fmt.Sprintf("metadata.status is approved but metadata.approved_at %q is not an ISO date (YYYY-MM-DD)", at.value)
	}
	if day.After(now) {
		return fmt.Sprintf("metadata.status is approved but metadata.approved_at %s is in the future", at.value)
	}
	return ""
}

// metaField is one metadata key read as a string, or why it is not one.
type metaField struct{ value, problem string }

func metaString(meta *yaml.Node, key string) metaField {
	v, n := mappingValue(meta, key)
	switch {
	case n == 0:
		return metaField{problem: "metadata." + key + " is missing"}
	case n > 1:
		return metaField{problem: "metadata." + key + " is given twice"}
	case v.Kind != yaml.ScalarNode || v.ShortTag() != "!!str":
		return metaField{problem: "metadata." + key + " is not a string"}
	}
	return metaField{value: v.Value}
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
