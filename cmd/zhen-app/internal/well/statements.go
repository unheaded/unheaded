// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package well

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"unheaded/pkg/zhencapture"
	"unheaded/pkg/zhenmemory"
)

// Every statement of the app, but for zhenmemory.RecallSQL. unheaded_zhen
// unless it reads kanban_tasks, which is in unheaded_app.
//
// The rows are other programs' too, and older than this one's caps: a text is
// cut by the server, before it is sent, and JSON that is too long is left out.
const (
	memoriesShapeSQL = `SELECT id, question, answer, source, model, created_at FROM zhen_memories LIMIT 0`

	saveSQL = `
		INSERT INTO zhen_conversations
		       (session_id, role, content, sources, model, tokens_input, tokens_output, elapsed_ms)
		VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8)`

	conversationsSQL = `
		SELECT id, session_id, role, left(content, $1::int),
		       CASE WHEN octet_length(sources::text) <= $1::int THEN sources ELSE '[]'::jsonb END,
		       model, tokens_input, tokens_output, elapsed_ms, created_at
		  FROM zhen_conversations
		 ORDER BY created_at DESC
		 LIMIT $2`

	searchSQL = `
		SELECT id, session_id, role, left(content, $2::int),
		       CASE WHEN octet_length(sources::text) <= $2::int THEN sources ELSE '[]'::jsonb END,
		       model, tokens_input, tokens_output, elapsed_ms, created_at,
		       ts_rank(search_vector, websearch_to_tsquery('english', $1)) AS rank
		  FROM zhen_conversations
		 WHERE search_vector @@ websearch_to_tsquery('english', $1)
		 ORDER BY rank DESC, created_at DESC
		 LIMIT $3`

	// recallSQL and the two after it read one character more than an answer
	// quotes (quotedRunes).
	recallSQL = `
		SELECT role, left(content, 301), model, created_at
		  FROM zhen_conversations
		 WHERE created_at > NOW() - make_interval(days => $1)
		   AND (content ILIKE $2 OR search_vector @@ websearch_to_tsquery('english', $3))
		 ORDER BY created_at DESC
		 LIMIT 20`

	decidedSQL = `
		SELECT role, left(content, 301), model, created_at
		  FROM zhen_conversations
		 WHERE (content ILIKE $1 OR search_vector @@ websearch_to_tsquery('english', $2))
		   AND (role = 'assistant' OR content ILIKE ANY (ARRAY['%decided%', '%decision%', '%chose%', '%accepted%', '%approved%', '%agreed%']))
		 ORDER BY created_at DESC
		 LIMIT 10`

	// anyWordSQL is asked when the two above find nothing: the rows that
	// share any word with $1, closest first. PostgreSQL builds the query from
	// its own parse of the text, stemmed and without stop words, so an
	// operator typed into it is never one.
	anyWordSQL = `
		WITH q AS (
		    SELECT NULLIF(replace(plainto_tsquery('english', $1)::text, ' & ', ' | '), '')::tsquery AS any_word
		)
		SELECT c.role, left(c.content, 301), c.model, c.created_at
		  FROM zhen_conversations c, q
		 WHERE c.created_at > NOW() - make_interval(days => $2)
		   AND length(c.content) > 20
		   AND c.search_vector @@ q.any_word
		 ORDER BY ts_rank(c.search_vector, q.any_word) DESC, c.created_at DESC
		 LIMIT $3`

	rememberSQL = `INSERT INTO zhen_memories (question, answer, source, model) VALUES ($1, $2, 'user', $3) RETURNING id`
	forgetSQL   = `DELETE FROM zhen_memories WHERE id = $1`

	// actionsSQL takes the type's prefix as a LIKE pattern: "%" is every type.
	actionsSQL = `
		SELECT id, action_type, status, left(intent, $2::int),
		       CASE WHEN octet_length(parameters::text) <= $2::int THEN parameters ELSE '{"left_out": "too long"}'::jsonb END,
		       left(result_summary, $2::int), left(error, $2::int), triggered_by, planned_at, completed_at, elapsed_ms
		  FROM zhen_actions
		 WHERE action_type LIKE $1
		 ORDER BY id DESC
		 LIMIT $3`

	runsSQL = `
		SELECT id, status, left(intent, $1::int),
		       CASE WHEN octet_length(parameters::text) <= $1::int THEN parameters ELSE '{"left_out": "too long"}'::jsonb END,
		       left(result_summary, $1::int), left(error, $1::int), planned_at, completed_at, elapsed_ms
		  FROM zhen_actions
		 WHERE action_type = 'runbook.execute'
		 ORDER BY id DESC
		 LIMIT $2`

	actionsContextSQL = `
		SELECT id, action_type, status, left(intent, 500), triggered_by, to_char(planned_at, 'YYYY-MM-DD HH24:MI:SS')
		  FROM zhen_actions
		 ORDER BY id DESC
		 LIMIT 15`

	runsContextSQL = `
		SELECT id, status, left(intent, 500), elapsed_ms, to_char(planned_at, 'YYYY-MM-DD HH24:MI:SS')
		  FROM zhen_actions
		 WHERE action_type = 'runbook.execute'
		 ORDER BY id DESC
		 LIMIT 10`

	boardCountsSQL = `
		SELECT status, COUNT(*)
		  FROM kanban_tasks
		 WHERE deleted_at IS NULL AND archived_at IS NULL
		 GROUP BY status
		 ORDER BY status`

	boardRecentSQL = `
		SELECT id, left(title, 500), status, owner, progress, updated_at
		  FROM kanban_tasks
		 WHERE deleted_at IS NULL AND archived_at IS NULL
		 ORDER BY updated_at DESC
		 LIMIT 10`

	// boardListsSQL is the newest twelve cards of each column.
	boardListsSQL = `
		SELECT status, id, title, owner, progress
		  FROM (SELECT status, id, left(title, 500) AS title, owner, progress,
		               row_number() OVER (PARTITION BY status ORDER BY updated_at DESC) AS n
		          FROM kanban_tasks
		         WHERE deleted_at IS NULL AND archived_at IS NULL) newest
		 WHERE n <= 12
		 ORDER BY status, n`
)

// listTexts is how many texts of the longest kind a list may hold. One that is
// full ends early: two hundred long rows are more than the app has room for.
const listTexts = 32

// The columns' widths (migration 052).
const (
	conversationModelRunes = 100
	memoryModelRunes       = 50
)

// saveWait is how many statements' time a turn waits for the connection: a slow
// read does not cost another person what they said.
const saveWait = 3

// Turn is one message of a conversation, to be saved.
type Turn struct {
	Role    string // "user" or "assistant"
	Content string
	Sources string // a JSON list, or ""
	Model   string
	TokensIn,
	TokensOut int
	Elapsed time.Duration
}

// Save writes turns, redacted. A turn that cannot be saved is a log line and
// no error: the person has their answer.
func (s *Store) Save(ctx context.Context, turns ...Turn) {
	ctx = context.WithoutCancel(ctx) // a browser that left does not undo what was said
	for _, t := range turns {
		// Before the rules: a NUL inside a secret would hide it from them.
		t.Content, t.Model = text(t.Content), text(t.Model)
		t, err := s.redact(t)
		if err != nil {
			s.log.Error().Err(err).Msg("a turn was not saved: it could not be redacted")
			s.refused.Add(1)
			continue
		}
		// Cut after the rules: half a secret would no longer match.
		t.Content = cut(t.Content, s.maxSaved)
		if len(t.Sources) > s.maxSaved { // half a list is no JSON
			t.Sources = "[]"
		}
		err = s.zhen.exec(ctx, "save a turn", saveWait*s.zhen.timeout, saveSQL, s.session, t.Role, t.Content, t.Sources,
			clip(t.Model, conversationModelRunes), t.TokensIn, t.TokensOut, t.Elapsed.Milliseconds())
		switch {
		case err == nil:
			s.saved.Add(1)
		case errors.Is(err, errAway):
			s.noWell.Add(1)
		default:
			s.refused.Add(1)
		}
	}
}

// Saves is what became of the turns given to Save since the start.
type Saves struct {
	Saved   uint64
	Refused uint64 // by the redactor, or by the server
	NoWell  uint64
}

// Saves counts them.
func (s *Store) Saves() Saves {
	return Saves{Saved: s.saved.Load(), Refused: s.refused.Load(), NoWell: s.noWell.Load()}
}

// Memory is a stored answer shown beside a live one. It is display only: it
// never replaces the answer and never enters what the daemon is sent.
type Memory struct {
	ID        int64   `json:"id"`
	Question  string  `json:"question"`
	Answer    string  `json:"answer"`
	Source    string  `json:"source"`
	Model     string  `json:"model"`
	Score     float64 `json:"score"`
	CreatedAt *string `json:"created_at"`
	// Provenance is where it came from, as one line.
	Provenance string `json:"provenance"`
}

// SideNote is the best stored memory for a question, or nil. Every failure is
// nil too.
func (s *Store) SideNote(ctx context.Context, question string) *Memory {
	q := strings.TrimSpace(question)
	if q == "" || len(q) > zhenmemory.MaxQueryBytes || text(q) != q {
		return nil
	}
	var found *Memory
	err := s.zhen.query(ctx, "match a memory", zhenmemory.RecallSQL, func(r *sql.Rows) error {
		var m Memory
		var created sql.NullTime
		if err := r.Scan(&m.ID, &m.Question, &m.Answer, &m.Source, &m.Model, &created, &m.Score); err != nil {
			return err
		}
		m.Question, m.Answer = cut(m.Question, s.maxSaved), cut(m.Answer, s.maxSaved)
		date := "unknown date"
		if created.Valid {
			date = created.Time.UTC().Format(time.DateOnly)
			m.CreatedAt = &date
		}
		topic := strings.ReplaceAll(strings.TrimSpace(m.Question), "\n", " ")
		if short := clip(topic, 60); short != topic {
			topic = short + "…"
		}
		m.Provenance = "[memory: " + topic + " @ " + date + " via well]"
		found = &m
		return nil
	}, q, 1)
	if err != nil {
		return nil
	}
	return found
}

// line is one message as the chat's answers quote it.
type line struct {
	role, content, model string
	at                   time.Time
}

func (s *Store) lines(ctx context.Context, what, statement string, args ...any) ([]line, error) {
	var out []line
	err := s.zhen.query(ctx, what, statement, func(r *sql.Rows) error {
		var l line
		if err := r.Scan(&l.role, &l.content, &l.model, &l.at); err != nil {
			return err
		}
		out = append(out, l)
		return nil
	}, args...)
	return out, err
}

// conversation is a row of zhen_conversations as the API gives it.
type conversation struct {
	ID           int64           `json:"id"`
	SessionID    string          `json:"session_id"`
	Role         string          `json:"role"`
	Content      string          `json:"content"`
	Sources      json.RawMessage `json:"sources"`
	Model        string          `json:"model"`
	TokensInput  int64           `json:"tokens_input"`
	TokensOutput int64           `json:"tokens_output"`
	ElapsedMS    int64           `json:"elapsed_ms"`
	CreatedAt    stamp           `json:"created_at"`
	Rank         *float64        `json:"rank,omitempty"`
}

// conversations runs one of the two lists; the search has a rank as well.
func (s *Store) conversations(ctx context.Context, what, statement string, ranked bool, args ...any) ([]conversation, error) {
	out, room := []conversation{}, listTexts*s.maxSaved
	err := s.zhen.query(ctx, what, statement, func(r *sql.Rows) error {
		var c conversation
		var sources []byte
		dest := []any{&c.ID, &c.SessionID, &c.Role, &c.Content, &sources, &c.Model, &c.TokensInput, &c.TokensOutput, &c.ElapsedMS, &c.CreatedAt}
		if ranked {
			c.Rank = new(float64)
			dest = append(dest, c.Rank)
		}
		if err := r.Scan(dest...); err != nil {
			return err
		}
		c.Sources = sources
		if s := bytes.TrimSpace(sources); len(s) == 0 || s[0] != '[' {
			c.Sources = json.RawMessage("[]")
		}
		c.Content = cut(c.Content, s.maxSaved)
		out = append(out, c)
		return spend(&room, len(c.Content)+len(c.Sources))
	}, args...)
	return out, err
}

// spend takes n bytes from a list's room, and ends the list when there is
// none left.
func spend(room *int, n int) error {
	if *room -= n; *room <= 0 {
		return errEnough
	}
	return nil
}

// fit cuts the texts of an action.
func (s *Store) fit(a *action) (size int) {
	for _, t := range []*string{&a.Intent, &a.ResultSummary, &a.Error} {
		*t = cut(*t, s.maxSaved)
		size += len(*t)
	}
	return size + len(a.Parameters)
}

// action is a row of zhen_actions. The list of runs has no type and no
// "triggered by": it is all one type.
type action struct {
	ID            int64           `json:"id"`
	ActionType    *string         `json:"action_type,omitempty"`
	Status        string          `json:"status"`
	Intent        string          `json:"intent"`
	Parameters    json.RawMessage `json:"parameters"`
	ResultSummary string          `json:"result_summary"`
	Error         string          `json:"error"`
	TriggeredBy   *string         `json:"triggered_by,omitempty"`
	PlannedAt     stamp           `json:"planned_at"`
	CompletedAt   stamp           `json:"completed_at"`
	ElapsedMS     int64           `json:"elapsed_ms"`
}

func (s *Store) actions(ctx context.Context, prefix string, limit int) ([]action, error) {
	out, room := []action{}, listTexts*s.maxSaved
	err := s.zhen.query(ctx, "list actions", actionsSQL, func(r *sql.Rows) error {
		a := action{ActionType: new(string), TriggeredBy: new(string)}
		var parameters []byte
		if err := r.Scan(&a.ID, a.ActionType, &a.Status, &a.Intent, &parameters, &a.ResultSummary, &a.Error, a.TriggeredBy,
			&a.PlannedAt, &a.CompletedAt, &a.ElapsedMS); err != nil {
			return err
		}
		a.Parameters = parameters
		size := s.fit(&a)
		out = append(out, a)
		return spend(&room, size)
	}, prefix+"%", s.maxSaved, limit)
	return out, err
}

func (s *Store) runs(ctx context.Context, limit int) ([]action, error) {
	out, room := []action{}, listTexts*s.maxSaved
	err := s.zhen.query(ctx, "list runbook runs", runsSQL, func(r *sql.Rows) error {
		var a action
		var parameters []byte
		if err := r.Scan(&a.ID, &a.Status, &a.Intent, &parameters, &a.ResultSummary, &a.Error,
			&a.PlannedAt, &a.CompletedAt, &a.ElapsedMS); err != nil {
			return err
		}
		a.Parameters = parameters
		size := s.fit(&a)
		out = append(out, a)
		return spend(&room, size)
	}, s.maxSaved, limit)
	return out, err
}

// remember keeps an answer, redacted: a memory has no end date and is shown to
// everyone who asks alike.
func (s *Store) remember(ctx context.Context, question, answer, model string) (int64, error) {
	question, _ = zhencapture.Redact(question)
	answer, _ = zhencapture.Redact(answer)
	model, _ = zhencapture.Redact(model)
	var id int64
	err := s.zhen.query(ctx, "remember", rememberSQL, func(r *sql.Rows) error { return r.Scan(&id) },
		question, answer, clip(model, memoryModelRunes))
	return id, err
}

func (s *Store) forget(ctx context.Context, id int64) error {
	return s.zhen.exec(ctx, "forget", s.zhen.timeout, forgetSQL, id)
}

func (s *Store) boardCounts(ctx context.Context) (map[string]int64, error) {
	counts := map[string]int64{}
	err := s.board.query(ctx, "count the board", boardCountsSQL, func(r *sql.Rows) error {
		var status string
		var n int64
		if err := r.Scan(&status, &n); err != nil {
			return err
		}
		counts[status] = n
		return nil
	})
	return counts, err
}

// card is a row of kanban_tasks.
type card struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	Owner     string `json:"owner"`
	Progress  int64  `json:"progress"`
	UpdatedAt stamp  `json:"updated_at"`
}

func (s *Store) boardRecent(ctx context.Context) ([]card, error) {
	out := []card{}
	err := s.board.query(ctx, "list recent cards", boardRecentSQL, func(r *sql.Rows) error {
		var c card
		if err := r.Scan(&c.ID, &c.Title, &c.Status, &c.Owner, &c.Progress, &c.UpdatedAt); err != nil {
			return err
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

// stamp is a time as the page reads it: ISO 8601, UTC, with microseconds when
// there are any, or null.
type stamp struct{ sql.NullTime }

// MarshalJSON writes the time or null.
func (s stamp) MarshalJSON() ([]byte, error) {
	if !s.Valid {
		return []byte("null"), nil
	}
	layout := "2006-01-02T15:04:05-07:00"
	if s.Time.Nanosecond() >= int(time.Microsecond) {
		layout = "2006-01-02T15:04:05.000000-07:00"
	}
	return json.Marshal(s.Time.UTC().Format(layout))
}

// text is s as PostgreSQL can hold it: UTF-8 with no NUL.
func text(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, string(utf8.RuneError)), "\x00", "")
}

// cut is the most of s that is n bytes and no broken character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.Clone(s[:n])
}

// clip is the first n characters of s.
func clip(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}
