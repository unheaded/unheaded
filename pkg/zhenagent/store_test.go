// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package zhenagent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// conformance runs the same contract against any Store: the MemStore
// here, the SQLStore against a throwaway Well (store_well_test.go).
func conformance(t *testing.T, s Store, addCard func(Card), prefix string) {
	t.Helper()
	ctx := context.Background()
	id := func(n string) string { return prefix + n }
	sha := "0123456789abcdef0123456789abcdef01234567"
	addCard(Card{ID: id("ok"), Title: "ok", Description: "x", Status: "todo", Type: "task", Owner: Owner, OptInSHA256: CardSHA256("ok", "x")})
	addCard(Card{ID: id("theirs"), Title: "theirs", Status: "todo", Type: "task", Owner: "Stevie", OptInSHA256: CardSHA256("theirs", "")})
	addCard(Card{ID: id("wish"), Title: "wish", Status: "todo", Type: "wishlist", Owner: Owner, OptInSHA256: CardSHA256("wish", "")})
	addCard(Card{ID: id("race"), Title: "race", Status: "todo", Type: "bug", Owner: Owner, OptInSHA256: CardSHA256("race", "")})
	// H4: Zhen's name on a card hands nothing over, and an opt-in covers the
	// title and description it was given.
	addCard(Card{ID: id("unasked"), Title: "unasked", Status: "todo", Type: "task", Owner: Owner})
	addCard(Card{ID: id("edited"), Title: "edited", Description: "after", Status: "todo", Type: "task", Owner: Owner, OptInSHA256: CardSHA256("edited", "before")})
	addCard(Card{ID: id("retitled"), Title: "after", Description: "x", Status: "todo", Type: "task", Owner: Owner, OptInSHA256: CardSHA256("before", "x")})

	cs, err := s.Candidates(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, c := range cs {
		got[c.ID] = true
	}
	if got[id("unasked")] {
		t.Error("a card no operator opted in is a candidate")
	}
	for _, card := range []string{"unasked", "edited", "retitled"} {
		err := s.Claim(ctx, Run{ID: NewRunID(), CardID: id(card), Mode: ModeInteractive, Family: "repo-task",
			Branch: "zhen/" + id(card), BaseCommit: strings.Repeat("a", 40), LeaseUntil: time.Now().Add(time.Hour)})
		if !errors.Is(err, ErrClaimConflict) {
			t.Errorf("claim of %s: %v", card, err)
		}
	}
	if !got[id("ok")] || !got[id("race")] || got[id("theirs")] || got[id("wish")] {
		t.Fatalf("candidates = %v", got)
	}

	// A race: 8 claims for one card, one wins.
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := s.Claim(ctx, Run{ID: NewRunID(), CardID: id("race"), Mode: ModeInteractive, Family: "repo-task",
				Branch: "zhen/" + id("race"), BaseCommit: sha, LeaseUntil: time.Now().Add(time.Hour)})
			if err == nil {
				wins.Add(1)
			} else if !errors.Is(err, ErrClaimConflict) {
				t.Errorf("claim: %v", err)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("race winners = %d", wins.Load())
	}

	// claim -> start -> finish succeeded -> review accepted.
	run := Run{ID: NewRunID(), CardID: id("ok"), Mode: ModeOvernight, Family: "repo-task", Branch: "zhen/" + id("ok"), BaseCommit: sha,
		LeaseUntil: time.Now().Add(time.Hour)}
	if err := s.Claim(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := s.Claim(ctx, Run{ID: NewRunID(), CardID: id("ok"), Mode: ModeInteractive, Family: "x", Branch: "zhen/x", BaseCommit: sha,
		LeaseUntil: time.Now().Add(time.Hour)}); !errors.Is(err, ErrClaimConflict) {
		t.Errorf("second claim on an in-progress card: %v", err)
	}
	if err := s.Finish(ctx, run.ID, Outcome{Status: StatusSucceeded}); err == nil {
		t.Error("claimed -> succeeded allowed")
	}
	if err := s.Start(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, run.ID); err == nil {
		t.Error("double start allowed")
	}
	if err := s.Renew(ctx, run.ID, time.Now().Add(2*time.Hour)); err != nil {
		t.Errorf("renew: %v", err)
	}
	if err := s.Finish(ctx, run.ID, Outcome{Status: StatusSucceeded, HeadCommit: sha, ClaudeNanoUSD: 7,
		Summary: RouteSummary{Route: "local_only", Check: "pass", LocalAttempts: 1}}); err != nil {
		t.Fatal(err)
	}
	okCard := Card{ID: id("ok"), Owner: Owner}
	entry := &CommitEntry{Hash: sha, Message: "zhen: ok", Date: "2026-10-23T00:00:00Z", Branch: run.Branch, Run: run.ID}
	if err := s.MoveCard(ctx, okCard, "review", 100, entry); err != nil {
		t.Fatal(err)
	}
	// The card has left the worker's hands: a second move writes nothing.
	if err := s.MoveCard(ctx, okCard, "todo", 0, entry); !errors.Is(err, ErrCardChanged) {
		t.Errorf("move of a card in review: %v, want ErrCardChanged", err)
	}
	if err := s.MoveCard(ctx, Card{ID: id("none"), Owner: Owner}, "todo", 0, nil); !errors.Is(err, ErrCardChanged) {
		t.Errorf("move of no card: %v, want ErrCardChanged", err)
	}
	if err := s.Renew(ctx, run.ID, time.Now().Add(3*time.Hour)); err == nil {
		t.Error("renewing a finished run allowed")
	}
	g, err := s.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Status != StatusSucceeded || g.HeadCommit != sha || g.ClaudeNanoUSD != 7 || g.Summary.Check != "pass" || g.Mode != ModeOvernight {
		t.Errorf("run = %+v", g)
	}
	if err := s.Review(ctx, run.ID, StatusAccepted, "merged"); err != nil {
		t.Fatal(err)
	}
	if err := s.Review(ctx, run.ID, StatusRejected, "changed my mind"); err == nil {
		t.Error("second decision allowed")
	}
	if g, _ := s.Get(ctx, run.ID); g.Status != StatusAccepted || g.ReviewReason != "merged" || g.ReviewedAt == nil {
		t.Errorf("after review = %+v", g)
	}
	if _, err := s.Get(ctx, "ffffffffffffffff"); !errors.Is(err, ErrNoRun) {
		t.Errorf("unknown run: %v", err)
	}
	if n, _ := s.Attempts(ctx, id("ok")); n != 1 {
		t.Errorf("attempts = %d", n)
	}

	// An expired lease is abandoned.
	addCard(Card{ID: id("stale"), Title: "stale", Status: "todo", Type: "task", Owner: Owner, OptInSHA256: CardSHA256("stale", "")})
	stale := Run{ID: NewRunID(), CardID: id("stale"), Mode: ModeInteractive, Family: "repo-task", Branch: "zhen/" + id("stale"),
		BaseCommit: sha, LeaseUntil: time.Now().Add(2 * time.Second)}
	if err := s.Claim(ctx, stale); err != nil {
		t.Fatal(err)
	}
	ex, err := s.ExpireLeases(ctx, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range ex {
		if r.CardID == id("race") {
			t.Error("a run whose lease still holds was abandoned")
		}
		if r.ID == stale.ID && r.Status == StatusAbandoned {
			found = true
		}
	}
	if !found {
		t.Errorf("expired = %+v", ex)
	}
	rs, err := s.List(ctx, 100)
	if err != nil || len(rs) < 3 {
		t.Errorf("list = %d, %v", len(rs), err)
	}
	for i := 1; i < len(rs); i++ {
		if rs[i].ClaimedAt.After(rs[i-1].ClaimedAt) {
			t.Errorf("list is not newest first: %v before %v", rs[i-1].ClaimedAt, rs[i].ClaimedAt)
		}
	}
}

// scheduledConformance is a scheduled run (migration 037): no branch, no
// base commit, born running, never reviewed, its card never a candidate.
func scheduledConformance(t *testing.T, s interface {
	Store
	ScheduledStore
}, addCard func(Card), prefix string) {
	t.Helper()
	ctx := context.Background()
	card := prefix + "sched-1"
	addCard(Card{ID: card, Title: "Scheduled: sweep", Status: "in-progress", Type: ScheduledCardType, Owner: ScheduledCardOwner})
	run := Run{ID: NewRunID(), CardID: card, Family: "service-health-sweep", LeaseUntil: time.Now().Add(15 * time.Minute)}
	if err := s.BeginScheduled(ctx, run); err != nil {
		t.Fatalf("begin scheduled: %v", err)
	}
	g, err := s.Get(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Status != StatusRunning || g.Mode != ModeScheduled || g.Branch != "" || g.BaseCommit != "" || g.CardID != card {
		t.Fatalf("scheduled run = %+v", g)
	}
	if err := s.BeginScheduled(ctx, Run{ID: NewRunID(), CardID: card, Family: "Bad Family!", LeaseUntil: time.Now().Add(time.Minute)}); err == nil {
		t.Error("bad family accepted")
	}
	if err := s.BeginScheduled(ctx, Run{ID: "nope", CardID: card, Family: "x", LeaseUntil: time.Now().Add(time.Minute)}); err == nil {
		t.Error("bad run id accepted")
	}
	if err := s.BeginScheduled(ctx, Run{ID: NewRunID(), CardID: card, Family: "x", LeaseUntil: time.Now().Add(-time.Minute)}); err == nil {
		t.Error("a lease in the past accepted")
	}
	if err := s.Finish(ctx, run.ID, Outcome{Status: StatusFailed, Error: "exit 1: verification: 0/1 passed",
		Summary: RouteSummary{Route: "runbook", Check: "fail"}}); err != nil {
		t.Fatal(err)
	}
	if g, _ := s.Get(ctx, run.ID); g.Status != StatusFailed || g.Error == "" || g.Summary.Check != "fail" {
		t.Errorf("finished scheduled run = %+v", g)
	}
	// A succeeded scheduled run is not reviewable.
	ok := Run{ID: NewRunID(), CardID: card, Family: "service-health-sweep", LeaseUntil: time.Now().Add(15 * time.Minute)}
	if err := s.BeginScheduled(ctx, ok); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, ok.ID, Outcome{Status: StatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	if err := s.Review(ctx, ok.ID, StatusAccepted, "x"); err == nil {
		t.Error("a scheduled run was reviewed")
	}
	cs, err := s.Candidates(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.ID == card {
			t.Error("a scheduled-run card is a worker candidate")
		}
	}
}

func TestMemStore_Conformance(t *testing.T) {
	m := NewMemStore()
	conformance(t, m, m.AddCard, "m-")
	scheduledConformance(t, m, m.AddCard, "m-")
	if c, _ := m.CardState("m-ok"); c.Status != "review" || len(c.Commits) != 1 || c.Commits[0].Run == "" {
		t.Errorf("card = %+v", c)
	}
}

// A card with an active run or MaxAttempts counted ones, or off the board, is
// not offered; a cancelled run costs nothing.
func TestMemStore_Candidates(t *testing.T) {
	past := func(status string) Run { return Run{Status: status} }
	for name, tc := range map[string]struct {
		card Card
		runs []Run
		want bool
	}{
		"no runs":       {want: true},
		"one failed":    {runs: []Run{past(StatusFailed)}, want: true},
		"cancelled":     {runs: []Run{past(StatusCancelled), past(StatusCancelled), past(StatusFailed)}, want: true},
		"tried twice":   {runs: []Run{past(StatusAbandoned), past(StatusRejected)}},
		"claimed":       {runs: []Run{past(StatusClaimed)}},
		"running":       {runs: []Run{past(StatusRunning)}},
		"deleted card":  {card: Card{Deleted: true}},
		"archived card": {card: Card{Archived: true}},
	} {
		m := NewMemStore()
		c := tc.card
		c.ID, c.Owner, c.Status, c.Type, c.OptInSHA256 = "c", Owner, "todo", "task", CardSHA256("", "")
		m.AddCard(c)
		for _, r := range tc.runs {
			r.ID, r.CardID = NewRunID(), "c"
			m.runs[r.ID] = &r
			m.order = append(m.order, r.ID)
		}
		got, err := m.Candidates(context.Background(), 5)
		if err != nil || (len(got) == 1) != tc.want {
			t.Errorf("%s: %d candidates (%v), want offered %v", name, len(got), err, tc.want)
		}
	}
}

func TestCanMove(t *testing.T) {
	for _, ok := range [][2]string{{"claimed", "running"}, {"running", "failed"}, {"succeeded", "rejected"}, {"claimed", "abandoned"}} {
		if !CanMove(ok[0], ok[1]) {
			t.Errorf("%v refused", ok)
		}
	}
	for _, bad := range [][2]string{{"claimed", "succeeded"}, {"failed", "running"}, {"accepted", "rejected"}, {"succeeded", "running"}, {"x", "y"}} {
		if CanMove(bad[0], bad[1]) {
			t.Errorf("%v allowed", bad)
		}
	}
}
