// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chain

import (
	"bytes"
	"cmp"
	"crypto/sha512"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"unheaded/pkg/audit"
)

// What an event says may come from a model, so no content of it may keep it
// out of the table. RowOf makes a row PostgreSQL takes of any event, before it
// is hashed, and the same row of the same event. What had to be written
// otherwise shows in the row:
//
//   - in a text, a byte the database refuses (NUL, or one that is no UTF-8)
//     becomes \x and its two hex digits. A text that already holds such a
//     sequence has its backslash written \x5c, so the two are told apart and
//     each \xNN reads back as one byte.
//   - a column's text past its length ends in \x5c(cut: N bytes, sha384 ...).
//   - in details, a value JSON or the table cannot hold becomes an object with
//     the key "unstorable" that says what it was, with its size and hash where
//     it was too much. A key of the event's own that is "unstorable" is written
//     \x75nstorable.
//   - a value a column's CHECK refuses is replaced by one it takes, and what
//     was given is in details.unstorable, by the column's name.

const (
	maxColumn    = 1024   // bytes of a column: two are indexed, and a btree entry holds 2704
	maxSignature = 16_384 // bytes
	maxKey       = 512    // bytes of a key in details
	maxString    = 8192   // bytes of a string in details
	maxDepth     = 32     // of details
	maxValues    = 5000   // under one key of details
	maxKeys      = 500    // of details itself
	noteKey      = "unstorable"
)

// DefaultMaxDetails is how many bytes of JSON a row's details may be.
const DefaultMaxDetails = 64 << 10

// Escape writes every byte PostgreSQL's text refuses as \xNN, so that it is
// seen and can be read back.
func Escape(s string) string {
	if utf8.ValidString(s) && !strings.Contains(s, "\x00") && !strings.Contains(s, `\x`) {
		return s
	}
	const digits = "0123456789abcdef"
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if c := s[i]; c == 0 || r == utf8.RuneError && n == 1 || c == '\\' && isEscape(s[i:]) {
			b.WriteString(`\x`)
			b.WriteByte(digits[c>>4])
			b.WriteByte(digits[c&15])
		} else {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// isEscape reports whether s begins as an escape is written.
func isEscape(s string) bool {
	hexDigit := func(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' }
	return len(s) >= 4 && s[0] == '\\' && s[1] == 'x' && hexDigit(s[2]) && hexDigit(s[3])
}

// Text is s escaped, in at most limit bytes (300 or more). What is cut ends in a
// form no escaped text has, with the size and the hash of the whole.
func Text(s string, limit int) string {
	if len(s) <= limit {
		if e := Escape(s); len(e) <= limit {
			return e
		}
	}
	tail := fmt.Sprintf(`\x5c(cut: %d bytes, sha384 %s)`, len(s), sha(s))
	return begin(s, limit-len(tail)) + tail
}

// begin is the beginning of s, escaped, in at most limit bytes, with no rune
// and no escape cut in two.
func begin(s string, limit int) string {
	e := Escape(s[:min(len(s), limit+utf8.UTFMax)])
	if len(e) <= limit {
		return e
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(e[cut]) {
		cut--
	}
	for back := 1; back < 4 && back <= cut; back++ {
		if isEscape(e[cut-back:]) {
			cut -= back
			break
		}
	}
	return e[:cut]
}

func sha(s string) string {
	h := sha512.Sum384([]byte(s))
	return hex.EncodeToString(h[:])
}

// RowOf is the event as a row with no place in the chain yet. It never fails.
// An event with no time the table can hold has none here: who gives the row its
// place puts the time of that in. maxDetails is DefaultMaxDetails when 0.
func RowOf(event *audit.AuditEvent, maxDetails int) *Row {
	if maxDetails <= 0 {
		maxDetails = DefaultMaxDetails
	}
	notes := map[string]any{}
	oneOf := func(column, given, instead string, taken ...string) string {
		if slices.Contains(taken, given) {
			return given
		}
		notes[column] = Text(given, maxColumn)
		return instead
	}
	r := &Row{
		ID: Text(event.ID, maxColumn/2), Signature: Text(event.Signature, maxSignature),
		Type:     oneOf("event_type", string(event.Type), "system", "authentication", "authorization", "configuration", "data_access", "system"),
		Severity: oneOf("severity", string(event.Severity), "warning", "info", "warning", "error", "critical"),
		Outcome:  oneOf("outcome", string(event.Outcome), "failure", "success", "failure", "pending"),
		Action:   Text(event.Action, maxColumn),
	}
	if r.Action == "" {
		r.Action = "unknown"
		notes["action"] = ""
	}
	if at := event.Timestamp.UTC(); at.IsZero() || at.Year() < 1 || at.Year() > 9999 {
		notes["occurred_at"] = at.Format(time.RFC3339Nano)
	} else {
		us := at.UnixMicro()
		r.OccurredAt = &us
	}
	if a := event.Actor; a != nil {
		r.ActorID, r.ActorType, r.ActorName = optional(a.ID), optional(a.Type), optional(a.Name)
	}
	if o := event.Resource; o != nil {
		r.ResourceID, r.ResourceType = optional(o.ID), optional(o.Type)
	}
	if s := event.Source; s != nil {
		r.SourceIP, r.SourceService, r.RequestID = optional(s.IP), optional(s.Service), optional(s.RequestID)
	}
	r.Details = detailsText(event.Details, notes, maxDetails)
	return r
}

// optional is NULL for "".
func optional(s string) *string {
	if s == "" {
		return nil
	}
	s = Text(s, maxColumn)
	return &s
}

// withV1 gives the row its version 1 hash, over the details as a reader of the
// stored row decodes them.
func (r *Row) withV1() *Row {
	details, err := goJSON(r.Details, false)
	if err != nil {
		details = r.Details // not reached: detailsText wrote it
	}
	var at time.Time
	if r.OccurredAt != nil {
		at = time.UnixMicro(*r.OccurredAt)
	}
	r.Hash = audit.HashV1(r.ID, at, audit.EventType(r.Type), r.Action, audit.Outcome(r.Outcome), r.PreviousHash, details)
	return r
}

// Place puts the row after another: its place, that one's hash, when the Well
// took it, and both of its own hashes.
func (r *Row) Place(seq int64, previousHash string, recordedAt int64) error {
	version := int64(Version2)
	r.Version, r.Seq, r.PreviousHash, r.RecordedAt = &version, &seq, previousHash, &recordedAt
	if r.OccurredAt == nil {
		r.OccurredAt = &recordedAt
	}
	hash, err := r.withV1().ComputeV2()
	r.ChainHash = &hash
	return err
}

// Again gives the row an id that says there is a row of its own id already. Its
// place makes the new one single, and no event's id can be written so.
func (r *Row) Again() error {
	r.ID += fmt.Sprintf(`\x5c(again, row %d)`, *r.Seq)
	return r.Place(*r.Seq, r.PreviousHash, *r.RecordedAt)
}

// detailsText is the details as JSON the table takes, with the notes on the
// row's columns.
func detailsText(m map[string]any, notes map[string]any, limit int) string {
	if len(m) <= maxKeys {
		out := make(map[string]any, len(m)+1)
		size := make(map[string]int, len(m))
		total := len(encode(notes)) + len(noteKey) + 6
		for k, v := range m {
			b := budget(maxValues)
			s, ok := b.storable(v, 1)
			if !ok || len(encode(s)) > limit {
				s = tooLarge(v)
			}
			k = keyText(k)
			out[k], size[k] = s, len(encode(s))
			total += len(encode(k)) + size[k] + 2
		}
		// The largest go first, so that what is small stays whatever else is
		// there; by name where two are equal, so that one event has one row.
		order := make([]string, 0, len(out))
		for k := range out {
			order = append(order, k)
		}
		slices.SortFunc(order, func(a, b string) int { return cmp.Or(cmp.Compare(size[b], size[a]), strings.Compare(a, b)) })
		for _, k := range order {
			if total <= limit || size[k] <= 256 {
				break
			}
			text := encode(out[k])
			out[k] = note("too large", "bytes", len(text), "sha384", sha(text))
			total += len(encode(out[k])) - size[k]
		}
		if total <= limit {
			if len(notes) > 0 {
				out[noteKey] = notes // no key of the event's own is written so (keyText)
			}
			return encode(out)
		}
	}
	notes["details"] = tooLarge(m)
	return encode(map[string]any{noteKey: notes})
}

// note says in the place of a value what it was.
func note(what string, more ...any) map[string]any {
	n := map[string]any{noteKey: what}
	for i := 0; i+1 < len(more); i += 2 {
		n[fmt.Sprint(more[i])] = more[i+1]
	}
	return n
}

// tooLarge is the note on a value with too much in it, or too deep.
func tooLarge(v any) map[string]any {
	text, err := marshal(v)
	if err != nil {
		return note("too large", "error", begin(err.Error(), 256))
	}
	return note("too large", "bytes", len(text), "sha384", sha(text))
}

// marshal is json.Marshal for a value whose own method may panic.
func marshal(v any) (text string, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	b, err := json.Marshal(v)
	return string(b), err
}

// encode writes what storable gave, which JSON always holds.
func encode(v any) string {
	text, err := marshal(v)
	if err != nil {
		return strconv.Quote("unstorable: " + Escape(err.Error())) // not reached
	}
	return text
}

func keyText(k string) string {
	if k == noteKey {
		return `\x75` + noteKey[1:]
	}
	return Text(k, maxKey)
}

func stringValue(s string) any {
	if len(s) <= maxString {
		if e := Escape(s); len(e) <= maxString {
			return e
		}
	}
	return note("too long", "bytes", len(s), "sha384", sha(s), "start", begin(s, 256))
}

var numberRE = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

// numberValue is a number of at most 64 characters between 1e-20 and 1e20, or
// its text. The database writes a number out in full, so a short one with a
// large exponent would be a long row (078 refuses one past 1e41, and a megabyte in all), and one no
// float64 holds would keep the row from whoever reads it into a map.
func numberValue(n json.Number) any {
	if len(n) <= 64 && numberRE.MatchString(n.String()) {
		if c, err := canonicalNumber(n.String()); err == nil {
			digits, e, _ := strings.Cut(strings.TrimPrefix(c, "-"), "e")
			if c == "0" {
				return 0 // the database has no -0, and version 1 tells it from 0
			}
			if exp, _ := strconv.Atoi(e); exp+len(digits) > -20 && exp+len(digits) <= 20 {
				return n
			}
		}
	}
	return note("number", "value", stringValue(n.String()))
}

// budget is how many more values one key of details may hold.
type budget int

// storable is v as JSON and the table hold it; false when it is too deep or has
// too many values.
func (b *budget) storable(v any, depth int) (any, bool) {
	if *b--; *b < 0 || depth > maxDepth {
		return nil, false
	}
	switch v := v.(type) {
	case nil:
		return nil, true
	case json.Number:
		return numberValue(v), true
	case json.RawMessage:
		// As it was written: a decoder keeps one of two equal keys and changes
		// what is no UTF-8.
		return note("raw JSON", "value", stringValue(string(v))), true
	case json.Marshaler, encoding.TextMarshaler:
		return b.viaJSON(v, depth)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String:
		return stringValue(rv.String()), true
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v, true
	case reflect.Float32, reflect.Float64:
		if f := rv.Float(); math.IsNaN(f) || math.IsInf(f, 0) {
			return note("number", "value", strconv.FormatFloat(f, 'g', -1, 64)), true
		}
		text, err := marshal(v)
		if err != nil {
			return note("number", "error", begin(err.Error(), 256)), true
		}
		return numberValue(json.Number(text)), true
	case reflect.Pointer:
		if rv.IsNil() {
			return nil, true
		}
		return b.storable(rv.Elem().Interface(), depth+1)
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return b.viaJSON(v, depth)
		}
		if rv.IsNil() {
			return nil, true
		}
		out := make(map[string]any, min(rv.Len(), int(*b)+1))
		for it := rv.MapRange(); it.Next(); {
			e, ok := b.storable(it.Value().Interface(), depth+1)
			if !ok {
				return nil, false
			}
			out[keyText(it.Key().String())] = e
		}
		return out, true
	case reflect.Slice, reflect.Array:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			return b.viaJSON(v, depth) // base64
		}
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return nil, true
		}
		out := make([]any, 0, min(rv.Len(), int(*b)+1))
		for i := range rv.Len() {
			e, ok := b.storable(rv.Index(i).Interface(), depth+1)
			if !ok {
				return nil, false
			}
			out = append(out, e)
		}
		return out, true
	}
	return b.viaJSON(v, depth)
}

// viaJSON is for a type that says itself what it is in JSON. A byte in it that
// is no UTF-8 is U+FFFD there, as encoding/json writes it.
func (b *budget) viaJSON(v any, depth int) (any, bool) {
	text, err := marshal(v)
	if err != nil {
		return note(fmt.Sprintf("value of type %T", v), "error", begin(err.Error(), 256)), true
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.UseNumber()
	var plain any
	if err := dec.Decode(&plain); err != nil {
		return note(fmt.Sprintf("value of type %T", v), "error", begin(err.Error(), 256)), true
	}
	return b.storable(plain, depth+1)
}
