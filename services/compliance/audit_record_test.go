// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package compliance

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
)

func auditBytes(decision, violation, class byte) []byte {
	b := make([]byte, 64)
	binary.LittleEndian.PutUint16(b[8:10], 7)
	binary.LittleEndian.PutUint16(b[10:12], 9)
	b[12], b[13], b[14] = decision, violation, class
	binary.LittleEndian.PutUint32(b[16:20], 0xABCDE)
	b[20] = 3
	return b
}

func TestIngestAuditRecord_AllowAndBlock(t *testing.T) {
	svc := newTestService(t)
	if err := svc.IngestAuditRecord(auditBytes(auditDecisionAllow, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := svc.IngestAuditRecord(auditBytes(auditDecisionBlock, auditViolationPIIEgress, 3)); err != nil {
		t.Fatal(err)
	}
	svc.aggregateViolations(context.Background())
	score := svc.GetScore()
	if score.NoData || score.Allowed != 1 || score.Blocked != 1 || score.ScorePct != 50.0 {
		t.Fatalf("score = %+v, want one allowed, one blocked, 50%%", score)
	}
	v := svc.ListViolations()
	if len(v) != 1 {
		t.Fatalf("violations = %d, want 1", len(v))
	}
	if v[0].SrcServiceID != "7" || v[0].DstServiceID != "9" || v[0].ViolationType != ViolationPIIEgress ||
		v[0].Classification != ClassSovereignPII || v[0].TraceID != "abcde" || v[0].ZoneID != "3" {
		t.Fatalf("violation = %+v", v[0])
	}
}

func TestIngestAuditRecord_HostileInputRefused(t *testing.T) {
	svc := newTestService(t)
	for name, b := range map[string][]byte{
		"short":           make([]byte, 63),
		"long":            make([]byte, 65),
		"nil":             nil,
		"zero decision":   auditBytes(0, 0, 0),
		"bad decision":    auditBytes(9, 0, 0),
		"bad violation":   auditBytes(auditDecisionBlock, 0x7f, 0),
		"none on a block": auditBytes(auditDecisionBlock, 0, 0),
	} {
		if err := svc.IngestAuditRecord(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if s := svc.GetScore(); s.TotalPackets != 0 {
		t.Fatalf("TotalPackets = %d after refused input, want 0", s.TotalPackets)
	}
}

// A ratio of audit records to packets reads 1 by construction: a dropped ring
// record is counted on neither side. It claimed a measurement nothing can make,
// so the score carries no such field until the ring exposes its lost count.
func TestScoreClaimsNoAuditCompleteness(t *testing.T) {
	b, err := json.Marshal(ComplianceScore{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "audit_completeness") {
		t.Fatalf("score JSON carries audit_completeness: %s", b)
	}
}

// Each kind of violation the program writes is recorded as that kind, and an
// allowed packet leaves its line in the audit log.
func TestIngestAuditRecord_Kinds(t *testing.T) {
	svc := newTestService(t)
	kinds := []ViolationType{ViolationPolicy, ViolationEncryption, ViolationPIIEgress, ViolationZone}
	for _, b := range []byte{auditViolationPolicy, auditViolationEncryption, auditViolationPIIEgress, auditViolationZone} {
		if err := svc.IngestAuditRecord(auditBytes(auditDecisionBlock, b, 1)); err != nil {
			t.Fatal(err)
		}
	}
	for i, v := range svc.ListViolations() {
		if v.ViolationType != kinds[i] || v.ActionTaken != ActionBlock || v.Timestamp.IsZero() {
			t.Errorf("violation %d: %+v, want %s", i, v, kinds[i])
		}
	}
	if err := svc.IngestAuditRecord(auditBytes(auditDecisionAllow, 0, 2)); err != nil {
		t.Fatal(err)
	}
	if n := len(svc.auditLog); n != 5 {
		t.Fatalf("%d audit entries, want 5", n)
	}
	if e := svc.auditLog[4]; e.Action != ActionAllow || e.SrcServiceID != "7" || e.DstServiceID != "9" || e.TraceID != "abcde" || e.Classification != ClassSensitive || e.ZoneID != "3" || e.ViolationType != "" {
		t.Errorf("the allowed packet: %+v", e)
	}
}
