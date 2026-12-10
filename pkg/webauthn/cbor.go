// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package webauthn

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

// A bounded CBOR reader (RFC 8949) for exactly what WebAuthn sends: the
// attestation object and the COSE key (ADR-157 section 1). It reads integers
// that fit an int64, byte and text strings, arrays, maps and the two
// booleans, in the shortest form only, and refuses everything else: floats,
// tags, null, undefined, other simple values, indefinite lengths, a length
// that is not the shortest form, a map key that is not an integer or a text
// string, a key twice in one map, nesting deeper than MaxDepth, more than
// MaxItems values, input over MaxInput bytes, a declared length past the
// input, and (Decode) bytes after the value. Nothing is allocated from a
// declared length before the input is known to hold it.

// Limits of one decode.
const (
	MaxInput = 4096 // bytes of input
	MaxDepth = 4    // containers nested in one another
	MaxItems = 256  // values in all, containers included
)

// Errors of Decode, each a refusal of one rule.
var (
	ErrTooLong      = errors.New("cbor: input over the size cap")
	ErrTruncated    = errors.New("cbor: input ends inside a value")
	ErrUnsupported  = errors.New("cbor: a float, tag, null, undefined, simple value or indefinite length")
	ErrMalformed    = errors.New("cbor: reserved additional information")
	ErrNotShortest  = errors.New("cbor: an argument not in its shortest form")
	ErrIntRange     = errors.New("cbor: an integer outside int64")
	ErrDuplicateKey = errors.New("cbor: a map key twice")
	ErrKeyType      = errors.New("cbor: a map key that is not an integer or a text string")
	ErrDepth        = errors.New("cbor: nested deeper than the cap")
	ErrTooMany      = errors.New("cbor: more values than the cap")
	ErrUTF8         = errors.New("cbor: a text string that is not UTF-8")
	ErrTrailing     = errors.New("cbor: bytes after the value")
)

// Kind is the type of a Value.
type Kind uint8

// The kinds a Value can be.
const (
	KindInt Kind = iota + 1
	KindBytes
	KindText
	KindArray
	KindMap
	KindBool
)

// Value is one decoded item. Only the field of its Kind is set. Bytes
// aliases the input.
type Value struct {
	Kind  Kind
	Int   int64
	Bytes []byte
	Text  string
	Array []Value
	Map   []Pair
	Bool  bool
}

// Pair is one map entry, in the order of the input.
type Pair struct{ Key, Val Value }

// Equal reports whether two values hold the same data.
func (v Value) Equal(o Value) bool {
	if v.Kind != o.Kind {
		return false
	}
	switch v.Kind {
	case KindInt:
		return v.Int == o.Int
	case KindBytes:
		return bytes.Equal(v.Bytes, o.Bytes)
	case KindText:
		return v.Text == o.Text
	case KindBool:
		return v.Bool == o.Bool
	case KindArray:
		if len(v.Array) != len(o.Array) {
			return false
		}
		for i := range v.Array {
			if !v.Array[i].Equal(o.Array[i]) {
				return false
			}
		}
		return true
	case KindMap:
		if len(v.Map) != len(o.Map) {
			return false
		}
		for i := range v.Map {
			if !v.Map[i].Key.Equal(o.Map[i].Key) || !v.Map[i].Val.Equal(o.Map[i].Val) {
				return false
			}
		}
		return true
	}
	return false
}

// Get returns a map's value under an integer key.
func (v Value) Get(key int64) (Value, bool) {
	for _, p := range v.Map {
		if p.Key.Kind == KindInt && p.Key.Int == key {
			return p.Val, true
		}
	}
	return Value{}, false
}

// GetText returns a map's value under a text key.
func (v Value) GetText(key string) (Value, bool) {
	for _, p := range v.Map {
		if p.Key.Kind == KindText && p.Key.Text == key {
			return p.Val, true
		}
	}
	return Value{}, false
}

// Decode reads exactly one value from b; anything after it is refused.
func Decode(b []byte) (Value, error) {
	v, rest, err := DecodeFirst(b)
	if err != nil {
		return Value{}, err
	}
	if len(rest) != 0 {
		return Value{}, ErrTrailing
	}
	return v, nil
}

// DecodeFirst reads one value from the start of b and returns what follows
// it (the authenticator data has extensions after the credential's key).
func DecodeFirst(b []byte) (Value, []byte, error) {
	if len(b) > MaxInput {
		return Value{}, nil, ErrTooLong
	}
	d := decoder{b: b}
	v, err := d.value(0)
	if err != nil {
		return Value{}, nil, err
	}
	return v, b[d.off:], nil
}

type decoder struct {
	b     []byte
	off   int
	items int
}

func (d *decoder) remaining() int { return len(d.b) - d.off }

// asLen turns a declared length or count into an int when it is at most
// limit (never more than MaxInput).
func asLen(arg uint64, limit int) (int, bool) {
	if arg > MaxInput {
		return 0, false
	}
	n := int(arg)
	return n, n <= limit
}

// head reads an initial byte and its argument, refusing a long form for a
// value a shorter one holds.
func (d *decoder) head() (major byte, ai byte, arg uint64, err error) {
	if d.off >= len(d.b) {
		return 0, 0, 0, ErrTruncated
	}
	ib := d.b[d.off]
	d.off++
	major, ai = ib>>5, ib&0x1f
	var n int
	switch {
	case ai < 24:
		return major, ai, uint64(ai), nil
	case ai == 24:
		n = 1
	case ai == 25:
		n = 2
	case ai == 26:
		n = 4
	case ai == 27:
		n = 8
	case ai == 31:
		return major, ai, 0, nil // indefinite length or break: the caller refuses
	default:
		return 0, 0, 0, ErrMalformed
	}
	if d.remaining() < n {
		return 0, 0, 0, ErrTruncated
	}
	p := d.b[d.off : d.off+n]
	d.off += n
	var floor uint64
	switch n {
	case 1:
		arg, floor = uint64(p[0]), 24
	case 2:
		arg, floor = uint64(binary.BigEndian.Uint16(p)), 0x100
	case 4:
		arg, floor = uint64(binary.BigEndian.Uint32(p)), 0x10000
	case 8:
		arg, floor = binary.BigEndian.Uint64(p), 0x100000000
	}
	// Major 7 with ai 24 is a simple value and 25-27 are floats: refused by
	// the caller before the shortest-form rule matters.
	if major != 7 && arg < floor {
		return 0, 0, 0, ErrNotShortest
	}
	return major, ai, arg, nil
}

func (d *decoder) count(n uint64) error {
	k, ok := asLen(n, MaxItems-d.items)
	if !ok {
		return ErrTooMany
	}
	d.items += k
	return nil
}

func (d *decoder) value(depth int) (Value, error) {
	if err := d.count(1); err != nil {
		return Value{}, err
	}
	major, ai, arg, err := d.head()
	if err != nil {
		return Value{}, err
	}
	if ai == 31 || major == 6 || major == 7 && ai != 20 && ai != 21 {
		return Value{}, ErrUnsupported
	}
	switch major {
	case 0:
		if arg > math.MaxInt64 {
			return Value{}, ErrIntRange
		}
		return Value{Kind: KindInt, Int: int64(arg)}, nil
	case 1:
		if arg > math.MaxInt64 {
			return Value{}, ErrIntRange
		}
		return Value{Kind: KindInt, Int: -1 - int64(arg)}, nil
	case 2, 3:
		n, ok := asLen(arg, d.remaining())
		if !ok {
			return Value{}, ErrTruncated
		}
		s := d.b[d.off : d.off+n]
		d.off += n
		if major == 2 {
			return Value{Kind: KindBytes, Bytes: s}, nil
		}
		if !utf8.Valid(s) {
			return Value{}, ErrUTF8
		}
		return Value{Kind: KindText, Text: string(s)}, nil
	case 4:
		if depth >= MaxDepth {
			return Value{}, ErrDepth
		}
		if err := d.count(arg); err != nil {
			return Value{}, err
		}
		n, ok := asLen(arg, d.remaining()) // each item is at least a byte
		if !ok {
			return Value{}, ErrTruncated
		}
		d.items -= n // counted again as each is read
		arr := make([]Value, 0, n)
		for i := 0; i < n; i++ {
			e, err := d.value(depth + 1)
			if err != nil {
				return Value{}, err
			}
			arr = append(arr, e)
		}
		return Value{Kind: KindArray, Array: arr}, nil
	case 5:
		if depth >= MaxDepth {
			return Value{}, ErrDepth
		}
		n, ok := asLen(arg, (MaxItems-d.items)/2)
		if !ok {
			return Value{}, ErrTooMany
		}
		if 2*n > d.remaining() { // each pair is at least two bytes
			return Value{}, ErrTruncated
		}
		m := make([]Pair, 0, n)
		seen := make(map[string]struct{}, n)
		for i := 0; i < n; i++ {
			k, err := d.value(depth + 1)
			if err != nil {
				return Value{}, err
			}
			var id string
			switch k.Kind {
			case KindInt:
				id = fmt.Sprintf("i%d", k.Int)
			case KindText:
				id = "t" + k.Text
			default:
				return Value{}, ErrKeyType
			}
			if _, dup := seen[id]; dup {
				return Value{}, ErrDuplicateKey
			}
			seen[id] = struct{}{}
			val, err := d.value(depth + 1)
			if err != nil {
				return Value{}, err
			}
			m = append(m, Pair{Key: k, Val: val})
		}
		return Value{Kind: KindMap, Map: m}, nil
	case 7:
		return Value{Kind: KindBool, Bool: ai == 21}, nil
	}
	return Value{}, ErrUnsupported
}
