// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chain

import (
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"unheaded/pkg/audit"
)

var escapeRE = regexp.MustCompile(`\\x[0-9a-f]{2}`)

// undo reads an escaped text back.
func undo(s string) string {
	return escapeRE.ReplaceAllStringFunc(s, func(e string) string {
		b, err := hex.DecodeString(e[2:])
		if err != nil {
			panic(err)
		}
		return string(b)
	})
}

// holdsNUL reports a \u0000 in a JSON text, which jsonb refuses.
func holdsNUL(text string) bool {
	return strings.Contains(strings.ReplaceAll(text, `\\`, ""), `\u0000`)
}

func fit(s string) bool { return utf8.ValidString(s) && !strings.Contains(s, "\x00") }

func TestEscape(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"plain é 😀 \t\n\x7f":     "plain é 😀 \t\n\x7f",
		`C:\dir\file \n \X00`:    `C:\dir\file \n \X00`,
		"a\x00b":                 `a\x00b`,
		"a\xffb":                 `a\xffb`,
		"\xed\xa0\x80":           `\xed\xa0\x80`, // half a surrogate pair
		"caf\xc3":                `caf\xc3`,
		`a\x00b`:                 `a\x5cx00b`, // the text, not the byte
		`a\xAB \x0 \x0g`:         `a\xAB \x0 \x0g`,
		"\\\x00":                 `\\x00`,
		"\\x0\x00":               `\x0\x00`,
		`\x5cx00`:                `\x5cx5cx00`,
		"\ufffd, not a bad byte": "\ufffd, not a bad byte",
	} {
		got := Escape(in)
		if got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
		if undo(got) != in {
			t.Errorf("%q: read back as %q", in, undo(got))
		}
	}
}

func TestText_Cut(t *testing.T) {
	long := strings.Repeat("é", 5000)
	got := Text(long, 1024)
	if len(got) > 1024 || len(got) < 1000 || !fit(got) || !strings.HasPrefix(got, "ééé") || !strings.Contains(got, `\x5c(cut: 10000 bytes, sha384 `) {
		t.Errorf("%d bytes: %q", len(got), got)
	}
	if Text(long[:len(long)-2]+"è", 1024) == got || Text(long, 1024) != got {
		t.Error("the cut text does not tell what was cut")
	}
	// No text can look like a cut one, and the cut never halves an escape.
	if strings.Contains(Text(got, 4096), `\x5c(cut`) && undo(Text(got, 4096)) != got {
		t.Error("a text that looks cut was taken for one")
	}
	for n := range 8 {
		s := Text(strings.Repeat("a", n)+strings.Repeat("\x00", 3000), 1024)
		body, _, ok := strings.Cut(s, `\x5c(cut`)
		if !ok || undo(body) != strings.Repeat("a", n)+strings.Repeat("\x00", (len(body)-n)/4) {
			t.Errorf("%d: cut in the middle of an escape: %q", n, body[len(body)-8:])
		}
	}
	if s := Text(strings.Repeat("a", 1024), 1024); len(s) != 1024 || strings.Contains(s, "cut") {
		t.Errorf("a text that fits was cut: %q", s)
	}
}

type panics struct{}

func (panics) MarshalJSON() ([]byte, error) { panic("no") }

type refuses struct{}

func (refuses) MarshalJSON() ([]byte, error) { return nil, errors.New("will not\x00") }

type mode string

// nest is 0 in n arrays.
func nest(n int) any {
	v := any(0)
	for range n {
		v = []any{v}
	}
	return v
}

func detailsOf(t *testing.T, m map[string]any) (string, map[string]any) {
	t.Helper()
	r := RowOf(&audit.AuditEvent{ID: "x", Timestamp: time.Unix(1, 0), Type: audit.EventTypeSystem, Severity: audit.SeverityInfo, Action: "a", Outcome: audit.OutcomeSuccess, Details: m}, 0)
	if !fit(r.Details) || holdsNUL(r.Details) {
		t.Fatalf("not storable: %.200q", r.Details)
	}
	if len(r.Details) > DefaultMaxDetails {
		t.Fatalf("%d bytes of details", len(r.Details))
	}
	if _, err := r.ComputeV2(); err != nil {
		t.Fatal(err)
	}
	if !r.withV1().ValidV1() {
		t.Errorf("version 1 does not hold for %.200s", r.Details)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(r.Details), &got); err != nil {
		t.Fatal(err)
	}
	read := &audit.AuditEvent{ID: r.ID, Timestamp: time.UnixMicro(*r.OccurredAt), Type: "system", Action: "a", Outcome: "success", Details: got, Hash: r.Hash}
	if !read.VerifyHash() {
		t.Errorf("an event read back does not give its version 1 hash: %.200s", r.Details)
	}
	return r.Details, got
}

func TestRowOf_Details(t *testing.T) {
	cycle := map[string]any{}
	cycle["a"], cycle["b"] = cycle, cycle
	deep := any("bottom")
	for range 5000 {
		deep = []any{deep}
	}
	wide := make([]any, 200_000)
	for name, c := range map[string]struct {
		v    any
		want string // the value's JSON; "" checks only the kind of note
		note string
	}{
		"nothing":         {map[string]any{}, `{}`, ""},
		"markup":          {"<a>&", `"\u003ca\u003e\u0026"`, ""},
		"plain":           {map[string]any{"a": 1, "b": []any{"x", nil, true, 1.5}}, `{"a":1,"b":["x",null,true,1.5]}`, ""},
		"NUL":             {"a\x00b", `"a\\x00b"`, ""},
		"bad byte in key": {map[string]any{"k\xff": 1, "k\ufffd": 2, "k\xfe": 3}, `{"k\\xfe":3,"k\\xff":1,"k` + "\ufffd" + `":2}`, ""},
		"NaN":             {math.NaN(), `{"unstorable":"number","value":"NaN"}`, ""},
		"infinity":        {math.Inf(-1), `{"unstorable":"number","value":"-Inf"}`, ""},
		"a map like it":   {map[string]any{"unstorable": "number", "value": "NaN"}, `{"\\x75nstorable":"number","value":"NaN"}`, ""},
		"minus zero":      {[]any{math.Copysign(0, -1), json.Number("-0.0e-0")}, `[0,0]`, ""},
		"huge number":     {json.Number("1e999999"), `{"unstorable":"number","value":"1e999999"}`, ""},
		"past numeric":    {[]any{json.Number("1e39"), json.Number("1e40"), json.Number("1E-400"), 1e300, json.Number("1E-401"), json.Number("1e99999999999999999999")}, `[1e39,{"unstorable":"number","value":"1e40"},{"unstorable":"number","value":"1E-400"},{"unstorable":"number","value":"1e+300"},{"unstorable":"number","value":"1E-401"},{"unstorable":"number","value":"1e99999999999999999999"}]`, ""},
		"no number":       {json.Number("0x1"), `{"unstorable":"number","value":"0x1"}`, ""},
		"exact number":    {json.Number("9007199254740993"), `9007199254740993`, ""},
		"raw JSON":        {json.RawMessage(`{"a":1,"a":2}`), `{"unstorable":"raw JSON","value":"{\"a\":1,\"a\":2}"}`, ""},
		"named type":      {map[mode][]mode{"k": {"a\x00"}}, `{"k":["a\\x00"]}`, ""},
		"a time":          {time.Unix(0, 0).UTC(), `"1970-01-01T00:00:00Z"`, ""},
		"a struct":        {struct{ A string }{"a\x00"}, `{"A":"a\\x00"}`, ""},
		"nil pointer":     {(*int)(nil), `null`, ""},
		"a function":      {func() {}, "", "value of type func()"},
		"complex":         {complex(1, 2), "", "value of type complex128"},
		"it panics":       {panics{}, "", "value of type chain.panics"},
		"it refuses":      {refuses{}, "", "value of type chain.refuses"},
		"a cycle":         {cycle, "", ""},
		"deep":            {deep, "", ""},
		"33 deep":         {nest(33), "", "too large"},
		"31 deep":         {nest(31), strings.Repeat("[", 31) + "0" + strings.Repeat("]", 31), ""},
		"5001 values":     {make([]int, 5001), "", "too large"},
		"4999 values":     {make([]int, 4999), "[" + strings.TrimSuffix(strings.Repeat("0,", 4999), ",") + "]", ""},
		"wide":            {wide, "", "too large"},
		"long":            {strings.Repeat("x\x00", 1<<20), "", "too long"},
		"many keys": {func() any {
			m := map[string]any{}
			for i := range 100_000 {
				m[strings.Repeat("k", i%50)+string(rune('a'+i%26))+time.Duration(i).String()] = i
			}
			return m
		}(), "", "too large"},
	} {
		t.Run(name, func(t *testing.T) {
			text, got := detailsOf(t, map[string]any{"v": c.v, "decision": "refused"})
			if again, _ := detailsOf(t, map[string]any{"decision": "refused", "v": c.v}); again != text {
				t.Error("the same details gave another row")
			}
			if got["decision"] != "refused" {
				t.Errorf("a value beside it was lost: %.300s", text)
			}
			if c.want != "" {
				if want := `{"decision":"refused","v":` + c.want + `}`; text != want {
					t.Errorf("%s\nwant %s", text, want)
				}
				return
			}
			if c.note == "" {
				return
			}
			note, _ := got["v"].(map[string]any)
			if note["unstorable"] != c.note {
				t.Errorf("%.300s, want the note %q", text, c.note)
			}
			if strings.HasPrefix(c.note, "too") {
				if n, _ := note["bytes"].(float64); n < 60 || len(note["sha384"].(string)) != 96 {
					t.Errorf("no size and hash: %.300s", text)
				}
			}
		})
	}
	// Many values that each fit: the largest go first, the small ones stay.
	m := map[string]any{"decision": "allowed"}
	for i := range 40 {
		m["k"+string(rune('A'+i))] = strings.Repeat("y", 4000)
	}
	text, got := detailsOf(t, m)
	if got["decision"] != "allowed" || len(got) != 41 {
		t.Errorf("%d keys", len(got))
	}
	for range 5 {
		if again, _ := detailsOf(t, m); again != text {
			t.Fatal("which of two equal values goes is left to chance")
		}
	}
	// More keys than a row can hold.
	m = map[string]any{}
	for i := range 501 {
		m[time.Duration(i).String()] = i
	}
	text, got = detailsOf(t, m)
	note, _ := got["unstorable"].(map[string]any)
	if note == nil || note["details"].(map[string]any)["sha384"] == nil || len(got) != 1 {
		t.Errorf("%.300s", text)
	}
}

// What the table's CHECKs refuse is kept beside a value they take.
func TestRowOf_Columns(t *testing.T) {
	huge := strings.Repeat("\x00", 1<<20)
	ev := &audit.AuditEvent{ID: huge, Type: "auth.login", Severity: "warn\x00", Action: "", Outcome: "denied",
		Actor: &audit.Actor{ID: huge, Type: huge, Name: huge}, Resource: &audit.Resource{ID: huge, Type: huge},
		Source: &audit.Source{IP: huge, Service: huge, RequestID: huge}, Signature: huge, Details: map[string]any{"unstorable": "mine"}}
	r := RowOf(ev, 0)
	if r.Type != "system" || r.Severity != "warning" || r.Action != "unknown" || r.Outcome != "failure" || r.OccurredAt != nil {
		t.Errorf("%+v", r)
	}
	if want := `{"\\x75nstorable":"mine","unstorable":{"action":"","event_type":"auth.login","occurred_at":"0001-01-01T00:00:00Z","outcome":"denied","severity":"warn\\x00"}}`; r.Details != want {
		t.Errorf("%s\nwant %s", r.Details, want)
	}
	for name, s := range map[string]string{"id": r.ID, "actor_id": *r.ActorID, "actor_type": *r.ActorType, "actor_name": *r.ActorName, "resource_id": *r.ResourceID,
		"resource_type": *r.ResourceType, "source_ip": *r.SourceIP, "source_service": *r.SourceService, "request_id": *r.RequestID, "signature": r.Signature} {
		if !fit(s) || len(s) > 20_000 || name != "signature" && len(s) > 1024 || !strings.Contains(s, "cut: 1048576 bytes") {
			t.Errorf("%s: %d bytes", name, len(s))
		}
	}
	for _, at := range []time.Time{time.Date(10_000, 1, 1, 0, 0, 0, 0, time.UTC), time.Unix(math.MaxInt64/2, 0), time.Unix(-1<<60, 0)} {
		r := RowOf(&audit.AuditEvent{ID: "x", Timestamp: at}, 0)
		if r.OccurredAt != nil || !strings.Contains(r.Details, "occurred_at") {
			t.Errorf("%v: %v %s", at, r.OccurredAt, r.Details)
		}
	}
	at := time.Date(2026, 12, 26, 1, 2, 3, 123456789, time.FixedZone("x", 3600))
	if r := RowOf(&audit.AuditEvent{ID: "x", Timestamp: at, Type: "system", Severity: "info", Action: "a", Outcome: "success"}, 0); *r.OccurredAt != at.UnixMicro() || r.Details != "{}" {
		t.Errorf("%d %s", *r.OccurredAt, r.Details)
	}
}

// fuzzEvent makes an event of anything.
func fuzzEvent(id, typ, action, actor, key, value string, number float64, at int64, shape byte) *audit.AuditEvent {
	var v any = value
	switch shape % 8 {
	case 1:
		v = number
	case 2:
		v = map[string]any{value: number, "unstorable": key}
	case 3:
		v = []any{value, []string{key}, nil}
	case 4:
		v = json.Number(value)
	case 5:
		v = json.RawMessage(value)
	case 6:
		for range int(at&0xff) + 1 {
			v = map[string]any{key: v}
		}
	case 7:
		v = strings.Repeat(value, min(int(at&0xffff), 1<<20/(len(value)+1)))
	}
	return &audit.AuditEvent{ID: id, Timestamp: time.Unix(at, int64(shape)), Type: audit.EventType(typ), Severity: audit.Severity(key), Action: action,
		Outcome: audit.Outcome(value), Actor: &audit.Actor{ID: actor, Type: key, Name: value}, Resource: &audit.Resource{ID: value, Type: typ},
		Source: &audit.Source{IP: key, Service: actor, RequestID: value}, Signature: value, Details: map[string]any{key: v, "decision": actor}}
}

func addSeeds(f *testing.F) {
	f.Add("ev-1", "system", "act", "alice", "k", "v", 1.5, int64(1_766_000_000), byte(0))
	f.Add("", "", "", "", "", "", math.NaN(), int64(0), byte(1))
	f.Add("a\x00", "auth\xff.login", "\x00", `\x00`, "unstorable", "\xed\xa0\x80", math.Inf(1), int64(math.MaxInt64), byte(2))
	f.Add("ev-1", "system", "act", "bob", "k\x00", "-0.0e-0", math.Copysign(0, -1), int64(math.MinInt64), byte(4))
	f.Add("x", "system", "act", "bob", "k", `{"a":"\u0000","a":"\ud800"}`, 5e-324, int64(1), byte(5))
	f.Add("x", "system", "act", "bob", "k", `1e999999999999999999999`, math.MaxFloat64, int64(1), byte(4))
	f.Add("x", "system", "act", "bob", "k", "deep", 1.0, int64(255), byte(6))
	f.Add("x", "system", "act", "bob", "k", "ten thousand years before", 1.0, int64(-377_705_116_800), byte(0))
	noise, sum := "", sha512.Sum512(nil) // no index makes it smaller
	for range 60 {
		noise, sum = noise+hex.EncodeToString(sum[:]), sha512.Sum512(sum[:])
	}
	f.Add(noise, "system", noise, noise, "k", noise, 1.0, int64(1), byte(0))
	f.Add(strings.Repeat("i", 5000), "system", "act", strings.Repeat("\xff", 5000), "k", "long\x00\\x00", 1.0, int64(65535), byte(7))
}

// FuzzRowOf: whatever an event holds, its row is one the table can take, and
// one event has one row.
func FuzzRowOf(f *testing.F) {
	addSeeds(f)
	f.Fuzz(func(t *testing.T, id, typ, action, actor, key, value string, number float64, at int64, shape byte) {
		r := RowOf(fuzzEvent(id, typ, action, actor, key, value, number, at, shape), 0)
		texts := []string{r.ID, r.Type, r.Severity, r.Action, r.Outcome, r.Details, r.Signature}
		for _, p := range []*string{r.ActorID, r.ActorType, r.ActorName, r.ResourceID, r.ResourceType, r.SourceIP, r.SourceService, r.RequestID} {
			texts = append(texts, text(p))
			if len(text(p)) > maxColumn {
				t.Errorf("%d bytes in a column", len(text(p)))
			}
		}
		for _, s := range texts {
			if !fit(s) {
				t.Errorf("PostgreSQL refuses %q", s)
			}
		}
		if holdsNUL(r.Details) || !json.Valid([]byte(r.Details)) || len(r.Details) > DefaultMaxDetails {
			t.Errorf("details %d bytes: %.200q", len(r.Details), r.Details)
		}
		if r.Action == "" || len(r.ID) > maxColumn {
			t.Errorf("action %q, id of %d bytes", r.Action, len(r.ID))
		}
		first, err := r.ComputeV2()
		if err != nil {
			t.Fatal(err)
		}
		again := RowOf(fuzzEvent(id, typ, action, actor, key, value, number, at, shape), 0)
		if second, _ := again.ComputeV2(); second != first {
			t.Error("one event, two rows")
		}
		if s := Escape(value); !fit(s) || undo(s) != value {
			t.Errorf("%q escaped as %q", value, s)
		}
	})
}
