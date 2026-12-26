// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package auditstream

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Hello is the first line the sender sends: which life of which stream comes.
type Hello struct {
	Hello  int    `json:"hello"` // Version
	Stream string `json:"stream"`
	Life   string `json:"life"`
}

// Answer is what the receiver says: at first how far it has the life, then how
// far it has come. No other word comes back.
type Answer struct {
	N    int64   `json:"n"`    // the newest number on its disk, 0 for none
	Hash string  `json:"hash"` // and that line's hash
	No   Refusal `json:"no,omitempty"`
}

// Refusal is why the receiver ends a connection.
type Refusal string

// The refusals.
const (
	NoBusy  Refusal = "busy"  // the stream has a connection already
	NoFull  Refusal = "full"  // no room on the disk
	NoFork  Refusal = "fork"  // the line does not follow what the receiver has
	NoLimit Refusal = "limit" // more in a day than was agreed
	NoBad   Refusal = "bad"   // no line, no such stream, or not this sender's
)

// Refused is a refusal as an error.
type Refused struct{ Why Refusal }

func (r Refused) Error() string { return "the receiver refused: " + string(r.Why) }

// ErrTooLong is a line over MaxLine.
var ErrTooLong = errors.New("a line that is too long")

// NewReader is a buffer ReadLine can read any line from.
func NewReader(r io.Reader) *bufio.Reader { return bufio.NewReaderSize(r, MaxLine) }

// ReadLine reads one line without its newline. The bytes are good until the
// next read. A line cut off by the end of the input is io.ErrUnexpectedEOF.
func ReadLine(r *bufio.Reader) ([]byte, error) {
	b, err := r.ReadSlice('\n')
	switch {
	case err == nil:
		return b[:len(b)-1], nil
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, ErrTooLong
	case errors.Is(err, io.EOF) && len(b) > 0:
		return nil, io.ErrUnexpectedEOF
	}
	return nil, err
}

// WriteMessage writes a Hello or an Answer.
func WriteMessage(w io.Writer, v any) error {
	b, err := marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// maxMessage bounds a Hello or an Answer.
const maxMessage = 1024

// ReadMessage reads a Hello or an Answer into v.
func ReadMessage(r *bufio.Reader, v any) error {
	b, err := ReadLine(r)
	if err != nil {
		return err
	}
	if len(b) > maxMessage {
		return ErrTooLong
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("no message: %w", err)
	}
	return nil
}
