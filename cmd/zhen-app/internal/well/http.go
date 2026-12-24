// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package well

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"unheaded/pkg/httputil"
	"unheaded/pkg/ports"
)

// object is a JSON answer; its keys are written in order of name.
type object map[string]any

// away is what a route says without a Well.
type away struct {
	status int
	word   string
	list   string // the key the page looks for rows under, or ""
}

var (
	noConversations = away{http.StatusOK, "The Well is not connected", "conversations"}
	noResults       = away{http.StatusOK, "The Well is not connected", "results"}
	noRows          = away{http.StatusServiceUnavailable, "The Well not connected", "rows"}
	noBoard         = away{http.StatusServiceUnavailable, "The Well not connected", ""}
	noRemember      = away{http.StatusServiceUnavailable, "The Well is not connected — cannot persist memories", ""}
	noForget        = away{http.StatusServiceUnavailable, "The Well is not connected", ""}
)

func (a away) refuse(w http.ResponseWriter, status int, word string) {
	body := object{"error": word}
	if a.list != "" {
		body[a.list] = []any{}
	}
	httputil.WriteJSON(w, status, body)
}

// failed answers a statement that did not run. The reason is in the log.
func (a away) failed(w http.ResponseWriter, err error) {
	if errors.Is(err, errAway) {
		a.refuse(w, a.status, a.word)
		return
	}
	a.refuse(w, http.StatusInternalServerError, "well_error")
}

// limit is the request's limit, at most most. It answers 400 itself.
func (a away) limit(w http.ResponseWriter, r *http.Request, usual, most int) (int, bool) {
	if !r.URL.Query().Has("limit") {
		return usual, true
	}
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil && !errors.Is(err, strconv.ErrRange) || n < 0 {
		a.refuse(w, http.StatusBadRequest, "limit must be a whole number, 0 or more")
		return 0, false
	}
	return min(n, most), true
}

// param is a query parameter as the Well can take it.
func param(r *http.Request, name string) string {
	return strings.TrimSpace(text(r.URL.Query().Get(name)))
}

// Conversations is GET /api/v1/conversations: the newest messages.
func (s *Store) Conversations(w http.ResponseWriter, r *http.Request) {
	if s.zhen.ready() == nil {
		noConversations.failed(w, errAway)
		return
	}
	limit, ok := noConversations.limit(w, r, 50, 200)
	if !ok {
		return
	}
	rows, err := s.conversations(r.Context(), "list conversations", conversationsSQL, false, s.maxSaved, limit)
	if err != nil {
		noConversations.failed(w, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, object{"conversations": rows, "total": len(rows)})
}

// SearchConversations is GET /api/v1/conversations/search: full-text search,
// best match first. The rows are under two keys: "results", as the Python app
// has always answered, and "conversations", which is the one the page reads.
func (s *Store) SearchConversations(w http.ResponseWriter, r *http.Request) {
	if s.zhen.ready() == nil {
		noResults.failed(w, errAway)
		return
	}
	q := param(r, "q")
	if q == "" {
		noResults.refuse(w, http.StatusBadRequest, "q parameter required")
		return
	}
	limit, ok := noResults.limit(w, r, 20, 100)
	if !ok {
		return
	}
	rows, err := s.conversations(r.Context(), "search conversations", searchSQL, true, q, s.maxSaved, limit)
	if err != nil {
		noResults.failed(w, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, object{"query": q, "results": rows, "conversations": rows, "total": len(rows)})
}

// RecentActions is GET /api/v1/audit/recent: the newest audit rows, of the
// types that begin with action_type when it is given.
func (s *Store) RecentActions(w http.ResponseWriter, r *http.Request) {
	if s.zhen.ready() == nil {
		noRows.failed(w, errAway)
		return
	}
	limit, ok := noRows.limit(w, r, 25, 200)
	if !ok {
		return
	}
	rows, err := s.actions(r.Context(), param(r, "action_type"), limit)
	if err != nil {
		noRows.failed(w, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, object{"rows": rows, "limit": limit})
}

// RecentRuns is GET /api/v1/runbooks/recent: the newest runbook executions.
func (s *Store) RecentRuns(w http.ResponseWriter, r *http.Request) {
	if s.zhen.ready() == nil {
		noRows.failed(w, errAway)
		return
	}
	limit, ok := noRows.limit(w, r, 10, 50)
	if !ok {
		return
	}
	rows, err := s.runs(r.Context(), limit)
	if err != nil {
		noRows.failed(w, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, object{"rows": rows})
}

// BoardSummary is GET /api/v1/kanban/summary: cards in each column and the ten
// changed last, from the board's own database.
func (s *Store) BoardSummary(w http.ResponseWriter, r *http.Request) {
	counts, err := s.boardCounts(r.Context())
	if err != nil {
		noBoard.failed(w, err)
		return
	}
	recent, err := s.boardRecent(r.Context())
	if err != nil {
		noBoard.failed(w, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, object{
		"counts": counts, "total": total(counts), "recent_tasks": recent,
		"kanban_url": fmt.Sprintf("http://localhost:%d", ports.KanbanApp),
	})
}

// body reads a request of at most most bytes into v. It answers 400 or 413
// itself.
func (a away) body(w http.ResponseWriter, r *http.Request, most int, v any) bool {
	status, err := httputil.ReadJSON(w, r, int64(most), v)
	switch {
	case err == nil:
		return true
	case status == http.StatusRequestEntityTooLarge:
		a.refuse(w, status, fmt.Sprintf("the request is over %d bytes (ZHEN_MAX_BODY_BYTES)", most))
	default:
		a.refuse(w, status, "the body must be a JSON object with fields of the right type")
	}
	return false
}

// Remember is POST /api/v1/remember: it keeps a question and its answer. A
// body may be maxBody bytes, the two texts together Config.MaxSaved: PostgreSQL
// makes no tsvector of a very large text, and one such row fails every recall.
func (s *Store) Remember(maxBody int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.zhen.ready() == nil {
			noRemember.failed(w, errAway)
			return
		}
		var in struct{ Question, Answer, Model string }
		if !noRemember.body(w, r, maxBody, &in) {
			return
		}
		question, answer := strings.TrimSpace(text(in.Question)), strings.TrimSpace(text(in.Answer))
		if question == "" || answer == "" {
			noRemember.refuse(w, http.StatusBadRequest, "question and answer required")
			return
		}
		if n := len(question) + len(answer); n > s.maxSaved {
			noRemember.refuse(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("This question and answer are too long to remember: %d bytes, and at most %d are kept.", n, s.maxSaved))
			return
		}
		id, err := s.remember(r.Context(), question, answer, text(in.Model))
		if err != nil {
			noRemember.failed(w, err)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, object{"status": "remembered", "memory_id": id})
	})
}

// Forget is POST /api/v1/forget: it removes a memory by its id.
func (s *Store) Forget(maxBody int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.zhen.ready() == nil {
			noForget.failed(w, errAway)
			return
		}
		var in struct {
			ID json.Number `json:"memory_id"`
		}
		if !noForget.body(w, r, maxBody, &in) {
			return
		}
		if in.ID == "" {
			noForget.refuse(w, http.StatusBadRequest, "memory_id required")
			return
		}
		id, err := in.ID.Int64()
		if err != nil || id < 1 {
			noForget.refuse(w, http.StatusBadRequest, "memory_id must be a whole number over 0")
			return
		}
		if err := s.forget(r.Context(), id); err != nil {
			noForget.failed(w, err)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, object{"status": "forgotten", "memory_id": id})
	})
}
