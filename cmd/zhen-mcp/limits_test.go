// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/codeindex"
)

// What a caller may do, and how much: the opt-ins, refused arguments, names,
// paths and size limits. The calls that must work are beside those that must
// not, so that a check that is gone and one that refuses everything both show.

func jsonArgs(t *testing.T, m map[string]any) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// One opt-in does not open the other's tools, by a call as by the list.
func TestOneOptInDoesNotOpenTheOther(t *testing.T) {
	root := testRoot(t)
	target := filepath.Join(root, "new.txt")
	args := map[string]string{
		"file_write":      jsonArgs(t, map[string]any{"path": target, "content": "x"}),
		"file_patch":      jsonArgs(t, map[string]any{"path": filepath.Join(root, "README.md"), "old_text": "hello", "new_text": "bye"}),
		"runbook_execute": `{"name":"slo-check","dry_run":true}`,
	}
	for flag, closed := range map[string][]string{envAllowExec: {"file_write", "file_patch"}, envAllowWrite: {"runbook_execute"}} {
		srv := testServer(t, root, map[string]string{flag: "1"})
		for _, name := range closed {
			if res := call(t, srv, name, args[name]); !res.IsError || !strings.Contains(res.Content[0].Text, gatedTools[name]+"=1") {
				t.Errorf("%s with only %s = %+v, want disabled and its own flag named", name, flag, res)
			}
		}
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("file_write wrote with only the exec opt-in")
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "ran.marker")); err == nil {
		t.Error("a runbook ran with only the write opt-in")
	}
}

// The Champion dispatches tools this server does not offer. Their names are
// unknown here with every opt-in given.
func TestChampionToolNamesAreNotCallable(t *testing.T) {
	root := testRoot(t)
	srv := testServer(t, root, map[string]string{envAllowWrite: "1", envAllowExec: "1"})
	target := filepath.Join(root, "new.txt")
	for _, name := range []string{"write_file", "patch_file", "read_file", "model_switch", "kanban_create", "memory_write", "teach_write", "run_check", "", "FILE_WRITE"} {
		res := call(t, srv, name, jsonArgs(t, map[string]any{"path": target, "content": "x"}))
		if !res.IsError || !strings.HasPrefix(res.Content[0].Text, "Unknown tool: ") {
			t.Errorf("%q = %+v, want unknown", name, res)
		}
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("a tool that is not offered wrote a file")
	}
}

// The operator's grant is on a call of a tool the operator opened, and on no other.
func TestGrantOnlyWithItsOptIn(t *testing.T) {
	srv := testServer(t, testRoot(t), map[string]string{envAllowWrite: "1"})
	for name, want := range map[string]string{
		"write_file": envAllowWrite + "=1", "patch_file": envAllowWrite + "=1",
		"runbook_execute": "", "read_file": "", "local_llm": "", "kanban_create": "",
	} {
		got := ""
		for _, ref := range srv.toolCall(name, nil).Justification {
			got += ref.SourceLabel
		}
		if got != want {
			t.Errorf("a %s call carries the grant %q, want %q", name, got, want)
		}
	}
}

// A refusal says what it was: a path that is not allowed, a call that waits
// for a person this server cannot ask, a file that is not there.
func TestRefusalsAreToldApart(t *testing.T) {
	root := testRoot(t)
	srv := testServer(t, root, map[string]string{envAllowWrite: "1", envAllowExec: "1"})
	const noConfirm = "takes no confirmations"
	for _, tc := range []struct{ tool, args, has, not string }{
		{"runbook_execute", `{"name":"slo-check"}`, noConfirm, "not found"},
		{"file_read", `{"path":"/etc/shadow"}`, "ACCESS DENIED", noConfirm},
		{"runbook_show", `{}`, `argument "name"`, "empty"},
		{"runbook_execute", `{"dry_run":true}`, `argument "name"`, "empty"},
		{"runbook_execute", `{"name":"","dry_run":true}`, "empty runbook name", "invalid"},
		{"runbook_execute", `{"name":"slo-check","dry_run":"true"}`, "must be a boolean", noConfirm},
		{"corpus_search", `{"query":7}`, `argument "query"`, "search terms"},
		{"code_callers", `{}`, `argument "symbol"`, "empty"},
		{"file_read", `{}`, `argument "path"`, "ACCESS DENIED"},
		{"file_read", `{"path":""}`, "empty path", "ACCESS DENIED"},
		{"file_read", jsonArgs(t, map[string]any{"path": filepath.Join(root, "gone")}), "not found", "ACCESS DENIED"},
		{"file_patch", jsonArgs(t, map[string]any{"path": filepath.Join(root, "README.md"), "old_text": "absent", "new_text": "x"}), "", "not found: "},
	} {
		text := call(t, srv, tc.tool, tc.args).Content[0].Text
		if !strings.Contains(text, tc.has) || strings.Contains(text, tc.not) {
			t.Errorf("%s %s = %q, want %q in it and not %q", tc.tool, tc.args, text, tc.has, tc.not)
		}
	}
}

// A missing or mistyped argument is refused by name, before anything is written.
func TestWriteArgumentsAreChecked(t *testing.T) {
	root := testRoot(t)
	srv := testServer(t, root, map[string]string{envAllowWrite: "1"})
	readme, target := filepath.Join(root, "README.md"), filepath.Join(root, "new.txt")
	for _, tc := range []struct {
		tool, bad string
		args      map[string]any
	}{
		{"file_write", "path", map[string]any{"content": "x"}},
		{"file_write", "path", map[string]any{"path": 7, "content": "x"}},
		{"file_write", "content", map[string]any{"path": target}},
		{"file_write", "content", map[string]any{"path": target, "content": []string{"x"}}},
		{"file_write", "content", map[string]any{"path": target, "content": nil}},
		{"file_patch", "path", map[string]any{"old_text": "hello", "new_text": "bye"}},
		{"file_patch", "old_text", map[string]any{"path": readme, "new_text": "bye"}},
		{"file_patch", "new_text", map[string]any{"path": readme, "old_text": "hello"}},
		{"file_patch", "new_text", map[string]any{"path": readme, "old_text": "hello", "new_text": 0}},
	} {
		res := call(t, srv, tc.tool, jsonArgs(t, tc.args))
		if !res.IsError || !strings.Contains(res.Content[0].Text, fmt.Sprintf("argument %q", tc.bad)) {
			t.Errorf("%s %v = %+v, want %q refused", tc.tool, tc.args, res, tc.bad)
		}
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("a refused file_write left a file")
	}
	if b, _ := os.ReadFile(readme); string(b) != "hello from the sandbox\n" {
		t.Errorf("a refused file_patch changed README.md to %q", b)
	}
	// A patch that finds nothing, or that would leave the sandbox, is an error too.
	outside := filepath.Join(t.TempDir(), "o.txt")
	if err := os.WriteFile(outside, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{readme, outside} {
		old := "hello"
		if p == readme {
			old = "not in the file"
		}
		if res := call(t, srv, "file_patch", jsonArgs(t, map[string]any{"path": p, "old_text": old, "new_text": "bye"})); !res.IsError {
			t.Errorf("file_patch %s = %+v, want isError", p, res)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "hello" {
		t.Error("a patch outside the root landed")
	}
}

// file_read returns a whole file up to its cap and says when it cut one.
func TestFileReadCap(t *testing.T) {
	root := testRoot(t)
	srv := testServer(t, root, nil)
	for size, cut := range map[int]bool{maxFileReadBytes: false, maxFileReadBytes + 1: true} {
		p := filepath.Join(root, "big.txt")
		if err := os.WriteFile(p, []byte(strings.Repeat("z", size)), 0o600); err != nil {
			t.Fatal(err)
		}
		text := call(t, srv, "file_read", jsonArgs(t, map[string]any{"path": p})).Content[0].Text
		if n := strings.Count(text, "z"); n > maxFileReadBytes+10 || n < maxFileReadBytes {
			t.Errorf("%d bytes: %d came back, cap %d", size, n, maxFileReadBytes)
		}
		if strings.Contains(text, "[truncated by zhen-mcp") != cut {
			t.Errorf("%d bytes: the note is wrong, want cut %v: …%s", size, cut, text[len(text)-60:])
		}
	}
}

// Numbers are whole numbers in range. What is asked beyond a tool's cap is cut
// to it, and nothing or less asks for the default.
func TestCountArgumentsAreBounded(t *testing.T) {
	ix := &codeindex.Index{Head: "0123456789abcdef"}
	for i := range 150 {
		ix.Chunks = append(ix.Chunks, codeindex.Chunk{ID: fmt.Sprint("a", i), Path: fmt.Sprintf("p%d.go", i), Kind: "func", Symbol: "Greet", Content: "body-of-it"})
		ix.Calls = append(ix.Calls, codeindex.Call{Caller: "Use", Callee: "Greet", Path: "called-from.go", Line: i + 1})
	}
	dir := t.TempDir()
	if err := codeindex.Save(dir, ix); err != nil {
		t.Fatal(err)
	}
	vor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name, ok := strings.CutPrefix(r.URL.Path, "/api/topics/"); ok {
			_ = json.NewEncoder(w).Encode(map[string]string{"name": name, "category": "wiki", "content": strings.Repeat("s", 2*corpusSnippetBytes)})
			return
		}
		var topics []map[string]string
		for i := range 30 {
			topics = append(topics, map[string]string{"name": fmt.Sprintf("wotan-%d", i), "topic": fmt.Sprintf("wotan-%d", i), "category": "wiki"})
		}
		_ = json.NewEncoder(w).Encode(topics)
	}))
	defer vor.Close()
	srv := testServer(t, testRoot(t), map[string]string{envVorURL: vor.URL, "ZHEN_CODE_INDEX_DIR": dir})

	for _, tool := range []struct {
		name, key, arg, value, counted string
		def, most                      int
	}{
		{"code_definition", "limit", "symbol", "Greet", "body-of-it", 5, 20},
		{"code_callers", "limit", "symbol", "Greet", "called-from.go", 20, 100},
		{"corpus_search", "k", "query", "wotan", "(source_trust: unlabelled)", corpusDefaultK, corpusMaxK},
	} {
		for asked, want := range map[any]int{
			nil: tool.def, 0: tool.def, -3: tool.def, 1: 1, tool.most: tool.most, tool.most + 1: tool.most, 1 << 31: tool.most,
			1<<31 + 1: -1, -(1<<31 + 1): -1, 1.5: -1, "7": -1, true: -1,
		} {
			args := map[string]any{tool.arg: tool.value}
			if asked != nil {
				args[tool.key] = asked
			}
			res := call(t, srv, tool.name, jsonArgs(t, args))
			if want < 0 {
				if !res.IsError || !strings.Contains(res.Content[0].Text, "must be an integer") {
					t.Errorf("%s %s=%v = %.200s, want it refused", tool.name, tool.key, asked, res.Content[0].Text)
				}
				continue
			}
			if got := strings.Count(res.Content[0].Text, tool.counted); res.IsError || got != want {
				t.Errorf("%s %s=%v gave %d results (error %v), want %d", tool.name, tool.key, asked, got, res.IsError, want)
			}
			if n := strings.Count(res.Content[0].Text, "s"); tool.name == "corpus_search" && n > want*(corpusSnippetBytes+40)+40 {
				t.Errorf("corpus_search returned about %d bytes for %d topics, want snippets of %d", n, want, corpusSnippetBytes)
			}
		}
	}

	for symbol, refused := range map[string]bool{strings.Repeat("x", maxCodeSymbolBytes): false, strings.Repeat("x", maxCodeSymbolBytes+1): true, "": true, "rm -rf /": true} {
		for _, name := range []string{"code_definition", "code_callers"} {
			if res := call(t, srv, name, jsonArgs(t, map[string]any{"symbol": symbol})); res.IsError != refused {
				t.Errorf("%s with a symbol of %d bytes = %.80s, want refused %v", name, len(symbol), res.Content[0].Text, refused)
			}
		}
	}
}

// local_llm's limits, from both sides: at the limit the request goes out as asked.
func TestLocalLLMLimits(t *testing.T) {
	ts, seen := fakeLlama(t, 200, `{"model":"m","choices":[{"message":{"content":"ok"}}]}`)
	srv := testServer(t, testRoot(t), map[string]string{envLocalLLMURL: ts.URL})
	half := strings.Repeat("a", localLLMMaxPromptBytes/2)
	for _, tc := range []struct {
		args      map[string]any
		ok        bool
		maxTokens float64
		temp      float64
	}{
		{map[string]any{"prompt": "x"}, true, localLLMDefaultMaxTokens, localLLMDefaultTemp},
		{map[string]any{"prompt": "x", "max_tokens": 1, "temperature": 2}, true, 1, 2},
		{map[string]any{"prompt": "x", "max_tokens": localLLMMaxTokensCap + 1}, true, localLLMMaxTokensCap, localLLMDefaultTemp},
		{map[string]any{"prompt": half, "system": half}, true, localLLMDefaultMaxTokens, localLLMDefaultTemp},
		{map[string]any{"prompt": half, "system": half + "a"}, false, 0, 0},
		{map[string]any{"prompt": "x", "max_tokens": -1}, false, 0, 0},
		{map[string]any{"prompt": "x", "temperature": -0.1}, false, 0, 0},
		{map[string]any{"prompt": "x", "temperature": 2.1}, false, 0, 0},
	} {
		*seen = nil
		res := call(t, srv, "local_llm", jsonArgs(t, tc.args))
		if res.IsError == tc.ok || (len(*seen) == 1) != tc.ok {
			t.Errorf("%.80v: isError %v, %d requests; want accepted %v", tc.args, res.IsError, len(*seen), tc.ok)
			continue
		}
		if !tc.ok {
			continue
		}
		if (*seen)[0]["max_tokens"] != tc.maxTokens || (*seen)[0]["temperature"] != tc.temp {
			t.Errorf("%.80v sent max_tokens %v temperature %v", tc.args, (*seen)[0]["max_tokens"], (*seen)[0]["temperature"])
		}
		if msgs, _ := (*seen)[0]["messages"].([]any); tc.args["system"] == nil && len(msgs) != 1 {
			t.Errorf("%.80v sent %d messages, want no empty system message", tc.args, len(msgs))
		}
	}
	answer := func(n int) string {
		ts, _ := fakeLlama(t, 200, `{"choices":[{"message":{"content":"`+strings.Repeat("y", n)+`"}}]}`)
		return call(t, testServer(t, testRoot(t), map[string]string{envLocalLLMURL: ts.URL}), "local_llm", `{"prompt":"x"}`).Content[0].Text
	}
	if text := answer(localLLMMaxAnswerChars); strings.Contains(text, "truncated") {
		t.Error("an answer of exactly the cap is cut")
	}
	if n := strings.Count(answer(localLLMMaxAnswerChars+500), "y"); n > localLLMMaxAnswerChars+50 {
		t.Errorf("%d characters of a long answer came back, cap %d", n, localLLMMaxAnswerChars)
	}
	for secs, ok := range map[string]bool{"600": true, "600.1": false, "-1": false, "0.5": true} {
		if cfg := testConfig(t, testRoot(t), map[string]string{envLocalLLMTimeout: secs}); (cfg.llmErr == nil) != ok {
			t.Errorf("a timeout of %s seconds: %v, want accepted %v", secs, cfg.llmErr, ok)
		}
	}
}

// A bad setting stops the call though the server would answer, and a task
// family that is no plain name is left out of the capture.
func TestLocalLLMRefusesABadSettingAndDropsABadFamily(t *testing.T) {
	ts, seen := fakeLlama(t, 200, `{"choices":[{"message":{"content":"ok"}}]}`)
	for _, secs := range []string{"0", "601", "soon"} {
		srv := testServer(t, testRoot(t), map[string]string{envLocalLLMURL: ts.URL, envLocalLLMTimeout: secs})
		if res := call(t, srv, "local_llm", `{"prompt":"x"}`); !res.IsError || len(*seen) != 0 {
			t.Errorf("a timeout of %q: %+v after %d requests", secs, res, len(*seen))
		}
	}
	dir := filepath.Join(t.TempDir(), "cap")
	srv := testServer(t, testRoot(t), map[string]string{envLocalLLMURL: ts.URL, envCaptureDir: dir})
	for _, family := range []any{"../up", "Upper", strings.Repeat("a", 65), 7} {
		if res := call(t, srv, "local_llm", jsonArgs(t, map[string]any{"prompt": "x", "task_family": family})); res.IsError {
			t.Errorf("task_family %v = %+v", family, res)
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("capture files = %v", files)
	}
	if b, err := os.ReadFile(files[0]); err != nil || strings.Count(string(b), "\n") != 4 || strings.Contains(string(b), `"task_family":"`) {
		t.Errorf("capture = %s, %v; want four records without a family", b, err)
	}
}

// Every tool the server runs itself asks the Champion first.
func TestEveryOwnToolIsGated(t *testing.T) {
	hits := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits++; _, _ = io.WriteString(w, "[]") }))
	defer ts.Close()
	srv := testServer(t, testRoot(t), map[string]string{envVorURL: ts.URL, envLocalLLMURL: ts.URL})
	srv.cfg.services = []service{{name: "x", base: ts.URL}}
	for name, args := range map[string]string{
		"corpus_search": `{"query":"rm -rf /etc"}`, "service_health": `{"note":"rm -rf /etc"}`, "local_llm": `{"prompt":"rm -rf /etc"}`,
		"code_definition": `{"symbol":"x","note":"rm -rf /etc"}`, "code_callers": `{"symbol":"x","note":"rm -rf /etc"}`,
	} {
		if res := call(t, srv, name, args); !res.IsError || !strings.HasPrefix(res.Content[0].Text, "ACCESS DENIED: ") || len(res.Content[0].Text) < 20 {
			t.Errorf("%s = %+v, want ACCESS DENIED with a reason", name, res)
		}
	}
	if hits != 0 {
		t.Errorf("%d requests went out for refused calls", hits)
	}
}

// A bare name must mean one runbook. With two of a name neither is chosen.
func TestAmbiguousRunbookNameIsRefused(t *testing.T) {
	root := testRoot(t)
	put := func(rel, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "runbooks", rel), []byte("metadata:\n  name: "+name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("infra/slo-check.yaml", "the-other")
	put("top.yaml", "top-level")
	put("both.yaml", "both-top")
	put("infra/both.yaml", "both-infra")
	srv := testServer(t, root, map[string]string{envAllowExec: "1"})
	for _, name := range []string{"slo-check", "both"} {
		for _, tool := range []string{"runbook_show", "runbook_execute"} {
			if res := call(t, srv, tool, jsonArgs(t, map[string]any{"name": name, "dry_run": true})); !res.IsError || !strings.Contains(res.Content[0].Text, "ambiguous") {
				t.Errorf("%s %s = %+v, want ambiguous", tool, name, res)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "ran.marker")); err == nil {
		t.Error("an ambiguous runbook ran")
	}
	if text := call(t, srv, "runbook_list", `{}`).Content[0].Text; !strings.Contains(text, "### other/\n  - both\n  - top\n") {
		t.Errorf("runbooks at the top are not listed as such: %s", text)
	}
	for name, want := range map[string]string{"infra/slo-check": "the-other", "observe/slo-check": "name: slo-check", "top": "top-level"} {
		if res := call(t, srv, "runbook_show", jsonArgs(t, map[string]any{"name": name})); res.IsError || !strings.Contains(res.Content[0].Text, want) {
			t.Errorf("runbook_show %s = %+v, want %q", name, res, want)
		}
	}
}

// A run that fails is an error, and only the end of a long output comes back.
func TestRunbookExecuteFailureAndOutputCap(t *testing.T) {
	root := testRoot(t)
	srv := testServer(t, root, map[string]string{envAllowExec: "1"})
	run := func(body string) (string, bool) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "scripts", "run-runbook.py"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		res := call(t, srv, "runbook_execute", `{"name":"slo-check","dry_run":true}`)
		return res.Content[0].Text, res.IsError
	}
	if text, failed := run("import sys\nprint('went wrong')\nsys.exit(3)\n"); !failed || !strings.Contains(text, "FAILED (exit 3") || !strings.Contains(text, "went wrong") {
		t.Errorf("a failed run = %v %q", failed, text)
	}
	if text, failed := run(fmt.Sprintf("print('q' * %d + 'END')\n", runbookOutputTail+500)); failed || !strings.Contains(text, "[…]") || !strings.Contains(text, "END") || strings.Count(text, "q") > runbookOutputTail {
		t.Errorf("a long output: failed %v, %d bytes of it", failed, strings.Count(text, "q"))
	}
	if text, failed := run(fmt.Sprintf("import sys\nsys.stdout.write('q' * %d)\n", runbookOutputTail)); failed || strings.Contains(text, "[…]") || strings.Count(text, "q") != runbookOutputTail {
		t.Errorf("an output of the cap: failed %v, %d bytes of it", failed, strings.Count(text, "q"))
	}
}

// The root is where every path rule starts: a wrong one must not be taken.
func TestProjectRootIsADirectoryOfThisRepo(t *testing.T) {
	root := testRoot(t)
	if _, err := findProjectRoot(filepath.Join(root, "go.mod"), nil); err == nil {
		t.Error("a file was taken as the project root")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if got, err := findProjectRoot(link, nil); err != nil || got != mustReal(t, root) {
		t.Errorf("a link as root = %q, %v; want what it points to", got, err)
	}
	// Half a root is passed over for the whole one above it.
	for _, half := range []func(dir string) error{
		func(dir string) error { return os.WriteFile(filepath.Join(dir, "go.mod"), nil, 0o600) },
		func(dir string) error { return os.Mkdir(filepath.Join(dir, "runbooks"), 0o750) },
		func(dir string) error {
			_ = os.WriteFile(filepath.Join(dir, "runbooks"), nil, 0o600)
			return os.WriteFile(filepath.Join(dir, "go.mod"), nil, 0o600)
		},
		func(dir string) error {
			_ = os.Mkdir(filepath.Join(dir, "runbooks"), 0o750)
			return os.Mkdir(filepath.Join(dir, "go.mod"), 0o750)
		},
	} {
		dir, err := os.MkdirTemp(root, "half")
		if err != nil {
			t.Fatal(err)
		}
		if err := half(dir); err != nil {
			t.Fatal(err)
		}
		if got, err := findProjectRoot("", []string{filepath.Join(root, "missing"), dir}); err != nil || got != mustReal(t, root) {
			t.Errorf("from half a root = %q, %v; want %s", got, err, root)
		}
	}
	if _, err := newServer(config{}, slog.New(slog.DiscardHandler)); err == nil {
		t.Error("a server without a project root started")
	}
}

// A hit is answered with the topic of its own category, and so with that
// topic's trust label. A topic that cannot be read is not counted.
func TestCorpusSearchKeepsTheHitsCategory(t *testing.T) {
	vor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		category := r.URL.Query().Get("category")
		switch r.URL.Path {
		case "/api/search":
			_, _ = io.WriteString(w, `[{"topic":"notes","category":"outside"},{"topic":"notes","category":"wiki"},{"topic":"gone","category":"wiki"}]`)
		case "/api/topics":
			_, _ = io.WriteString(w, `[]`)
		case "/api/topics/notes":
			trust := "canonical"
			if category == "outside" {
				trust = "external"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"name": "notes", "category": category, "content": "text of " + category, "source_trust": trust})
		default:
			http.NotFound(w, r)
		}
	}))
	defer vor.Close()
	res := call(t, testServer(t, testRoot(t), map[string]string{envVorURL: vor.URL}), "corpus_search", `{"query":"wotan"}`)
	if text := res.Content[0].Text; res.IsError || !strings.HasPrefix(text, "Found 1 results") || !strings.Contains(text, "[1] outside/notes (source_trust: external)\ntext of outside") {
		t.Errorf("corpus_search = %s", text)
	}
}

// A vor address that is refused costs corpus_search and no other tool.
func TestBadVorAddressCostsOneTool(t *testing.T) {
	root := testRoot(t)
	srv := testServer(t, root, map[string]string{envVorURL: "file:///etc/passwd"})
	if res := call(t, srv, "corpus_search", `{"query":"wotan"}`); !res.IsError || !strings.Contains(res.Content[0].Text, "vor unavailable") {
		t.Errorf("corpus_search = %+v", res)
	}
	if res := call(t, srv, "file_read", jsonArgs(t, map[string]any{"path": filepath.Join(root, "README.md")})); res.IsError {
		t.Errorf("file_read = %+v", res)
	}
}

func TestArgumentsAreAnObject(t *testing.T) {
	srv := testServer(t, testRoot(t), nil)
	for raw, ok := range map[string]bool{"": true, "null": true, "{}": true, "[]": false, `"x"`: false, "7": false, "{": false} {
		if res := call(t, srv, "runbook_list", raw); res.IsError == ok {
			t.Errorf("arguments %q = %+v, want accepted %v", raw, res, ok)
		}
	}
}

// A service is healthy only when its own probe path answers 200 in time.
func TestServiceHealthReadsTheStatus(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ready":
		case "/slow/health":
			select {
			case <-r.Context().Done():
			case <-time.After(3 * healthTimeout):
			}
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer ts.Close()
	srv := testServer(t, testRoot(t), nil)
	srv.cfg.services = []service{{name: "own-path", base: ts.URL, health: "/ready"}, {name: "sick", base: ts.URL}, {name: "slow", base: ts.URL + "/slow"}, {name: "no-url", base: "http://%zz"}}
	text := call(t, srv, "service_health", `{}`).Content[0].Text
	if !strings.Contains(text, "1/4 healthy") || !strings.Contains(text, "[OK]   own-path") {
		t.Errorf("service_health = %s", text)
	}
}

// One log line per call names who called and what came of it.
func TestCallLogNamesTheCaller(t *testing.T) {
	var buf strings.Builder
	root := testRoot(t)
	srv, err := newServer(testConfig(t, root, nil), slog.New(slog.NewJSONHandler(&buf, nil)))
	if err != nil {
		t.Fatal(err)
	}
	call(t, srv, "service_health", `{}`)
	if log := buf.String(); !strings.Contains(log, `"principal":"tty:`) || !strings.Contains(log, `"is_error":false`) || !strings.Contains(log, `"input_sha256"`) || strings.Count(log, `"tool call"`) != 1 {
		t.Errorf("log = %s", log)
	}
	if u, err := user.Current(); err != nil || processPrincipal() != "tty:"+u.Username {
		t.Errorf("principal = %q, want the user of this process (%v)", processPrincipal(), err)
	}
	if clip(strings.Repeat("a", 512), 512) != strings.Repeat("a", 512) || clip(strings.Repeat("a", 513), 512) != strings.Repeat("a", 512)+"…" {
		t.Error("clip does not cut at its bound")
	}
}
