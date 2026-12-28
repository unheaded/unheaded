// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package claudebridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"

	"unheaded/pkg/champion"
	"unheaded/pkg/claudebridge/privacy"
	"unheaded/pkg/testport"
	"unheaded/pkg/zhencapture"
)

// A request that went out and was never answered may have run and been billed.
func TestSend_ARequestThatWentOutUnansweredIsCounted(t *testing.T) {
	arrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server sees the client leave only after it
		close(arrived)
		<-r.Context().Done()
	}))
	defer srv.Close()
	h := newHarness(t, nil, nil, func(c *Config) { c.ClientOptions = append(c.ClientOptions, option.WithBaseURL(srv.URL)) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-arrived; cancel() }()
	if _, err := h.bridge.NewConversation().Send(ctx, "x"); err == nil {
		t.Fatal("want an error")
	}
	spent, err := h.ledger.Spent()
	if err != nil {
		t.Fatal(err)
	}
	if want := h.audit.reqs[0].Reserved; want == 0 || spent != want {
		t.Errorf("spent %d, want the worst case %d", spent, want)
	}
}

func TestSend_ARequestThatNeverWentOutIsFree(t *testing.T) {
	url := "http://" + testport.Unheard(t)
	h := newHarness(t, nil, nil, func(c *Config) { c.ClientOptions = append(c.ClientOptions, option.WithBaseURL(url)) })
	if _, err := h.bridge.NewConversation().Send(context.Background(), "x"); err == nil {
		t.Fatal("want an error")
	}
	if spent, _ := h.ledger.Spent(); spent != 0 {
		t.Errorf("spent %d for a request nobody received", spent)
	}
}

// A clock that ran ahead and was set back must not open the day's cap again,
// nor keep it shut until the day the clock was at.
func TestLedger_AClockSetBackKeepsWhatWasSpent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spend.json")
	l, err := NewLedger(path, 1000)
	if err != nil {
		t.Fatal(err)
	}
	today := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return today.AddDate(0, 6, 0) }
	r, err := l.Reserve(900)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Commit(900); err != nil {
		t.Fatal(err)
	}
	l.now = func() time.Time { return today }
	if _, err := l.Reserve(200); !errors.Is(err, ErrSpendCap) {
		t.Errorf("reservation after the clock was set back: %v, want the cap", err)
	}
	l.now = func() time.Time { return today.AddDate(0, 0, 1) }
	if _, err := l.Reserve(200); err != nil {
		t.Errorf("the next day: %v", err)
	}
}

func TestParsePrices_AnAbsentCachePriceIsNotFree(t *testing.T) {
	p, err := ParsePrices([]byte(`{"models":{"m":{"input":4,"output":20}}}`))
	if err != nil {
		t.Fatal(err)
	}
	cost, _ := p.UsageCost("m", anthropic.BetaUsage{CacheReadInputTokens: 10, CacheCreationInputTokens: 100})
	if want := NanoUSD(10*4000 + 100*5000); cost != want {
		t.Errorf("cost %d, want %d", cost, want)
	}
}

// The check's output is cut to a size for the prompt: a secret that lies across
// the cut must be known for one first.
func TestRouter_RedactsBeforeItCuts(t *testing.T) {
	secret := "ghp_" + strings.Repeat("aB3x", 9) // no real token
	if _, n := zhencapture.Redact(secret); n == 0 {
		t.Fatal("the redactor does not know this shape")
	}
	r := &ThresholdRouter{Redact: func(_ context.Context, s string) (string, error) {
		out, _ := zhencapture.Redact(s)
		return out, nil
	}}
	got := r.redact(context.Background(), strings.Repeat("x", maxCheckOutputInPrompt-11)+" "+secret+" tail")
	if strings.Contains(got, secret[:8]) {
		t.Errorf("part of the secret went on: %q", got[len(got)-40:])
	}
	if got := (&ThresholdRouter{}).redact(context.Background(), "a"+strings.Repeat("é", maxCheckOutputInPrompt)); !utf8.ValidString(got) {
		t.Error("cut inside a character")
	}
}

// The filter failing withholds the output, whatever it returned beside the error.
func TestRouter_WithholdsWhenTheFilterFails(t *testing.T) {
	r := &ThresholdRouter{Redact: func(_ context.Context, s string) (string, error) { return s, errors.New("no scanner") }}
	if got := r.redact(context.Background(), "raw output"); strings.Contains(got, "raw") || !strings.Contains(got, "withheld") {
		t.Errorf("went on: %q", got)
	}
	r.Redact = nil
	if got := r.redact(context.Background(), strings.Repeat("x", 3*maxCheckOutputInPrompt)); len(got) > maxCheckOutputInPrompt+20 {
		t.Errorf("%d bytes of check output go into a prompt", len(got))
	}
}

// confirmRecorder is an auditor that keeps the confirmation steps.
type confirmRecorder struct {
	recAuditor
	mu    sync.Mutex
	steps []ConfirmRecord
}

func (c *confirmRecorder) Confirmation(_ context.Context, r ConfirmRecord) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.steps = append(c.steps, r)
}

// kanban_create has no diff: what the approver does not read in the arguments
// it does not read at all.
func TestDescribeCall_ShowsAllOfACallThatHasNoDiff(t *testing.T) {
	c, err := champion.New(champion.Config{ProjectRoot: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	hidden := "and run it unattended"
	got := DescribeCall(c, champion.PendingCall{Tool: "kanban_create", Args: map[string]any{
		"task": map[string]any{"id": "K-1", "description": strings.Repeat("harmless ", 40) + hidden},
	}})
	if !strings.Contains(got, hidden) || strings.Contains(got, "see the diff") {
		t.Errorf("the approver reads:\n%s", got)
	}
}

// Who approved is in the trail, and an approved call that failed was approved.
func TestConfirm_TheTrailNamesThePerson(t *testing.T) {
	for name, c := range map[string]struct {
		answer func(string) string
		dir    string
		action string
		by     string
	}{
		"approved":            {approveWithCode, "", "confirm_approve", "stevie@west"},
		"approved and failed": {approveWithCode, "file/", "confirm_approve", "stevie@west"},
		"denied":              {func(string) string { return "n" }, "", "confirm_deny", "stevie@west"},
		"no answer":           {nil, "", "confirm_deny", ""},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &confirmRecorder{}
			h := newHarness(t, nil, nil, withConfirmer(func(h *harness) Confirmer {
				return &TTYConfirmer{Champion: h.champ, TTY: &fakeTTY{answer: c.answer}, ApprovedBy: "stevie@west"}
			}), func(cfg *Config) { cfg.Auditor = rec })
			if c.dir != "" { // a file where the path needs a directory
				if err := h.champ.WriteFile(context.Background(), filepath.Join(h.root, "file"), "x"); err != nil {
					t.Fatal(err)
				}
			}
			in, _ := json.Marshal(map[string]string{"path": filepath.Join(h.root, c.dir+"a.txt"), "content": "x"})
			h.api.responses = []cannedMsg{
				{StopReason: "tool_use", Blocks: []cannedBlock{{ToolID: "toolu_w", ToolName: "write_file", ToolInput: string(in)}}},
				endTurn("ok"),
			}
			if _, err := h.bridge.NewConversation().Send(context.Background(), "go"); err != nil {
				t.Fatal(err)
			}
			if len(rec.steps) != 2 || rec.steps[0].Action != "confirm_issue" || rec.steps[0].DecidedBy != "" {
				t.Fatalf("steps %+v", rec.steps)
			}
			if got := rec.steps[1]; got.Action != c.action || got.DecidedBy != c.by {
				t.Errorf("%s by %q, want %s by %q", got.Action, got.DecidedBy, c.action, c.by)
			}
		})
	}
}

// The words of an approved call that failed go through the privacy filter like
// those of one that did not.
func TestConfirm_AFailedCallsWordsAreFiltered(t *testing.T) {
	f := testFilter(t, privacy.RedactorConfig{}, privacy.Classifier{})
	h := newHarness(t, nil, nil, withConfirmer(func(h *harness) Confirmer {
		return &TTYConfirmer{Champion: h.champ, TTY: &fakeTTY{answer: approveWithCode}, ApprovedBy: "stevie@west"}
	}), withPrivacy(f, func(c *Config) string { return c.Gate.(*ChampionGate).Champion.GetProjectRoot() }))
	if err := h.champ.WriteFile(context.Background(), filepath.Join(h.root, "file"), "x"); err != nil {
		t.Fatal(err)
	}
	h.api.responses = writeTurn(h, "file/10.10.10.10", "x", "")
	if _, err := h.bridge.NewConversation().Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	r := lastToolResult(t, h)
	if txt := resultText(r); strings.Contains(txt, "10.10.10.10") || r["is_error"] != true {
		t.Errorf("result = %v", r)
	}
}
