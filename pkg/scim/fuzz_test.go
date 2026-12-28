// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package scim

import (
	"encoding/json"
	"strings"
	"testing"
)

// S-FEDERATE Step 120: no input panics a parser, and what is accepted is
// within the grammar's bounds.

func FuzzFilter(f *testing.F) {
	for _, s := range []string{`userName eq "x"`, `externalId eq "a\"b"`, `userName eq "x" and userName eq "y"`, `userName eq "`, ``} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := ParseFilter(s)
		if err != nil {
			return
		}
		if (got.Attr != AttrUserName && got.Attr != AttrExternalID) || len(got.Value) > maxValue {
			t.Fatalf("%q -> %+v", s, got)
		}
		if strings.ContainsAny(got.Value, "\x00\n\r\t") {
			t.Fatalf("%q -> a control character in %q", s, got.Value)
		}
	})
}

func FuzzPatch(f *testing.F) {
	f.Add([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`))
	f.Add([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"members[value eq \"14\"]"}]}`))
	f.Add([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"active":"False","displayName":"x"}}]}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if p, err := ParseUserPatch(raw); err == nil {
			if p.DisplayName != nil && len(*p.DisplayName) > maxField || p.UserName != nil && (len(*p.UserName) > maxField || *p.UserName == "") {
				t.Fatalf("%q -> %+v", raw, p)
			}
		}
		if p, err := ParseGroupPatch(raw); err == nil {
			ids := append(append([]string{}, p.Add...), p.Remove...)
			if p.Replace != nil {
				ids = append(ids, *p.Replace...)
			}
			for _, id := range ids {
				if !validID(id) {
					t.Fatalf("%q -> member %q", raw, id)
				}
			}
		}
	})
}

// Of all paths with a bracket, one is taken, in any ASCII case.
func FuzzPatchPath(f *testing.F) {
	for _, s := range []string{`emails[type eq "work"].value`, `EMAILS[Type EQ "Work"].Value`, `emails[type eq "home"].value`, `emails[type eq "work"]`,
		`emails[type eq "work" or type eq "home"].value`, `emails[type eq "wor\u212a"].value`, "emails[type eq \"wor\u212a\"].value", `emails`, `active[value eq true]`, `[`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, path string) {
		op, err := json.Marshal(map[string]any{"schemas": []string{SchemaPatchOp}, "Operations": []any{map[string]any{"op": "replace", "path": path, "value": "jo@acme.example"}}})
		if err != nil {
			return
		}
		p, err := ParseUserPatch(op)
		if err != nil || !strings.ContainsAny(path, "[]") {
			return
		}
		if ascii := strings.Map(func(r rune) rune {
			if r >= 'A' && r <= 'Z' {
				return r + 'a' - 'A'
			}
			return r
		}, path); ascii != `emails[type eq "work"].value` {
			t.Fatalf("%q was taken: %+v", path, p)
		}
		if p.Email == nil || *p.Email != "jo@acme.example" || p.Active != nil || p.UserName != nil || p.DisplayName != nil {
			t.Fatalf("%q -> %+v", path, p)
		}
	})
}

func FuzzUserJSON(f *testing.F) {
	f.Add([]byte(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"x","userName":"y","emails":[{"value":"a@b"}]}`))
	f.Add([]byte(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"x","userName":"y","password":"p"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		u, err := ParseUser(raw)
		if err != nil {
			return
		}
		if u.ExternalID == "" || u.UserName == "" || len(u.UserName) > maxField || len(u.ExternalID) > maxField || len(u.PrimaryEmail()) > maxEmail {
			t.Fatalf("%q -> %+v", raw, u)
		}
	})
}

func FuzzGroupCreate(f *testing.F) {
	f.Add([]byte(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"externalId":"g","displayName":"G","members":[{"value":"14"}]}`))
	f.Add([]byte(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"externalId":"g","members":null}`))
	f.Add([]byte(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:Group"],"externalId":"g","externalId":"h"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		g, err := ParseGroupCreate(raw)
		if err != nil {
			return
		}
		if len(g.ExternalID) > maxField || len(g.Members) > maxMembers {
			t.Fatalf("%q -> %+v", raw, g)
		}
		for _, id := range g.Members {
			if !validID(id) {
				t.Fatalf("%q -> member %q", raw, id)
			}
		}
	})
}
