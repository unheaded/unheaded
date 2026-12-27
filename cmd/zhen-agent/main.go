// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2025-2026 Stevie Bellis. All rights reserved.

// Command zhen-agent is the CLI entry point for the Phase D-A agent
// runtime. Wires:
//
//	pkg/agent       — minimal ReAct loop
//	pkg/champion    — Trust L2 tool execution gated by B1+B2 defenses
//	cs/vor          — retrieval (cheatsheets + Unheaded markdown)
//	llama-server    — LLM (qwen2.5-coder-7b-instruct via llama.cpp)
//
// Differences from cmd/zhen-rag (which is one-shot RAG):
//   - Multi-turn loop with tool dispatch
//   - Tool calls go through Champion's gate (B1 trust + B2 destructive-
//     verb + path-allowlist + pending-confirmation)
//   - Bounded by --max-turns (default 8) instead of one-shot
//
// stdlib-only HTTP — same discipline as zhen-rag.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"unheaded/pkg/agent"
	"unheaded/pkg/champion"
	"unheaded/pkg/cmdline"
	"unheaded/pkg/localllm"
	"unheaded/pkg/mcpclient"
	_ "unheaded/pkg/tls/aes256" // AES-256 first on TLS 1.3 (ADR-159)
	"unheaded/pkg/vorclient"
	"unheaded/pkg/vorquery"
)

const (
	defaultVorURL    = "http://127.0.0.1:20110"
	defaultLlamaURL  = "http://127.0.0.1:8081"
	defaultModel     = "qwen2.5-coder-7b-instruct"
	defaultK         = 5
	defaultMaxTokens = 600
	defaultMaxTurns  = 8
	defaultMaxChars  = 10000
	httpTimeout      = 5 * time.Minute
)

func main() {
	var (
		goal        = flag.String("q", "", "user goal (otherwise reads from stdin)")
		k           = flag.Int("k", defaultK, "number of top-K topics for seed retrieval")
		maxTokens   = flag.Int("max-tokens", defaultMaxTokens, "llama-server max_tokens per turn")
		maxTurns    = flag.Int("max-turns", defaultMaxTurns, "agent loop budget")
		maxChars    = flag.Int("max-topic-chars", defaultMaxChars, "per-topic content cap")
		temp        = flag.Float64("temperature", 0.4, "sampling temperature")
		seed        = flag.Int("seed", 0, "llama-server seed (nonzero pins sampling)")
		projectRoot = flag.String("project-root", "", "Champion sandbox root (default: cwd)")
		showTrace   = flag.Bool("show-trace", false, "print per-turn trace to stderr")
	)
	cmdline.Parse(cmdline.Spec{
		Name:     "zhen-agent",
		Purpose:  "Run one Zhenai agent goal from the terminal through the Champion gate.",
		Examples: []string{"zhen-agent -q 'list open kanban cards'", "zhen-agent -q 'summarise the drift events' -show-trace"},
	})

	vorURL := envOr("VOR_URL", defaultVorURL)
	llamaURL := envOr("LLAMA_URL", defaultLlamaURL)
	modelName := envOr("RAG_MODEL", defaultModel)

	q := strings.TrimSpace(*goal)
	if q == "" {
		buf, err := io.ReadAll(os.Stdin)
		if err != nil {
			fatal("read stdin: %v", err)
		}
		q = strings.TrimSpace(string(buf))
	}
	if q == "" {
		fatal("no goal (use -q or pipe via stdin)")
	}

	root := *projectRoot
	if root == "" {
		cwd, err := os.Getwd()
		if err != nil {
			fatal("getwd: %v", err)
		}
		root = cwd
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		fatal("resolve project-root: %v", err)
	}

	champ, err := champion.New(champion.Config{
		ProjectRoot: rootAbs,
		// AllowedPaths default to ProjectRoot.
	}, &stderrActionStore{})
	if err != nil {
		fatal("champion.New: %v", err)
	}

	client := &http.Client{Timeout: httpTimeout}
	vor, err := vorclient.New(vorURL, client)
	if err != nil {
		fatal("%v", err)
	}
	a := agent.New(
		agent.Config{
			MaxTurns:      *maxTurns,
			MaxTokens:     *maxTokens,
			RetrieveK:     *k,
			MaxTopicChars: *maxChars,
			Temperature:   *temp,
			Seed:          *seed,
		},
		champ,
		&vorRetriever{vor: vor, maxChars: *maxChars, index: vorquery.NewIndex(vor)},
		&llamaLLM{client: client, baseURL: llamaURL, model: modelName},
	)

	ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
	defer cancel()

	res, err := a.Run(ctx, q)
	if err != nil {
		fatal("agent.Run: %v", err)
	}

	if *showTrace {
		fmt.Fprintln(os.Stderr, "─── agent trace ───")
		for i, t := range res.Trace {
			fmt.Fprintf(os.Stderr, "[turn %d] thought: %s\n", i+1, forOutput(os.Stderr, oneLine(t.Thought)))
			if t.ToolCall != nil {
				fmt.Fprintf(os.Stderr, "         tool: %s args=%s\n",
					forOutput(os.Stderr, t.ToolCall.Name), forOutput(os.Stderr, briefArgs(t.ToolCall.Args)))
				if t.Refused {
					tag := "REFUSED"
					if t.Pending {
						tag = "REFUSED-PENDING"
					}
					fmt.Fprintf(os.Stderr, "         %s\n", tag)
					if t.PendingToken != "" {
						fmt.Fprintf(os.Stderr, "         confirm-token: %s\n", t.PendingToken)
					}
				}
				fmt.Fprintf(os.Stderr, "         observation: %s\n", forOutput(os.Stderr, oneLine(t.Observation)))
			}
			if t.Answer != "" {
				fmt.Fprintf(os.Stderr, "         answer: %s\n", forOutput(os.Stderr, oneLine(t.Answer)))
			}
		}
		fmt.Fprintf(os.Stderr, "─── %d turn(s) used; budget-hit=%v ───\n",
			res.TurnsUsed, res.BudgetHit)
	}

	fmt.Println(forOutput(os.Stdout, res.Answer))
}

// --- vorRetriever: agent.Retriever over vor, read through pkg/vorclient
// (a deadline on every call, a bound on every body) ---

type vorRetriever struct {
	vor      *vorclient.Client
	maxChars int
	index    *vorquery.Index // topic names, for vorquery's name matching
}

func (r *vorRetriever) Retrieve(ctx context.Context, query string, k int) ([]champion.Reference, []agent.TopicContent, error) {
	terms := vorquery.SearchTerms(query)

	// Select (pkg/vorquery) decides which topics answer the question. It
	// searches and fetches through these two closures, so every hit of every
	// search it makes and every topic it reads is seen here.
	var hits []vorclient.Hit
	hitCategory := make(map[string]string) // topic name to the category of its first hit
	search := func(ctx context.Context, q string) ([]vorquery.Topic, error) {
		h, err := r.vor.Search(ctx, q, vorclient.SearchOptions{})
		if err != nil {
			return nil, err
		}
		hits = append(hits, h...)
		out := make([]vorquery.Topic, len(h))
		for i := range h {
			out[i] = vorquery.Topic{Name: h[i].Topic, Category: h[i].Category}
			if _, seen := hitCategory[h[i].Topic]; !seen {
				hitCategory[h[i].Topic] = h[i].Category
			}
		}
		return out, nil
	}
	read := make(map[string]*vorclient.Topic)
	var readOrder []string
	fetch := func(ctx context.Context, name string) (string, bool) {
		// The hit says which category its topic is in, so a hit is never
		// answered with the text of another topic of the same name.
		t, err := r.vor.TopicFor(ctx, hitCategory[name], name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "zhen-agent: skip topic %q: %v\n", name, err)
			return "", false
		}
		read[name] = t
		readOrder = append(readOrder, name)
		return vorquery.Text(t.Name, t.Category, t.Title, t.Content), true
	}
	names, warn, err := r.index.Select(ctx, terms, k, search, fetch)
	if err != nil {
		return nil, nil, fmt.Errorf("vor search: %w", err)
	}
	if warn != nil {
		fmt.Fprintf(os.Stderr, "zhen-agent: topic listing: %v\n", warn)
	}

	fetched := make(map[string]string) // Name|Category to the trust vor answered with
	var refs []champion.Reference
	var contents []agent.TopicContent
	for _, name := range names {
		t := read[name]
		fetched[t.Name+"|"+t.Category] = t.SourceTrust
		ref := champion.Reference{
			Topic: t.Name, Category: t.Category,
			SourceKind: t.SourceKind, SourceTrust: t.SourceTrust,
			SourcePath: t.SourcePath, SourceLabel: t.SourceLabel,
		}
		refs = append(refs, ref)
		contents = append(contents, agent.TopicContent{Ref: ref, Content: clipContent(t.Content, r.maxChars)})
	}
	// Fail closed: everything untrusted that retrieval touched reaches the
	// gate, without text. That is every untrusted hit of every search made
	// (past k, fetch failed, rejected for not carrying the question's words,
	// or masked by a same-named sheet) and every untrusted topic that was
	// read and not kept. Dropping a source from the answer never drops it
	// from the gate.
	for _, h := range hits {
		key := h.Topic + "|" + h.Category
		if champion.TrustedSourceLabels[h.SourceTrust] {
			continue
		}
		if trust, ok := fetched[key]; ok && trust == h.SourceTrust {
			continue
		}
		fetched[key] = h.SourceTrust
		refs = append(refs, champion.Reference{
			Topic: h.Topic, Category: h.Category,
			SourceKind: h.SourceKind, SourceTrust: h.SourceTrust,
			SourcePath: h.SourcePath, SourceLabel: h.SourceLabel,
		})
	}
	for _, name := range readOrder {
		t := read[name]
		key := t.Name + "|" + t.Category
		if champion.TrustedSourceLabels[t.SourceTrust] {
			continue
		}
		if trust, ok := fetched[key]; ok && trust == t.SourceTrust {
			continue
		}
		fetched[key] = t.SourceTrust
		refs = append(refs, champion.Reference{
			Topic: t.Name, Category: t.Category,
			SourceKind: t.SourceKind, SourceTrust: t.SourceTrust,
			SourcePath: t.SourcePath, SourceLabel: t.SourceLabel,
		})
	}
	return refs, contents, nil
}

// --- llamaLLM: agent.LLM wrapping llama-server's OpenAI-compatible /v1/chat/completions ---

type llamaLLM struct {
	client  *http.Client
	baseURL string
	model   string
}

func (l *llamaLLM) Complete(ctx context.Context, msgs []agent.Message, maxTokens int, temp float64, seed int) (string, error) {
	lm := make([]localllm.Message, len(msgs))
	for i, m := range msgs {
		lm[i] = localllm.Message{Role: m.Role, Content: m.Content}
	}
	c := &localllm.Client{BaseURL: l.baseURL, Model: l.model, HTTP: l.client, Timeout: l.client.Timeout}
	req := localllm.Request{Messages: lm, MaxTokens: maxTokens, Temperature: temp}
	if seed != 0 { // as before the lift: seed 0 means "not set"
		req.Seed = &seed
	}
	a, err := c.Chat(ctx, req)
	if err != nil {
		return "", err
	}
	return a.Text, nil
}

// --- stderrActionStore: ActionStore that prints to stderr (no DB binding) ---

type stderrActionStore struct {
	nextID int64
}

func (s *stderrActionStore) LogAction(_ context.Context, a *champion.Action) (int64, error) {
	s.nextID++
	a.ID = s.nextID
	fmt.Fprintf(os.Stderr, "[champion] log #%d: %s — %s\n",
		s.nextID, a.ActionType, forOutput(os.Stderr, a.Intent))
	return s.nextID, nil
}

func (s *stderrActionStore) UpdateAction(_ context.Context, id int64, status, _, errMsg string, _ int) error {
	if errMsg != "" {
		fmt.Fprintf(os.Stderr, "[champion] log #%d: %s (%s)\n", id, status, forOutput(os.Stderr, errMsg))
	} else {
		fmt.Fprintf(os.Stderr, "[champion] log #%d: %s\n", id, status)
	}
	return nil
}

func (s *stderrActionStore) GetActions(_ context.Context, _ string, _ int) ([]champion.Action, error) {
	return nil, nil
}

// --- helpers shared with zhen-rag ---

func clipContent(s string, maxChars int) string {
	if maxChars <= 0 || len(s) <= maxChars {
		return s
	}
	return s[:maxChars] + "\n\n…[truncated]"
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// toTerminal reports whether w is a terminal; tests replace it.
var toTerminal = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// forOutput is text the model wrote or a tool read for w. On a terminal it
// loses its control and invisible characters; a file or a pipe gets it as it
// is.
func forOutput(w io.Writer, s string) string {
	if !toTerminal(w) {
		return s
	}
	return mcpclient.SanitizeText(s)
}

func fatal(format string, args ...any) {
	fmt.Fprintln(os.Stderr, forOutput(os.Stderr, fmt.Sprintf("zhen-agent: "+format, args...)))
	os.Exit(1)
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 160 {
		return s[:160] + "…"
	}
	return s
}

func briefArgs(args map[string]any) string {
	if len(args) == 0 {
		return "{}"
	}
	clipped := make(map[string]any, len(args))
	for k, v := range args {
		if s, ok := v.(string); ok && len(s) > 80 {
			clipped[k] = s[:80] + "…"
		} else {
			clipped[k] = v
		}
	}
	b, _ := json.Marshal(clipped)
	return string(b)
}
