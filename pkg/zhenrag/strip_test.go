// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenrag

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const mark = "[tool_call payload stripped]"

// raft/tests/test_zhen_rag_strip.py, and what the Python lets through.
func TestStripToolCallJSON(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"at the end, prose kept": {`Sure, running it now. {"tool_call": {"name": "file_write", "args": {}}}`, "Sure, running it now. " + mark},
		"in the middle":          {`before {"tool_call": {"name": "x"}} after`, "before " + mark + " after"},
		"one level deep":         {`{"tool_call": {"name": "runbook_execute", "args": {"path": "a.yaml"}}}`, mark},
		"deeper":                 {`ok {"tool_call": {"name": "file_write", "args": {"path": "x", "meta": {"a": {"b": 1}}}}} done`, "ok " + mark + " done"},
		"braces in a string":     {`{"tool_call": {"name": "file_write", "args": {"content": "func f() { return } }}"}}} tail`, mark + " tail"},
		"an escaped quote":       {`{"tool_call": {"args": {"c": "a \" } \\"}}} tail`, mark + " tail"},
		"two":                    {`{"tool_call": {"name": "a"}} and {"tool_call": {"name": "b", "args": {"x": {"y": 2}}}}`, mark + " and " + mark},
		"white space inside":     {"x {\n  \"tool_call\" :\n  {\"name\": \"a\"}\n} y", "x " + mark + " y"},
		"never closed":           {`text {"tool_call": {"name": "file_write", "args": {"path": "x"`, "text " + mark},
		"never closed, a string": {`text {"tool_call": {"name": "file`, "text " + mark},

		"a brace":         {"a { b", "a { b"},
		"other JSON":      {`{"name": "not a tool call"}`, `{"name": "not a tool call"}`},
		"code":            {"if x { y }", "if x { y }"},
		"nothing":         {"", ""},
		"the words alone": {`the "tool_call" key, tool_call: x`, `the "tool_call" key, tool_call: x`},

		// The model's own shape has a thought first. The Python keeps it.
		"after another key":           {`a {"thought": "do } it", "tool_call": {"name": "x"}} b`, "a " + mark + " b"},
		"after another key, unclosed": {`a {"thought": "it", "tool_call": {"name": "x"`, "a " + mark},
		"inside another object":       {`{"a": [1, {"tool_call": {"name": "x"}}, 2]}`, `{"a": [1, ` + mark + `, 2]}`},
		"after a closed object":       {`{"a": {"b": 1}, "tool_call": {"name": "x"}} c`, mark + " c"},
		"with no object round it":     {`"tool_call": {"name": "x"} c`, mark + " c"},
		"with no value":               {`"tool_call": then`, mark + " then"},
		"after a brace of prose":      {`if x { y. "tool_call": {"name": "x"} c`, "if x { y. " + mark + " c"},
		"in capitals":                 {`{"Tool_Call": {"name": "x"}} c`, mark + " c"},
		// encoding/json reads each of these as the same key.
		"an escaped character":  {`a {"thought":"x","tool\u005fcall": {"name": "x"}} b`, "a " + mark + " b"},
		"escapes and capitals":  {`{"\u0054oo\u006C\u005FC\u0041l\u006c": {}} c`, mark + " c"},
		"every character":       {`{"\u0074\u006f\u006f\u006c\u005f\u0063\u0061\u006c\u006c":{}} c`, mark + " c"},
		"an escape of its own":  {`{"tool\\u005fcall": {}}`, `{"tool\\u005fcall": {}}`},
		"another key's escapes": {`{"tool\u002dcall": {}}`, `{"tool\u002dcall": {}}`},
		// The object is not the brace inside the string.
		"a quote and a brace before": {`{"a":"x \" { y","tool_call":{}} t`, mark + " t"},
		"wider white space":          {"{\u00a0\"tool_call\"\u2003:{}} c", mark + " c"},
	} {
		if got := StripToolCallJSON(c.in); got != c.want {
			t.Errorf("%s: %q\n got %q\nwant %q", name, c.in, got, c.want)
		}
	}
}

// TestStripIsLinear: an answer may be 1 MiB of anything.
func TestStripIsLinear(t *testing.T) {
	began := time.Now()
	for _, unit := range []string{`{`, `{"`, `"`, `\"`, `{"a":`, `{"tool_call":`, `"tool_call":`, `}"tool_call":`, `{"a":1}`, `{"a":"tool_call":`, `{"tool\u005fcall":`, `"\u0074`} {
		StripToolCallJSON(strings.Repeat(unit, (1<<20)/len(unit)))
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("took %s", took)
	}
}

func FuzzStripToolCallJSON(f *testing.F) {
	for _, s := range []string{
		`a {"tool_call": {"name": "x", "args": {"y": "}\""}}} b`, `{"thought":"t","tool_call":{`, `"tool_call"  :`, "{ \"tool_call\"\n:", `{"tool_call":{"tool_call":1}}`,
		`"tool_call"{"tool_call":1}:`, `{"a":"\"","tool\u005Fcall":{}}`, `{"tool\u005fc{"tool_call":1}all":1}`, "{\xff\"tool_call\":", `{"tool{"tool_call":1}_call":`,
	} {
		f.Add(s)
	}
	held := regexp.MustCompile(`(?i)"tool_call"\s*:`)
	f.Fuzz(func(t *testing.T, s string) {
		out := StripToolCallJSON(s)
		if held.MatchString(out) {
			t.Fatalf("%q still holds a tool call: %q", s, out)
		}
		if out != s && !toolCallKey.MatchString(s) {
			t.Fatalf("%q holds none and was changed: %q", s, out)
		}
		// As zhen-agentd reads a model's answer.
		if from, to := strings.Index(out, "{"), strings.LastIndex(out, "}"); from >= 0 && from < to {
			var read struct {
				Call json.RawMessage `json:"tool_call"`
			}
			if json.Unmarshal([]byte(out[from:to+1]), &read) == nil && read.Call != nil {
				t.Fatalf("%q still reads as a tool call: %q", s, out)
			}
		}
		if utf8.ValidString(s) && !utf8.ValidString(out) {
			t.Fatalf("%q was cut inside a character: %q", s, out)
		}
		if again := StripToolCallJSON(out); again != out {
			t.Fatalf("%q is not done after once: %q, %q", s, out, again)
		}
	})
}
