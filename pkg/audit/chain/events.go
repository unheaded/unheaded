// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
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
	return &eventRows{f: f, dec: json.NewDecoder(f), keep: keep}, nil
}

// Next implements Rows. The file is closed at its end or the first error.
func (r *eventRows) Next(ctx context.Context) (*Row, error) {
	for {
		err := ctx.Err()
		var line json.RawMessage
		if err == nil {
			r.n++
			err = r.dec.Decode(&line)
		}
		if errors.Is(err, io.EOF) {
			return nil, r.f.Close()
		}
		if err != nil {
			return nil, errors.Join(fmt.Errorf("event %d: %w", r.n, err), r.f.Close())
		}
		if row := eventRow(line, r.n); r.keep(row) {
			return row, nil
		}
	}
}

// columns are the keys of a row's JSON.
var columns = func() map[string]bool {
	m := map[string]bool{}
	for i, t := 0, reflect.TypeFor[Row](); i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		m[name] = true
	}
	return m
}()

// eventRow is the row of one JSON value. One that is no row, or that two readers
// may read differently, is a row that says so: a line somebody spoiled must not
// end the check of all the others.
func eventRow(line []byte, n int) *Row {
	row := new(Row)
	err := json.Unmarshal(line, row)
	if strict := strictJSON(string(line)); strict != nil {
		err = strict
	}
	var keys map[string]json.RawMessage
	if err == nil {
		err = json.Unmarshal(line, &keys)
	}
	for k := range keys {
		// encoding/json takes a key in capitals for the same one.
		if !columns[k] && err == nil {
			err = errors.New("a key that no row has")
		}
	}
	if err != nil {
		row.Unreadable = fmt.Sprintf("event %d of the file: %v; sha384 %s", n, err, sha(string(line)))
	}
	return row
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
