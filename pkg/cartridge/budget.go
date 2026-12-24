// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cartridge

import (
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// budgetTSV is ADR-108's verifier budget per kernel (addendum 2026-12-07).
//
//go:embed verifier-budget.tsv
var budgetTSV string

// budgetFile is where the table lives in the repository. A binary carries
// the copy it was built with: a new row is read after a rebuild, not before.
const budgetFile = "pkg/cartridge/verifier-budget.tsv"

// ErrNoBudget is the refusal for a kernel the table has no row for.
var ErrNoBudget = errors.New("no ADR-108 verifier budget")

var (
	kernelMMRE = regexp.MustCompile(`^(\d+)\.(\d+)`)
	// A row's key is a major.minor and nothing else: BudgetFor looks a
	// kernel up by exactly that.
	kernelKeyRE = regexp.MustCompile(`^\d+\.\d+$`)
)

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
		if len(f) != 4 || f[3] == "" {
			return nil, fmt.Errorf("%s line %d: want kernel, cart_xdp, cart_tick, reason, tab-separated", budgetFile, i+1)
		}
		if !kernelKeyRE.MatchString(f[0]) {
			return nil, fmt.Errorf("%s line %d: kernel %q: want the major.minor alone (7.0, not 7.0.0-48-generic): a longer key matches no kernel", budgetFile, i+1, f[0])
		}
		if _, dup := out[f[0]]; dup {
			return nil, fmt.Errorf("%s line %d: kernel %s twice", budgetFile, i+1, f[0])
		}
		row := map[string]int{}
		for j, prog := range ProgramNames {
			n, err := strconv.Atoi(f[1+j])
			if err != nil || n < 1 || n > 1_000_000 {
				return nil, fmt.Errorf("%s line %d: %s %q: want 1..1000000", budgetFile, i+1, prog, f[1+j])
			}
			row[prog] = n
		}
		out[f[0]] = row
	}
	return out, nil
}

// BudgetFor is the embedded budget of each program on a kernel release. A
// kernel with no row has no budget: no cartridge runs on it, and the error
// (ErrNoBudget) names the release, the key a row needs and the file.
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
		return nil, fmt.Errorf("%w for kernel %s: %s, which is compiled into this binary, has no %s row, so cartridges are held on it", ErrNoBudget, release, budgetFile, key)
	}
	return b, nil
}

// CheckBudget fails when a program's verifier count is missing or over the
// budget for the kernel release, or when that kernel has no budget. A kernel
// with no budget is refused with the counts just measured on it: they are
// what a row is written from, and the load that produced them needed root.
func CheckBudget(release string, verifier map[string]int) error {
	b, err := BudgetFor(release)
	if errors.Is(err, ErrNoBudget) {
		measured := make([]string, 0, len(ProgramNames))
		for _, prog := range ProgramNames {
			if n, ok := verifier[prog]; ok {
				measured = append(measured, fmt.Sprintf("%s %d", prog, n))
			} else {
				measured = append(measured, prog+" not reported")
			}
		}
		return fmt.Errorf("%w; measured here: %s verified insns", err, strings.Join(measured, ", "))
	}
	if err != nil {
		return err
	}
	key, _ := KernelKey(release) // BudgetFor has just read it
	for _, prog := range ProgramNames {
		n, ok := verifier[prog]
		switch {
		case !ok:
			return fmt.Errorf("%s: the load on kernel %s reported no verifier count", prog, release)
		case n > b[prog]:
			return fmt.Errorf("%s: %d verified insns over the ADR-108 budget %d for kernel %s (the %s row of %s)", prog, n, b[prog], release, key, budgetFile)
		}
	}
	return nil
}
