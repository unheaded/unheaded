// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package shield

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/policy"
	"unheaded/pkg/wotan"
)

// Middleware's SourceIP is RemoteAddr: a rule on an address must match it.
func TestMiddleware_SourceIPRuleMatchesRemoteAddr(t *testing.T) {
	for _, tc := range []struct{ rule, remote string }{
		{"192.0.2.7", "192.0.2.7:41000"},
		{"192.0.2.7", "[::ffff:192.0.2.7]:41000"},
		{"2001:db8::7", "[2001:DB8:0::7]:41000"},
	} {
		svc := newTestService(nil)
		if err := svc.AddRule(&Rule{ID: "b", Action: ActionBlock, Enabled: true,
			Conditions: []Condition{{Field: "source_ip", Operator: "equals", Value: tc.rule}}}); err != nil {
			t.Fatal(err)
		}
		h := svc.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		code := func(remote string) int {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = remote
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w.Code
		}
		if c := code(tc.remote); c != http.StatusForbidden {
			t.Errorf("rule %s, client %s: %d, want 403", tc.rule, tc.remote, c)
		}
		if c := code("192.0.2.70:41000"); c != http.StatusOK {
			t.Errorf("rule %s, another client: %d, want 200", tc.rule, c)
		}
	}
}

// Two rules of one priority: the same one wins every time.
func TestEvaluate_EqualPriorityIsStable(t *testing.T) {
	svc := newTestService(nil)
	for i := range 8 {
		if err := svc.AddRule(&Rule{ID: fmt.Sprintf("r%d", i), Action: ActionLog, Priority: 5, Enabled: true,
			Conditions: []Condition{{Field: "path", Value: "/"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for range 50 {
		if d := svc.Evaluate(t.Context(), newTestRequest("", "192.0.2.1", "GET", "/")); d.RuleID != "r0" {
			t.Fatalf("rule %s won, want r0", d.RuleID)
		}
	}
}

// A rule that would match everything, or do nothing, by a slip is refused.
func TestAddRule_RefusesWhatItCannotJudge(t *testing.T) {
	for name, r := range map[string]*Rule{
		"field":    {Action: ActionBlock, Conditions: []Condition{{Field: "source-ip", Operator: "equals", Value: "192.0.2.1"}}},
		"operator": {Action: ActionBlock, Conditions: []Condition{{Field: "path", Operator: "not_equals", Value: "/x"}}},
		"value":    {Action: ActionBlock, Conditions: []Condition{{Field: "path", Operator: "equals", Value: 7}}},
		"action":   {Action: "deny", Conditions: []Condition{{Field: "path", Operator: "equals", Value: "/x"}}},
	} {
		svc := newTestService(nil)
		if err := svc.AddRule(r); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if n := len(svc.ListRules()); n != 0 {
			t.Errorf("%s: %d rules kept, want 0", name, n)
		}
	}
}

// uint16's last sequence number used to spin for ever with the lock held.
func TestCheckReplay_LastSequenceNumberReturns(t *testing.T) {
	v := newTestVerifier()
	done := make(chan [3]bool, 1)
	go func() {
		done <- [3]bool{v.checkReplay("f", 60000), v.checkReplay("f", 65535), v.checkReplay("f", 65535)}
	}()
	select {
	case got := <-done:
		if want := [3]bool{true, true, false}; got != want {
			t.Fatalf("got %v, want %v", got, want)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("checkReplay did not return")
	}
}

// The slot's own claim says nothing about which family signed.
func TestVerifySovereign_FamilyIsTheSignatures(t *testing.T) {
	v := newTestVerifier()
	sig, _ := loadTestData(v) // ML-DSA
	res := NewSovereignVerifier(v).VerifySovereign(makePacket(sig),
		&SovereignSig{Sigs: [3]SovereignSigSlot{{SigRef: 1, AlgoID: 0x01}}})
	if got := res.SlotResults[0]; !got.Valid || got.Family != FamilyLattice || got.AlgoID != 0x02 {
		t.Fatalf("slot = %+v, want a valid lattice signature", got)
	}
}

func TestVerifyPacket_UnknownTierIsNotAPass(t *testing.T) {
	v := newTestVerifier()
	pe := NewLayer2PolicyEngine()
	pe.SetPolicy(&AppPQCPolicy{ServiceID: 42, RequiredTier: 9})
	tv := NewTierVerifier(v, NewSovereignVerifier(v), pe, wotan.NewPQCStateManager())
	if res := tv.VerifyPacket(&PQCPacketInfo{DstSvcID: 42}, nil); res.Passed() {
		t.Fatalf("tier 9 passed with nothing verified: %+v", res)
	}
	if res := tv.VerifyPacket(&PQCPacketInfo{DstSvcID: 41}, nil); res.Tier != policy.TierStandard {
		t.Fatalf("another service: tier %v", res.Tier)
	}
}

func TestUpdateState_LosesNoCount(t *testing.T) {
	v := newTestVerifier()
	sm := wotan.NewPQCStateManager()
	tv := NewTierVerifier(v, NewSovereignVerifier(v), nil, sm)
	const workers, each = 8, 2000
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range each {
				tv.updateState(&TierVerifyResult{PQCResult: &PQCVerifyResult{Passed: true}})
			}
		})
	}
	wg.Wait()
	if got := sm.Read().VerifyPass; got != workers*each {
		t.Fatalf("VerifyPass = %d, want %d", got, workers*each)
	}
}
