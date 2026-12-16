// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package logsource reads the log store for the dashboard's log viewer
// (ADR-164). Source is the interface; ClickHouse is the store of today, and
// ADR-151 may make it another.
//
// Every read is bounded: by a time range, a number of rows, a body size and a
// time limit. What a person types never becomes part of a statement.
package logsource

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DefaultRange is how far back a read goes when nothing is said.
	DefaultRange = time.Hour
	// MaxRange is the longest range of one read.
	MaxRange = 7 * 24 * time.Hour
	// DefaultLimit and MaxLimit are the rows of one read.
	DefaultLimit = 100
	MaxLimit     = 1000

	maxService = 128
	maxSearch  = 200
)

// Levels are the levels a filter may name, in order. A line has the level its
// program gave it, where the line says so, and the journal's otherwise: a
// container that logs to stderr is "err" to the journal line by line.
var Levels = []string{"trace", "debug", "info", "warn", "error", "fatal"}

var (
	// ErrFilter is a filter that is refused; its text is for the person.
	ErrFilter = errors.New("log filter")
	// ErrNotConfigured means no log store is set up for the dashboard.
	ErrNotConfigured = errors.New("the log store is not configured")
	// ErrUnavailable means the store did not answer, or not in time. What it
	// said is in the error only as a status and a code, never its text: that
	// quotes the statement.
	ErrUnavailable = errors.New("the log store does not answer")
)

// Entry is one log line.
type Entry struct {
	ID        string         `json:"id"`
	Timestamp time.Time      `json:"timestamp"`
	Host      string         `json:"host"`
	Service   string         `json:"service"`
	Level     string         `json:"level"`
	Message   string         `json:"message"`
	Fields    map[string]any `json:"fields,omitempty"`
	Size      int            `json:"-"` // of the line as it was read, in bytes
}

// Filter says which lines. From is included, To is not; with Before, lines at
// To are included whose ID sorts before it, so that the oldest line of one
// answer (its time and ID) is where the next one goes on.
type Filter struct {
	Service string
	Level   string
	Search  string
	From    time.Time
	To      time.Time
	Before  string
	Limit   int
}

// Source is a log store as the viewer reads it.
type Source interface {
	// Query returns the newest Limit lines of the filter, oldest first (by
	// time, then ID). Fewer than Limit means that there are no more.
	Query(ctx context.Context, f Filter) ([]Entry, error)
	// Services names what has logged since the given time.
	Services(ctx context.Context, since time.Time) ([]string, error)
}

// ParseFilter reads a filter from a query string: service, level, search,
// from and to (RFC 3339, or Unix seconds), limit. Without a range it is the
// last hour; a limit over the maximum is the maximum.
func ParseFilter(q url.Values, now time.Time) (Filter, error) {
	f := Filter{Service: q.Get("service"), Level: q.Get("level"), Search: q.Get("search"), To: now, Limit: DefaultLimit}
	if len(f.Service) > maxService || !printable(f.Service) {
		return Filter{}, fmt.Errorf("%w: service: at most %d characters, none of them control characters", ErrFilter, maxService)
	}
	if f.Level != "" && !slices.Contains(Levels, f.Level) {
		return Filter{}, fmt.Errorf("%w: level: one of %s", ErrFilter, strings.Join(Levels, ", "))
	}
	if len(f.Search) > maxSearch || !printable(f.Search) {
		return Filter{}, fmt.Errorf("%w: search: at most %d bytes, no control characters", ErrFilter, maxSearch)
	}
	var err error
	if v := q.Get("to"); v != "" {
		if f.To, err = parseTime(v); err != nil {
			return Filter{}, fmt.Errorf("%w: to: %w", ErrFilter, err)
		}
	}
	f.From = f.To.Add(-DefaultRange)
	if v := q.Get("from"); v != "" {
		if f.From, err = parseTime(v); err != nil {
			return Filter{}, fmt.Errorf("%w: from: %w", ErrFilter, err)
		}
	}
	switch d := f.To.Sub(f.From); {
	case d <= 0:
		return Filter{}, fmt.Errorf("%w: from is not before to", ErrFilter)
	// A page's clock and this one differ by a little: "the last 7 days" of
	// the one is a moment more of the other.
	case d > MaxRange+5*time.Minute:
		return Filter{}, fmt.Errorf("%w: at most %d days at a time", ErrFilter, int(MaxRange.Hours()/24))
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return Filter{}, fmt.Errorf("%w: limit: a number from 1", ErrFilter)
		}
		f.Limit = min(n, MaxLimit)
	}
	return f, nil
}

func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// earliest and latest are the times ClickHouse's DateTime64(3) and everything
// between here and there hold without surprises.
var (
	earliest = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	latest   = time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)
)

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		n, nerr := strconv.ParseInt(s, 10, 64)
		if nerr != nil {
			return time.Time{}, errors.New("RFC 3339 or Unix seconds")
		}
		t = time.Unix(n, 0)
	}
	if t.Before(earliest) || t.After(latest) {
		return time.Time{}, errors.New("a time between 2000 and 2200")
	}
	return t.UTC(), nil
}
