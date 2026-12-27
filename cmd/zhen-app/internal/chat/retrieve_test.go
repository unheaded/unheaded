// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/vorclient"
)

// The sheets and searches of raft/tests/test_zhen_rag_retrieve.py: what live
// vor returned on 2026-10-25 and 2026-11-11.

const worktree = ".claude/worktrees/agent-a586f4d4bea34e922"

type sheet struct{ name, category, content string }

func hit(topic, category string) sheet { return sheet{name: topic, category: category} }

var searches = map[string][]sheet{
	"what is wotan": {hit("what-is-unheaded", "docs/binder-book/eli5"), hit("wotan-cloud-battle-plan", "docs/battle-plans/tools")},
	// vor's cap of 50 lines: every one is of the same long plan.
	"wotan":      slices.Repeat([]sheet{hit("wotan-cloud-battle-plan", "docs/battle-plans/tools")}, 50),
	"stale copy": {hit("Wotan-Stale-Copy", worktree+"/wiki"), hit("pki-overview", "docs/security")},
	"rotate ca":  {hit("ca-compromise-root-rotation", "docs/runbook-briefs"), hit("pki-overview", "docs/security")},
	"ccna":       {hit("kerberos", "security")}, // inside KRB5CCNAME
	"getting":    {hit("pki-overview", "docs/security")},
	"junos": {hit("junos-lonely", "networking"), hit("junos-interfaces", "networking"), hit("junos-architecture", "networking"),
		hit("Junos-Stale", worktree+"/networking")},
	"steps":     {hit("pki-overview", "docs/security"), hit("junos-interfaces", "networking")},
	"associate": {hit("junos-architecture", "networking")},
	"service":   {hit("Service-Wotan", "")}, // vor does not say where it is
	"twins":     {hit("twins", "b"), hit("twins", "a")},
}

var topics = []sheet{
	{"what-is-unheaded", "docs/binder-book/eli5", ""},
	{"ADR-093-what-shape-is-this-thing", "docs/adr", ""},
	{"what-unheaded-does", "docs/binder-book/middle-school", ""},
	{"wotan-cloud-battle-plan", "docs/battle-plans/tools", ""},
	{"ADR-005-wotan-message-backbone", "docs/adr", ""},
	{"ADR-023-wotan-virtual-memory", "docs/adr", ""},
	{"Service-Wotan", worktree + "/wiki", "stale"},
	{"Service-Wotan", "wiki", ""},
	{"Wotan-Memory-Model", "wiki", ""},
	{"Draft-Wotan-Memory-03", "wiki", ""},
	{"WOTAN_TOPICS", "docs/protocol", ""},
	{"Wotan-Stale-Copy", worktree + "/wiki", ""},
	{"ca-compromise-root-rotation", "docs/runbook-briefs", "How to rotate the CA after a compromise."},
	{"pki-overview", "docs/security", "A stale copy of a certificate is refused. Getting one: the steps to rotate the CA are in the runbook."},
	{"kerberos", "security", "export KRB5CCNAME=/tmp/krb5cc_1000"},
	{"junos-lonely", "networking", "show version"},
	{"junos-interfaces", "networking", "Steps to configure an interface, then commit."},
	{"junos-architecture", "networking", "Routing engine and forwarding engine. Associate level steps for the exam are listed below."},
	{"junos-unsearched", "networking", "The steps an associate takes first."},
	{"Junos-Stale", worktree + "/networking", ""},
	{"twins", "a", "the first"},
	{"twins", "b", "the second"},
}

// fakeVor answers as vor does. Its fields are read after the calls are over.
type fakeVor struct {
	mu         sync.Mutex
	searched   []string
	fetched    []string
	listed     int
	failing    []string // searches that are a 500
	noListing  bool
	topics     []sheet
	raw        map[string]string // a topic's whole reply
	hold       chan struct{}     // every call waits for it
	delay      time.Duration     // every call takes it
	unexpected []string
}

func (f *fakeVor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.hold != nil {
		<-f.hold
	}
	time.Sleep(f.delay)
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
		f.unexpected = append(f.unexpected, r.Method+" "+r.URL.String())
	}
	type row struct {
		Topic    string `json:"topic,omitempty"`
		Name     string `json:"name,omitempty"`
		Category string `json:"category"`
	}
	name, isTopic := strings.CutPrefix(r.URL.Path, "/api/topics/")
	switch {
	case r.URL.Path == "/api/search":
		q := r.URL.Query().Get("q")
		f.searched = append(f.searched, q)
		if slices.Contains(f.failing, q) {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		var out []row // vor answers null for nothing found
		for _, h := range searches[q] {
			out = append(out, row{Topic: h.name, Category: h.category})
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.URL.Path == "/api/topics":
		f.listed++
		if f.noListing {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		var out []row
		for _, s := range f.topics {
			out = append(out, row{Name: s.name, Category: s.category})
		}
		_ = json.NewEncoder(w).Encode(out)
	case isTopic:
		f.fetched = append(f.fetched, name)
		if reply, ok := f.raw[name]; ok {
			_, _ = io.WriteString(w, reply)
			return
		}
		for _, s := range f.topics {
			if c := r.URL.Query().Get("category"); s.name == name && (c == "" || c == s.category) {
				_ = json.NewEncoder(w).Encode(map[string]string{"name": s.name, "category": s.category, "content": "# " + s.name + "\n" + s.content,
					"source_trust": "external", "source_kind": "user-source", "source_label": "unheaded", "source_path": s.category + "/" + s.name + ".md"})
				return
			}
		}
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	default:
		f.unexpected = append(f.unexpected, r.URL.String())
	}
}

func (f *fakeVor) retriever(t *testing.T, timeout time.Duration, log io.Writer) *Retriever {
	t.Helper()
	if f.topics == nil {
		f.topics = topics
	}
	srv := httptest.NewServer(f)
	t.Cleanup(func() {
		srv.Close()
		if len(f.unexpected) != 0 {
			t.Errorf("vor was asked %q", f.unexpected)
		}
	})
	vor, err := vorclient.New(srv.URL, &http.Client{Transport: &http.Transport{}})
	if err != nil {
		t.Fatal(err)
	}
	return NewRetriever(vor, timeout, 2, zerolog.New(log))
}

func retrieve(t *testing.T, f *fakeVor, q string, k int) []string {
	t.Helper()
	return ids(f.retriever(t, time.Minute, io.Discard).Retrieve(t.Context(), q, k))
}

func retrieveIn(t *testing.T, f *fakeVor, timeout time.Duration, q string) []string {
	t.Helper()
	return ids(f.retriever(t, timeout, io.Discard).Retrieve(t.Context(), q, 50))
}

func ids(sources []Source) []string {
	var out []string
	for _, s := range sources {
		out = append(out, s.ID)
	}
	return out
}

const junosQuestion = "explain the steps towards Junos, Associate (JNCIA-Junos)"

func TestQuestionWordsAreNotSentToVor(t *testing.T) {
	f := &fakeVor{}
	retrieve(t, f, "What is Wotan?", 5)
	if !slices.Equal(f.searched, []string{"wotan"}) {
		t.Errorf("searched %q", f.searched)
	}
}

func TestWhatIsWotanFindsTheWotanSheets(t *testing.T) {
	got := retrieve(t, &fakeVor{}, "what is wotan", 5)
	// The name matches, the most specific first, with vor's one hit between.
	if want := []string{"Service-Wotan", "wotan-cloud-battle-plan", "WOTAN_TOPICS", "Wotan-Memory-Model", "Draft-Wotan-Memory-03"}; !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestAWorktreeCopyIsNoSource(t *testing.T) {
	r := (&fakeVor{}).retriever(t, time.Minute, io.Discard)
	got := r.Retrieve(t.Context(), "wotan", 20)
	for _, s := range got {
		if strings.HasPrefix(s.Category, ".claude/") || strings.Contains(s.Content, "stale") || s.ID == "Wotan-Stale-Copy" {
			t.Errorf("a stale copy: %+v", s)
		}
	}
	if !slices.Contains(ids(got), "Service-Wotan") {
		t.Error("the sheet itself went with its copy")
	}
	// With no category to ask by, vor gives the copy: that is no source.
	f := &fakeVor{noListing: true}
	if got := retrieve(t, f, "service", 5); got != nil || !slices.Equal(f.fetched, []string{"Service-Wotan"}) {
		t.Errorf("the copy vor gave for the bare name: %q, fetched %q", got, f.fetched)
	}
	if got := ids(r.Retrieve(t.Context(), "stale copy", 5)); !slices.Equal(got, []string{"pki-overview"}) {
		t.Errorf("from a search: %q", got)
	}
}

func TestWithoutANameMatchVorsOrderIsKept(t *testing.T) {
	f := &fakeVor{}
	got := retrieve(t, f, "how do I rotate the CA?", 5)
	if !slices.Equal(f.searched, []string{"rotate ca"}) || !slices.Equal(got, []string{"ca-compromise-root-rotation", "pki-overview"}) {
		t.Errorf("searched %q, got %q", f.searched, got)
	}
}

func TestAQuestionOfFillerWordsIsStillAsked(t *testing.T) {
	f := &fakeVor{}
	retrieve(t, f, "what is this?", 5)
	if len(f.searched) == 0 || f.searched[0] != "what is this" {
		t.Errorf("searched %q", f.searched)
	}
	if got := retrieve(t, f, " \n", 5); got != nil {
		t.Errorf("nothing asked: %q", got)
	}
}

func TestTheListingIsKept(t *testing.T) {
	f := &fakeVor{}
	r := f.retriever(t, time.Minute, io.Discard)
	r.Retrieve(t.Context(), "what is wotan", 5)
	r.Retrieve(t.Context(), "wotan", 5)
	if f.listed != 1 {
		t.Errorf("the listing was read %d times", f.listed)
	}
}

func TestASubstringIsNoSource(t *testing.T) {
	f := &fakeVor{}
	if got := retrieve(t, f, "ccna?", 5); got != nil || !slices.Equal(f.fetched, []string{"kerberos"}) || !slices.Equal(f.searched, []string{"ccna"}) {
		t.Errorf("got %q, fetched %q, searched %q", got, f.fetched, f.searched)
	}
	f = &fakeVor{}
	if got := retrieve(t, f, "tell me about getting the ccna", 5); got != nil || f.fetched != nil || !slices.Equal(f.searched, []string{"getting ccna", "getting", "ccna"}) {
		t.Errorf("got %q, fetched %q, searched %q", got, f.fetched, f.searched)
	}
}

func TestALongQuestionGoesWordByWord(t *testing.T) {
	f := &fakeVor{}
	want := []string{"junos-architecture", "junos-unsearched", "junos-interfaces"}
	if got := retrieve(t, f, junosQuestion, 5); !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if !slices.Equal(f.searched, []string{"steps towards junos associate jncia-junos", "steps", "towards", "junos", "associate", "jncia"}) {
		t.Errorf("searched %q", f.searched)
	}
	if slices.Contains(f.fetched, "pki-overview") || slices.Contains(f.fetched, "Junos-Stale") || !slices.Contains(f.fetched, "junos-lonely") {
		t.Errorf("fetched %q", f.fetched)
	}
	if once := slices.Compact(slices.Sorted(slices.Values(f.fetched))); len(once) != len(f.fetched) {
		t.Errorf("fetched twice: %q", f.fetched)
	}
	if got := retrieve(t, &fakeVor{}, junosQuestion, 1); !slices.Equal(got, want[:1]) {
		t.Errorf("k 1: %q", got)
	}
	if got := retrieve(t, &fakeVor{failing: []string{"steps"}}, junosQuestion, 5); !slices.Equal(got, want) {
		t.Errorf("a word whose search failed: %q", got)
	}
}

func TestAtMostTwelveSheetsAreRead(t *testing.T) {
	f := &fakeVor{}
	for i := range 30 {
		f.topics = append(f.topics, sheet{"zork-" + string(rune('a'+i%26)) + string(rune('a'+i/26)), "c", ""})
	}
	if got := retrieve(t, f, "zork", 50); len(got) != 12 || len(f.fetched) != 12 {
		t.Errorf("%d sources, %d read", len(got), len(f.fetched))
	}
}

// TestAVorThatFailsIsNoSourceAndNoError: the answer then has no source, and
// the page says so. The log has why, and never the question.
func TestAVorThatFailsIsNoSourceAndNoError(t *testing.T) {
	var log bytes.Buffer
	f := &fakeVor{failing: []string{"canary wotan"}}
	if got := f.retriever(t, time.Minute, &log).Retrieve(t.Context(), "canary wotan", 5); got != nil || f.fetched != nil {
		t.Errorf("a failed search: %q, fetched %q", ids(got), f.fetched)
	}
	f = &fakeVor{noListing: true}
	if got := ids(f.retriever(t, time.Minute, &log).Retrieve(t.Context(), "what is wotan", 5)); !slices.Equal(got, []string{"wotan-cloud-battle-plan"}) {
		t.Errorf("no listing: %q", got)
	}
	f = &fakeVor{noListing: true}
	if got := retrieve(t, f, junosQuestion, 5); got != nil || f.fetched != nil {
		t.Errorf("no listing, word by word: %q, fetched %q", got, f.fetched)
	}
	vor, _ := vorclient.New("http://127.0.0.1:1", &http.Client{Transport: &http.Transport{}})
	if got := NewRetriever(vor, time.Minute, 1, zerolog.New(&log)).Retrieve(t.Context(), "canary wotan", 5); got != nil {
		t.Errorf("nobody listens: %q", ids(got))
	}
	if n := strings.Count(log.String(), "\n"); n != 3 || strings.Contains(log.String(), "canary") || !strings.Contains(log.String(), "connection refused") {
		t.Errorf("%d lines:\n%s", n, &log)
	}
}

// TestRetrievalsTakeTurns: sixteen questions at once over a dozen sheets of
// 4 MB each were more than the unit's memory.
func TestRetrievalsTakeTurns(t *testing.T) {
	var log bytes.Buffer
	f := &fakeVor{hold: make(chan struct{})}
	letGo := sync.OnceFunc(func() { close(f.hold) })
	r := f.retriever(t, time.Minute, &log)
	t.Cleanup(letGo) // before the server's own Close
	var running sync.WaitGroup
	for range 2 {
		running.Go(func() {
			if got := r.Retrieve(t.Context(), "rotate ca", 5); len(got) != 2 {
				t.Errorf("with a turn: %q", ids(got))
			}
		})
	}
	for deadline := time.Now().Add(5 * time.Second); len(r.turns) != 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("two do not run at once")
		}
	}
	// A third waits for one, no longer than for vor; a reader who left does not.
	quick := *r
	quick.timeout = 100 * time.Millisecond
	began := time.Now()
	if got := quick.Retrieve(t.Context(), "wotan", 5); got != nil || time.Since(began) > 3*time.Second || strings.Count(log.String(), "no turn") != 1 {
		t.Errorf("a third: %q after %s, log %s", ids(got), time.Since(began), &log)
	}
	gone, leave := context.WithCancel(t.Context())
	leave()
	if got := r.Retrieve(gone, "wotan", 5); got != nil || strings.Count(log.String(), "\n") != 1 {
		t.Errorf("for nobody: %q, log %s", ids(got), &log)
	}
	letGo()
	running.Wait()
	quick.timeout = 5 * time.Second
	if got := quick.Retrieve(t.Context(), "rotate ca", 5); len(got) != 2 || len(r.turns) != 0 {
		t.Errorf("a turn is not given back: %q, %d held", ids(got), len(r.turns))
	}
}

func TestRetrievalEndsAtItsTimeout(t *testing.T) {
	f := &fakeVor{hold: make(chan struct{})}
	r := f.retriever(t, 100*time.Millisecond, io.Discard)
	t.Cleanup(func() { close(f.hold) }) // before the server's own Close
	began := time.Now()
	if got := r.Retrieve(t.Context(), "wotan", 5); got != nil || time.Since(began) > 3*time.Second {
		t.Errorf("%q after %s", ids(got), time.Since(began))
	}
	// Many calls that each end in time do not add up past it, and what was
	// read until then is kept.
	many := &fakeVor{delay: 300 * time.Millisecond}
	for i := range 12 {
		many.topics = append(many.topics, sheet{"zork-" + string(rune('a'+i)), "c", ""})
	}
	began = time.Now()
	if got := retrieveIn(t, many, 1500*time.Millisecond, "zork"); len(got) == 0 || len(got) > 5 || time.Since(began) > 3*time.Second {
		t.Errorf("%q after %s", got, time.Since(began))
	}
	// And past vorclient's own 5 s, when the setting says so.
	slow := &fakeVor{hold: make(chan struct{})}
	time.AfterFunc(5500*time.Millisecond, func() { close(slow.hold) })
	if got := slow.retriever(t, time.Minute, io.Discard).Retrieve(t.Context(), "rotate ca", 5); len(got) != 2 {
		t.Errorf("a slow answer was not waited for: %q", ids(got))
	}
}

func TestTheShapeOfASource(t *testing.T) {
	f := &fakeVor{raw: map[string]string{
		"ca-compromise-root-rotation": `{"name":"ca-compromise-root-rotation","category":"docs/runbook-briefs","content":"rotate ca ` + strings.Repeat("é", 10000) + ` end"}`,
	}}
	got := f.retriever(t, time.Minute, io.Discard).Retrieve(t.Context(), "rotate ca", 5)
	if len(got) != 2 {
		t.Fatalf("%q", ids(got))
	}
	if want := (Source{ID: "pki-overview", Category: "docs/security", Source: "docs/security/pki-overview.md", Type: "user-source", Trust: "external",
		Label: "unheaded", Content: "# pki-overview\n" + topics[13].content, Distance: 1}); got[1] != want {
		t.Errorf("got  %+v\nwant %+v", got[1], want)
	}
	// A vor that leaves things out, and a long sheet.
	long := got[0]
	if want := "rotate ca " + strings.Repeat("é", 9990) + "\n\n…[truncated]"; long.Content != want {
		t.Errorf("content of %d characters: …%q", len([]rune(long.Content)), long.Content[len(long.Content)-40:])
	}
	long.Content = ""
	if want := (Source{ID: "ca-compromise-root-rotation", Category: "docs/runbook-briefs", Source: "ca-compromise-root-rotation", Type: "embedded", Trust: "canonical"}); long != want {
		t.Errorf("got  %+v\nwant %+v", long, want)
	}
}

// TestTheWordsPastTheCutStillCount: a sheet is judged whole.
func TestTheWordsPastTheCutStillCount(t *testing.T) {
	f := &fakeVor{raw: map[string]string{"pki-overview": `{"name":"pki-overview","category":"docs/security","content":"` + strings.Repeat("x ", 6000) + ` stale copy"}`}}
	if got := retrieve(t, f, "stale copy", 5); !slices.Equal(got, []string{"pki-overview"}) {
		t.Errorf("%q", got)
	}
}

// TestAHitIsTheSheetOfItsCategory: two sheets of one name are two sheets.
func TestAHitIsTheSheetOfItsCategory(t *testing.T) {
	got := (&fakeVor{}).retriever(t, time.Minute, io.Discard).Retrieve(t.Context(), "twins", 5)
	if len(got) != 1 || got[0].Category != "b" || !strings.Contains(got[0].Content, "the second") {
		t.Errorf("%+v", got)
	}
}

// TestWhatVorSaysOfASheetIsShort: a label is a few words, whoever wrote it.
func TestWhatVorSaysOfASheetIsShort(t *testing.T) {
	long := strings.Repeat("é", 5000)
	b, _ := json.Marshal(map[string]string{"name": "rotate-ca", "content": "x", "category": long, "source_path": long, "source_kind": long, "source_trust": long, "source_label": long})
	f := &fakeVor{topics: []sheet{{"rotate-ca", long, ""}}, raw: map[string]string{"rotate-ca": string(b), "ca-compromise-root-rotation": `{"name":7}`}}
	got := f.retriever(t, time.Minute, io.Discard).Retrieve(t.Context(), "rotate ca", 5)
	if len(got) != 1 {
		t.Fatalf("%q", ids(got))
	}
	for name, v := range map[string]string{"category": got[0].Category, "source": got[0].Source, "type": got[0].Type, "trust": got[0].Trust, "label": got[0].Label} {
		if n := len([]rune(v)); n != maxLabelRunes {
			t.Errorf("%s has %d characters", name, n)
		}
	}
	name := strings.Repeat("rotate-ca-", 60)
	f = &fakeVor{topics: []sheet{{name, "c", ""}}}
	if got := retrieve(t, f, "rotate ca", 5); got != nil || slices.Contains(f.fetched, name) {
		t.Errorf("a name of %d bytes was asked for", len(name))
	}
}
