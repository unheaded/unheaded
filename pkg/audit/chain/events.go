// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Events is a Source over the events alone, one Row's JSON after another in
// the order of the chain: the rows a stream has carried away, with no database
// to ask. Open begins at the first event each time it is called; a break makes
// the check read them again to say what kind it is.
type Events struct {
	Open func() (io.ReadCloser, error)
}

type eventRows struct {
	f    io.ReadCloser
	dec  *json.Decoder
	n    int
	keep func(*Row) bool
}

func (e Events) rows(keep func(*Row) bool) (*eventRows, error) {
	f, err := e.Open()
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	return &eventRows{f: f, dec: dec, keep: keep}, nil
}

// Next implements Rows. The file is closed at its end or the first error.
func (r *eventRows) Next(ctx context.Context) (*Row, error) {
	for {
		err := ctx.Err()
		row := new(Row)
		if err == nil {
			r.n++
			err = r.dec.Decode(row)
		}
		if errors.Is(err, io.EOF) {
			return nil, r.f.Close()
		}
		if err != nil {
			return nil, errors.Join(fmt.Errorf("event %d: %w", r.n, err), r.f.Close())
		}
		if r.keep(row) {
			return row, nil
		}
	}
}

func (r *eventRows) first(ctx context.Context) (*Row, error) {
	row, err := r.Next(ctx)
	if row != nil {
		err = r.f.Close()
	}
	return row, err
}

// Legacy implements Source.
func (e Events) Legacy(context.Context) (Rows, error) {
	return e.rows(func(r *Row) bool { return r.Seq == nil })
}

// Chained implements Source.
func (e Events) Chained(context.Context) (Rows, error) {
	return e.rows(func(r *Row) bool { return r.Seq != nil })
}

// First implements Source.
func (e Events) First(ctx context.Context) (*Row, error) {
	rows, err := e.rows(func(r *Row) bool { return r.Seq != nil })
	if err != nil {
		return nil, err
	}
	return rows.first(ctx)
}

// ByHash implements Source.
func (e Events) ByHash(ctx context.Context, hash string) (*Row, error) {
	rows, err := e.rows(func(r *Row) bool { return r.Hash == hash || r.ChainHash != nil && *r.ChainHash == hash })
	if err != nil {
		return nil, err
	}
	return rows.first(ctx)
}

// Followers implements Source.
func (e Events) Followers(ctx context.Context, hash string) (int, error) {
	rows, err := e.rows(func(r *Row) bool { return r.PreviousHash == hash })
	if err != nil {
		return 0, err
	}
	n := 0
	for {
		r, err := rows.Next(ctx)
		if r == nil || err != nil {
			return n, err
		}
		if n++; n == 2 {
			return n, rows.f.Close()
		}
	}
}
