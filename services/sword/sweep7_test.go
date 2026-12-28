// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package sword

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"unheaded/pkg/deploy/strategy"
)

// memHistory is a History in memory that says it is the Well.
type memHistory struct {
	mu        sync.Mutex
	recs      []*Deployment
	recorded  int
	recordErr error
	updateErr error
}

func (h *memHistory) Mode() string { return "well" }

func (h *memHistory) Load(context.Context) ([]*Deployment, error) { return h.recs, nil }

func (h *memHistory) Record(context.Context, *Deployment, []*Deployment) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recorded++
	return h.recordErr
}

func (h *memHistory) Update(context.Context, *Deployment, Status, []*Deployment) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.updateErr
}

func (h *memHistory) Ready(context.Context) error { return nil }

func record(id, service, version string, st Status) *Deployment {
	return &Deployment{ID: id, Service: service, Version: version, Replicas: 1, Status: st, CreatedAt: time.Now().UTC(),
		Strategy: StrategySpec{Type: strategy.TypeRecreate}}
}

func (fx *fixture) never(images ...string) {
	fx.f.Mu.Lock()
	for _, i := range images {
		fx.f.NeverHealthy[i] = true
	}
	fx.f.Mu.Unlock()
}

func (fx *fixture) rollback(t *testing.T, id string) int {
	t.Helper()
	return fx.do(t, http.MethodPost, "/api/v1/deployments/"+id+"/rollback", "").Code
}

// A rollback that did not work is recorded and published as failed, never as
// rolled back.
func TestSword_AFailedRollbackSaysSo(t *testing.T) {
	check := func(t *testing.T, fx *fixture, d *Deployment, want Status) {
		t.Helper()
		if d.Status != want || d.RolledBackTo != "" || !strings.Contains(d.Message, "rollback failed: ") || strings.HasSuffix(d.Message, "failed:") {
			t.Errorf("%s, rolled back to %q: %q; want %s and the cause", d.Status, d.RolledBackTo, d.Message, want)
		}
		fx.pub.mu.Lock()
		defer fx.pub.mu.Unlock()
		last := fx.pub.events[len(fx.pub.events)-1]
		if msg, _ := last.body["message"].(string); last.topic != TopicFailed || !strings.HasPrefix(msg, "rollback failed: ") {
			t.Errorf("last event %s %q", last.topic, msg)
		}
	}
	t.Run("automatic", func(t *testing.T) {
		fx := newFixtureWithin(t, failFast)
		fx.deploy(t, "v1", "recreate")
		fx.never("steel-echo-v1", "steel-echo-v2")
		check(t, fx, fx.deploy(t, "v2", "recreate"), StatusFailed)
	})
	t.Run("manual, of a success", func(t *testing.T) {
		fx := newFixtureWithin(t, failFast)
		fx.deploy(t, "v1", "recreate")
		d := fx.deploy(t, "v2", "recreate")
		fx.never("steel-echo-v1")
		if code := fx.rollback(t, d.ID); code != http.StatusAccepted {
			t.Fatalf("rollback = %d", code)
		}
		check(t, fx, fx.wait(t, d.ID), StatusSucceeded)
	})
}

// The hold stops new versions, not the way back.
func TestSword_ARollbackIsAllowedWhileCritical(t *testing.T) {
	h := &fakeHold{}
	fx := newFixture(t, func(c *Config) { c.Hold = h })
	fx.deploy(t, "v1", "recreate")
	d := fx.deploy(t, "v2", "recreate")
	h.set(true, "critical alert firing: WotanDown")
	if code := fx.rollback(t, d.ID); code != http.StatusAccepted {
		t.Fatalf("rollback while critical = %d", code)
	}
	if d := fx.wait(t, d.ID); d.Status != StatusRolledBack {
		t.Fatalf("%s: %s", d.Status, d.Message)
	}
	assertOnly(t, fx.f, "v1", 3)
}

func TestSword_RollbackRefusals(t *testing.T) {
	fx := newFixture(t)
	d1 := fx.deploy(t, "v1", "recreate")
	if code := fx.rollback(t, d1.ID); code != http.StatusConflict {
		t.Errorf("with nothing before it = %d, want 409", code)
	}
	d2 := fx.deploy(t, "v2", "recreate")
	fx.f.Mu.Lock()
	fx.f.HealthyAfter = 100
	fx.f.Mu.Unlock()
	if code := fx.rollback(t, d2.ID); code != http.StatusAccepted {
		t.Fatalf("rollback = %d", code)
	}
	if code := fx.rollback(t, d2.ID); code != http.StatusConflict {
		t.Errorf("while it runs = %d, want 409", code)
	}
	if rec := fx.do(t, http.MethodPost, "/api/v1/deployments", reqBody("v3", "recreate")); rec.Code != http.StatusConflict {
		t.Errorf("a deploy while it runs = %d, want 409", rec.Code)
	}
	if d := fx.wait(t, d2.ID); d.Status != StatusRolledBack {
		t.Fatalf("%s: %s", d.Status, d.Message)
	}
	if code := fx.rollback(t, d2.ID); code != http.StatusConflict {
		t.Errorf("a second time = %d, want 409", code)
	}
}

func TestSword_NoAutoRollbackLeavesTheFailure(t *testing.T) {
	fx := newFixtureWithin(t, failFast, func(c *Config) { c.NoAutoRollback = true })
	fx.deploy(t, "v1", "recreate")
	fx.never("steel-echo-v2")
	if d := fx.deploy(t, "v2", "recreate"); d.Status != StatusFailed || d.RolledBackTo != "" {
		t.Fatalf("%s, rolled back to %q", d.Status, d.RolledBackTo)
	}
	for _, id := range fx.f.DesiredIDs() {
		if strings.Contains(id, "-v1-") {
			t.Errorf("%s came back", id)
		}
	}
}

func TestSword_ServicesDeployAtTheSameTime(t *testing.T) {
	fx := newFixture(t)
	fx.f.Mu.Lock()
	fx.f.HealthyAfter = 50
	fx.f.Mu.Unlock()
	var ids []string
	for _, svc := range []string{"steel-echo", "other-echo"} {
		body := strings.Replace(reqBody("v1", "recreate"), `"steel-echo"`, `"`+svc+`"`, 1)
		body = strings.Replace(body, `"proxy":{"listen":"tcp:127.0.0.1:26601","connect":"tcp:127.0.0.1:8080"},`, "", 1)
		rec := fx.do(t, http.MethodPost, "/api/v1/deployments", body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("%s = %d %s", svc, rec.Code, rec.Body.String())
		}
		var d Deployment
		if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, d.ID)
	}
	for _, id := range ids {
		if d := fx.wait(t, id); d.Status != StatusSucceeded {
			t.Errorf("%s ended %s: %s", d.Service, d.Status, d.Message)
		}
	}
}

// --- history ---

func fullHistory() []*Deployment {
	recs := make([]*Deployment, maxHistory)
	for i := range recs {
		recs[i] = record(fmt.Sprintf("d%d", i), "old", fmt.Sprintf("v%d", i), StatusSucceeded)
	}
	return recs
}

// The file is the only copy of its records: a full one refuses the deploy.
func TestSword_AFullFileRefuses(t *testing.T) {
	dir := t.TempDir()
	recs := fullHistory()
	if err := NewFileHistory(dir).Record(context.Background(), nil, recs); err != nil {
		t.Fatal(err)
	}
	fx := newFixture(t, func(c *Config) { c.DataDir = dir })
	if rec := fx.do(t, http.MethodPost, "/api/v1/deployments", reqBody("v1", "recreate")); rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body.String())
	}
	if l := fx.s.List(); len(l) != maxHistory || l[0].ID != "d0" {
		t.Errorf("%d records, first %s; want none forgotten", len(l), l[0].ID)
	}
}

// The Well keeps every record, so memory may forget the oldest.
func TestSword_AFullWellForgetsTheOldest(t *testing.T) {
	fx := newFixture(t, func(c *Config) { c.History = &memHistory{recs: fullHistory()} })
	d := fx.deploy(t, "v1", "recreate")
	if d.Status != StatusSucceeded {
		t.Fatalf("%s: %s", d.Status, d.Message)
	}
	if l := fx.s.List(); len(l) != maxHistory || l[0].ID != "d1" || l[maxHistory-1].ID != d.ID {
		t.Errorf("%d records, %s..%s", len(l), l[0].ID, l[len(l)-1].ID)
	}
	if _, ok := fx.s.Get("d0"); ok {
		t.Error("d0 is still found by its id")
	}
}

// Switching to the Well brings the file's records along, once.
func TestSword_ImportsTheFileIntoAnEmptyWell(t *testing.T) {
	dir := t.TempDir()
	if err := NewFileHistory(dir).Record(context.Background(), nil, []*Deployment{
		record("a", "svc", "v1", StatusSucceeded), record("b", "svc", "v2", StatusSucceeded)}); err != nil {
		t.Fatal(err)
	}
	open := func(h *memHistory) (*Service, error) {
		s, err := New(Config{DataDir: dir, History: h})
		if err == nil {
			t.Cleanup(s.Close)
		}
		return s, err
	}
	empty := &memHistory{}
	s, err := open(empty)
	if err != nil || len(s.List()) != 2 || empty.recorded != 2 {
		t.Fatalf("into an empty Well: %v, %d recorded", err, empty.recorded)
	}
	used := &memHistory{recs: []*Deployment{record("c", "svc", "v3", StatusSucceeded)}}
	if s, err = open(used); err != nil || len(s.List()) != 1 || used.recorded != 0 {
		t.Errorf("into a used Well: %v, %d recorded", err, used.recorded)
	}
	if _, err = open(&memHistory{recordErr: errors.New("well down")}); err == nil {
		t.Error("an import that failed was read as an empty history")
	}
}

func TestSword_AmbiguousRecordsAreFatal(t *testing.T) {
	for name, recs := range map[string][]*Deployment{
		"no id": {record("", "svc", "v1", StatusSucceeded)}, "null": {nil},
		"the same id twice": {record("a", "svc", "v1", StatusSucceeded), record("a", "svc", "v2", StatusSucceeded)},
	} {
		if s, err := New(Config{History: &memHistory{recs: recs}}); err == nil {
			s.Close()
			t.Errorf("%s: loaded", name)
		}
	}
}

// A change that could not be stored is logged; the deployment goes on.
func TestSword_AnUnsavedChangeIsLogged(t *testing.T) {
	var buf bytes.Buffer
	log := zerolog.New(zerolog.SyncWriter(&buf))
	fx := newFixture(t, func(c *Config) { c.History, c.Log = &memHistory{updateErr: errors.New("well went away")}, &log })
	d := fx.deploy(t, "v1", "recreate")
	fx.s.Close()
	if d.Status != StatusSucceeded || !strings.Contains(buf.String(), "could not persist") || !strings.Contains(buf.String(), "well went away") {
		t.Errorf("%s; log %s", d.Status, buf.String())
	}
}
