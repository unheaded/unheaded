// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cartridge

import (
	_ "embed"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// budgetTSV is ADR-108's verifier budget per kernel (addendum 2026-12-07).
//
//go:embed verifier-budget.tsv
var budgetTSV string

var kernelMMRE = regexp.MustCompile(`^(\d+)\.(\d+)`)

// KernelKey is the major.minor of a kernel release ("7.0.0-44-generic" ->
// "7.0"), the key of the budget table.
func KernelKey(release string) (string, error) {
	m := kernelMMRE.FindStringSubmatch(release)
	if m == nil {
		return "", fmt.Errorf("kernel release %q: no major.minor", release)
	}
	return m[1] + "." + m[2], nil
}

// Budgets parses a budget table: kernel major.minor -> program -> budget.
func Budgets(tsv string) (map[string]map[string]int, error) {
	out := map[string]map[string]int{}
	for i, line := range strings.Split(tsv, "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 4 || !kernelMMRE.MatchString(f[0]) || f[3] == "" {
			return nil, fmt.Errorf("verifier budget line %d: want kernel, cart_xdp, cart_tick, reason", i+1)
		}
		if _, dup := out[f[0]]; dup {
			return nil, fmt.Errorf("verifier budget line %d: kernel %s twice", i+1, f[0])
		}
		row := map[string]int{}
		for j, prog := range ProgramNames {
			n, err := strconv.Atoi(f[1+j])
			if err != nil || n < 1 || n > 1_000_000 {
				return nil, fmt.Errorf("verifier budget line %d: %s %q: want 1..1000000", i+1, prog, f[1+j])
			}
			row[prog] = n
		}
		out[f[0]] = row
	}
	return out, nil
}

// BudgetFor is the embedded budget of each program on a kernel release. A
// kernel with no row has no budget: no cartridge runs on it.
func BudgetFor(release string) (map[string]int, error) {
	key, err := KernelKey(release)
	if err != nil {
		return nil, err
	}
	all, err := Budgets(budgetTSV)
	if err != nil {
		return nil, err
	}
	b, ok := all[key]
	if !ok {
		return nil, fmt.Errorf("no ADR-108 verifier budget for kernel %s (pkg/cartridge/verifier-budget.tsv): cartridges are held on it", key)
	}
	return b, nil
}

// CheckBudget fails when a program's verifier count is missing or over the
// budget for the kernel release, or when that kernel has no budget.
func CheckBudget(release string, verifier map[string]int) error {
	b, err := BudgetFor(release)
	if err != nil {
		return err
	}
	for _, prog := range ProgramNames {
		n, ok := verifier[prog]
		switch {
		case !ok:
			return fmt.Errorf("%s: no verifier count", prog)
		case n > b[prog]:
			return fmt.Errorf("%s: %d verified insns over the ADR-108 budget %d for kernel %s", prog, n, b[prog], release)
		}
	}
	return nil
}
