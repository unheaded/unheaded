// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package mcpclient

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/testport"
)

// buildZhenMCP builds cmd/zhen-mcp into a temp dir and returns the binary.
func buildZhenMCP(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	bin := filepath.Join(t.TempDir(), "zhen-mcp")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// #nosec G204 -- test-only build of this repo's own command.
	out, err := exec.CommandContext(ctx, goBin, "build", "-o", bin, "unheaded/cmd/zhen-mcp").CombinedOutput()
	if err != nil {
		t.Fatalf("go build cmd/zhen-mcp: %v\n%s", err, out)
	}
	return bin
}

// TestRealZhenMCPServer drives cmd/zhen-mcp (built for the test). It calls
// only read-only tools, and none that asks the host's own services
// (service_health has its test in cmd/zhen-mcp): runbook_list, runbook_show with bad arguments (refused before the Champion
// runs it), local_llm against a port nothing listens on (an isError
// result, not a hang), and a tool name that does not exist.
func TestRealZhenMCPServer(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and spawns the real zhen-mcp server")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	server := buildZhenMCP(t)

	// local_llm must find nothing listening; captures stay off.
	deadURL := "http://" + testport.Unheard(t)
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "ZHEN_") {
			env = append(env, kv)
		}
	}
	env = append(env, "ZHEN_LOCAL_LLM_URL="+deadURL, "ZHEN_LOCAL_LLM_TIMEOUT=10", "ZHEN_MCP_PROJECT_ROOT="+root)

	ctx := context.Background()
	c, err := Start(ctx, Config{
		Command:     server,
		Env:         env,
		InitTimeout: 60 * time.Second,
		CallTimeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	d := c.Diagnostics()
	t.Logf("server %q %q, protocol %s", d.ServerName, d.ServerVersion, d.ProtocolVersion)
	if d.ProtocolVersion != LatestProtocolVersion {
		t.Errorf("negotiated %s, want %s", d.ProtocolVersion, LatestProtocolVersion)
	}

	tools, err := c.Tools(ctx)
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	got := map[string]bool{}
	for _, tl := range tools {
		got[tl.Name] = true
		if !json.Valid(tl.InputSchema) {
			t.Errorf("%s: invalid schema", tl.Name)
		}
		t.Logf("tool %s: %.80s", tl.Name, tl.Description)
	}
	for _, want := range []string{"corpus_search", "file_read", "service_health", "runbook_list", "runbook_show", "local_llm"} {
		if !got[want] {
			t.Errorf("tool %s missing", want)
		}
	}
	// Mutating tools are listed only when the server's env opts in, and here it does not.
	for _, tool := range []string{"file_write", "file_patch", "runbook_execute"} {
		if got[tool] {
			t.Errorf("tool %s is listed", tool)
		}
	}
	if skipped := c.Diagnostics().SkippedTools; len(skipped) > 0 {
		t.Errorf("skipped tools: %v", skipped)
	}

	res, err := c.Call(ctx, "runbook_list", nil)
	if err != nil {
		t.Fatalf("runbook_list: %v", err)
	}
	if res.IsError || !strings.HasPrefix(res.Text, "Available Runbooks (") {
		t.Errorf("runbook_list = %+v", res)
	}
	t.Logf("runbook_list: %.200s", res.Text)

	res, err = c.Call(ctx, "runbook_show", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("runbook_show: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text, `missing required argument "name"`) {
		t.Errorf("runbook_show without name = %+v", res)
	}
	t.Logf("runbook_show {}: %s (isError=%v)", res.Text, res.IsError)

	res, err = c.Call(ctx, "local_llm", json.RawMessage(`{"prompt":"hello"}`))
	if err != nil {
		t.Fatalf("local_llm: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Text, "local LLM unavailable") {
		t.Errorf("local_llm with nothing listening = %+v", res)
	}
	t.Logf("local_llm (down): %.160s (isError=%v)", res.Text, res.IsError)

	res, err = c.Call(ctx, "no_such_tool", nil)
	if err != nil {
		t.Fatalf("no_such_tool: %v", err)
	}
	t.Logf("no_such_tool: %q (isError=%v)", res.Text, res.IsError)
	if !res.IsError || !strings.Contains(res.Text, "Unknown tool: no_such_tool") {
		t.Errorf("no_such_tool = %+v, want isError with \"Unknown tool\"", res)
	}

	if err := c.Ping(ctx); err != nil {
		t.Errorf("Ping: %v", err)
	}
}
