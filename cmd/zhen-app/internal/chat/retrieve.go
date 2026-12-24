// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chat

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"unheaded/cmd/zhen-app/internal/outbound"
	"unheaded/pkg/vorclient"
	"unheaded/pkg/vorquery"
)

const (
	maxContentRunes = 10000
	contentCut      = "\n\n…[truncated]"
	// maxLabelRunes is for the few words vor has about a sheet, maxNameBytes
	// for its name, which cannot be cut: the page links to it.
	maxLabelRunes = 500
	maxNameBytes  = 256
)

// Source is a sheet that answers a question. All of it is what vor sent, and
// a sheet can come from anywhere: it is shown, escaped, and given to nobody.
type Source struct {
	ID, Category, Source, Type, Trust, Label, Content string
	// Distance is the rank: vor has no other measure.
	Distance float64
}

// Retriever finds the sheets for a question. Which they are is pkg/vorquery's
// rule, the one zhen-agentd follows as well.
type Retriever struct {
	vor     *vorclient.Client
	index   *vorquery.Index
	listed  *listing
	timeout time.Duration
	turns   chan struct{} // one is held by each retrieval that runs
	log     zerolog.Logger
}

// NewRetriever returns a Retriever whose every retrieval ends at timeout, its
// wait for a turn included. atOnce run at once: a retrieval reads a dozen
// sheets whole to choose from them, and vor's largest are 4 MiB.
func NewRetriever(vor *vorclient.Client, timeout time.Duration, atOnce int, log zerolog.Logger) *Retriever {
	listed := &listing{vor: vor.WithTimeout(timeout)}
	return &Retriever{vor: listed.vor, index: vorquery.NewIndex(listed), listed: listed, timeout: timeout, turns: make(chan struct{}, atOnce), log: log}
}

// listing is vor's listing for the index, and remembers which category each
// name is in. Asked for a bare name, vor may give the stale copy of a sheet
// in an agent's worktree.
type listing struct {
	vor *vorclient.Client

	mu         sync.Mutex
	categories map[string]string
}

func (l *listing) Topics(ctx context.Context) ([]vorclient.TopicSummary, error) {
	topics, err := l.vor.Topics(ctx)
	if err != nil {
		return nil, err
	}
	categories := make(map[string]string, len(topics))
	for _, t := range topics {
		if _, seen := categories[t.Name]; !seen && !vorquery.IsWorktreeCopy(t.Category) {
			categories[t.Name] = t.Category
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.categories = categories
	return topics, nil
}

func (l *listing) category(name string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.categories[name]
}

// Retrieve is at most k sheets, the best first. It may be none: no sheet
// answers the question, or vor does not, and the log then says so.
func (r *Retriever) Retrieve(ctx context.Context, question string, k int) []Source {
	terms := vorquery.SearchTerms(question)
	if len(terms) == 0 {
		return nil
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	select {
	case r.turns <- struct{}{}:
		defer func() { <-r.turns }()
	case <-ctx.Done():
		if caller.Err() == nil {
			r.log.Warn().Msg("no turn to ask vor came in time; the question has no sources")
		}
		return nil
	}
	categories := map[string]string{} // a topic's, as its first hit has it
	search := func(ctx context.Context, q string) ([]vorquery.Topic, error) {
		hits, err := r.vor.Search(ctx, q, vorclient.SearchOptions{})
		found := make([]vorquery.Topic, 0, len(hits))
		for _, h := range hits {
			found = append(found, vorquery.Topic{Name: h.Topic, Category: h.Category})
			if _, seen := categories[h.Topic]; !seen && !vorquery.IsWorktreeCopy(h.Category) {
				categories[h.Topic] = h.Category
			}
		}
		return found, err
	}
	read := map[string]*vorclient.Topic{}
	fetch := func(ctx context.Context, name string) (string, bool) {
		if len(name) > maxNameBytes {
			return "", false
		}
		category, hit := categories[name]
		if !hit {
			category = r.listed.category(name)
		}
		t, err := r.vor.TopicFor(ctx, category, name)
		if err != nil || vorquery.IsWorktreeCopy(t.Category) {
			return "", false
		}
		read[name] = t
		return vorquery.Text(t.Name, t.Category, t.Title, t.Content), true
	}
	names, warn, err := r.index.Select(ctx, terms, k, search, fetch)
	if err == nil {
		err = warn
	}
	if err != nil && caller.Err() == nil {
		r.log.Warn().AnErr("reason", outbound.Reason(err)).Msg("vor did not answer; the question has fewer sources, or none")
	}
	var out []Source
	for _, name := range names {
		t := read[name]
		s := Source{ID: name, Category: clip(t.Category, maxLabelRunes), Source: clip(or(t.SourcePath, name), maxLabelRunes),
			Type: clip(or(t.SourceKind, "embedded"), maxLabelRunes), Trust: clip(or(t.SourceTrust, vorclient.TrustCanonical), maxLabelRunes),
			Label: clip(t.SourceLabel, maxLabelRunes), Content: t.Content, Distance: float64(len(out))}
		if cut := clip(s.Content, maxContentRunes); cut != s.Content {
			s.Content = strings.Clone(cut) + contentCut
		}
		out = append(out, s)
	}
	return out
}

func or(s, other string) string {
	if s == "" {
		return other
	}
	return s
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
