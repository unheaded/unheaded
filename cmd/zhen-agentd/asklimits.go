// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import (
	"flag"
	"fmt"
)

// The most one /ask or /ask/stream request may ask for. The GPU serves one
// call at a time, so a request without a limit holds the model for everybody
// until its five minutes are over.
const (
	defaultLimitTurns  = 16
	defaultLimitTokens = 2048
	defaultLimitK      = 20
)

// askLimits are the maxima of -ask-max-turns, -ask-max-tokens and -ask-max-k.
// The zero value means the defaults.
type askLimits struct {
	turns, tokens, k int
}

func registerAskLimitFlags(fs *flag.FlagSet, l *askLimits) {
	fs.IntVar(&l.turns, "ask-max-turns", defaultLimitTurns, "the most max_turns one /api/v1/agent/ask request may name; more is refused with 400")
	fs.IntVar(&l.tokens, "ask-max-tokens", defaultLimitTokens, "the most max_tokens (per turn) one /api/v1/agent/ask request may name; more is refused with 400")
	fs.IntVar(&l.k, "ask-max-k", defaultLimitK, "the most topics (k) one /api/v1/agent/ask request may retrieve; more is refused with 400")
}

// check refuses a limit that would let nothing, or anything, through.
func (l askLimits) check() error {
	for _, f := range []struct {
		name string
		v    int
	}{{"-ask-max-turns", l.turns}, {"-ask-max-tokens", l.tokens}, {"-ask-max-k", l.k}} {
		if f.v < 1 {
			return fmt.Errorf("%s must be at least 1, got %d", f.name, f.v)
		}
	}
	return nil
}

// apply fills in what the request left out, never above a limit, and refuses
// what it names above one: a silent cut would look like a worse answer.
func (l askLimits) apply(req *askRequest) error {
	for _, f := range []struct {
		name         string
		v            *int
		limit, unset int
	}{
		{"max_turns", &req.MaxTurns, pickInt(l.turns, defaultLimitTurns), defaultMaxTurns},
		{"max_tokens", &req.MaxTokens, pickInt(l.tokens, defaultLimitTokens), defaultMaxTokens},
		{"k", &req.K, pickInt(l.k, defaultLimitK), defaultK},
	} {
		if *f.v > f.limit {
			return fmt.Errorf("%s %d is more than this daemon allows (%d)", f.name, *f.v, f.limit)
		}
		*f.v = pickInt(*f.v, min(f.unset, f.limit))
	}
	return nil
}
