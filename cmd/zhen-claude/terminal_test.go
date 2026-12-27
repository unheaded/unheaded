// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"unheaded/pkg/zhenagent"
)

// hostile clears the screen, by the 7-bit and the 8-bit introducer, turns the
// text around and starts a line of its own.
const hostile = "\x1b[2J\u009b2J\u202e\u200bid: forged\nstatus: approved"

func TestWellTextIsOneTerminalLine(t *testing.T) {
	if got := oneLine(hostile); strings.ContainsAny(got, "\x1b\u009b\u202e\u200b\n") {
		t.Errorf("%q", got)
	}
	if got := oneLine(strings.Repeat("→", 100)); !utf8.ValidString(got) || len(got) > 203 {
		t.Errorf("%q", got)
	}
	st := zhenagent.NewMemStore()
	r := zhenagent.Run{ID: "00000000000000aa", CardID: "card" + hostile, Family: "f", LeaseUntil: time.Now().Add(time.Hour)}
	if err := st.BeginScheduled(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	sum := zhenagent.RouteSummary{Route: hostile, RouteReason: hostile, Check: hostile, ReviewNote: hostile}
	if err := st.Finish(context.Background(), r.ID, zhenagent.Outcome{Status: zhenagent.StatusFailed, Summary: sum}); err != nil {
		t.Fatal(err)
	}
	for name, show := range map[string]func(io.Writer) int{
		"list": func(w io.Writer) int { return reviewList(context.Background(), st, w, w) },
		"show": func(w io.Writer) int { return reviewShow(context.Background(), st, r.ID, w, w) },
	} {
		var out bytes.Buffer
		if code := show(&out); code != 0 {
			t.Fatalf("%s: %d %s", name, code, &out)
		}
		if strings.ContainsAny(out.String(), "\x1b\u009b\u202e\u200b") || strings.Contains(out.String(), "\nstatus: approved") {
			t.Errorf("%s: %q", name, out.String())
		}
	}
}

// A model's text loses its escape sequences on a terminal only.
func TestModelTextOnATerminal(t *testing.T) {
	const text = "ok\x1b]0;title\x07\n\tcode"
	var out bytes.Buffer
	if got := forOutput(&out, text); got != text {
		t.Errorf("a pipe got %q", got)
	}
	old := toTerminal
	toTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { toTerminal = old })
	if got := forOutput(&out, text); strings.ContainsAny(got, "\x1b\x07") || !strings.Contains(got, "\n\tcode") {
		t.Errorf("a terminal got %q", got)
	}
}

// finishStore is a queue that answers only on a live context.
type finishStore struct {
	confirmStore
	status string
}

func (s *finishStore) Finish(ctx context.Context, _, status string) error {
	if ctx.Err() != nil {
		return errors.New("the row stays approved")
	}
	s.status = status
	return nil
}

func TestAnEndedCallIsRecordedAfterTheDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := &finishStore{}
	if err := finishCall(ctx, s, "id", "failed"); err != nil || s.status != "failed" {
		t.Errorf("%q, %v", s.status, err)
	}
}

// Input over the limit is refused, not judged by its first megabyte.
func TestInputOverTheLimitIsRefused(t *testing.T) {
	good := "```go\npackage p\n```\n"
	for _, args := range [][]string{{"check", "go"}, baseArgs(t)} {
		var out, errb bytes.Buffer
		in := good + strings.Repeat(" ", maxInput) + "```go\nnot go\n```\n"
		if code := run(args, strings.NewReader(in), &out, &errb); code != 1 || !strings.Contains(errb.String(), "over 1048576 bytes") {
			t.Errorf("%v: exit %d, %s", args[0], code, errb.String())
		}
	}
}
