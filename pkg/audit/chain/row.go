// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package chain is the hash chain of the Well's audit_events: the hash of a
// row (version 2; version 1 is audit.AuditEvent.ComputeHash) and the check of
// the whole chain. It knows no database: it reads rows through Source, from the
// Well (pkg/audit/storage) or from the events alone (Events), so whoever holds
// a copy of the stream can judge it.
// wiki/Zhen-Audit.md says what the chain proves and what it does not.
package chain

import (
	"bytes"
	"cmp"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"unheaded/pkg/audit"
)

// Hash versions, as audit_events.hash_version holds them. NULL is Version1:
// the column came with version 2 (db/migrations/078).
const (
	Version1 = 1
	Version2 = 2
)

// Row is one row of audit_events as the database holds it. A pointer is a
// column that may be NULL. The times are microseconds since 1970, what
// PostgreSQL keeps; nil is a time that is none (infinity).
//
// Its JSON is the row as a reader far from the database needs it: with the
// place (gapless from 1), the predecessor's hash and its own, every field the
// hash covers is there, and a NULL is told from an empty string.
type Row struct {
	ID            string  `json:"id"`
	OccurredAt    *int64  `json:"occurred_at_us"`
	Type          string  `json:"event_type"`
	Severity      string  `json:"severity"`
	Action        string  `json:"action"`
	Outcome       string  `json:"outcome"`
	ActorID       *string `json:"actor_id"`
	ActorType     *string `json:"actor_type"`
	ActorName     *string `json:"actor_name"`
	ResourceID    *string `json:"resource_id"`
	ResourceType  *string `json:"resource_type"`
	SourceIP      *string `json:"source_ip"`
	SourceService *string `json:"source_service"`
	RequestID     *string `json:"request_id"`
	Details       string  `json:"details"` // JSON text
	PreviousHash  string  `json:"previous_hash"`
	Hash          string  `json:"hash"` // version 1, SHA-256
	Signature     string  `json:"signature"`
	RecordedAt    *int64  `json:"recorded_at_us"`
	Version       *int64  `json:"hash_version"`
	Seq           *int64  `json:"chain_seq"`
	ChainHash     *string `json:"chain_hash"` // version 2, SHA-384

	// Unreadable says why whoever gives the row could not give all of it, with a
	// hash of what it is (pkg/audit/storage), or why it is not one row (Events).
	// The check names such a row and goes on.
	Unreadable string `json:"unreadable,omitempty"`
}

// identity is one string for all the row holds: its hash, or that of its fields
// where it cannot be hashed as a row.
func (r *Row) identity() string {
	if contents, err := r.ComputeV2(); err == nil {
		return contents
	}
	b, err := json.Marshal(r)
	if err != nil {
		return "unreadable: " + err.Error() // not reached: texts and numbers
	}
	return "unreadable: " + sha(string(b))
}

// ComputeV2 is the version 2 hash: SHA-384 (ADR-159) over every column but the
// hash itself, the version and the predecessor's hash with them. Each field is
// its name, whether it is there, and its value, the name and the value with
// their lengths before them, so no two rows give one input.
func (r *Row) ComputeV2() (string, error) {
	if r.Unreadable != "" {
		return "", errors.New(r.Unreadable)
	}
	details, err := canonicalJSON(r.Details)
	if err != nil {
		return "", fmt.Errorf("details: %w", err)
	}
	h := sha512.New384()
	field := func(name string, value *string) {
		writeText(h, name)
		if value == nil {
			_, _ = h.Write([]byte{0})
			return
		}
		_, _ = h.Write([]byte{1})
		writeText(h, *value)
	}
	number := func(name string, value *int64) {
		if value == nil {
			field(name, nil)
			return
		}
		s := strconv.FormatInt(*value, 10)
		field(name, &s)
	}
	form, detail := "unheaded.audit_events", string(details)
	field("form", &form)
	number("hash_version", r.Version)
	number("chain_seq", r.Seq)
	field("previous_hash", &r.PreviousHash)
	field("id", &r.ID)
	number("occurred_at", r.OccurredAt)
	number("recorded_at", r.RecordedAt)
	field("event_type", &r.Type)
	field("severity", &r.Severity)
	field("action", &r.Action)
	field("outcome", &r.Outcome)
	field("actor_id", r.ActorID)
	field("actor_type", r.ActorType)
	field("actor_name", r.ActorName)
	field("resource_id", r.ResourceID)
	field("resource_type", r.ResourceType)
	field("source_ip", r.SourceIP)
	field("source_service", r.SourceService)
	field("request_id", r.RequestID)
	field("details", &detail)
	field("hash", &r.Hash)
	field("signature", &r.Signature)
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeText(w io.Writer, s string) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(s)))
	_, _ = w.Write(n[:])
	_, _ = io.WriteString(w, s)
}

// ValidV1 reports whether the row's version 1 hash is the hash of its
// contents. That hash was taken over the JSON as Go wrote it, and the
// database gives the same JSON back in another form: a number may have been an
// integer past 2^53 or a float, and U+FFFD may have been a byte that was no
// UTF-8. Each form the row may have been written from is tried.
func (r *Row) ValidV1() bool {
	if r.OccurredAt == nil {
		return false
	}
	at := time.UnixMicro(*r.OccurredAt)
	for _, exact := range []bool{false, true} {
		details, err := goJSON(r.Details, exact)
		if err != nil {
			return false
		}
		for _, d := range []string{
			details,
			strings.ReplaceAll(details, "\ufffd", `\ufffd`),
			strings.ReplaceAll(details, `\ufffd`, "\ufffd"),
		} {
			if r.Hash == audit.HashV1(r.ID, at, audit.EventType(r.Type), r.Action, audit.Outcome(r.Outcome), r.PreviousHash, d) {
				return true
			}
		}
	}
	return false
}

// goJSON is the JSON text as encoding/json writes the map it decodes to, ""
// for an empty one, which is what version 1 hashed. exact keeps each number as
// it is written; without it a number goes through a float64.
func goJSON(text string, exact bool) (string, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	if exact {
		dec.UseNumber()
	}
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return "", err
	}
	if len(m) == 0 {
		return "", nil
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// canonicalJSON is one byte string for every way to write the same JSON
// value: keys sorted, numbers as their digits and exponent, every string and
// container with its length before it. A text that readers take for different
// values (strictJSON) has none.
func canonicalJSON(text string) ([]byte, error) {
	if err := strictJSON(text); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := writeJSON(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// maxNesting is past what a program of ours writes (maxDepth) and what the Well
// gives (pkg/audit/storage).
const maxNesting = 1000

// strictJSON refuses a text that is not one JSON value with one meaning: a key
// twice in an object, of which one reader takes the first and another the last;
// half a surrogate pair or a byte that is no UTF-8, which a decoder changes; and
// one nested too deep to be read safely.
func strictJSON(text string) error {
	if !utf8.ValidString(text) {
		return errors.New("a byte that is no UTF-8")
	}
	depth := 0
	inText := false
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case inText && c == '\\':
			n, err := escapeLen(text[i:])
			if err != nil {
				return err
			}
			i += n - 1
		case c == '"':
			inText = !inText
		case !inText && (c == '[' || c == '{'):
			if depth++; depth > maxNesting {
				return fmt.Errorf("nested deeper than %d", maxNesting)
			}
		case !inText && (c == ']' || c == '}'):
			depth--
		}
	}
	if !json.Valid([]byte(text)) {
		return errors.New("not one JSON value")
	}
	return oneOfEachKey(json.NewDecoder(strings.NewReader(text)))
}

// escapeLen is the length of the escape s begins with, both halves of a
// surrogate pair as one.
func escapeLen(s string) (int, error) {
	unit := func(s string) (uint64, bool) {
		if len(s) < 6 || s[0] != '\\' || s[1] != 'u' {
			return 0, false
		}
		n, err := strconv.ParseUint(s[2:6], 16, 16)
		return n, err == nil
	}
	first, ok := unit(s)
	switch {
	case !ok:
		return 2, nil // json.Valid judges it
	case first < 0xd800 || first > 0xdfff:
		return 6, nil
	}
	if second, ok := unit(s[6:]); ok && first < 0xdc00 && second >= 0xdc00 && second <= 0xdfff {
		return 12, nil
	}
	return 0, errors.New("half a surrogate pair")
}

// oneOfEachKey reads one valid value.
func oneOfEachKey(dec *json.Decoder) error {
	dec.UseNumber()
	token, err := dec.Token()
	if err != nil {
		return err
	}
	open, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if open == '{' {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			k, _ := key.(string)
			if seen[k] {
				return fmt.Errorf("the key %.64q twice in one object", k)
			}
			seen[k] = true
		}
		if err := oneOfEachKey(dec); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func writeJSON(b *bytes.Buffer, v any) error {
	switch v := v.(type) {
	case nil:
		b.WriteByte('n')
	case bool:
		if v {
			b.WriteByte('t')
		} else {
			b.WriteByte('f')
		}
	case json.Number:
		n, err := canonicalNumber(v.String())
		if err != nil {
			return err
		}
		b.WriteByte('#')
		writeText(b, n)
	case string:
		b.WriteByte('"')
		writeText(b, v)
	case []any:
		b.WriteByte('[')
		writeText(b, strconv.Itoa(len(v)))
		for _, e := range v {
			if err := writeJSON(b, e); err != nil {
				return err
			}
		}
	case map[string]any:
		b.WriteByte('{')
		writeText(b, strconv.Itoa(len(v)))
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, cmp.Compare[string])
		for _, k := range keys {
			writeText(b, k)
			if err := writeJSON(b, v[k]); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON type %T", v)
	}
	return nil
}

// canonicalNumber writes a JSON number as [-]digits, "e" and an exponent,
// with no zero at either end of the digits; every zero is "0".
func canonicalNumber(s string) (string, error) {
	mantissa, exp := s, 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		var err error
		if exp, err = strconv.Atoi(s[i+1:]); err != nil || exp > math.MaxInt32 || exp < math.MinInt32 {
			return "", fmt.Errorf("number %.32q: exponent out of range", s)
		}
		mantissa = s[:i]
	}
	sign := ""
	if rest, neg := strings.CutPrefix(mantissa, "-"); neg {
		sign, mantissa = "-", rest
	}
	whole, frac, _ := strings.Cut(mantissa, ".")
	exp -= len(frac)
	digits := strings.TrimLeft(whole+frac, "0")
	trimmed := strings.TrimRight(digits, "0")
	exp += len(digits) - len(trimmed)
	if trimmed == "" {
		return "0", nil
	}
	return sign + trimmed + "e" + strconv.Itoa(exp), nil
}
