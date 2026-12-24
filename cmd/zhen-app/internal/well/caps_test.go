// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package well

import (
	"database/sql/driver"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// Gate G9, the Well's side: what is saved and what is read back has a size
// (ZHEN_MAX_SAVED_BYTES, here 200).

// TestASavedTextIsCutAfterTheRules: half a secret would not match them.
func TestASavedTextIsCutAfterTheRules(t *testing.T) {
	b := up(t)
	long := strings.Repeat("é", 100) // 200 bytes
	b.Save(t.Context(),
		Turn{Role: "user", Content: long},
		Turn{Role: "user", Content: "x" + long},
		Turn{Role: "user", Content: strings.Repeat("a ", 95) + mail},
		Turn{Role: "assistant", Content: "x", Sources: `["` + strings.Repeat("s", testSaved-4) + `"]`},
		Turn{Role: "assistant", Content: "x", Sources: `["` + strings.Repeat("s", testSaved-3) + `"]`})
	calls := b.zhen.asked()
	if len(calls) != 5 {
		t.Fatalf("%d statements", len(calls))
	}
	for i, want := range []string{long, "x" + strings.Repeat("é", 99), strings.Repeat("a ", 95) + redactedMail[:10]} {
		if got := calls[i].args[2]; got != want {
			t.Errorf("content %d: %q", i, got)
		}
	}
	if got, _ := calls[3].args[3].(string); len(got) != testSaved {
		t.Errorf("sources that fit: %d bytes", len(got))
	}
	if got := calls[4].args[3]; got != "[]" {
		t.Errorf("sources that do not: %v", got)
	}
}

// TestALongRowIsCutWhenItIsRead: a row may be another program's, or older
// than the cap. The server cuts by characters, the app by bytes.
func TestALongRowIsCutWhenItIsRead(t *testing.T) {
	long := strings.Repeat("é", testSaved)
	turn := turnRow()
	turn[3] = long
	action := []driver.Value{int64(9), "file.read", "completed", long, []byte(`{}`), long, long, "zhen", when, nil, int64(12)}
	run := []driver.Value{int64(5), "failed", long, []byte(`{}`), long, long, when, when, int64(12)}
	for target, c := range map[string]struct {
		row    []driver.Value
		texts  int
		asArgs int // which argument is the cap
	}{
		"GET /api/v1/conversations":            {turn, 1, 0},
		"GET /api/v1/conversations/search?q=x": {append(append([]driver.Value{}, turn...), 0.5), 2, 1}, // under two keys
		"GET /api/v1/audit/recent":             {action, 3, 1},
		"GET /api/v1/runbooks/recent":          {run, 3, 0},
	} {
		b := up(t)
		b.zhen.queue(c.row)
		status, got := ask(t, b.Store, target, "")
		if n := strings.Count(got, "é"); status != 200 || !utf8.ValidString(got) || n != c.texts*testSaved/2 {
			t.Errorf("%s: %d, %d characters", target, status, n)
		}
		call := b.zhen.asked()[0]
		if call.args[c.asArgs] != int64(testSaved) {
			t.Errorf("%s: asked with %v", target, call.args)
		}
		for _, column := range []string{"content", "result_summary", "error"} {
			if sql := squash(call.sql); strings.Contains(sql, column+",") && !strings.Contains(sql, "left("+column+",") {
				t.Errorf("%s: %s comes whole: %s", target, column, sql)
			}
		}
	}
	b := up(t)
	b.zhen.queue([]driver.Value{int64(1), long, long, "user", "m", when, 0.5})
	if note := b.SideNote(t.Context(), "x"); note == nil || len(note.Question) != testSaved || len(note.Answer) != testSaved {
		t.Errorf("side note %+v", note)
	}
}

// TestAListEndsWhenItIsFull: two hundred long rows are not one answer.
func TestAListEndsWhenItIsFull(t *testing.T) {
	text := strings.Repeat("x", testSaved)
	turn := turnRow()
	turn[3], turn[4] = text, []byte("[]")
	action := []driver.Value{int64(9), "file.read", "completed", "", []byte(`{}`), text, "", "zhen", when, nil, int64(12)}
	run := []driver.Value{int64(5), "failed", "", []byte(`{}`), text, "", when, when, int64(12)}
	for target, row := range map[string][]driver.Value{
		"GET /api/v1/conversations?limit=200": turn, "GET /api/v1/audit/recent?limit=200": action, "GET /api/v1/runbooks/recent?limit=50": run,
	} {
		b := up(t)
		var rows [][]driver.Value
		for range 50 {
			rows = append(rows, row)
		}
		b.zhen.queue(rows...)
		status, got := ask(t, b.Store, target, "")
		if n := strings.Count(got, text); status != 200 || !json.Valid([]byte(got)) || n != listTexts {
			t.Errorf("%s: %d, %d rows", target, status, n)
		}
		if !b.Connected() || b.log.Len() != 0 && strings.Contains(b.log.String(), "columns") {
			t.Errorf("%s: log %s", target, b.log)
		}
	}
}

// TestAQuotedMessageIsReadShort: an answer quotes 300 characters at most, and
// says when there were more.
func TestAQuotedMessageIsReadShort(t *testing.T) {
	for name, sql := range map[string]string{"recall": recallSQL, "decided": decidedSQL, "any word": anyWordSQL} {
		if got := squash(sql); !strings.Contains(got, "content, 301)") {
			t.Errorf("%s: %s", name, got)
		}
	}
	if quotedRunes != 300 {
		t.Errorf("%d characters are quoted, and the statements read 301", quotedRunes)
	}
	b := up(t)
	b.zhen.queue(said("user", strings.Repeat("d", quotedRunes+1), ""))
	if got, _ := b.Command(t.Context(), "what did we decide about x"); !strings.Contains(got, strings.Repeat("d", quotedRunes)+"...") {
		t.Errorf("%q", got)
	}
}

func TestAStoreNeedsACap(t *testing.T) {
	cfg := testConfig()
	cfg.MaxSaved = 0
	if _, err := Open(cfg, up(t).Store.log); err == nil || !strings.Contains(err.Error(), "ZHEN_MAX_SAVED_BYTES") {
		t.Errorf("%v", err)
	}
}
