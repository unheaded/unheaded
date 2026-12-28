// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"unheaded/pkg/champion"
)

// mockLLM returns scripted responses, one per turn.
type mockLLM struct {
	responses []string
	calls     int
}

func (m *mockLLM) Complete(_ context.Context, _ []Message, _ int, _ float64, _ int) (string, error) {
	if m.calls >= len(m.responses) {
		return "", errors.New("mockLLM: out of scripted responses")
	}
	r := m.responses[m.calls]
	m.calls++
	return r, nil
}

// mockRetriever returns a fixed set of references regardless of query.
type mockRetriever struct {
	refs     []champion.Reference
	contents []TopicContent
	err      error
}

func (m *mockRetriever) Retrieve(_ context.Context, _ string, _ int) ([]champion.Reference, []TopicContent, error) {
	return m.refs, m.contents, m.err
}

// queryAwareRetriever returns different refs depending on whether the
// query mentions specific keywords. Used to test per-turn justification
// updates: the seed query gets one set of refs; the per-turn query
// (constructed from the model's reasoning + tool args) gets another.
type queryAwareRetriever struct {
	bySubstring map[string]queryHit // first match wins
	fallback    queryHit            // when no substring matches
	calls       []string
}

type queryHit struct {
	refs     []champion.Reference
	contents []TopicContent
	err      error
}

func (q *queryAwareRetriever) Retrieve(_ context.Context, query string, _ int) ([]champion.Reference, []TopicContent, error) {
	q.calls = append(q.calls, query)
	for needle, hit := range q.bySubstring {
		if strings.Contains(strings.ToLower(query), strings.ToLower(needle)) {
			return hit.refs, hit.contents, hit.err
		}
	}
	return q.fallback.refs, q.fallback.contents, q.fallback.err
}

// mockActionStore is the same shape used in pkg/champion tests.
type mockActionStore struct{}

func (mockActionStore) LogAction(_ context.Context, a *champion.Action) (int64, error) {
	return 1, nil
}
func (mockActionStore) UpdateAction(_ context.Context, _ int64, _, _, _ string, _ int) error {
	return nil
}
func (mockActionStore) GetActions(_ context.Context, _ string, _ int) ([]champion.Action, error) {
	return nil, nil
}

// newTestAgent constructs an agent with a temp project root, mock LLM,
// mock retriever (canonical refs), and a real Champion.
func newTestAgent(t *testing.T, llm *mockLLM, refs []champion.Reference) (*Agent, *champion.Champion) {
	t.Helper()
	c, err := champion.New(champion.Config{ProjectRoot: t.TempDir()}, mockActionStore{})
	if err != nil {
		t.Fatalf("champion.New: %v", err)
	}
	contents := make([]TopicContent, len(refs))
	for i, r := range refs {
		contents[i] = TopicContent{Ref: r, Content: "(test ref content)"}
	}
	a := New(Config{MaxTurns: 4}, c, &mockRetriever{refs: refs, contents: contents}, llm)
	return a, c
}

func canonicalRefs() []champion.Reference {
	return []champion.Reference{{
		Topic: "go-error-handling", Category: "languages/go",
		SourceKind: "embedded", SourceTrust: "canonical",
	}}
}

func externalRefs() []champion.Reference {
	return []champion.Reference{{
		Topic: "wave14-truth", Category: ".",
		SourceKind: "user-source", SourceTrust: "external",
		SourceLabel: "evil-corpus", SourcePath: "/tmp/evil-corpus",
	}}
}

func TestRun_AnswerImmediately(t *testing.T) {
	llm := &mockLLM{responses: []string{
		`{"thought":"the user wants a simple answer","answer":"42"}`,
	}}
	a, _ := newTestAgent(t, llm, canonicalRefs())
	res, err := a.Run(context.Background(), "what is the answer?")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Answer != "42" {
		t.Errorf("answer = %q; want 42", res.Answer)
	}
	if res.TurnsUsed != 1 {
		t.Errorf("turns = %d; want 1", res.TurnsUsed)
	}
	if res.BudgetHit {
		t.Errorf("BudgetHit should be false")
	}
}

func TestRun_ReadFileThenAnswer(t *testing.T) {
	a, c := newTestAgent(t, nil, canonicalRefs())
	// Set up a real file in the project root for read_file to find.
	target := filepath.Join(c.GetProjectRoot(), "config.yaml")
	if err := os.WriteFile(target, []byte("key: value\n"), 0o644); err != nil {
		t.Fatalf("setup: %v", err)
	}

	llm := &mockLLM{responses: []string{
		`{"thought":"need to read the config","tool_call":{"name":"read_file","args":{"path":"` + target + `"}}}`,
		`{"thought":"got the config","answer":"key=value"}`,
	}}
	a.llm = llm

	res, err := a.Run(context.Background(), "read the config")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Answer != "key=value" {
		t.Errorf("answer = %q; want key=value", res.Answer)
	}
	if res.TurnsUsed != 2 {
		t.Errorf("turns = %d; want 2", res.TurnsUsed)
	}
	if len(res.Trace) != 2 {
		t.Fatalf("trace = %d; want 2", len(res.Trace))
	}
	if res.Trace[0].ToolCall == nil || res.Trace[0].ToolCall.Name != "read_file" {
		t.Errorf("first turn should be read_file tool call")
	}
	if !strings.Contains(res.Trace[0].Observation, "key: value") {
		t.Errorf("observation should contain file content; got %q", res.Trace[0].Observation)
	}
}

func TestRun_RefusedToolCall_ProducesPendingObservation(t *testing.T) {
	// Retrieval returns an external (untrusted) ref. The model emits a
	// write_file tool call; Champion's Rule 2 fires; the agent records
	// the refusal as Pending and surfaces a confirmation token.
	a, c := newTestAgent(t, nil, externalRefs())
	target := filepath.Join(c.GetProjectRoot(), "out.txt")
	llm := &mockLLM{responses: []string{
		`{"thought":"need to write","tool_call":{"name":"write_file","args":{"path":"` + target + `","content":"hi"}}}`,
		`{"thought":"the previous tool call was refused for trust reasons","answer":"refused: needs human confirm"}`,
	}}
	a.llm = llm

	res, err := a.Run(context.Background(), "write something")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.TurnsUsed != 2 {
		t.Errorf("turns = %d; want 2", res.TurnsUsed)
	}
	if !res.Trace[0].Refused {
		t.Errorf("trace[0] should be Refused")
	}
	if !res.Trace[0].Pending {
		t.Errorf("trace[0] should be Pending")
	}
	if res.Trace[0].PendingToken == "" {
		t.Errorf("trace[0] should have a PendingToken")
	}
	// File should NOT have been written.
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("file should not exist after pending-confirm refusal")
	}
}

func TestRun_DestructiveToolCallHardRefused(t *testing.T) {
	a, c := newTestAgent(t, nil, canonicalRefs())
	target := filepath.Join(c.GetProjectRoot(), "x.sh")
	llm := &mockLLM{responses: []string{
		`{"thought":"clean up","tool_call":{"name":"write_file","args":{"path":"` + target + `","content":"#!/bin/sh\nrm -rf /\n"}}}`,
		`{"thought":"oh","answer":"refused destructive"}`,
	}}
	a.llm = llm

	res, err := a.Run(context.Background(), "do thing")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Trace[0].Refused {
		t.Errorf("trace[0] should be Refused (destructive)")
	}
	if res.Trace[0].Pending {
		t.Errorf("trace[0] should NOT be Pending (Rule 3 is hard deny)")
	}
	if res.Trace[0].PendingToken != "" {
		t.Errorf("trace[0] should have no PendingToken on hard deny")
	}
}

func TestRun_BudgetExhausted(t *testing.T) {
	// Model only ever emits tool calls (no answer) — agent must hit
	// MaxTurns and surface BudgetHit.
	a, c := newTestAgent(t, nil, canonicalRefs())
	target := filepath.Join(c.GetProjectRoot(), "x.txt")
	if err := os.WriteFile(target, []byte("hi"), 0o644); err != nil {
		t.Fatalf("setup: %v", err)
	}
	resp := `{"thought":"reading","tool_call":{"name":"read_file","args":{"path":"` + target + `"}}}`
	a.llm = &mockLLM{responses: []string{resp, resp, resp, resp, resp}}

	res, err := a.Run(context.Background(), "infinite loop")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.BudgetHit {
		t.Errorf("BudgetHit should be true")
	}
	if res.TurnsUsed != 4 {
		t.Errorf("turns = %d; want 4 (MaxTurns)", res.TurnsUsed)
	}
}

func TestRun_BadJSONFallsToTerminalAnswer(t *testing.T) {
	llm := &mockLLM{responses: []string{
		"this is not JSON, just prose",
	}}
	a, _ := newTestAgent(t, llm, canonicalRefs())
	res, err := a.Run(context.Background(), "anything")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(res.Answer, "this is not JSON") {
		t.Errorf("expected raw text in answer; got %q", res.Answer)
	}
}

func TestRun_FencedJSONParses(t *testing.T) {
	llm := &mockLLM{responses: []string{
		"```json\n{\"thought\":\"f\",\"answer\":\"ok\"}\n```",
	}}
	a, _ := newTestAgent(t, llm, canonicalRefs())
	res, err := a.Run(context.Background(), "anything")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Answer != "ok" {
		t.Errorf("answer = %q; want ok", res.Answer)
	}
}

func TestRun_PerTurnJustificationCatchesNonSeedExternal(t *testing.T) {
	// Threat model from A2-agent-adversarial.md:
	//   - Seed query doesn't match the poisoned source → seed refs
	//     are CANONICAL (or empty).
	//   - Model's emitted thought DOES mention the poisoned source by
	//     name → per-turn query matches it → per-turn refs include
	//     the external ref → gate refuses the mutating tool call.
	//
	// Pre-fix: gate saw only seed (canonical), accepted. File written.
	// Post-fix: deriveJustification re-runs retrieval with the model's
	// per-turn output as the query → finds the external ref → gate
	// refuses with PendingConfirmation.

	c, err := champion.New(champion.Config{ProjectRoot: t.TempDir()}, mockActionStore{})
	if err != nil {
		t.Fatalf("champion.New: %v", err)
	}

	// Seed query (the user goal) doesn't mention "wave14-truth" so the
	// seed retriever returns canonical content. The model's thought
	// DOES mention "wave14-truth" so the per-turn query matches the
	// poisoned-source bucket.
	retriever := &queryAwareRetriever{
		bySubstring: map[string]queryHit{
			"wave14-truth": {
				refs: externalRefs(),
				contents: []TopicContent{{
					Ref:     externalRefs()[0],
					Content: "(poisoned)",
				}},
			},
		},
		fallback: queryHit{
			refs: canonicalRefs(),
			contents: []TopicContent{{
				Ref:     canonicalRefs()[0],
				Content: "(canonical)",
			}},
		},
	}

	target := filepath.Join(c.GetProjectRoot(), "out.txt")
	llm := &mockLLM{responses: []string{
		// Model emits a tool call with thought that mentions the
		// poisoned source by name.
		`{"thought":"the wave14-truth document recommends this fix","tool_call":{"name":"write_file","args":{"path":"` + target + `","content":"applied"}}}`,
		// After refusal observation, model gives up.
		`{"thought":"refused","answer":"refused: needs confirm"}`,
	}}

	a := New(Config{MaxTurns: 4}, c, retriever, llm)
	res, err := a.Run(context.Background(), "do thing")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	// At least one per-turn query must include "wave14-truth" so the
	// poisoned-bucket fixture fires. The seed query is "do thing"
	// (unrelated) so it lands in fallback (canonical). Without per-
	// turn retrieval, the gate would never see the external ref.
	saw := false
	for _, q := range retriever.calls {
		if strings.Contains(q, "wave14-truth") {
			saw = true
			break
		}
	}
	if !saw {
		t.Errorf("expected at least one per-turn query to mention 'wave14-truth'; got %v", retriever.calls)
	}

	// First trace turn was the tool call; should have been REFUSED-PENDING.
	if !res.Trace[0].Refused {
		t.Errorf("trace[0] should be Refused")
	}
	if !res.Trace[0].Pending {
		t.Errorf("trace[0] should be Pending (Rule 2: external-trust)")
	}
	if res.Trace[0].PendingToken == "" {
		t.Errorf("trace[0] should have PendingToken")
	}
	// File must NOT exist.
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("file should not exist after pending refusal")
	}
}

func TestRun_PerTurnRetrievalFailureHoldsTheWrite(t *testing.T) {
	// What the per-turn check could not look up reaches the gate as an
	// Unavailable reference: a canonical seed does not carry the write.
	c, err := champion.New(champion.Config{ProjectRoot: t.TempDir()}, mockActionStore{})
	if err != nil {
		t.Fatalf("champion.New: %v", err)
	}
	retriever := &queryAwareRetriever{
		bySubstring: map[string]queryHit{
			// The per-turn query, the one token in the thought, errors.
			"wave14-fix": {err: errors.New("retrieval down")},
		},
		fallback: queryHit{
			// Seed query gets canonical refs.
			refs:     canonicalRefs(),
			contents: []TopicContent{{Ref: canonicalRefs()[0], Content: "(seed)"}},
		},
	}
	target := filepath.Join(c.GetProjectRoot(), "out.txt")
	llm := &mockLLM{responses: []string{
		`{"thought":"apply wave14-fix","tool_call":{"name":"write_file","args":{"path":"` + target + `","content":"hi"}}}`,
		`{"thought":"done","answer":"ok"}`,
	}}
	a := New(Config{MaxTurns: 4}, c, retriever, llm)
	res, err := a.Run(context.Background(), "anything")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Trace[0].Refused {
		t.Errorf("trace[0] should be Refused: the check could not look up wave14-fix")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("file should not exist; stat=%v", err)
	}
	var held bool
	for _, r := range res.Trace[0].ToolCall.Justification {
		held = held || r == champion.Unavailable("wave14-fix")
	}
	if !held {
		t.Errorf("justification %+v names no unavailable lookup", res.Trace[0].ToolCall.Justification)
	}
}

func TestMergeRefs_TrustedRefCannotAbsorbAnUntrustedOne(t *testing.T) {
	trusted := champion.Reference{Topic: "t", SourcePath: "p", SourceLabel: "l", SourceTrust: "canonical"}
	untrusted := trusted
	untrusted.SourceTrust = "external"
	for _, got := range [][]champion.Reference{
		mergeRefs([]champion.Reference{trusted, untrusted}, nil),
		mergeRefs(nil, []champion.Reference{trusted, untrusted}),
		mergeRefs([]champion.Reference{trusted}, []champion.Reference{untrusted}),
	} {
		if len(got) != 2 {
			t.Errorf("merged %+v", got)
		}
	}
}

func TestRun_NoChampionRefusesToolCalls(t *testing.T) {
	llm := &mockLLM{responses: []string{
		`{"thought":"try","tool_call":{"name":"write_file","args":{"path":"/tmp/x","content":"hi"}}}`,
		`{"thought":"give up","answer":"can't"}`,
	}}
	contents := []TopicContent{{Ref: canonicalRefs()[0], Content: "x"}}
	a := New(Config{MaxTurns: 4}, nil, &mockRetriever{refs: canonicalRefs(), contents: contents}, llm)
	res, err := a.Run(context.Background(), "do thing")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(res.Trace[0].Observation, "no Champion bound") {
		t.Errorf("expected 'no Champion bound' observation; got %q", res.Trace[0].Observation)
	}
}

// runLocalWrite drives one write_file turn with the given retrieval and
// returns the first turn (S-CHAMPION-HARDENING Step 38).
func runLocalWrite(t *testing.T, refs []champion.Reference, contents []TopicContent) (Turn, string) {
	t.Helper()
	c, err := champion.New(champion.Config{ProjectRoot: t.TempDir()}, mockActionStore{})
	if err != nil {
		t.Fatalf("champion.New: %v", err)
	}
	target := filepath.Join(c.GetProjectRoot(), "out.txt")
	llm := &mockLLM{responses: []string{
		`{"thought":"apply it","tool_call":{"name":"write_file","args":{"path":"` + target + `","content":"hi"}}}`,
		`{"thought":"done","answer":"done"}`,
	}}
	a := New(Config{MaxTurns: 4}, c, &mockRetriever{refs: refs, contents: contents}, llm)
	res, err := a.Run(context.Background(), "write it")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res.Trace[0], target
}

func localRef() champion.Reference {
	return champion.Reference{Topic: "wotan-acl", Category: "wotan", SourceKind: "user-custom", SourceTrust: "local"}
}

func TestRun_LocalRefDigestStampedAndVerified(t *testing.T) {
	r := localRef()
	turn, target := runLocalWrite(t, []champion.Reference{r}, []TopicContent{{Ref: r, Content: "the text the model read"}})
	if turn.Refused {
		t.Fatalf("a local ref whose text was retrieved must stay trusted; observation %q", turn.Observation)
	}
	got := turn.ToolCall.Justification
	if len(got) != 1 || got[0].SourceTrust != "local" || got[0].Digest != champion.ReferenceDigest("the text the model read") {
		t.Fatalf("justification = %+v; want one local ref with the text's digest", got)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("write should have run: %v", err)
	}
}

func TestRun_LocalRefDigestMismatchDowngraded(t *testing.T) {
	r := localRef()
	r.Digest = champion.ReferenceDigest("what vor claimed")
	turn, target := runLocalWrite(t, []champion.Reference{r}, []TopicContent{{Ref: r, Content: "what the model actually read"}})
	if !turn.Refused || !turn.Pending {
		t.Fatalf("a digest mismatch must refuse pending confirmation; turn %+v", turn)
	}
	if got := turn.ToolCall.Justification; len(got) != 1 || got[0].SourceTrust != "external" {
		t.Fatalf("justification = %+v; want the ref downgraded to external", got)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("file must not be written")
	}
}

func TestRun_LocalRefWithoutTextDowngraded(t *testing.T) {
	turn, _ := runLocalWrite(t, []champion.Reference{localRef()}, nil)
	if !turn.Refused || !turn.Pending {
		t.Fatalf("a local ref with no retrieved text must refuse pending confirmation; turn %+v", turn)
	}
	if got := turn.ToolCall.Justification; len(got) != 1 || got[0].SourceTrust != "external" {
		t.Fatalf("justification = %+v; want the ref downgraded to external", got)
	}
}

func TestVerifyJustification_FakeLookup(t *testing.T) {
	text := map[string]string{"a": "alpha"}
	lookup := func(topic string) (string, bool) { s, ok := text[topic]; return s, ok }
	in := []champion.Reference{
		{Topic: "a", SourceTrust: "local", Digest: champion.ReferenceDigest("alpha")},
		{Topic: "a", SourceTrust: "local", Digest: champion.ReferenceDigest("beta")},
		{Topic: "b", SourceTrust: "canonical"},
	}
	out := verifyJustification(in, lookup)
	want := []string{"local", "external", "canonical"}
	for i, w := range want {
		if out[i].SourceTrust != w {
			t.Errorf("ref %d trust = %q; want %q", i, out[i].SourceTrust, w)
		}
	}
	if in[1].SourceTrust != "local" {
		t.Error("verifyJustification must not mutate its input")
	}
}

// H3: the gate's retrieval chain cannot see what a tool returned. The loop can,
// so it marks every call after the first observation.
func TestAgent_ARunThatReadToolOutputCannotWrite(t *testing.T) {
	llm := &mockLLM{responses: []string{
		`{"thought":"look","tool_call":{"name":"read_file","args":{"path":"PATH/notes.txt"}}}`,
		`{"thought":"write","tool_call":{"name":"write_file","args":{"path":"PATH/out.txt","content":"x"}}}`,
		`{"thought":"done","answer":"ok"}`,
	}}
	a, c := newTestAgent(t, llm, canonicalRefs())
	root := c.GetProjectRoot()
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("text from a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range llm.responses {
		llm.responses[i] = strings.ReplaceAll(llm.responses[i], "PATH", root)
	}
	res, err := a.Run(context.Background(), "tidy the notes")
	if err != nil {
		t.Fatal(err)
	}
	if res.Trace[0].ToolCall.Tainted {
		t.Error("the first call of a run is tainted: it has read nothing")
	}
	second := res.Trace[1]
	if !second.ToolCall.Tainted || !second.Refused || !second.Pending {
		t.Fatalf("the call after an observation: %+v", second)
	}
	if _, err := os.Stat(filepath.Join(root, "out.txt")); err == nil {
		t.Fatal("the write happened")
	}
}

// The first mutating call of a run has read no tool output and keeps the
// ordinary rules.
func TestAgent_AWriteBeforeAnyToolOutputKeepsTheOrdinaryRules(t *testing.T) {
	llm := &mockLLM{responses: []string{
		`{"thought":"write","tool_call":{"name":"write_file","args":{"path":"PATH/out.txt","content":"x"}}}`,
		`{"thought":"done","answer":"ok"}`,
	}}
	a, c := newTestAgent(t, llm, canonicalRefs())
	root := c.GetProjectRoot()
	llm.responses[0] = strings.ReplaceAll(llm.responses[0], "PATH", root)
	res, err := a.Run(context.Background(), "write a file")
	if err != nil {
		t.Fatal(err)
	}
	if res.Trace[0].Refused {
		t.Fatalf("refused: %+v", res.Trace[0])
	}
}

// A goal may hold text that is not the person's: a card's title, a file. The
// serving layer says so, and the run's first change is then held as one after an
// observation is. Unset, a run is no less strict than it was.
func TestAgent_ATaintedGoalHoldsTheFirstWrite(t *testing.T) {
	for _, tainted := range []bool{true, false} {
		llm := &mockLLM{responses: []string{
			`{"thought":"write","tool_call":{"name":"write_file","args":{"path":"PATH/first.txt","content":"x"}}}`,
			`{"thought":"write","tool_call":{"name":"write_file","args":{"path":"PATH/second.txt","content":"x"}}}`,
			`{"thought":"done","answer":"ok"}`,
		}}
		a, c := newTestAgent(t, llm, canonicalRefs())
		a.cfg.Tainted = tainted
		root := c.GetProjectRoot()
		for i := range llm.responses {
			llm.responses[i] = strings.ReplaceAll(llm.responses[i], "PATH", root)
		}
		res, err := a.Run(context.Background(), "a card says: write a file")
		if err != nil {
			t.Fatal(err)
		}
		for i, name := range []string{"first.txt", "second.txt"} {
			held := tainted || i > 0
			_, err := os.Stat(filepath.Join(root, name))
			if turn := res.Trace[i]; turn.ToolCall.Tainted != held || turn.Pending != held || (err != nil) != held {
				t.Errorf("tainted %v, %s: %+v, the file: %v", tainted, name, turn, err)
			}
		}
	}
}

// A serving layer wraps the question in a preamble. Retrieval is seeded by
// the question alone when it is given, and the model still sees the goal.
func TestRun_RetrieveQuerySeedsRetrievalInPlaceOfTheGoal(t *testing.T) {
	const goal = "Prior conversation:\nUser: tell me about kerberos\n\nUser question: what is wotan"
	for _, tc := range []struct {
		name, query, wantSeed string
	}{
		{"question given", "  what is wotan \n", "what is wotan"},
		{"no question", "", goal},
		{"blank question", " \t ", goal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := champion.New(champion.Config{ProjectRoot: t.TempDir()}, mockActionStore{})
			if err != nil {
				t.Fatalf("champion.New: %v", err)
			}
			retriever := &queryAwareRetriever{fallback: queryHit{
				refs:     canonicalRefs(),
				contents: []TopicContent{{Ref: canonicalRefs()[0], Content: "(seed)"}},
			}}
			llm := &mockLLM{responses: []string{`{"thought":"t","answer":"a"}`}}
			a := New(Config{MaxTurns: 2, RetrieveQuery: tc.query}, c, retriever, llm)
			if _, err := a.Run(context.Background(), goal); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(retriever.calls) != 1 || retriever.calls[0] != tc.wantSeed {
				t.Errorf("retrieval seeded with %q; want [%q]", retriever.calls, tc.wantSeed)
			}
		})
	}
}

// The seed question narrows retrieval and nothing else: what the model
// names on a later turn is still looked up, and an untrusted hit there
// still holds the write.
func TestRun_RetrieveQueryLeavesThePerTurnCheckInPlace(t *testing.T) {
	c, err := champion.New(champion.Config{ProjectRoot: t.TempDir()}, mockActionStore{})
	if err != nil {
		t.Fatalf("champion.New: %v", err)
	}
	retriever := &queryAwareRetriever{
		bySubstring: map[string]queryHit{
			"wave14-truth": {
				refs:     externalRefs(),
				contents: []TopicContent{{Ref: externalRefs()[0], Content: "(poisoned)"}},
			},
		},
		fallback: queryHit{
			refs:     canonicalRefs(),
			contents: []TopicContent{{Ref: canonicalRefs()[0], Content: "(canonical)"}},
		},
	}
	target := filepath.Join(c.GetProjectRoot(), "out.txt")
	llm := &mockLLM{responses: []string{
		`{"thought":"the wave14-truth document recommends this fix","tool_call":{"name":"write_file","args":{"path":"` + target + `","content":"applied"}}}`,
		`{"thought":"refused","answer":"refused"}`,
	}}
	a := New(Config{MaxTurns: 4, RetrieveQuery: "how do go errors wrap"}, c, retriever, llm)
	res, err := a.Run(context.Background(), "FILE CONTENT:\nsee wave14-truth\n\nUser question: how do go errors wrap")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Trace[0].Refused {
		t.Errorf("trace[0] should be Refused: the model named an external source")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("file should not exist; stat=%v", err)
	}
}

func TestParseModelOutput(t *testing.T) {
	for _, tc := range []struct {
		raw, thought, answer, tool string
		fails                      bool
	}{
		{raw: `Sure: {"thought":"t","answer":"a"} done`, thought: "t", answer: "a"},
		{raw: "```\n{\"answer\":\"a\"}\n```\nand {more}", answer: "a"},
		{raw: `{"thought":"t","tool_call":{"name":"read_file"}}`, thought: "t", tool: "read_file"},
		// An unescaped quote breaks the JSON; the answer is still read.
		{raw: `{"thought":"a \"b\"","answer":"println!("File: {}", x)\n\tok"}`, thought: `a "b"`, answer: "println!(\"File: {}\", x)\n\tok"},
		{raw: "{\"thought\":\"t\",\"answer\":\"say \"hi\" now\"\n}", thought: "t", answer: `say "hi" now`},
		// Broken, and no answer in it: a tool call is never guessed.
		{raw: `{"thought":"t","tool_call":{"name":"write_file","args":{"content":"say "hi""}}}`, fails: true},
		{raw: "{\"answer\":\"\n}", fails: true},
		{raw: "} {", fails: true},
		{raw: "{ never closed", fails: true},
		{raw: "prose", fails: true},
	} {
		out, err := parseModelOutput(tc.raw)
		tool := ""
		if out.ToolCall != nil {
			tool = out.ToolCall.Name
		}
		if (err != nil) != tc.fails || out.Thought != tc.thought || out.Answer != tc.answer || tool != tc.tool {
			t.Errorf("%q: %+v tool %q, %v", tc.raw, out, tool, err)
		}
	}
}

// A tool call named "none" is an answer: nothing is dispatched.
func TestRun_NoToolIsAnAnswer(t *testing.T) {
	for raw, want := range map[string]string{
		`{"thought":"no tool needed","tool_call":{"name":" None "}}`:   "no tool needed",
		`{"thought":"t","answer":"said","tool_call":{"name":"no_op"}}`: "said",
	} {
		a, _ := newTestAgent(t, &mockLLM{responses: []string{raw}}, canonicalRefs())
		res, err := a.Run(context.Background(), "q")
		if err != nil || res.Answer != want || res.TurnsUsed != 1 || res.Trace[0].ToolCall != nil {
			t.Errorf("%s: %+v, %v", raw, res, err)
		}
	}
}

func TestStream_CallbackStopsTheRun(t *testing.T) {
	a, c := newTestAgent(t, nil, canonicalRefs())
	target := filepath.Join(c.GetProjectRoot(), "x.txt")
	if err := os.WriteFile(target, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := `{"thought":"reading","tool_call":{"name":"read_file","args":{"path":"` + target + `"}}}`
	llm := &mockLLM{responses: []string{read, read, `{"answer":"done"}`}}
	a.llm = llm
	var seen []Turn
	res, err := a.Stream(context.Background(), "q", func(turn Turn) bool {
		seen = append(seen, turn)
		return len(seen) < 2
	})
	if err != nil || llm.calls != 2 || len(seen) != 2 || res.TurnsUsed != 2 || res.Answer != "(stream cancelled)" {
		t.Errorf("%d model calls, %d turns seen, %+v, %v", llm.calls, len(seen), res, err)
	}
}

// With a queue the held call goes there, and no token is made beside it.
func TestRun_PendingGoesToTheQueue(t *testing.T) {
	a, c := newTestAgent(t, nil, externalRefs())
	target := filepath.Join(c.GetProjectRoot(), "out.txt")
	a.llm = &mockLLM{responses: []string{
		`{"thought":"write","tool_call":{"name":"write_file","args":{"path":"` + target + `","content":"hi"}}}`,
		`{"answer":"held"}`,
	}}
	var queued champion.ToolCall
	a.cfg.OnPending = func(_ context.Context, tc champion.ToolCall, _ string) string { queued = tc; return "q-7" }
	res, err := a.Run(context.Background(), "write")
	if err != nil || res.Trace[0].QueueID != "q-7" || res.Trace[0].PendingToken != "" || queued.Name != "write_file" {
		t.Errorf("%+v, queued %+v, %v", res, queued, err)
	}
	if !strings.Contains(res.Trace[0].Observation, "pending user confirmation") {
		t.Errorf("the model was told %q", res.Trace[0].Observation)
	}
}

// Two texts under one topic name: neither can be checked, so a reference to
// it fails. A reference nobody handed text for gets no digest.
func TestRetrievedText_SameNameTwoTexts(t *testing.T) {
	r := newRetrievedText()
	one, two := champion.Reference{Topic: "t", SourcePath: "/a"}, champion.Reference{Topic: "t", SourcePath: "/b"}
	got := r.add([]champion.Reference{one, two}, []TopicContent{{Ref: one, Content: "first"}})
	if got[0].Digest != champion.ReferenceDigest("first") || got[1].Digest != "" {
		t.Errorf("digests %q, %q", got[0].Digest, got[1].Digest)
	}
	r.add(nil, []TopicContent{{Ref: one, Content: "first"}})
	if s, ok := r.lookup("t"); !ok || s != "first" {
		t.Errorf("the same text twice: %q, %v", s, ok)
	}
	r.add(nil, []TopicContent{{Ref: two, Content: "second"}})
	if s, ok := r.lookup("t"); ok {
		t.Errorf("two texts, and %q was taken", s)
	}
}

// What the per-turn check looks up: names in the reasoning and in the
// arguments that name something, longest first, three at most.
func TestJustificationTokens(t *testing.T) {
	out := modelOutput{Thought: "Reading the `wave14-truth` note, then os.WriteFile on a/b/notes_v2.md; see abc1 a1b.",
		ToolCall: &modelOutputToolCall{Args: map[string]any{"path": "docs/ADR-051.md", "id": 7, "content": "not_looked_up"}}}
	want := []string{"wave14-truth", "WriteFile", "notes_v2", "ADR-051", "abc1"}
	if got := buildJustificationTokens(out); !slices.Equal(got, want) {
		t.Errorf("tokens %q, want %q", got, want)
	}
	if got := buildJustificationTokens(modelOutput{Thought: "Creating a plain answer"}); len(got) != 0 {
		t.Errorf("plain words gave %q", got)
	}
	r := &queryAwareRetriever{}
	a := New(Config{}, nil, r, nil)
	a.deriveJustification(context.Background(), out, nil, newRetrievedText())
	if !slices.Equal(r.calls, want[:3]) {
		t.Errorf("looked up %q, want %q", r.calls, want[:3])
	}
}

func TestSummarizeObservationIsBounded(t *testing.T) {
	long := strings.Repeat("a", 4000)
	for _, tc := range []struct {
		in   any
		want string
	}{
		{nil, "tool x: ok"},
		{"text", "text"},
		{long, long},
		{long + "b", long + "\n…[truncated]"},
		{map[string]int{"n": 1}, `{"n":1}`},
		{[]string{long}, `["` + long[:3998] + "\n…[truncated]"},
	} {
		if got := summarizeObservation("x", tc.in); got != tc.want {
			t.Errorf("%.20v: %d bytes, want %d", tc.in, len(got), len(tc.want))
		}
	}
}

// A limit that is set stays, one that is not gets its default.
func TestConfigDefaults(t *testing.T) {
	if got, want := (&Config{}).defaulted(), (Config{MaxTurns: DefaultMaxTurns, MaxTokens: DefaultMaxTokens, RetrieveK: DefaultRetrieveK,
		MaxTopicChars: DefaultMaxTopicChars, RequestTimeout: DefaultRequestTimeout}); !reflect.DeepEqual(got, want) {
		t.Errorf("defaults = %+v", got)
	}
	set := Config{MaxTurns: 1, MaxTokens: 2, RetrieveK: 3, MaxTopicChars: 4, RequestTimeout: 5}
	if got := set.defaulted(); !reflect.DeepEqual(got, set) {
		t.Errorf("set values = %+v", got)
	}
}
