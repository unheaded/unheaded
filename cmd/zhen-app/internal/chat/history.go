// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chat

import (
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"unheaded/pkg/zhenrag"
)

const (
	maxTurns    = 2 * 10 // a question and its answer are two
	maxSessions = 100
	// maxSessionsEach is one person's. The page has a new one at each load.
	maxSessionsEach = 10
	// replayedTurns is how many of them go along with the next question.
	replayedTurns = 2 * 2
)

// session is one conversation: the browser's name for it, and whose it is.
type session struct{ person, id string }

// turn is what one side said.
type turn struct{ role, text string }

// history is the conversations of this run of the program, in memory. What
// it holds is ready to go back to the model: no turn is over its cap, and
// none has a tool call in it (gate G7).
type history struct {
	maxBytes int // of a turn

	mu       sync.Mutex
	sessions map[session][]turn
	order    []session // the oldest first
}

func newHistory(maxBytes int) *history {
	return &history{maxBytes: maxBytes, sessions: map[session][]turn{}}
}

// last is the newest n turns, the oldest of them first.
func (h *history) last(s session, n int) []turn {
	h.mu.Lock()
	defer h.mu.Unlock()
	turns := h.sessions[s]
	return append([]turn(nil), turns[max(0, len(turns)-n):]...)
}

// add keeps a question and its answer. A new session past a person's own number
// pushes out their oldest, and one past the number of all the oldest of all.
func (h *history) add(s session, question, answer string) {
	pair := []turn{{"user", h.clean(question)}, {"assistant", h.clean(answer)}}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, known := h.sessions[s]; !known {
		var own []int // where the person's others are in the order
		for i, o := range h.order {
			if o.person == s.person {
				own = append(own, i)
			}
		}
		switch {
		case len(own) >= maxSessionsEach:
			h.drop(own[0])
		case len(h.order) >= maxSessions:
			h.drop(0)
		}
		h.order = append(h.order, s)
	}
	turns := append(h.sessions[s], pair...)
	h.sessions[s] = append([]turn(nil), turns[max(0, len(turns)-maxTurns):]...)
}

// drop forgets the session at i of the order.
func (h *history) drop(i int) {
	delete(h.sessions, h.order[i])
	h.order = slices.Delete(h.order, i, i+1)
}

// clean strips before it cuts: half a payload no longer looks like one.
func (h *history) clean(text string) string {
	text = strings.TrimSpace(zhenrag.StripToolCallJSON(text))
	if len(text) <= h.maxBytes {
		return text
	}
	end := h.maxBytes
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return strings.Clone(text[:end])
}
