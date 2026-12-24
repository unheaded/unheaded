// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package verdict

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

//go:embed seed/items.json seed/recs.json seed/events.jsonl
var seedFS embed.FS

// Catalog is the read-only inventory plus recommendations.
type Catalog struct {
	Snapshot string            `json:"snapshot"`
	Source   string            `json:"source"`
	Caveats  map[string]string `json:"caveats"`
	Items    []Item            `json:"items"`
	Rubric   string            `json:"rubric"`
	Recs     map[string]Rec    `json:"recs"`

	itemsRaw json.RawMessage // served as-is so null "imp" survives
	byID     map[string]int
	seed     []Event
}

// LoadCatalog reads the embedded seed inventory and recommendations and
// checks that every item has exactly one valid recommendation.
func LoadCatalog() (*Catalog, error) {
	ib, err := seedFS.ReadFile("seed/items.json")
	if err != nil {
		return nil, err
	}
	rb, err := seedFS.ReadFile("seed/recs.json")
	if err != nil {
		return nil, err
	}
	var items struct {
		Snapshot string            `json:"snapshot"`
		Source   string            `json:"source"`
		Caveats  map[string]string `json:"caveats"`
		Items    json.RawMessage   `json:"items"`
	}
	if err := json.Unmarshal(ib, &items); err != nil {
		return nil, fmt.Errorf("items.json: %w", err)
	}
	var recs struct {
		Rubric string         `json:"rubric"`
		Recs   map[string]Rec `json:"recs"`
	}
	if err := json.Unmarshal(rb, &recs); err != nil {
		return nil, fmt.Errorf("recs.json: %w", err)
	}
	c := &Catalog{Snapshot: items.Snapshot, Source: items.Source, Caveats: items.Caveats,
		Rubric: recs.Rubric, Recs: recs.Recs, itemsRaw: items.Items, byID: map[string]int{}}
	if err := json.Unmarshal(items.Items, &c.Items); err != nil {
		return nil, fmt.Errorf("items: %w", err)
	}
	for i, it := range c.Items {
		if it.ID == "" || len(it.ID) > MaxIDBytes {
			return nil, fmt.Errorf("item %d: bad id", i)
		}
		if _, dup := c.byID[it.ID]; dup {
			return nil, fmt.Errorf("duplicate item id %q", it.ID)
		}
		c.byID[it.ID] = i
		r, ok := c.Recs[it.ID]
		if !ok {
			return nil, fmt.Errorf("item %q has no recommendation", it.ID)
		}
		if r.Verdict == VerdictNone || !r.Verdict.Valid() || !r.Tier.Valid() || r.Reason == "" {
			return nil, fmt.Errorf("item %q: invalid recommendation", it.ID)
		}
	}
	if len(c.Recs) != len(c.Items) {
		return nil, fmt.Errorf("recommendations (%d) do not match items (%d)", len(c.Recs), len(c.Items))
	}
	if err := loadSeed(c); err != nil {
		return nil, err
	}
	return c, nil
}

// Known reports whether id is in the inventory.
func (c *Catalog) Known(id string) bool { _, ok := c.byID[id]; return ok }

// Item returns the item for id.
func (c *Catalog) Item(id string) (Item, bool) {
	i, ok := c.byID[id]
	if !ok {
		return Item{}, false
	}
	return c.Items[i], true
}

// ItemsJSON returns the inventory exactly as seeded.
func (c *Catalog) ItemsJSON() json.RawMessage { return c.itemsRaw }

// VerdictStore is what the server needs from a verdict backend. Implemented
// by *Store (JSONL log) and wellstore.Store (PostgreSQL).
type VerdictStore interface {
	// RecordAs appends a verdict and says how its author logged in. The Well
	// store writes that into the verdict's audit row; the JSONL log, whose
	// lines are their own record of who and when, does not keep it.
	RecordAs(Event, Origin) (State, bool, error)
	Snapshot() (map[string]State, uint64)
	// Source names the backend in an export: "well", "jsonl" or "memory".
	Source() string
	Close() error
}

// AuditReader is a store that keeps an audit table (the Well store).
type AuditReader interface {
	// Audit returns at most limit rows, newest first; before > 0 returns
	// only rows with a smaller id.
	Audit(ctx context.Context, limit int, before int64) ([]AuditRow, error)
}

// SeedEvents returns the embedded verdict events (the 2026-11-15 audit),
// validated against the embedded catalog.
func SeedEvents() ([]Event, error) {
	c, err := LoadCatalog()
	if err != nil {
		return nil, err
	}
	return append([]Event(nil), c.seed...), nil
}

func loadSeed(c *Catalog) error {
	b, err := seedFS.ReadFile("seed/events.jsonl")
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e Event
		if err := json.Unmarshal(line, &e); err != nil {
			return fmt.Errorf("seed:%d: %w", n, err)
		}
		if err := e.Validate(c.Known); err != nil {
			return fmt.Errorf("seed:%d: %w", n, err)
		}
		c.seed = append(c.seed, e)
	}
	return sc.Err()
}

// Store is the append-only verdict log. Mirrors tyrin.verdict in the Well
// (migrations/well/config): rows are only ever added, the latest wins.
type Store struct {
	cat  *Catalog
	path string // "" = in-memory only

	mu      sync.RWMutex
	state   map[string]*State
	seq     uint64 // bumps on every accepted event; used as the ETag
	logFile *os.File
}

// Open loads the seed events, then replays the log at path (created if
// missing). An empty path keeps everything in memory.
func Open(cat *Catalog, path string) (*Store, error) {
	s := &Store{cat: cat, path: path, state: map[string]*State{}}
	for _, e := range cat.seed {
		s.apply(e)
	}
	if path == "" {
		return s, nil
	}
	// The log is opened inside its own directory (os.Root): the name cannot
	// lead anywhere else.
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	f, err := dir.OpenFile(filepath.Base(path), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := s.replay(f, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	s.logFile = f
	return s, nil
}

// Close flushes and closes the log.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logFile == nil {
		return nil
	}
	err := s.logFile.Sync()
	if cerr := s.logFile.Close(); err == nil {
		err = cerr
	}
	s.logFile = nil
	return err
}

func (s *Store) replay(r io.Reader, name string) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e Event
		if err := json.Unmarshal(line, &e); err != nil {
			return fmt.Errorf("%s:%d: %w", name, n, err)
		}
		if err := e.Validate(s.cat.Known); err != nil {
			return fmt.Errorf("%s:%d: %w", name, n, err)
		}
		s.apply(e)
	}
	return sc.Err()
}

func (s *Store) apply(e Event) {
	st := s.state[e.ID]
	if st == nil {
		st = &State{}
		s.state[e.ID] = st
	}
	st.V, st.Note, st.By, st.At = e.V, e.Note, e.By, e.At
	st.History = append(st.History, e)
	s.seq++
}

// Source is "jsonl" for a log on disk and "memory" without one.
func (s *Store) Source() string {
	if s.path == "" {
		return "memory"
	}
	return "jsonl"
}

// RecordAs is Record: the log line (id, verdict, note, by, at) is this
// store's whole record, and the origin is not kept.
func (s *Store) RecordAs(e Event, _ Origin) (State, bool, error) { return s.Record(e) }

// Record appends a verdict. It is idempotent: an event that matches the
// current verdict and note is not written, and changed=false is returned.
func (s *Store) Record(e Event) (st State, changed bool, err error) {
	if err := e.Validate(s.cat.Known); err != nil {
		return State{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur := s.state[e.ID]; cur != nil && cur.V == e.V && cur.Note == e.Note {
		return cur.clone(), false, nil
	}
	if cur := s.state[e.ID]; cur == nil && e.V == VerdictNone && e.Note == "" {
		return State{}, false, nil
	}
	if s.logFile != nil {
		b, err := json.Marshal(e)
		if err != nil {
			return State{}, false, err
		}
		b = append(b, '\n')
		if _, err := s.logFile.Write(b); err != nil {
			return State{}, false, fmt.Errorf("append log: %w", err)
		}
		if err := s.logFile.Sync(); err != nil {
			return State{}, false, fmt.Errorf("sync log: %w", err)
		}
	}
	s.apply(e)
	return s.state[e.ID].clone(), true, nil
}

func (st *State) clone() State {
	c := *st
	c.History = append([]Event(nil), st.History...)
	return c
}

// Snapshot returns a copy of every current state and the sequence number.
func (s *Store) Snapshot() (map[string]State, uint64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]State, len(s.state))
	for id, st := range s.state {
		out[id] = st.clone()
	}
	return out, s.seq
}

// Counts summarises verdicts and recommendations.
type Counts struct {
	Items     int             `json:"items"`
	Decided   int             `json:"decided"`
	ByVerdict map[Verdict]int `json:"by_verdict"`
	ByRec     map[Verdict]int `json:"by_rec"`
	Differs   []string        `json:"differs"` // ids where verdict != recommendation
}

// Summarise computes counts over a snapshot.
func (c *Catalog) Summarise(snap map[string]State) Counts {
	k := Counts{Items: len(c.Items), ByVerdict: map[Verdict]int{}, ByRec: map[Verdict]int{}}
	for _, it := range c.Items {
		k.ByRec[c.Recs[it.ID].Verdict]++
		st, ok := snap[it.ID]
		if !ok || st.V == VerdictNone {
			continue
		}
		k.Decided++
		k.ByVerdict[st.V]++
		if st.V != c.Recs[it.ID].Verdict {
			k.Differs = append(k.Differs, it.ID)
		}
	}
	sort.Strings(k.Differs)
	return k
}

// now is replaceable in tests.
var now = func() time.Time { return time.Now().UTC() }
