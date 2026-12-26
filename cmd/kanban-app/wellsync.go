// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// The Well is the board, and this process is one of its writers: zhen-agentd's
// worker moves cards, the Champion and an SQL seed write them, a commit hook
// links commits. wellSync asks the Well at every interval for one short text
// that differs after any change (KanbanStore.Digest); only when it differs
// are the cards read again, and the open pages are told what is new. One
// question per interval for the process, however many pages are open: the
// pages hang on this process's stream, never on the Well.

// envWellPoll is how often the Well is asked: a duration above zero, 2s
// unless set.
const (
	envWellPoll     = "KANBAN_WELL_POLL_INTERVAL"
	defaultWellPoll = 2 * time.Second
)

// wellPollFloor is the least time one question may take before the board
// says the Well does not answer.
const wellPollFloor = 5 * time.Second

// maxCardEvents is the most changes told one by one. More at once (a seed)
// are one board.reload: a page's queue holds ten events.
const maxCardEvents = 5

// Stream events beside task.*.
const (
	eventBoardReload = "board.reload" // the page reads the whole board again
	eventBoardState  = "board.state"  // boardState: read-only or not
)

func wellPollInterval() (time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(envWellPoll))
	if v == "" {
		return defaultWellPoll, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s=%q: want a duration above zero, such as 2s", envWellPoll, v)
	}
	return d, nil
}

// boardState is what the pages are told of the Well.
type boardState struct {
	ReadOnly bool       `json:"read_only"`
	Reason   string     `json:"reason,omitempty"`
	AsOf     *time.Time `json:"as_of,omitempty"` // when the cards were last known to be the Well's
}

const readOnlyReason = "read-only: the Well does not answer, so nothing is saved"

type wellSync struct {
	every time.Duration
	store TaskStore
	board *boardCopy
	tell  func(eventType string, data interface{})

	// digest and gen are the Well's text and the copy's generation at the
	// last whole read; only step uses them.
	digest string
	gen    uint64

	mu    sync.Mutex
	down  bool
	asOf  time.Time
	asked int // questions put to the Well, for the tests
}

func (y *wellSync) state() boardState {
	y.mu.Lock()
	defer y.mu.Unlock()
	if !y.down {
		return boardState{}
	}
	s := boardState{ReadOnly: true, Reason: readOnlyReason}
	if !y.asOf.IsZero() {
		at := y.asOf
		s.AsOf = &at
	}
	return s
}

// set records whether the Well answered and tells the pages when that is new.
func (y *wellSync) set(err error) {
	y.mu.Lock()
	was := y.down
	y.down = err != nil
	if err == nil {
		y.asOf = time.Now().UTC()
	}
	y.mu.Unlock()
	if was == (err != nil) {
		return
	}
	if err != nil {
		log.Warn().Err(err).Msg("the Well does not answer: the board is read-only")
	} else {
		log.Info().Msg("the Well answers: the board can be written")
	}
	y.tell(eventBoardState, y.state())
}

// run asks now and at every interval until ctx ends.
func (y *wellSync) run(ctx context.Context) {
	t := time.NewTicker(y.every)
	defer t.Stop()
	for ctx.Err() == nil {
		y.step(ctx)
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}

// step asks once, and reads the cards when something changed.
func (y *wellSync) step(ctx context.Context) {
	err := y.renew(ctx)
	if ctx.Err() == nil {
		y.set(err)
	}
}

func (y *wellSync) renew(ctx context.Context) error {
	gen := y.board.generation() // before the reads: see boardCopy.replace
	digest, err := y.askDigest(ctx)
	if err != nil {
		return err
	}
	if digest != "" && digest == y.digest && gen == y.gen && y.board.isLoaded() {
		return nil
	}
	cards, err := y.store.GetAllTasks()
	if err != nil {
		return err
	}
	news, first, ok := y.board.replace(cards, gen)
	if !ok {
		return nil // a save of ours came between: the next step reads again
	}
	// The digest was taken before the cards: a change in between is read
	// again at the next step, never missed.
	y.digest, y.gen = digest, gen
	switch {
	case first || len(news) > maxCardEvents:
		y.tell(eventBoardReload, map[string]int{"changes": len(news)})
	default:
		for _, n := range news {
			y.tell(n.kind, n.task)
		}
	}
	return nil
}

// askDigest is "" for a store without one (a test's): then every step reads
// the cards.
func (y *wellSync) askDigest(ctx context.Context) (string, error) {
	y.mu.Lock()
	y.asked++
	y.mu.Unlock()
	d, ok := y.store.(digester)
	if !ok {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, max(y.every, wellPollFloor))
	defer cancel()
	digest, err := d.Digest(ctx)
	if errors.Is(err, errNoDigest) {
		return "", nil
	}
	return digest, err
}

// watchWell starts the loop with the interval of the environment. main calls
// it; a server a test builds asks nothing by itself.
func (s *Server) watchWell() error {
	d, err := wellPollInterval()
	if err != nil {
		return err
	}
	s.sync = s.newWellSync(d)
	go s.sync.run(s.ctx)
	return nil
}

func (s *Server) newWellSync(every time.Duration) *wellSync {
	return &wellSync{every: every, store: s.store, board: s.boardCopy(), tell: s.broadcastUpdate}
}

// boardCopy is the copy the pages read.
func (s *Server) boardCopy() *boardCopy {
	if s.taskManager != nil {
		return &s.taskManager.boardCopy
	}
	return &s.copy
}

// boardState is what the pages are told: read-only while the Well does not
// answer, or when there is no database at all.
func (s *Server) boardState() boardState {
	if s.sync != nil {
		if st := s.sync.state(); st.ReadOnly {
			return st
		}
	}
	if !s.writable() {
		return boardState{ReadOnly: true, Reason: "read-only: no database, so writes are refused"}
	}
	return boardState{}
}
