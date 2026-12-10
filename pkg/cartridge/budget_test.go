// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cartridge

import (
	"strings"
	"testing"
)

func TestKernelKey(t *testing.T) {
	for in, want := range map[string]string{"7.0.0-44-generic": "7.0", "6.17.0-41-generic": "6.17", "6.17": "6.17"} {
		if got, err := KernelKey(in); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	if _, err := KernelKey("generic"); err == nil {
		t.Error("a release with no major.minor was accepted")
	}
}

// The embedded table parses, holds ADR-108's 500,000 for 6.17 and, until
// the 7.0 count is understood, nothing for 7.0.
func TestEmbeddedBudget(t *testing.T) {
	b, err := BudgetFor("6.17.0-41-generic")
	if err != nil || b["cart_xdp"] != 500_000 || b["cart_tick"] != 500_000 {
		t.Fatalf("6.17: %v %v", b, err)
	}
	if _, err := BudgetFor("7.0.0-44-generic"); err == nil || !strings.Contains(err.Error(), "held") {
		t.Fatalf("7.0 must have no budget yet: %v", err)
	}
}

func TestCheckBudget(t *testing.T) {
	ok := map[string]int{"cart_xdp": 42_743, "cart_tick": 146_897}
	if err := CheckBudget("6.17.0-41-generic", ok); err != nil {
		t.Fatal(err)
	}
	// The 7.0 counts of the same object (2026-12-07).
	if err := CheckBudget("6.17.0-41-generic", map[string]int{"cart_xdp": 245_185, "cart_tick": 834_229}); err == nil {
		t.Error("over budget accepted")
	}
	if err := CheckBudget("6.17.0-41-generic", map[string]int{"cart_xdp": 1}); err == nil {
		t.Error("a missing count accepted")
	}
	if err := CheckBudget("7.0.0-44-generic", ok); err == nil {
		t.Error("a kernel with no row accepted")
	}
}

func TestBudgetsRefusesBadTables(t *testing.T) {
	for _, tsv := range []string{
		"6.17\t500000\t500000",           // no reason
		"6.17\t500000\t0\tr",             // zero
		"6.17\t500000\t2000000\tr",       // over the kernel ceiling
		"x\t1\t1\tr",                     // not a kernel
		"6.17\t1\t1\tr\n6.17\t1\t1\tr",   // twice
		"6.17\t500000\t500000\tr\textra", // five fields
	} {
		if _, err := Budgets(tsv); err == nil {
			t.Errorf("%q accepted", tsv)
		}
	}
}
