// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cartridge

import (
	"errors"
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

// noRowKernel is a release no table will ever hold a row for, so these tests
// stand whichever kernels the embedded table gains.
const noRowKernel = "0.1.2-lab"

// A refusal has to be enough to act on without reading the code: the kernel
// as the host names it, the key a row needs, the file the row goes in, that
// the table is compiled in (so a rebuild follows), and what was just measured.
func TestCheckBudget_NoRowSaysWhatARowNeeds(t *testing.T) {
	err := CheckBudget(noRowKernel, map[string]int{"cart_xdp": 111, "cart_tick": 222})
	if !errors.Is(err, ErrNoBudget) {
		t.Fatalf("err = %v, want ErrNoBudget", err)
	}
	for _, want := range []string{
		noRowKernel,
		"no 0.1 row",
		"pkg/cartridge/verifier-budget.tsv",
		"compiled into",
		"held",
		"cart_xdp 111",
		"cart_tick 222",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not say %q", err, want)
		}
	}
}

// BudgetFor has no counts to give, and still names the kernel, the key and
// the file.
func TestBudgetFor_NoRowNamesKernelKeyAndFile(t *testing.T) {
	_, err := BudgetFor(noRowKernel)
	if !errors.Is(err, ErrNoBudget) {
		t.Fatalf("err = %v, want ErrNoBudget", err)
	}
	for _, want := range []string{noRowKernel, "no 0.1 row", "pkg/cartridge/verifier-budget.tsv", "held"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not say %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "measured") {
		t.Errorf("refusal %q speaks of a measurement nobody made", err)
	}
}

// Over budget is not "no budget": it names the row that was exceeded and is
// not ErrNoBudget, so a caller cannot take one for the other.
func TestCheckBudget_OverBudgetNamesTheRow(t *testing.T) {
	err := CheckBudget("6.17.0-41-generic", map[string]int{"cart_xdp": 42_743, "cart_tick": 500_001})
	if err == nil || errors.Is(err, ErrNoBudget) {
		t.Fatalf("err = %v, want an over-budget error", err)
	}
	for _, want := range []string{"cart_tick", "500001", "500000", "6.17.0-41-generic", "6.17 row", "pkg/cartridge/verifier-budget.tsv"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not say %q", err, want)
		}
	}
}

// The key is the kernel's major.minor and nothing more. A row keyed by a
// whole release ("7.0.0-48-generic") used to parse and then match no kernel:
// a budget that was written down and never applied.
func TestBudgetsRefusesAKeyThatIsNotMajorMinor(t *testing.T) {
	for _, key := range []string{"7.0.0-48-generic", "7.0.0", "7.0 ", "7", "v7.0"} {
		_, err := Budgets(key + "\t500000\t500000\tr")
		if err == nil {
			t.Errorf("key %q accepted", key)
			continue
		}
		if !strings.Contains(err.Error(), "major.minor") || !strings.Contains(err.Error(), "pkg/cartridge/verifier-budget.tsv") {
			t.Errorf("key %q: refusal %q does not name the rule and the file", key, err)
		}
	}
	if _, err := Budgets("7.0\t500000\t500000\tr"); err != nil {
		t.Errorf("a major.minor key was refused: %v", err)
	}
}
