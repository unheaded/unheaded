// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package scim

import (
	"errors"
	"strings"
	"testing"
)

func userPatch(op string) (UserPatch, error) {
	return ParseUserPatch([]byte(`{"schemas":["` + SchemaPatchOp + `"],"Operations":[` + op + `]}`))
}

// What Microsoft Entra sends when a person's address changes.
func TestParseUserPatch_EntraWorkEmail(t *testing.T) {
	for _, op := range []string{
		`{"op":"Replace","path":"emails[type eq \"work\"].value","value":"jo@acme.example"}`,
		`{"op":"Add","path":"Emails[type EQ \"work\"].Value","value":"jo@acme.example"}`,
		`{"op":"replace","value":{"emails[type eq \"work\"].value":"jo@acme.example"}}`,
	} {
		p, err := userPatch(op + `,{"op":"replace","path":"active","value":"False"}`)
		if err != nil || p.Email == nil || *p.Email != "jo@acme.example" || p.Active == nil || *p.Active {
			t.Errorf("%s: %+v, %v", op, p, err)
		}
	}
}

func TestParseUserPatch_OtherBracketsRefused(t *testing.T) {
	for op, want := range map[string]error{
		`{"op":"replace","path":"emails[type eq \"home\"].value","value":"x"}`:                                       ErrInvalidPath,
		`{"op":"replace","path":"emails[type eq \"work\"]","value":"x"}`:                                             ErrInvalidPath,
		`{"op":"replace","path":"emails[type eq \"work\"].display","value":"x"}`:                                     ErrInvalidPath,
		`{"op":"replace","path":"emails[primary eq true].value","value":"x"}`:                                        ErrInvalidPath,
		`{"op":"replace","path":" emails[type eq \"work\"].value","value":"x"}`:                                      ErrInvalidPath,
		`{"op":"replace","path":"phoneNumbers[type eq \"work\"].value","value":"x"}`:                                 ErrInvalidPath,
		`{"op":"remove","path":"emails[type eq \"work\"].value"}`:                                                    ErrMutability,
		`{"op":"replace","path":"emails[type eq \"work\"].value","value":["x"]}`:                                     ErrInvalidValue,
		`{"op":"replace","path":"emails[type eq \"work\"].value","value":"` + strings.Repeat("a", maxEmail+1) + `"}`: ErrInvalidValue,
		`{"op":"replace","value":{"emails":[{"value":"a"}],"emails[type eq \"work\"].value":"b"}}`:                   ErrInvalidSyntax,
	} {
		if p, err := userPatch(op); !errors.Is(err, want) {
			t.Errorf("%.80s: %+v, %v", op, p, err)
		}
	}
}
