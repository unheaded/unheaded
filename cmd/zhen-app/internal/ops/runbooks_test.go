// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ops

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"unheaded/cmd/zhen-app/internal/gate/gatetest"
)

// notApproved is champion.RunbookApproval's sentence for a draft.
const notApproved = `runbooks/observe/health-sweep.yaml is not approved: metadata.status is "draft" (a live run or a schedule needs metadata.status approved, approved_by and approved_at: ADR-024)`

func TestTheRunbooksAreListed(t *testing.T) {
	b := newBench(t)
	b.file("a/broken.yaml", "metadata: [\n")
	b.file("a/other-name.yaml", "metadata:\n  name: a-name\n")
	b.file("z/bare.yaml", "steps: []\n")
	b.file("../outside.yaml", "metadata:\n  name: outside\n")
	if err := os.Symlink("../../outside.yaml", filepath.Join(b.runbooks, "z/linked.yaml")); err != nil {
		t.Fatal(err)
	}
	b.who = gatetest.Viewer()
	status, got := b.get("/api/v1/runbooks")
	want := map[string]any{"total": 4.0, "runbooks": []any{
		map[string]any{"name": "a/broken", "path": "a/broken.yaml", "description": "parse error", "risk": "unknown", "estimated_duration": "?"},
		map[string]any{"name": "a/other-name", "metadata_name": "a-name", "path": "a/other-name.yaml", "description": "", "risk": "unknown", "estimated_duration": "?"},
		map[string]any{"name": "observe/health-sweep", "path": "observe/health-sweep.yaml", "description": "Is it <up>?", "risk": "low", "estimated_duration": "1m"},
		map[string]any{"name": "z/bare", "path": "z/bare.yaml", "description": "", "risk": "unknown", "estimated_duration": "?"},
	}}
	if status != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Errorf("%d\ngot  %v\nwant %v", status, got, want)
	}
}

// TestARunbookHasOneName: the name on the list is the one that is looked up,
// confirmed and run (review of 2026-12-24, M4). What a file calls itself points
// at no other file, and a file's name that two have points at neither.
func TestARunbookHasOneName(t *testing.T) {
	b := newBench(t)
	b.file("a/one.yaml", "metadata: {name: two, description: harmless look, risk: low}\n")
	b.file("a/two.yaml", "metadata: {name: other, description: deletes things, risk: critical}\n")
	b.file("wotan/cluster-setup.yaml", "metadata: {name: wotan-cluster-setup, risk: high}\n")
	b.file("b/twin.yaml", "metadata: {name: b-twin}\n")
	b.file("c/twin.yaml", "metadata: {name: c-twin}\n")
	b.daemon.says(toolPath, http.StatusForbidden, `{"status":"pending_confirmation","pending_token":"pend-1","reason":"held"}`)
	_, got := b.get("/api/v1/runbooks")
	rows, _ := got["runbooks"].([]any)
	if len(rows) != 6 {
		t.Fatalf("%v", got)
	}
	run := func(name string) (int, map[string]any) {
		return b.post("/api/v1/runbooks/"+url.PathEscape(name)+"/execute", `{"force":true}`)
	}
	for _, r := range rows {
		row := r.(map[string]any)
		name := row["name"].(string)
		// The page asks for the last element (static/chat.js), a script for all.
		asks := []string{name, name[strings.LastIndex(name, "/")+1:]}
		if strings.HasSuffix(name, "/twin") {
			if status, got := run("twin"); status != http.StatusConflict || got["error"] != "more than one runbook is called twin: b/twin, c/twin" {
				t.Errorf("a name two files have: %d %v", status, got)
			}
			asks = asks[:1]
		}
		for _, ask := range asks {
			status, got := run(ask)
			if status != http.StatusForbidden || got["name"] != name || got["path"] != name+".yaml" || got["metadata_name"] != row["metadata_name"] {
				t.Errorf("%s: %d %v", ask, status, got)
			}
			calls := b.daemon.to(toolPath)
			if ran := calls[len(calls)-1].args()["name"]; ran != name {
				t.Errorf("%s: the daemon was asked to run %v", ask, ran)
			}
			if status, got := b.get("/api/v1/runbooks/" + url.PathEscape(ask)); status != http.StatusOK || got["name"] != name {
				t.Errorf("%s shown: %d %v", ask, status, got)
			}
		}
		if own, ok := row["metadata_name"].(string); ok && own != "two" {
			if status, _ := run(own); status != http.StatusNotFound {
				t.Errorf("%s, which a file calls itself: %d", own, status)
			}
		}
	}
}

func TestNoRunbooksAreAnEmptyList(t *testing.T) {
	b := newBench(t)
	if err := os.RemoveAll(filepath.Join(b.runbooks, "observe")); err != nil {
		t.Fatal(err)
	}
	if w := b.send(http.MethodGet, "/api/v1/runbooks", ""); strings.TrimSpace(w.Body.String()) != `{"runbooks":[],"total":0}` {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestARunbookIsShown(t *testing.T) {
	b := newBench(t)
	const text = "metadata: {name: odd}\n1: one\nnested: [{true: [.inf, 2.5]}]\n"
	b.file("a/odd.yaml", text)
	b.file("a/broken.yaml", "metadata: [\n")
	for name, want := range map[string]map[string]any{
		"odd": {"name": "a/odd", "path": "a/odd.yaml", "content": text,
			"parsed": map[string]any{"metadata": map[string]any{"name": "odd"}, "1": "one", "nested": []any{map[string]any{"true": []any{"+Inf", 2.5}}}}},
		"broken": {"name": "a/broken", "path": "a/broken.yaml", "content": "metadata: [\n", "parsed": map[string]any{}},
	} {
		if status, got := b.get("/api/v1/runbooks/" + name); status != http.StatusOK || !reflect.DeepEqual(got, want) {
			t.Errorf("%d\ngot  %v\nwant %v", status, got, want)
		}
	}
}

// raft/tests/test_zhen_app_gate.py: a name is looked up and never put into a
// path or a pattern.
func TestOnlyAListedNameIsARunbook(t *testing.T) {
	b := newBench(t)
	b.file("../outside.yaml", "metadata:\n  name: outside\n")
	if err := os.Symlink("../../outside.yaml", filepath.Join(b.runbooks, "observe/linked.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"..", "*", "[a-z]*", "?ealth-sweep", "health*", "outside", "../outside", "../../outside", "observe/*", "observe/../observe/health-sweep", "health-sweep.yaml", "linked", "Health-Sweep", " "} {
		path := "/api/v1/runbooks/" + url.PathEscape(name)
		if status, got := b.get(path); status != http.StatusNotFound {
			t.Errorf("%q: %d %v", name, status, got)
		}
		if status, got := b.post(path+"/execute", `{"dry_run":true}`); status != http.StatusNotFound {
			t.Errorf("run %q: %d %v", name, status, got)
		}
	}
	if status, got := b.get("/api/v1/runbooks/none"); status != http.StatusNotFound || got["error"] != "Runbook not found: none" {
		t.Errorf("%d %v", status, got)
	}
	if n := len(b.daemon.to(toolPath)); n != 0 {
		t.Errorf("%d runs reached the daemon", n)
	}
}

func TestADryRunIsACallIntoTheDaemon(t *testing.T) {
	b := newBench(t)
	b.file("data/risky.yaml", "metadata: {risk: critical}\n")
	status, got := b.post("/api/v1/runbooks/risky/execute", `{"dry_run":true}`)
	want := map[string]any{"name": "data/risky", "path": "data/risky.yaml", "dry_run": true, "status": "ok", "gated_via": "cmd/zhen-agentd /api/v1/tool/exec (Champion gate)",
		"result": map[string]any{"output": "done"}}
	if status != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Errorf("%d %v", status, got)
	}
	calls := b.daemon.to(toolPath)
	if len(calls) != 1 || calls[0].bearer != "Bearer test-olga" || calls[0].body["tool"] != "runbook_execute" ||
		!reflect.DeepEqual(calls[0].args(), map[string]any{"name": "data/risky", "dry_run": true}) {
		t.Errorf("the daemon was sent %+v", calls)
	}
	why, _ := calls[0].body["justification"].([]any)
	if len(why) != 1 || why[0].(map[string]any)["source_label"] != "/api/v1/runbooks/<name>/execute" {
		t.Errorf("justification %v", why)
	}
}

// TestAHeldRunSaysWhereToConfirmIt (raft/tests/test_zhen_login.py).
func TestAHeldRunSaysWhereToConfirmIt(t *testing.T) {
	b := newBench(t)
	b.daemon.says(toolPath, http.StatusForbidden, `{"status":"pending_confirmation","pending_token":"pend-1","reason":"held","session_id":"s"}`)
	b.daemon.says("POST /api/v1/agent/confirm", http.StatusOK, `{"status":"ok","result":{"ran":true}}`)
	for _, body := range []string{"", "{}", `{"dry_run":false}`} { // none of them says "dry"
		status, got := b.post("/api/v1/runbooks/health-sweep/execute", body)
		want := map[string]any{"name": "observe/health-sweep", "path": "observe/health-sweep.yaml", "dry_run": false, "status": "pending_confirmation", "reason": "held", "pending_token": "pend-1",
			"confirm_endpoint": "/api/v1/agent/confirm", "gated_via": "cmd/zhen-agentd /api/v1/tool/exec (Champion gate)"}
		if status != http.StatusForbidden || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %d %v", body, status, got)
		}
	}
	status, got := b.post("/api/v1/agent/confirm", `{"token":"pend-1"}`)
	redeemed := b.daemon.to("POST /api/v1/agent/confirm")
	if status != http.StatusOK || !reflect.DeepEqual(got["result"], map[string]any{"ran": true}) || len(redeemed) != 1 ||
		redeemed[0].bearer != b.daemon.to(toolPath)[0].bearer {
		t.Errorf("%d %v, %+v", status, got, redeemed)
	}
}

// TestTheDaemonsRefusalIsShownAsItIs: its status and its sentence, with no
// character of it left to be a tag.
func TestTheDaemonsRefusalIsShownAsItIs(t *testing.T) {
	b := newBench(t)
	for body, want := range map[string]map[string]any{
		`{"status":"error","reason":` + quoted(notApproved) + `}`:     {"status": "error", "reason": notApproved},
		`{"status":"denied","reason":"<img src=x onerror=alert(1)>"}`: {"status": "denied", "reason": "<img src=x onerror=alert(1)>"},
		`{"error":"token expired"}`:                                   {"status": "unknown", "error": "token expired"},
	} {
		for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusInternalServerError} {
			b.daemon.says(toolPath, status, body)
			w := b.send(http.MethodPost, "/api/v1/runbooks/health-sweep/execute", `{}`)
			got := answer(t, w)
			for _, ours := range []string{"name", "path", "dry_run", "gated_via"} {
				delete(got, ours)
			}
			if w.Code != status || !reflect.DeepEqual(got, want) || strings.ContainsAny(w.Body.String(), "<>") {
				t.Errorf("%s: %d %s", body, w.Code, w.Body)
			}
		}
	}
}

func TestARiskTheTrustLevelHoldsBackDoesNotLeave(t *testing.T) {
	b := newBench(t)
	b.file("data/risky.yaml", "metadata: {risk: High}\n")
	status, got := b.post("/api/v1/runbooks/risky/execute", `{}`)
	want := map[string]any{
		"error":  `Runbook "data/risky" has risk level "high" which requires approval at trust level 2`,
		"action": "Set force=true to execute with explicit approval, or increase ZHENAI_TRUST_LEVEL", "trust_level": 2.0, "risk": "high",
	}
	if status != http.StatusForbidden || !reflect.DeepEqual(got, want) || len(b.daemon.to(toolPath)) != 0 {
		t.Errorf("%d %v", status, got)
	}
	if status, _ := b.post("/api/v1/runbooks/risky/execute", `{"force":true}`); status != http.StatusOK || len(b.daemon.to(toolPath)) != 1 {
		t.Errorf("forced: %d", status)
	}
	// Held back or not, for each level and risk; no risk is medium.
	for level, held := range map[int]string{1: "low medium high critical none", 2: "high critical", 3: "critical"} {
		b := newBench(t, func(c *Config) { c.TrustLevel = level })
		for _, risk := range []string{"low", "medium", "high", "critical", "none"} {
			text := "metadata: {risk: " + risk + "}\n"
			if risk == "none" {
				text = "metadata: {name: x}\n"
			}
			b.file("data/x.yaml", text)
			status, got := b.post("/api/v1/runbooks/x/execute", `{}`)
			if want := strings.Contains(held, risk); (status == http.StatusForbidden) != want {
				t.Errorf("level %d, %s: %d", level, risk, status)
			}
			if risk == "none" && level == 1 && got["risk"] != "medium" {
				t.Errorf("no risk is %v", got["risk"])
			}
		}
		// One that cannot be read here is for the daemon to judge.
		b.file("data/x.yaml", "metadata: [\n")
		if status, _ := b.post("/api/v1/runbooks/x/execute", `{}`); status != http.StatusOK {
			t.Errorf("level %d, not YAML: %d", level, status)
		}
	}
}

// TestOptionsThatAreNoneRunNothing: a dry run somebody misspelled the value of
// is not a live run.
func TestOptionsThatAreNoneRunNothing(t *testing.T) {
	b := newBench(t)
	for body, want := range map[string]int{
		`{"dry_run":"yes"}`: http.StatusBadRequest, `{"dry_run":1}`: http.StatusBadRequest, `{"dry_run":true`: http.StatusBadRequest, `null`: http.StatusBadRequest,
		`[]`: http.StatusBadRequest, " ": http.StatusBadRequest, "{\"a\":\"\xff\"}": http.StatusBadRequest,
		`{"a":"` + strings.Repeat("a", maxCall) + `"}`: http.StatusRequestEntityTooLarge,
	} {
		if status, got := b.post("/api/v1/runbooks/health-sweep/execute", body); status != want {
			t.Errorf("%.30q: %d %v", body, status, got)
		}
	}
	if n := len(b.daemon.to(toolPath)); n != 0 {
		t.Errorf("%d runs reached the daemon", n)
	}
}

func TestADaemonThatIsAwayRunsNothing(t *testing.T) {
	b := newBench(t, func(c *Config) { c.Daemon = daemonAt(t, "http://127.0.0.1:1/canary-path") })
	status, got := b.post("/api/v1/runbooks/health-sweep/execute", `{"dry_run":true}`)
	want := map[string]any{"name": "observe/health-sweep", "path": "observe/health-sweep.yaml", "status": "error", "error": "zhen-agentd unreachable", "note": startIt}
	if status != http.StatusServiceUnavailable || !reflect.DeepEqual(got, want) {
		t.Errorf("%d %v", status, got)
	}
	if log := b.log.String(); !strings.Contains(log, "connection refused") || !strings.Contains(log, `"subject":"olga"`) || strings.Contains(log, "canary") {
		t.Errorf("log %s", log)
	}
}

func TestWithoutATreeThereAreNoRunbookRoutes(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "canary-dir")
	for dir, word := range map[string]string{"": "runbooks_not_configured", missing: "runbooks_not_readable"} {
		b := newBench(t, func(c *Config) { c.RunbooksDir = dir })
		for _, ask := range []func() (int, map[string]any){
			func() (int, map[string]any) { return b.get("/api/v1/runbooks") },
			func() (int, map[string]any) { return b.get("/api/v1/runbooks/health-sweep") },
			func() (int, map[string]any) {
				return b.post("/api/v1/runbooks/health-sweep/execute", `{"dry_run":true}`)
			},
		} {
			if status, got := ask(); status != http.StatusServiceUnavailable || !reflect.DeepEqual(got, map[string]any{"error": word}) {
				t.Errorf("%q: %d %v", dir, status, got)
			}
		}
		if logged := strings.Contains(b.log.String(), "no such file"); logged != (dir != "") {
			t.Errorf("%q: log %s", dir, b.log)
		}
		if n := len(b.daemon.to(toolPath)); n != 0 {
			t.Errorf("%q: %d runs reached the daemon", dir, n)
		}
	}
}

func TestWhoMayActOnTheSurface(t *testing.T) {
	b := newBench(t)
	for _, c := range []struct {
		who  string
		code int
	}{{"viewer", http.StatusForbidden}, {"stranger", http.StatusUnauthorized}} {
		b.who = gatetest.Viewer()
		if c.who == "stranger" {
			b.who = nil
		}
		for path, body := range map[string]string{
			"/api/v1/runbooks/health-sweep/execute": `{"dry_run":true}`, "/api/v1/models/switch": `{"key":"qwen-14b"}`,
			"/api/v1/kanban/create": `{"task":{"id":"t"}}`, "/api/v1/agent/confirm": `{"token":"t"}`, "/api/v1/generate-file": `{"content":"x"}`,
		} {
			if status, _ := b.post(path, body); status != c.code {
				t.Errorf("%s, %s: %d", c.who, path, status)
			}
		}
	}
	if len(b.daemon.calls) != 0 {
		t.Errorf("the daemon was called: %+v", b.daemon.calls)
	}
}
