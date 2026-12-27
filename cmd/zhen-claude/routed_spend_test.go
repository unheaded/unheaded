// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The day's ledger holds what an escalation cost, also when another process
// spent past the cap while it ran; and the model is told where the check runs.
func TestRouted_CostIsRecordedPastTheCap(t *testing.T) {
	agent, wt := agentFixture(t)
	llama, _ := fakeLlamaSeq(t, "```file:lib.py\n"+brokenLib+"```")
	claude := newFakeClaudeTools(t, filepath.Join(wt, "lib.py"))
	args := routedArgs(t, agent, wt, llama.URL, "-check-path", "./")
	ledger := ""
	for i, a := range args {
		if a == "-ledger" {
			ledger = args[i+1]
		}
	}
	const others = 900_000_000_000 // 900 USD
	var mu sync.Mutex
	var bodies []string
	answer := claude.srv.Config.Handler
	claude.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		st, _ := json.Marshal(map[string]any{"day": time.Now().UTC().Format("2006-01-02"), "spent_nano_usd": int64(others), "requests": 1})
		if err := os.WriteFile(ledger, st, 0o600); err != nil {
			t.Error(err)
		}
		answer.ServeHTTP(w, r)
	})
	noCredentials(t)
	t.Setenv("ANTHROPIC_BASE_URL", claude.srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "test-not-a-key")
	var out, errb bytes.Buffer
	if code := run(args, strings.NewReader(""), &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	b, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Spent int64 `json:"spent_nano_usd"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if st.Spent <= others {
		t.Errorf("the escalation's cost is not in the ledger: %s", b)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) == 0 || !strings.Contains(bodies[0], `check \"fixture-check\", path \"./\"`) {
		t.Errorf("requests: %q", bodies)
	}
}
