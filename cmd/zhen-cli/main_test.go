// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

// ADR-059 Phase 2/3 regression cover: every CLI mutation must go through
// cmd/zhen-agentd /api/v1/tool/exec — never bypass Champion's gate. These
// tests assert the wire shape and route, not Champion's gate behaviour
// (covered upstream by pkg/champion tests).
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// fakeAgentd captures requests to /api/v1/tool/exec so the test can
// assert the CLI sent the expected wire shape, and replies with the
// canonical response shape.
type fakeAgentd struct {
	srv      *httptest.Server
	captured []toolExecRequest
	apiKeys  []string // X-API-Key of each captured request
	respond  func(req toolExecRequest) toolExecResponse
}

func newFakeAgentd(t *testing.T, respond func(toolExecRequest) toolExecResponse) *fakeAgentd {
	t.Helper()
	f := &fakeAgentd{respond: respond}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/tool/exec", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		var req toolExecRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatalf("decode: %v", err)
		}
		f.captured = append(f.captured, req)
		f.apiKeys = append(f.apiKeys, r.Header.Get("X-API-Key"))
		resp := f.respond(req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func newTestSession(agentdURL string) *session {
	return &session{
		agentdURL: agentdURL,
		client:    &http.Client{Timeout: time.Minute},
		maxChars:  200,
	}
}

// TestRunbookList_RoutesThroughToolExec asserts /runbook list emits a
// POST to /api/v1/tool/exec with tool="runbook_list" and emitted_by
// distinguishing the CLI from the web UI in audit trails.
func TestRunbookList_RoutesThroughToolExec(t *testing.T) {
	f := newFakeAgentd(t, func(req toolExecRequest) toolExecResponse {
		return toolExecResponse{Status: "ok", Result: []string{"observe/health-sweep"}}
	})
	s := newTestSession(f.srv.URL)
	s.handleRunbook([]string{"list"})

	if len(f.captured) != 1 {
		t.Fatalf("expected 1 captured request, got %d", len(f.captured))
	}
	got := f.captured[0]
	if got.Tool != "runbook_list" {
		t.Errorf("tool: got %q want %q", got.Tool, "runbook_list")
	}
	if got.EmittedBy != "zhen-cli" {
		t.Errorf("emitted_by: got %q want %q (audit trail must distinguish CLI vs web)", got.EmittedBy, "zhen-cli")
	}
	if len(got.Args) != 0 {
		t.Errorf("args: got %+v want empty", got.Args)
	}
}

// TestRunbookShow_PassesName asserts /runbook show <name> threads the
// name into args without mutating it.
func TestRunbookShow_PassesName(t *testing.T) {
	f := newFakeAgentd(t, func(req toolExecRequest) toolExecResponse {
		return toolExecResponse{Status: "ok", Result: "runbook body"}
	})
	s := newTestSession(f.srv.URL)
	s.handleRunbook([]string{"show", "observe/service-health-sweep"})

	if len(f.captured) != 1 {
		t.Fatalf("got %d requests", len(f.captured))
	}
	got := f.captured[0]
	if got.Tool != "runbook_show" {
		t.Errorf("tool: got %q want %q", got.Tool, "runbook_show")
	}
	if name, ok := got.Args["name"].(string); !ok || name != "observe/service-health-sweep" {
		t.Errorf("args.name: got %v want %q", got.Args["name"], "observe/service-health-sweep")
	}
}

// TestRunbookExec_BareNameDispatchesAsExecute asserts the shorthand
// `/runbook <name>` (without a subcommand) is routed to runbook_execute
// — the mutating tool — so Champion's full three-rule gate runs. This
// is the T6b closure regression test: the CLI must NEVER have a
// non-/api/v1/tool/exec path that runs runbooks. If a future refactor
// adds a direct-exec shortcut, this test will catch it because there
// would be 0 captured requests.
func TestRunbookExec_BareNameDispatchesAsExecute(t *testing.T) {
	f := newFakeAgentd(t, func(req toolExecRequest) toolExecResponse {
		return toolExecResponse{Status: "ok", Result: nil}
	})
	s := newTestSession(f.srv.URL)
	s.handleRunbook([]string{"observe/service-health-sweep"})

	if len(f.captured) != 1 {
		t.Fatalf("T6b regression: expected 1 /api/v1/tool/exec call, got %d (would mean a bypass path)", len(f.captured))
	}
	got := f.captured[0]
	if got.Tool != "runbook_execute" {
		t.Errorf("bare name should route to runbook_execute; got %q", got.Tool)
	}
	if dr, ok := got.Args["dry_run"].(bool); !ok || dr {
		t.Errorf("dry_run: got %v want false (real exec)", got.Args["dry_run"])
	}
}

// TestRunbookExec_PendingConfirmationIsSurfaced asserts the
// pending_confirmation status path threads token + reason without
// auto-confirming.
func TestRunbookExec_PendingConfirmationIsSurfaced(t *testing.T) {
	f := newFakeAgentd(t, func(req toolExecRequest) toolExecResponse {
		return toolExecResponse{
			Status:       "pending_confirmation",
			Reason:       "novel mutation requires explicit confirm",
			PendingToken: "tok-abc-123",
		}
	})
	s := newTestSession(f.srv.URL)
	s.handleRunbook([]string{"exec", "infra/restart-wotan"})
	// The CLI must NOT auto-confirm by hitting /api/v1/agent/confirm —
	// only one request should be captured.
	if len(f.captured) != 1 {
		t.Fatalf("auto-confirm regression: %d requests captured", len(f.captured))
	}
}

// A tool that did not run says so, and why, on the error stream.
func TestToolExec_RefusalsArePrinted(t *testing.T) {
	for _, status := range []string{"denied", "unknown", "used", "expired", "error"} {
		f := newFakeAgentd(t, func(toolExecRequest) toolExecResponse {
			return toolExecResponse{Status: status, Reason: "the reason"}
		})
		s := newTestSession(f.srv.URL)
		var out, errOut bytes.Buffer
		s.out, s.errOut = &out, &errOut
		s.handleRunbook([]string{"exec", "infra/restart-wotan"})
		if out.Len() != 0 || !strings.Contains(errOut.String(), status) || !strings.Contains(errOut.String(), "the reason") {
			t.Errorf("%s: stdout %q, stderr %q", status, out.String(), errOut.String())
		}
	}
}

// A request refused before the tool has another body: its text is not lost.
func TestToolExec_RefusedRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"invalid api key"}`)
	}))
	t.Cleanup(srv.Close)
	if _, err := newTestSession(srv.URL).toolExec("runbook_list", nil); err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "invalid api key") {
		t.Errorf("err = %v", err)
	}
}

// One question that gets no answer exits 1, with nothing on stdout.
func TestOneShotFailureExitsOne(t *testing.T) {
	if os.Getenv("ZHEN_CLI_TEST_MAIN") == "1" {
		os.Args = []string{"zhen-cli", "-q", "x"}
		main()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestOneShotFailureExitsOne$")
	cmd.Env = append(os.Environ(), "ZHEN_CLI_TEST_MAIN=1", "XDG_CONFIG_HOME="+t.TempDir(),
		"VOR_URL=http://127.0.0.1:1", "LLAMA_URL=http://127.0.0.1:1", "ZHEN_AGENTD_URL=http://127.0.0.1:1")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 || !strings.Contains(string(exit.Stderr), "vor search") {
		t.Errorf("err %v, stdout %q", err, out)
	}
}

// TestToolExec_DaemonUnreachableErrors asserts a clear error when
// zhen-agentd is down (degraded-mode signal for Phase 3 fallback work).
func TestToolExec_DaemonUnreachableErrors(t *testing.T) {
	// Use an invalid URL that the http client cannot reach.
	s := newTestSession("http://127.0.0.1:1") // port 1 is universally closed
	_, err := s.toolExec("runbook_list", nil)
	if err == nil {
		t.Fatal("expected unreachable error, got nil")
	}
	if !strings.Contains(err.Error(), "zhen-agentd unreachable") {
		t.Errorf("error message lost the daemon-unreachable hint: %v", err)
	}
}

// zhen-agentd no longer asserts direct-user for a caller (M-019): the CLI,
// whose user typed the command, states it, and sends the API key when set.
func TestToolExec_SendsDirectUserJustificationAndKey(t *testing.T) {
	f := newFakeAgentd(t, func(req toolExecRequest) toolExecResponse {
		return toolExecResponse{Status: "ok"}
	})
	s := newTestSession(f.srv.URL)
	s.agentdKey = "k-test"
	if _, err := s.toolExec("runbook_list", nil); err != nil {
		t.Fatal(err)
	}
	if f.apiKeys[0] != "k-test" {
		t.Errorf("X-API-Key = %q, want k-test", f.apiKeys[0])
	}
	got := f.captured[0].Justification
	if len(got) != 1 || got[0].SourceTrust != "direct-user" || got[0].SourceKind != "user-action" || got[0].Topic == "" {
		t.Errorf("justification = %+v, want one direct-user user-action reference", got)
	}

	s.agentdKey = ""
	if _, err := s.toolExec("runbook_list", nil); err != nil {
		t.Fatal(err)
	}
	if f.apiKeys[1] != "" {
		t.Errorf("X-API-Key sent without a key configured: %q", f.apiKeys[1])
	}
}

// The CLI sends the same chat prompt as cmd/zhen-rag (pkg/zhenrag), not a
// paraphrase of it: the golden is zhen-rag's prompt before the move.
func TestSystemPrompt_IsSharedChatPrompt(t *testing.T) {
	t.Parallel()
	want, err := os.ReadFile("../../pkg/zhenrag/testdata/prompts/zhen-rag.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := systemPrompt(); got != string(want) {
		t.Errorf("zhen-cli prompt (%d bytes) is not the shared chat prompt (%d bytes)", len(got), len(want))
	}
	if !strings.Contains(systemPrompt(), "CODE COMMENTS:") {
		t.Error("zhen-cli prompt lacks the CODE COMMENTS rule")
	}
}
