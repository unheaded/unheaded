// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chain

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/audit"
)

func ptr[T any](v T) *T { return &v }

func sampleRow() Row {
	return Row{
		ID: "ev-1", OccurredAt: ptr(int64(1_766_000_000_123_456)), Type: "authorization", Severity: "info",
		Action: "tool_call", Outcome: "success",
		ActorID: ptr("claude-api/m"), ActorType: ptr("model"), ActorName: ptr("M"),
		ResourceID: ptr("read_file"), ResourceType: ptr("tool"),
		SourceIP: ptr("192.0.2.7"), SourceService: ptr("zhen-claude"), RequestID: ptr("conv"),
		Details:      `{"decision": "allowed", "input_bytes": 40}`,
		PreviousHash: strings.Repeat("a", 96), Hash: strings.Repeat("b", 64), Signature: "",
		RecordedAt: ptr(int64(1_766_000_000_123_999)), Version: ptr(int64(2)), Seq: ptr(int64(7)),
	}
}

func mustHash(t *testing.T, r Row) string {
	t.Helper()
	h, err := r.ComputeV2()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Every field of a row but the hash itself changes the hash. The loop goes by
// the struct, so a column added later and left out of the hash fails here.
func TestComputeV2_CoversEveryField(t *testing.T) {
	base := mustHash(t, sampleRow())
	if len(base) != 96 {
		t.Fatalf("hash %q is not a hex SHA-384", base)
	}
	rt := reflect.TypeFor[Row]()
	for i := range rt.NumField() {
		name := rt.Field(i).Name
		if name == "ChainHash" || name == "Unreadable" {
			continue
		}
		for _, null := range []bool{false, true} {
			r := sampleRow()
			f := reflect.ValueOf(&r).Elem().Field(i)
			switch {
			case name == "Details":
				if null {
					continue
				}
				r.Details = `{"decision": "allowed", "input_bytes": 41}`
			case f.Kind() == reflect.String:
				if null {
					continue
				}
				f.SetString(f.String() + "x")
			case f.Type() == reflect.TypeFor[*string]():
				if null {
					f.SetZero()
				} else {
					f.Set(reflect.ValueOf(ptr(f.Elem().String() + "x")))
				}
			case f.Type() == reflect.TypeFor[*int64]():
				if null {
					f.SetZero()
				} else {
					f.Set(reflect.ValueOf(ptr(f.Elem().Int() + 1)))
				}
			default:
				t.Fatalf("field %s has a type this test does not know", name)
			}
			if mustHash(t, r) == base {
				t.Errorf("%s (to null: %v) can change without the hash changing", name, null)
			}
		}
	}
}

// No two rows give one input: text that moves from one field to the next, a
// NULL against an empty string, and separators inside a value.
func TestComputeV2_NoAmbiguity(t *testing.T) {
	seen := map[string]string{}
	add := func(name string, change func(*Row)) {
		r := sampleRow()
		change(&r)
		h := mustHash(t, r)
		if other, dup := seen[h]; dup {
			t.Errorf("%q and %q have one hash", name, other)
		}
		seen[h] = name
	}
	add("base", func(*Row) {})
	add("action|outcome", func(r *Row) { r.Action, r.Outcome = "a|b", "c" })
	add("action|outcome moved", func(r *Row) { r.Action, r.Outcome = "a", "b|c" })
	add("joined", func(r *Row) { r.Action, r.Outcome = "ab", "c" })
	add("joined moved", func(r *Row) { r.Action, r.Outcome = "a", "bc" })
	add("a field's name in a value", func(r *Row) { r.Action, r.Outcome = "x"+"outcome\x01y", "z" })
	add("the same, one field on", func(r *Row) { r.Action, r.Outcome = "x", "y"+"outcome\x01z" })
	add("actor name null", func(r *Row) { r.ActorName = nil })
	add("actor name empty", func(r *Row) { r.ActorName = ptr("") })
	add("actor id and type swapped", func(r *Row) { r.ActorID, r.ActorType = r.ActorType, r.ActorID })
	add("name as resource", func(r *Row) { r.ActorName, r.ResourceID = r.ResourceID, r.ActorName })
}

// The JSON in the hash is what it means, not how it is written: the database
// gives back other key order, spacing and number forms than were sent.
func TestCanonicalJSON(t *testing.T) {
	same := [][]string{
		{`{"b":1,"aa":2}`, `{"aa": 2, "b": 1}`},
		{`{"n":1.50}`, `{"n":1.5}`, `{"n":15e-1}`, `{"n":0.15E+1}`},
		{`{"n":1e21}`, `{"n":1000000000000000000000}`},
		{`{"n":-0}`, `{"n":0}`, `{"n":0.00}`, `{"n":0e5}`},
		{`{"s":"\u003ca\u003e"}`, `{"s":"<a>"}`},
		{"{\"s\":\"\\ufffd\"}", "{\"s\":\"\xef\xbf\xbd\"}"},
		{`{}`, ` { } `},
		{`[1,"2",null,true,false,{"x":[]}]`, `[1, "2", null, true, false, {"x": []}]`},
	}
	for _, group := range same {
		want, err := canonicalJSON(group[0])
		if err != nil {
			t.Fatalf("%s: %v", group[0], err)
		}
		for _, s := range group[1:] {
			got, err := canonicalJSON(s)
			if err != nil {
				t.Fatalf("%s: %v", s, err)
			}
			if string(got) != string(want) {
				t.Errorf("%s and %s differ", group[0], s)
			}
		}
	}
	seen := map[string]string{}
	for _, s := range []string{`{}`, `[]`, `null`, `""`, `"null"`, `0`, `"0"`, `1`, `-1`, `10`, `0.1`, `true`, `false`, `"true"`,
		`["a","b"]`, `["ab"]`, `["b","a"]`, `[["a"],"b"]`, `[["a","b"]]`, `{"a":"b"}`, `{"b":"a"}`, `{"a":{"b":1}}`, `{"a":1,"b":1}`,
		`"\ud83d\ude00"`, `"\\ud800"`, `9007199254740992`, `9007199254740993`, `{"a":[1,2]}`, `{"a":[12]}`} {
		got, err := canonicalJSON(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		if other, dup := seen[string(got)]; dup {
			t.Errorf("%s and %s have one form", s, other)
		}
		seen[string(got)] = s
	}
	for _, bad := range []string{``, `{`, `{} {}`, `{"a":1e99999999999}`, `nope`, `{"a":1,"a":2}`, `{"x":{"a":1,"b":2,"a":1}}`, `"\ud800"`, `"\udc00"`, `"\ud800\u0041"`, `"\udc00\udc00"`, "\"\xff\"", strings.Repeat("[", 2000) + strings.Repeat("]", 2000)} {
		if _, err := canonicalJSON(bad); err == nil {
			t.Errorf("%q was taken as JSON", bad)
		}
	}
}

// Version 1 is what ComputeHash gives, from the row as the database holds it.
func TestValidV1(t *testing.T) {
	at := time.Date(2026, 11, 3, 4, 5, 6, 789000, time.UTC)
	for name, details := range map[string]map[string]any{
		"none": nil, "empty": {},
		"plain":           {"n": 1, "s": "<x>", "f": 1.5},
		"past 2^53":       {"n": int64(math.MaxInt64)},
		"a float past it": {"n": 1e21},
		"not UTF-8":       {"s": "a\xffb"},
		"U+FFFD":          {"s": "a\ufffdb"},
	} {
		ev := &audit.AuditEvent{ID: "x", Timestamp: at, Type: audit.EventTypeSystem, Action: "a", Outcome: audit.OutcomeSuccess, Details: details}
		sent, err := json.Marshal(details)
		if err != nil {
			t.Fatal(err)
		}
		// What jsonb gives back: numbers written out, escapes undone, a space
		// after each colon and comma.
		stored := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\ufffd`, "\ufffd", "1e+21", "1000000000000000000000", ":", ": ").Replace(string(sent))
		if details == nil {
			stored = "{}"
		}
		r := Row{ID: "x", OccurredAt: ptr(at.UnixMicro()), Type: "system", Action: "a", Outcome: "success", Details: stored, Hash: ev.ComputeHash()}
		if !r.ValidV1() {
			t.Errorf("%s: a row written under version 1 is not valid when read back (%s)", name, stored)
		}
		r.Action = "b"
		if r.ValidV1() {
			t.Errorf("%s: a changed action was not seen", name)
		}
	}
	// encoding/json has written a byte that is no UTF-8 as the escape and, in
	// other releases, as the character; the database keeps the character.
	for _, written := range []string{`{"s":"a\ufffdb"}`, "{\"s\":\"a\ufffdb\"}"} {
		r := Row{ID: "x", OccurredAt: ptr(at.UnixMicro()), Details: "{\"s\": \"a\ufffdb\"}", Hash: audit.HashV1("x", at, "", "", "", "", written)}
		if !r.ValidV1() {
			t.Errorf("a row hashed over %s is not valid", written)
		}
	}
	r := Row{ID: "x", Type: "system", Details: "{}"}
	r.Hash = (&audit.AuditEvent{ID: "x", Type: "system"}).ComputeHash()
	if r.ValidV1() {
		t.Error("a row whose time is no time (infinity) is valid")
	}
}

// The form of the input is what every stored row was hashed over: it never
// changes for version 2. Each field is its name and value with their lengths.
func TestComputeV2_Golden(t *testing.T) {
	const want = "4d7273586f38627def8a703d85ee674bd6466235073c807e460fea1b1ec31364b61b1a5f48df631b031cd8b46f25c9af"
	if got := mustHash(t, sampleRow()); got != want {
		t.Errorf("%s, want %s", got, want)
	}
	r := sampleRow()
	r.Unreadable = "why"
	if _, err := r.ComputeV2(); err == nil {
		t.Error("a row that could not be read was hashed")
	}
}
