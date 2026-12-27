// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package scim

import (
	"errors"
	"testing"
)

// A null is no value of active: read as false it would disable a person whom
// the provider said nothing of.
func TestSweep_ActiveNull(t *testing.T) {
	for _, ops := range []string{
		`{"op":"replace","path":"active","value":null}`,
		`{"op":"replace","value":{"active":null}}`,
	} {
		p, err := ParseUserPatch([]byte(`{"schemas":["` + SchemaPatchOp + `"],"Operations":[` + ops + `]}`))
		if !errors.Is(err, ErrInvalidValue) || p.Active != nil {
			t.Errorf("%s: %v, active %v", ops, err, p.Active)
		}
	}
}

// An attribute named twice in a value object, in whatever case, would hold in
// the order of a map: enabled in one run and disabled in the next.
func TestSweep_AttributeTwiceInAValue(t *testing.T) {
	for range 20 {
		p, err := ParseUserPatch([]byte(`{"schemas":["` + SchemaPatchOp + `"],"Operations":[{"op":"replace","value":{"active":false,"Active":true}}]}`))
		if !errors.Is(err, ErrInvalidSyntax) {
			t.Fatalf("%v, active %v", err, *p.Active)
		}
	}
	if p, err := ParseUserPatch([]byte(`{"schemas":["` + SchemaPatchOp + `"],"Operations":[{"op":"replace","value":{"active":false,"displayName":"A"}}]}`)); err != nil || p.Active == nil || *p.Active || p.DisplayName == nil {
		t.Errorf("%+v %v", p, err)
	}
}
