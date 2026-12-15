// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package scim

import (
	"errors"
	"strings"
	"testing"
)

// S-FEDERATE Steps 118-120: the filter's small grammar, the types, PATCH.

func TestFilterAccepted(t *testing.T) {
	for in, want := range map[string]Filter{
		`userName eq "jo@acme.example"`:    {Attr: AttrUserName, Value: "jo@acme.example"},
		`USERNAME EQ "x"`:                  {Attr: AttrUserName, Value: "x"},
		`externalId eq "00u1"`:             {Attr: AttrExternalID, Value: "00u1"},
		`externalid Eq "a \"quoted\" one"`: {Attr: AttrExternalID, Value: `a "quoted" one`},
		`userName eq "back\\slash"`:        {Attr: AttrUserName, Value: `back\slash`},
		`userName eq "x' OR '1'='1"`:       {Attr: AttrUserName, Value: `x' OR '1'='1`},
		`userName eq ""`:                   {Attr: AttrUserName, Value: ""},
	} {
		got, err := ParseFilter(in)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v", in, got, err)
		}
	}
}

func TestFilterRefused(t *testing.T) {
	for _, in := range []string{
		`userName ne "x"`, `userName co "x"`, `userName sw "x"`, `userName pr`, `userName gt "x"`,
		`userName eq "x" and externalId eq "y"`, `userName eq "x" or userName eq "y"`, `not (userName eq "x")`,
		`(userName eq "x")`, `emails eq "x"`, `name.familyName eq "x"`, `emails[type eq "work"].value eq "x"`,
		`userName eq "x`, `userName eq x`, `userName  eq "x"`, `userName eq  "x"`, ` userName eq "x"`, `userName eq "x" `,
		`userName eq "` + strings.Repeat("a", 257) + `"`, `userName eq "a\nb"`, "userName eq \"\\u0041\"", `userName eq "a\tb"`,
		`userName eq "a\x00b"`, ``, `userName`, `userName eq`, `userName eq "x"y`, `urn:ietf:params:scim:schemas:core:2.0:User:userName eq "x"`,
	} {
		if _, err := ParseFilter(in); !errors.Is(err, ErrInvalidFilter) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestPatchUser(t *testing.T) {
	for name, body := range map[string]string{
		"path form":  `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":false}]}`,
		"value form": `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"Replace","value":{"active":false}}]}`,
		"string":     `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":"False"}]}`,
	} {
		p, err := ParseUserPatch([]byte(body))
		if err != nil || p.Active == nil || *p.Active {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	p, err := ParseUserPatch([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[
		{"op":"replace","path":"displayName","value":"Jo D."},
		{"op":"add","path":"emails","value":[{"value":"jo@acme.example","primary":true}]},
		{"op":"replace","path":"userName","value":"jo.d@acme.example"}]}`))
	if err != nil || *p.DisplayName != "Jo D." || *p.Email != "jo@acme.example" || *p.UserName != "jo.d@acme.example" || p.Active != nil {
		t.Fatalf("%+v %v", p, err)
	}
	for name, body := range map[string]string{
		"no schema":      `{"Operations":[{"op":"replace","path":"active","value":false}]}`,
		"remove active":  `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"active"}]}`,
		"an id":          `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"id","value":"7"}]}`,
		"externalId":     `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"externalId","value":"other"}]}`,
		"roles":          `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"roles","value":[{"value":"admin"}]}]}`,
		"unknown op":     `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"move","path":"active","value":false}]}`,
		"active number":  `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"active","value":0}]}`,
		"no operations":  `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[]}`,
		"101 operations": `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` + strings.Repeat(`{"op":"replace","path":"active","value":true},`, 100) + `{"op":"replace","path":"active","value":true}]}`,
		"value roles":    `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"roles":["admin"]}}]}`,
		"long name":      `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"displayName","value":"` + strings.Repeat("n", 256) + `"}]}`,
		"not json":       `{`,
	} {
		if _, err := ParseUserPatch([]byte(body)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestPatchGroup(t *testing.T) {
	p, err := ParseGroupPatch([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[
		{"op":"add","path":"members","value":[{"value":"12"},{"value":"13"}]},
		{"op":"remove","path":"members[value eq \"14\"]"},
		{"op":"remove","path":"members","value":[{"value":"15"}]}]}`))
	if err != nil || strings.Join(p.Add, ",") != "12,13" || strings.Join(p.Remove, ",") != "14,15" || p.Replace != nil {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = ParseGroupPatch([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"members","value":[{"value":"1"}]}]}`))
	if err != nil || p.Replace == nil || strings.Join(*p.Replace, ",") != "1" {
		t.Fatalf("replace: %+v %v", p, err)
	}
	// Without a path: the group's attributes as an object.
	p, err = ParseGroupPatch([]byte(`{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"schemas":["x"],"externalId":"g","displayName":"G"}},{"op":"add","value":{"id":"g","members":[{"value":"2"}]}},{"op":"replace","path":"displayName","value":"H"}]}`))
	if err != nil || strings.Join(p.Named, ",") != "g,g" || p.Replace != nil || strings.Join(p.Add, ",") != "2" {
		t.Fatalf("without a path: %+v %v", p, err)
	}
	for name, body := range map[string]string{
		"an object with roles":                `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"roles":["admin"]}}]}`,
		"an object with a key twice":          `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"externalId":"g","externalId":"h"}}]}`,
		"remove without a path":               `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","value":{"members":[{"value":"1"}]}}]}`,
		"no value":                            `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace"}]}`,
		"1001 operations":                     `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` + strings.Repeat(`{"op":"add","path":"members","value":[{"value":"1"}]},`, 1000) + `{"op":"add","path":"members","value":[{"value":"1"}]}]}`,
		"1001 members in a replace":           `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","path":"members","value":[` + strings.Repeat(`{"value":"1"},`, 999) + `{"value":"1"}]},{"op":"add","path":"members","value":[{"value":"1"}]}]}`,
		"remove displayName":                  `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"displayName"}]}`,
		"members in a replace without a path": `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"replace","value":{"members":[]}}]}`,
		"a bad member":                        `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[{"value":"x y"}]}]}`,
		"a bad filter":                        `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"remove","path":"members[display eq \"x\"]"}]}`,
		"1001 members":                        `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":[` + strings.Repeat(`{"value":"1"},`, 1000) + `{"value":"1"}]}]}`,
		"no value list":                       `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[{"op":"add","path":"members","value":"12"}]}`,
	} {
		if _, err := ParseGroupPatch([]byte(body)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestUserJSON(t *testing.T) {
	u, err := ParseUser([]byte(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"00u1","userName":"jo@acme.example",
		"displayName":"Jo","active":true,"emails":[{"value":"other@acme.example"},{"value":"jo@acme.example","primary":true}],
		"name":{"givenName":"Jo"},"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User":{"department":"x"}}`))
	if err != nil || u.ExternalID != "00u1" || u.UserName != "jo@acme.example" || u.PrimaryEmail() != "jo@acme.example" || u.Active == nil || !*u.Active {
		t.Fatalf("%+v %v", u, err)
	}
	for name, body := range map[string]string{
		"no schema":     `{"externalId":"x","userName":"y"}`,
		"no externalId": `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"y"}`,
		"no userName":   `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"x"}`,
		"long userName": `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"x","userName":"` + strings.Repeat("u", 256) + `"}`,
		"a password":    `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"x","userName":"y","password":"p"}`,
		"roles":         `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"x","userName":"y","roles":[{"value":"admin"}]}`,
		"dup key":       `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"externalId":"x","externalId":"z","userName":"y"}`,
		"not json":      `[`,
	} {
		if _, err := ParseUser([]byte(body)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
