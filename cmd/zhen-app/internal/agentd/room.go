// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package agentd

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// room bounds how many calls run at once, in all and for each person. A call
// that finds no place is refused and does not wait: it would only hold a
// connection as well.
type room struct {
	all, each int

	mu      sync.Mutex
	running []*running // in the order they began
}

type running struct {
	subject, name string
	began         time.Time
}

func newRoom(all, each int) *room { return &room{all: all, each: each} }

func (r *room) enter(subject, name string) (leave func(), err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	own := 0
	for _, c := range r.running {
		if c.subject == subject {
			own++
		}
	}
	switch {
	case own >= r.each:
		return nil, ErrPersonFull
	case len(r.running) >= r.all:
		return nil, ErrFull
	}
	me := &running{subject: subject, name: name, began: time.Now()}
	r.running = append(r.running, me)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.running = slices.DeleteFunc(r.running, func(c *running) bool { return c == me })
	}, nil
}

func (r *room) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.running))
	for _, c := range r.running {
		out = append(out, fmt.Sprintf("%s for %s, %s", c.name, c.subject, time.Since(c.began).Round(time.Second)))
	}
	return out
}
