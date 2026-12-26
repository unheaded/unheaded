// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"unheaded/cmd/unheaded-cli/output"
	"unheaded/pkg/audit/chain"
	"unheaded/pkg/database"
)

// eventsFile writes n chained rows as JSON lines, each spoiled by spoil.
func eventsFile(t *testing.T, n int, spoil func(i int, r *chain.Row)) string {
	t.Helper()
	var b bytes.Buffer
	prev := ""
	for i := range n {
		at, version, seq, actor := int64(1_766_000_000_000_000+i), int64(chain.Version2), int64(i+1), "alice"
		r := chain.Row{ID: "ev-" + string(rune('a'+i)), OccurredAt: &at, RecordedAt: &at, Type: "system", Severity: "info", Action: "x", Outcome: "success",
			ActorID: &actor, Details: "{}", PreviousHash: prev, Version: &version, Seq: &seq}
		h, err := r.ComputeV2()
		if err != nil {
			t.Fatal(err)
		}
		r.ChainHash, prev = &h, h
		if spoil != nil {
			spoil(i, &r)
		}
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(line, '\n'))
	}
	path := filepath.Join(t.TempDir(), "events")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runVerify(t *testing.T, format output.Format, o verifyOptions) (string, int) {
	t.Helper()
	var b bytes.Buffer
	err := auditVerify(context.Background(), output.NewWriter().SetOutput(&b).SetFormat(format), o)
	if err == nil {
		return b.String(), 0
	}
	var ee *ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("an error without an exit code: %v", err)
	}
	return b.String() + ee.Error(), ee.Code
}

func TestAuditVerify_ExitCodes(t *testing.T) {
	whole := eventsFile(t, 4, nil)
	mallory := "mallory"
	broken := eventsFile(t, 4, func(i int, r *chain.Row) {
		if i == 1 {
			r.ActorID = &mallory
		}
	})
	out, code := runVerify(t, output.FormatTable, verifyOptions{events: whole})
	if code != 0 || !strings.HasPrefix(out, "whole\n") || !strings.Contains(out, "anchor: none") {
		t.Errorf("whole: %d\n%s", code, out)
	}
	out, code = runVerify(t, output.FormatTable, verifyOptions{events: broken})
	if code != 1 || !strings.HasPrefix(out, `BROKEN: changed at row 2 ("ev-b"`) {
		t.Errorf("broken: %d\n%s", code, out)
	}
	mark := out[strings.Index(out, "[mark ")+6:]
	mark = mark[:32]

	accepted := filepath.Join(t.TempDir(), "accepted")
	if err := os.WriteFile(accepted, []byte(mark+" a drill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code = runVerify(t, output.FormatTable, verifyOptions{events: broken, accepted: accepted})
	if code != 0 || !strings.HasPrefix(out, "whole\n") || !strings.Contains(out, "accepted: changed at row 2") {
		t.Errorf("accepted: %d\n%s", code, out)
	}
	out, code = runVerify(t, output.FormatJSON, verifyOptions{events: broken})
	var rep chain.Report
	if err := json.NewDecoder(strings.NewReader(out)).Decode(&rep); code != 1 || err != nil || rep.Findings[0].Kind != chain.Changed {
		t.Errorf("json: %d, %v\n%s", code, err, out)
	}

	notMarks := eventsFile(t, 1, nil)
	for name, o := range map[string]verifyOptions{
		"no such events":   {events: whole + "x"},
		"no such accepted": {events: whole, accepted: whole + "x"},
		"bad accepted":     {events: whole, accepted: notMarks},
		"bad anchor":       {events: whole, anchor: notMarks},
		"no place to keep": {events: whole, anchor: filepath.Join(t.TempDir(), "none", "anchor"), writeAnchor: true},
	} {
		if out, code := runVerify(t, output.FormatTable, o); code != 2 {
			t.Errorf("%s: exit %d, want 2\n%s", name, code, out)
		}
	}
}

// The anchor moves on with a whole chain and stays with a broken one, so a cut
// tail is still seen the day after.
func TestAuditVerify_Anchor(t *testing.T) {
	anchor := filepath.Join(t.TempDir(), "anchor")
	verify := func(events string) (string, int) {
		return runVerify(t, output.FormatTable, verifyOptions{events: events, anchor: anchor, writeAnchor: true})
	}
	if out, code := verify(eventsFile(t, 3, nil)); code != 0 || !strings.Contains(out, `anchor {"at":`) {
		t.Fatalf("first: %d\n%s", code, out)
	}
	if out, code := verify(eventsFile(t, 5, nil)); code != 0 || strings.Contains(out, "anchor: none") {
		t.Fatalf("grown: %d\n%s", code, out)
	}
	for range 2 {
		if out, code := verify(eventsFile(t, 4, nil)); code != 1 || !strings.Contains(out, "BROKEN: cut") {
			t.Fatalf("cut: %d\n%s", code, out)
		}
	}
}

func TestAuditVerify_CommandLine(t *testing.T) {
	saved := checkWell
	defer func() { checkWell = saved }()
	checkWell = func(context.Context, chain.Options) (*chain.Report, error) {
		return nil, errors.New("connection refused")
	}
	run := func(args ...string) error {
		return NewRootCommand().Execute(append([]string{"audit", "verify"}, args...))
	}
	var ee *ExitError
	if err := run(); !errors.As(err, &ee) || ee.Code != 2 || !strings.Contains(err.Error(), "not checked") {
		t.Errorf("the Well is down: %v", err)
	}
	var ue *UsageError
	for _, args := range [][]string{{"extra"}, {"--write-anchor"}, {"--nope"}} {
		if err := run(args...); !errors.As(err, &ue) {
			t.Errorf("%v: %v, want a usage error", args, err)
		}
	}
}

func TestWellPassword(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "well-password"), []byte("from the file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ env, file, dir, want string }{
		"variable":   {"typed", "", dir, "typed"},
		"file":       {"", filepath.Join(dir, "well-password"), "", "from the file"},
		"credential": {"", "", dir, "from the file"},
		"both":       {"typed", filepath.Join(dir, "well-password"), "", ""},
		"empty":      {"", filepath.Join(dir, "empty"), "", ""},
		"none":       {"", "", "", ""},
	} {
		t.Setenv("WELL_PASSWORD", c.env)
		t.Setenv("WELL_PASSWORD_FILE", c.file)
		t.Setenv("CREDENTIALS_DIRECTORY", c.dir)
		got, err := wellPassword()
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
		if name == "none" && !errors.Is(err, database.ErrMissingCredentials) {
			t.Errorf("none: %v", err)
		}
	}
}
