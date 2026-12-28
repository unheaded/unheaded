// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package scim

import (
	"encoding/json"
	"errors"
	"strings"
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

// encoding/json takes U+017F for an s and U+212A for a k, so either spells a
// second member of the same name.
func TestSweep_ANameInOtherLetters(t *testing.T) {
	if _, err := ParseUser([]byte(`{"schemas":["` + SchemaUser + `"],"externalId":"x","userName":"jo","uſerName":"other"}`)); !errors.Is(err, ErrInvalidSyntax) {
		t.Errorf("userName twice: %v", err)
	}
	if _, err := ParseUser([]byte(`{"schemas":["` + SchemaUser + `"],"externalId":"x","userName":"jo","paſſword":"p"}`)); !errors.Is(err, ErrMutability) {
		t.Errorf("a password: %v", err)
	}
}

// userJSON is a good User with one member put in, or another value for one.
func userJSON(t *testing.T, name string, value any) []byte {
	t.Helper()
	u := map[string]any{"schemas": []string{SchemaUser}, "externalId": "x", "userName": "jo"}
	if name != "" {
		u[name] = value
	}
	b, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mails(n, size int) []Email {
	es := make([]Email, n)
	for i := range es {
		es[i].Value = strings.Repeat("e", size)
	}
	return es
}

func TestSweep_WhatAUserMaySay(t *testing.T) {
	for name, ok := range map[string][]byte{
		"as it is":          userJSON(t, "", nil),
		"a name of 255":     userJSON(t, "displayName", strings.Repeat("n", 255)),
		"twenty addresses":  userJSON(t, "emails", mails(20, 5)),
		"an address of 320": userJSON(t, "emails", mails(1, 320)),
	} {
		if _, err := ParseUser(ok); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, tc := range []struct {
		name string
		body []byte
		want error
	}{
		{"password", userJSON(t, "password", "p"), ErrMutability},
		{"roles", userJSON(t, "Roles", []string{"admin"}), ErrMutability},
		{"entitlements", userJSON(t, "entitlements", []string{"x"}), ErrMutability},
		{"a certificate", userJSON(t, "x509Certificates", []string{"x"}), ErrMutability},
		{"another schema", userJSON(t, "schemas", []string{SchemaGroup}), ErrInvalidValue},
		{"an empty externalId", userJSON(t, "externalId", ""), ErrInvalidValue},
		{"an externalId of 256", userJSON(t, "externalId", strings.Repeat("x", 256)), ErrInvalidValue},
		{"a name of 256", userJSON(t, "displayName", strings.Repeat("n", 256)), ErrInvalidValue},
		{"21 addresses", userJSON(t, "emails", mails(21, 5)), ErrInvalidValue},
		{"an address of 321", userJSON(t, "emails", mails(1, 321)), ErrInvalidValue},
		{"two objects", append(userJSON(t, "", nil), "{}"...), ErrInvalidSyntax},
	} {
		if _, err := ParseUser(tc.body); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if m := (User{Emails: mails(2, 3)}).PrimaryEmail(); m != "eee" {
		t.Errorf("no primary address: %q, want the first", m)
	}
}

func patchJSON(t *testing.T, ops ...map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"schemas": []string{SchemaPatchOp}, "Operations": ops})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A refusal says why in the words of RFC 7644: "it cannot change" and "that
// is no value" are not one thing to the provider that reads it.
func TestSweep_WhatAPatchIsRefusedFor(t *testing.T) {
	op := func(op, path string, v any) map[string]any { return map[string]any{"op": op, "path": path, "value": v} }
	for _, tc := range []struct {
		name string
		op   map[string]any
		want error
	}{
		{"remove with a value", op("remove", "active", false), ErrMutability},
		{"an externalId", op("replace", "externalId", "o"), ErrMutability},
		{"an empty userName", op("replace", "userName", ""), ErrInvalidValue},
		{"21 addresses", op("replace", "emails", mails(21, 5)), ErrInvalidValue},
		{"an address of 321", op("replace", "emails", mails(1, 321)), ErrInvalidValue},
		{"roles", op("add", "roles", []string{"admin"}), ErrInvalidPath},
	} {
		if p, err := ParseUserPatch(patchJSON(t, tc.op)); !errors.Is(err, tc.want) {
			t.Errorf("%s: %+v %v, want %v", tc.name, p, err, tc.want)
		}
	}
	id := func(s string) []Member { return []Member{{Value: s}} }
	for _, tc := range []struct {
		name string
		op   map[string]any
		want error
	}{
		{"every member removed", map[string]any{"op": "remove", "path": "members"}, ErrMutability},
		{"members replaced in an object", op("replace", "", map[string]any{"members": id("1")}), ErrMutability},
		{"an id of no digits", op("remove", `members[value eq "x"]`, nil), ErrInvalidPath},
		{"a member of 20 digits", op("add", "members", id(strings.Repeat("1", 20))), ErrInvalidValue},
		{"a member with no id", op("add", "members", id("")), ErrInvalidValue},
	} {
		if p, err := ParseGroupPatch(patchJSON(t, tc.op)); !errors.Is(err, tc.want) {
			t.Errorf("%s: %+v %v, want %v", tc.name, p, err, tc.want)
		}
	}
	// A provider that sends one operation a member stays under the members'
	// bound, not the hundred operations a user has.
	many := make([]map[string]any, 101)
	for i := range many {
		many[i] = op("add", "members", id("1"))
	}
	if p, err := ParseGroupPatch(patchJSON(t, many...)); err != nil || len(p.Add) != 101 {
		t.Errorf("101 operations: %d members, %v", len(p.Add), err)
	}
	if p, err := ParseGroupPatch(patchJSON(t, op("replace", "externalId", "g"), op("replace", "id", "h"))); err != nil || strings.Join(p.Named, ",") != "g,h" {
		t.Errorf("the group named by path: %v, %v", p.Named, err)
	}
}

func TestSweep_GroupCreate(t *testing.T) {
	const head = `{"schemas":["` + SchemaGroup + `"],`
	c, err := ParseGroupCreate([]byte(head + `"externalId":"g","displayName":"G","members":[{"value":"7"},{"value":"8"}]}`))
	if err != nil || c.ExternalID != "g" || strings.Join(c.Members, ",") != "7,8" {
		t.Errorf("%+v %v", c, err)
	}
	for name, body := range map[string]string{
		"another schema":         `{"schemas":["` + SchemaUser + `"],"externalId":"g"}`,
		"an externalId of 256":   head + `"externalId":"` + strings.Repeat("g", 256) + `"}`,
		"a member that is no id": head + `"externalId":"g","members":[{"value":"admin"}]}`,
		"members that are none":  head + `"externalId":"g","members":"7"}`,
	} {
		if c, err := ParseGroupCreate([]byte(body)); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("%s: %+v %v", name, c, err)
		}
	}
}

// What stands behind the closing quote, a control character and text that is
// not UTF-8 never reach the store.
func TestSweep_FilterText(t *testing.T) {
	for _, in := range []string{"userName eq \"a\tb\"", "userName eq \"a\x00\"", "userName eq \"a\x7f\"", "userName eq \"a\xff\"", `userName eq "a"b"`} {
		if f, err := ParseFilter(in); !errors.Is(err, ErrInvalidFilter) {
			t.Errorf("%q: %+v %v", in, f, err)
		}
	}
}

func TestSweep_MembersAreBounded(t *testing.T) {
	list := func(n int) []byte {
		return []byte("[" + strings.TrimSuffix(strings.Repeat(`{"value":"1"},`, n), ",") + "]")
	}
	if ids, err := membersValue(list(maxMembers)); err != nil || len(ids) != maxMembers {
		t.Errorf("%d members: %d, %v", maxMembers, len(ids), err)
	}
	if _, err := membersValue(list(maxMembers + 1)); !errors.Is(err, ErrInvalidValue) {
		t.Errorf("one too many: %v", err)
	}
}
