// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package ops

import (
	"encoding/json"
	"mime"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/zhen-app/internal/gate/gatetest"
)

func quoted(s string) string { b, _ := json.Marshal(s); return string(b) }

// ── the models ──────────────────────────────────────────────────────────

func TestTheModelsAreTheDaemons(t *testing.T) {
	b := newBench(t)
	b.who = gatetest.Viewer()
	status, got := b.get("/api/v1/models")
	want := map[string]any{"keys": []any{"qwen-7b", "qwen-14b"}, "current": "qwen-7b", "current_label": nil, "count": 2.0}
	if status != http.StatusOK || !reflect.DeepEqual(got, want) || b.daemon.to(modelsPath)[0].bearer != "Bearer test-vic" {
		t.Errorf("%d %v", status, got)
	}
	// None is loaded, or none that has a key.
	b.daemon.says(modelsPath, http.StatusOK, `{"active":"","models":[{"key":"a"}]}`)
	if _, got := b.get("/api/v1/models"); got["current"] != nil || got["current_label"] != "the-setting" || got["count"] != 1.0 {
		t.Errorf("none loaded: %v", got)
	}
}

func TestADaemonWithNoModelsIsAnEmptyList(t *testing.T) {
	want := map[string]any{"keys": []any{}, "current": nil, "current_label": "the-setting", "count": 0.0}
	for name, c := range map[string]struct {
		status int
		body   string
		change func(*Config)
	}{
		"away":     {change: func(c *Config) { c.Daemon = daemonAt(t, "http://127.0.0.1:1") }},
		"refuses":  {status: http.StatusForbidden, body: `{"error":"no"}`},
		"fails":    {status: http.StatusBadGateway, body: `{"error":"switch-model.sh"}`},
		"says 7":   {status: http.StatusOK, body: `{"models":7}`},
		"says {}":  {status: http.StatusOK, body: `{}`},
		"is wrong": {status: http.StatusOK, body: `<html>`},
	} {
		b := newBench(t)
		if c.change != nil {
			b = newBench(t, c.change)
		} else {
			b.daemon.says(modelsPath, c.status, c.body)
		}
		if status, got := b.get("/api/v1/models"); status != http.StatusOK || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %d %v", name, status, got)
		}
		if name != "says {}" && !strings.Contains(b.log.String(), "the models") {
			t.Errorf("%s: log %s", name, b.log)
		}
	}
}

// TestTheDaemonsSentenceIsCutInTheLog: it can be as long as an answer.
func TestTheDaemonsSentenceIsCutInTheLog(t *testing.T) {
	b := newBench(t)
	b.daemon.says(modelsPath, http.StatusBadGateway, `{"error":"why it failed `+strings.Repeat("x", 100<<10)+`"}`)
	_, _ = b.get("/api/v1/models")
	if line := b.log.String(); !strings.Contains(line, "HTTP 502: why it failed xxx") || len(line) > 2*maxReason {
		t.Errorf("%d bytes: %.300s", len(line), line)
	}
}

func TestAModelIsSwitchedThroughTheDaemon(t *testing.T) {
	b := newBench(t)
	b.daemon.says(toolPath, http.StatusOK, `{"status":"ok","result":{"key":"qwen-14b"}}`)
	status, got := b.post("/api/v1/models/switch", `{"key":" qwen-14b "}`)
	calls := b.daemon.to(toolPath)
	if status != http.StatusOK || !reflect.DeepEqual(got, map[string]any{"status": "ok", "result": map[string]any{"key": "qwen-14b"}}) || len(calls) != 1 ||
		calls[0].body["tool"] != "model_switch" || calls[0].bearer != "Bearer test-olga" || !reflect.DeepEqual(calls[0].args(), map[string]any{"key": "qwen-14b"}) {
		t.Errorf("%d %v %+v", status, got, calls)
	}
	// raft/tests/test_zhen_login.py: a held switch is redeemed from the page.
	b.daemon.says(toolPath, http.StatusForbidden, `{"status":"pending_confirmation","pending_token":"pend-1","reason":"held"}`)
	status, got = b.post("/api/v1/models/switch", `{"key":"qwen-14b"}`)
	if status != http.StatusForbidden || got["pending_token"] != "pend-1" || got["confirm_endpoint"] != "/api/v1/agent/confirm" || got["reason"] != "held" {
		t.Errorf("held: %d %v", status, got)
	}
}

func TestAModelNobodyListsIsNotSwitchedTo(t *testing.T) {
	b := newBench(t)
	for _, body := range []string{`{}`, `{"key":""}`, `{"key":"  "}`} {
		if status, got := b.post("/api/v1/models/switch", body); status != http.StatusBadRequest || got["error"] != "missing required field: key" {
			t.Errorf("%s: %d %v", body, status, got)
		}
	}
	for _, body := range []string{``, `{"key":7}`, `null`, `[]`} {
		if status, _ := b.post("/api/v1/models/switch", body); status != http.StatusBadRequest {
			t.Errorf("%s: %d", body, status)
		}
	}
	status, got := b.post("/api/v1/models/switch", `{"key":"../x"}`)
	want := map[string]any{"error": "unknown model key: ../x", "allowed": []any{"qwen-7b", "qwen-14b"}}
	if status != http.StatusBadRequest || !reflect.DeepEqual(got, want) {
		t.Errorf("%d %v", status, got)
	}
	// Without the list no key is known to be right or wrong: the daemon's own
	// answer says why.
	b.daemon.says(modelsPath, http.StatusBadGateway, `{"error":"switch-model.sh failed"}`)
	if status, got := b.post("/api/v1/models/switch", `{"key":"qwen-14b"}`); status != http.StatusBadGateway || got["error"] != "switch-model.sh failed" {
		t.Errorf("no list: %d %v", status, got)
	}
	b.daemon.says(modelsPath, http.StatusOK, `{"models":7}`)
	if status, got := b.post("/api/v1/models/switch", `{"key":"qwen-14b"}`); status != http.StatusBadGateway || got["error"] != "zhen-agentd gave no usable answer" {
		t.Errorf("a list that is none: %d %v", status, got)
	}
	if n := len(b.daemon.to(toolPath)); n != 0 {
		t.Errorf("%d switches reached the daemon", n)
	}
	b = newBench(t, func(c *Config) { c.Daemon = daemonAt(t, "http://127.0.0.1:1") })
	if status, got := b.post("/api/v1/models/switch", `{"key":"qwen-14b"}`); status != http.StatusServiceUnavailable || got["error"] != "zhen-agentd unreachable" || got["note"] != startIt {
		t.Errorf("away: %d %v", status, got)
	}
}

// ── a card ──────────────────────────────────────────────────────────────

func TestACardIsMadeThroughTheDaemon(t *testing.T) {
	b := newBench(t)
	b.daemon.says(toolPath, http.StatusOK, `{"status":"ok"}`)
	status, got := b.post("/api/v1/kanban/create", `{"task":{"id":"task-zhen-1","title":"<b> & 12345678901234567890"}}`)
	calls := b.daemon.to(toolPath)
	if status != http.StatusOK || got["status"] != "ok" || len(calls) != 1 || calls[0].body["tool"] != "kanban_create" || calls[0].bearer != "Bearer test-olga" ||
		!reflect.DeepEqual(calls[0].args(), map[string]any{"task": map[string]any{"id": "task-zhen-1", "title": "<b> & 12345678901234567890"}}) {
		t.Errorf("%d %v %+v", status, got, calls)
	}
	b.daemon.says(toolPath, http.StatusInternalServerError, `{"status":"error","reason":"duplicate id"}`)
	if status, got := b.post("/api/v1/kanban/create", `{"task":{"id":"x"}}`); status != http.StatusInternalServerError || got["reason"] != "duplicate id" {
		t.Errorf("refused: %d %v", status, got)
	}
}

func TestACardWithoutAnIDDoesNotLeave(t *testing.T) {
	b := newBench(t)
	for _, body := range []string{`{}`, `{"task":null}`, `{"task":"x"}`, `{"task":["id"]}`, `{"task":{}}`, `{"task":{"id":""}}`, `{"task":{"id":" "}}`, `{"task":{"id":null}}`, `{"task":{"id":7}}`} {
		status, got := b.post("/api/v1/kanban/create", body)
		if status != http.StatusBadRequest || !reflect.DeepEqual(got, map[string]any{"status": "error", "error": "task object with an id required"}) {
			t.Errorf("%s: %d %v", body, status, got)
		}
	}
	if n := len(b.daemon.to(toolPath)); n != 0 {
		t.Errorf("%d calls reached the daemon", n)
	}
}

// TestTheDaemonIsNeverSentMoreThanItReads: it reads 64 KiB of a call and
// cannot make sense of one that was cut.
func TestTheDaemonIsNeverSentMoreThanItReads(t *testing.T) {
	b := newBench(t)
	body := func(size int) string {
		const frame = `{"task":{"id":"x","title":""}}`
		return `{"task":{"id":"x","title":"` + strings.Repeat("<", size-len(frame)) + `"}}`
	}
	if status, _ := b.post("/api/v1/kanban/create", body(maxCall)); status != http.StatusOK {
		t.Errorf("at the cap: %d", status)
	}
	if status, got := b.post("/api/v1/kanban/create", body(maxCall+1)); status != http.StatusRequestEntityTooLarge || got["error"] != "the request is over 61440 bytes" {
		t.Errorf("over it: %d %v", status, got)
	}
	if calls := b.daemon.to(toolPath); len(calls) != 1 || calls[0].size > 64<<10 {
		t.Errorf("%d calls", len(calls))
	}
	b = newBench(t, func(c *Config) { c.MaxBodyBytes = 100 })
	if status, got := b.post("/api/v1/kanban/create", body(101)); status != http.StatusRequestEntityTooLarge || got["error"] != "the request is over 100 bytes" {
		t.Errorf("over the setting: %d %v", status, got)
	}
}

// ── what changes nothing ────────────────────────────────────────────────

func TestTheTrustLevel(t *testing.T) {
	for level, want := range map[int]map[string]any{
		1: {"trust_level": 1.0, "description": "Read-only — all executions require approval", "requires_approval": []any{"low", "medium", "high", "critical"}},
		2: {"trust_level": 2.0, "description": "Write with snapshot — high/critical risk require approval", "requires_approval": []any{"high", "critical"}},
		3: {"trust_level": 3.0, "description": "Autonomous — only critical risk requires approval", "requires_approval": []any{"critical"}},
	} {
		if status, got := newBench(t, func(c *Config) { c.TrustLevel = level }).get("/api/v1/trust"); status != http.StatusOK || !reflect.DeepEqual(got, want) {
			t.Errorf("%d: %d %v", level, status, got)
		}
	}
}

func TestAFileIsHandedBack(t *testing.T) {
	b := newBench(t)
	for name, want := range map[string]string{
		"hello.go": "hello.go", " a b.txt ": "a b.txt", "/etc/passwd": "passwd", "../../x.sh": "x.sh", `..\..\x.bat`: "x.bat", "dir/": "dir",
		"": "output.txt", "  ": "output.txt", ".": "output.txt", "..": "output.txt", "/": "output.txt", "a/..": "output.txt", ".\u200b.": "output.txt",
		"a\r\nSet-Cookie: x=1": "aSet-Cookie: x=1", `q".html"; x="`: `q".html"; x="`, "é真.md": "é真.md", "gnp\u202etxt.exe": "gnptxt.exe",
		strings.Repeat("é", 300): strings.Repeat("é", maxFileName),
	} {
		w := b.send(http.MethodPost, "/api/v1/generate-file", `{"filename":`+quoted(name)+`,"content":"<script>é"}`)
		kind, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
		if w.Code != http.StatusOK || err != nil || kind != "attachment" || params["filename"] != want || len(params) != 1 || w.Body.String() != "<script>é" {
			t.Errorf("%q: %d %q %v %q", name, w.Code, w.Header().Get("Content-Disposition"), err, w.Body)
		}
		h := w.Header()
		if h.Get("Content-Type") != "text/plain; charset=utf-8" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Set-Cookie") != "" || h.Get("Cache-Control") != "no-store" {
			t.Errorf("%q: headers %v", name, h)
		}
	}
	w := b.send(http.MethodPost, "/api/v1/generate-file", `{"content":"x"}`)
	if got := w.Header().Get("Content-Disposition"); got != "attachment; filename=output.txt" {
		t.Errorf("no name: %q", got)
	}
}

func TestAFileNeedsContent(t *testing.T) {
	b := newBench(t, func(c *Config) { c.MaxBodyBytes = 100 })
	for _, body := range []string{`{}`, `{"filename":"x"}`, `{"content":""}`} {
		if status, got := b.post("/api/v1/generate-file", body); status != http.StatusBadRequest || got["error"] != "content required" {
			t.Errorf("%s: %d %v", body, status, got)
		}
	}
	for body, want := range map[string]int{`{"content":7}`: http.StatusBadRequest, `{"content":"x","filename":7}`: http.StatusBadRequest,
		`{"content":"` + strings.Repeat("x", 100) + `"}`: http.StatusRequestEntityTooLarge} {
		if status, got := b.post("/api/v1/generate-file", body); status != want {
			t.Errorf("%s: %d %v", body, status, got)
		}
	}
}

// ── the status views ────────────────────────────────────────────────────

// TestTheStats (raft/tests/test_zhen_memory_recall.py, its case of the stats).
func TestTheStats(t *testing.T) {
	b := newBench(t)
	b.who = gatetest.Viewer()
	status, got := b.get("/api/v1/stats")
	want := map[string]any{
		"backend": "vor", "vor_url": b.cfg.VorURL, "vor_health": map[string]any{"sheets": 2344.0, "categories": 311.0, "status": "ok"},
		"inference_url": b.cfg.InferenceURL, "inference_model": "Qwen2.5-14B-Q4_K_M", "memory_match": "postgres full-text (english)",
		"local_max_tokens": 2048.0, "memory_recall": "display-only (T1 closed)",
	}
	if status != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Errorf("%d\ngot  %v\nwant %v", status, got, want)
	}
	for _, sick := range []reply{{http.StatusServiceUnavailable, `{"sheets":1}`}, {http.StatusOK, `[1]`}, {http.StatusOK, `ok`}, {http.StatusOK, `null`}} {
		b.vor.says("GET /api/health", sick.status, sick.body)
		b.llama.says("GET /v1/models", sick.status, sick.body)
		if status, got := b.get("/api/v1/stats"); status != http.StatusOK || got["vor_health"] != nil || got["inference_model"] != "the-setting" {
			t.Errorf("%v: %d %v", sick, status, got)
		}
	}
}

func TestTheStateOfEverything(t *testing.T) {
	b := newBench(t)
	b.who = gatetest.Viewer()
	status, got := b.get("/api/v1/system/state")
	when, err := time.Parse("2006-01-02T15:04:05Z", got["timestamp"].(string))
	if err != nil || time.Since(when).Abs() > time.Minute {
		t.Errorf("timestamp %v, %v", got["timestamp"], err)
	}
	delete(got, "timestamp")
	target := b.cfg.Targets[1].URL[:strings.Index(b.cfg.Targets[1].URL, "/wotan")]
	want := map[string]any{
		"webui":        map[string]any{"status": "ok", "rag_ready": true, "well_connected": true, "startup_error": nil},
		"vor":          map[string]any{"sheets": 2344.0, "categories": 311.0, "status": "ok"},
		"llama_server": map[string]any{"status": "ok", "model": "Qwen2.5-14B-Q4_K_M"},
		"agentd":       map[string]any{"status": "ok", "url": b.cfg.AgentdURL},
		// Where it is, and what the page shows of it: not all it says.
		"kanban": map[string]any{"status": "healthy", "wotan_enabled": true, "url": target},
		"wotan":  map[string]any{"status": "ok", "rooms": 3.0, "total_members": 12.0, "url": target},
		"wiki":   nil,
	}
	if status != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Errorf("%d\ngot  %v\nwant %v", status, got, want)
	}
	b.who = nil
	if status, got := b.get("/api/v1/system/state"); status != http.StatusUnauthorized || got["webui"] != nil {
		t.Errorf("a stranger: %d %v", status, got)
	}
}

func TestAServiceThatIsDownIsNull(t *testing.T) {
	b := newBench(t, func(c *Config) { c.Connected = func() bool { return false }; c.AgentdURL = "http://127.0.0.1:1" })
	b.vor.says("GET /api/health", http.StatusInternalServerError, `{"sheets":1}`)
	b.llama.says("GET /v1/models", http.StatusServiceUnavailable, `{}`)
	b.target.says("GET /kanban/health", http.StatusServiceUnavailable, `{"status":"ok"}`)
	b.target.says("GET /wotan/health", http.StatusOK, `{"status":"`+strings.Repeat("x", 100)+`","rooms":"many","total_members":4}`)
	status, got := b.get("/api/v1/system/state")
	for _, name := range []string{"vor", "llama_server", "agentd", "kanban", "wiki"} {
		if v, there := got[name]; status != http.StatusOK || !there || v != nil {
			t.Errorf("%s: %v, %v", name, v, there)
		}
	}
	if web := got["webui"].(map[string]any); web["well_connected"] != false {
		t.Errorf("webui %v", web)
	}
	// A field of another type is left out, and the others stay.
	wotan := got["wotan"].(map[string]any)
	if wotan["rooms"] != nil || wotan["total_members"] != 4.0 || wotan["status"] != strings.Repeat("x", maxStatus) {
		t.Errorf("wotan %v", wotan)
	}
	// One that says nothing, or no JSON, is up.
	for _, body := range []string{"", "OK", "[]", `{"status":7}`, `{"status":""}`} {
		b.target.says("GET /kanban/health", http.StatusOK, body)
		_, got := b.get("/api/v1/system/state")
		if kanban, _ := got["kanban"].(map[string]any); kanban["status"] != "ok" || len(kanban) != 2 {
			t.Errorf("%q: %v", body, got["kanban"])
		}
	}
	// The model server is up with nothing loaded.
	b.llama.says("GET /v1/models", http.StatusOK, `{"data":[]}`)
	if _, got := b.get("/api/v1/system/state"); !reflect.DeepEqual(got["llama_server"], map[string]any{"status": "ok", "model": nil}) {
		t.Errorf("no model: %v", got["llama_server"])
	}
}

// TestTheStateComesInTime: every service hangs, and so does the Well. They
// are asked at once, and each is given up on at the probe's limit.
func TestTheStateComesInTime(t *testing.T) {
	const limit = 500 * time.Millisecond
	hold := make(chan struct{})
	b := newBench(t, func(c *Config) { c.Probes.Timeout = limit; c.Connected = func() bool { <-hold; return true } })
	t.Cleanup(func() { close(hold) }) // before the stubs' own Close
	for s, path := range map[*stub]string{b.daemon: "GET /health", b.vor: "GET /api/health", b.llama: "GET /v1/models", b.target: "GET /kanban/health"} {
		s.hold[path] = hold
	}
	b.target.hold["GET /wotan/health"] = hold
	for path, slots := range map[string][]string{"/api/v1/system/state": {"vor", "llama_server", "agentd", "kanban", "wotan"}, "/api/v1/stats": {"vor_health"}} {
		began := time.Now()
		status, got := b.get(path)
		if took := time.Since(began); status != http.StatusOK || took < limit || took > limit*19/10 { // two in a row would be 1 s
			t.Errorf("%s: %d after %s", path, status, took)
		}
		for _, name := range slots {
			if v, there := got[name]; !there || v != nil {
				t.Errorf("%s: %s is %v, %v", path, name, v, there)
			}
		}
		if web, ok := got["webui"].(map[string]any); ok && web["well_connected"] != false {
			t.Errorf("a Well that says nothing is %v", web["well_connected"])
		}
	}
}

// TestTheSurfaceHasItsRoutes: no more than these.
func TestTheSurfaceHasItsRoutes(t *testing.T) {
	var got []string
	for name := range New(Config{}).Handlers() {
		got = append(got, name)
	}
	slices.Sort(got)
	want := []string{"GET /api/v1/models", "GET /api/v1/runbooks", "GET /api/v1/runbooks/<name>", "GET /api/v1/stats", "GET /api/v1/system/state", "GET /api/v1/trust",
		"POST /api/v1/agent/confirm", "POST /api/v1/generate-file", "POST /api/v1/kanban/create", "POST /api/v1/models/switch", "POST /api/v1/runbooks/<name>/execute"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	for _, own := range []string{"timestamp", "webui", "vor", "llama_server", "agentd"} {
		if !OwnSlot(own) {
			t.Errorf("%s could be a target's", own)
		}
	}
	if OwnSlot("kanban") {
		t.Error("kanban is a target's")
	}
}
