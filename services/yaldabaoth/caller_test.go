// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package yaldabaoth

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	wotanClient "unheaded/pkg/wotan-client"
)

// auditedBy lists "action user" of every entry, oldest first.
func auditedBy(s *Service) []string {
	var out []string
	for _, e := range s.Audit().Query(AuditFilter{}) {
		out = append(out, e.Action+" "+e.UserID)
	}
	return out
}

// The trail says who started, and who was refused: the field was never filled.
func TestAudit_NamesTheCallerOfAnExperiment(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"a verified caller", WithCaller(t.Context(), "alice"), "alice"},
		{"nobody verified", WithCaller(t.Context(), ""), ByUnverified},
		{"the program itself", t.Context(), ByProgram},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t)
			e, err := fx.s.StartExperiment(tc.ctx, delayExp("steel-echo-v2-0", 10*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.s.Wait(t.Context(), e.ID); err != nil {
				t.Fatal(err)
			}
			_, _ = fx.s.StartExperiment(tc.ctx, delayExp("pihole", time.Second))
			want := []string{"start " + tc.want, "revert " + ByProgram, "finish " + tc.want, "refuse " + tc.want}
			if got := auditedBy(fx.s); !slices.Equal(got, want) {
				t.Errorf("audited %q, want %q", got, want)
			}
		})
	}
}

// A game day's experiments are those of the one who scheduled it, although it
// runs on after the request has ended.
func TestAudit_NamesWhoScheduledTheGameDay(t *testing.T) {
	fx := newFixture(t)
	g := scheduler(fx)
	ctx, cancel := context.WithCancel(WithCaller(t.Context(), "alice"))
	stage := stageOf("one", *delayExp("steel-echo-v2-0", 10*time.Millisecond))
	stage.Delay = 20 * time.Millisecond
	if err := g.Schedule(ctx, GameDayScenario{Name: "a", Duration: time.Minute, Stages: []Stage{stage}}); err != nil {
		t.Fatal(err)
	}
	cancel()
	waitState(t, g, StateCompleted)
	want := []string{"start alice", "revert " + ByProgram, "finish alice"}
	if got := auditedBy(fx.s); !slices.Equal(got, want) {
		t.Errorf("audited %q, want %q", got, want)
	}
}

// Each abort path names its own kind of caller; over Wotan that is the sender
// Wotan verified, not the name the message gives.
func TestAudit_NamesTheCallerOfAnAbort(t *testing.T) {
	for _, tc := range []struct {
		name  string
		abort func(t *testing.T, fx *fixture)
		want  string
	}{
		{"http", func(_ *testing.T, fx *fixture) { fx.s.Abort(WithCaller(context.Background(), "bob"), "http", "x") }, "bob"},
		{"wotan", func(_ *testing.T, fx *fixture) {
			fx.s.HandleAbortMessage(&wotanClient.Message{SenderID: "mallory", VerifiedSender: "carol", Payload: `{}`})
		}, "carol"},
		{"wotan without auth", func(_ *testing.T, fx *fixture) {
			fx.s.HandleAbortMessage(&wotanClient.Message{SenderID: "mallory", Payload: `{}`})
		}, ByUnverified},
		{"file", func(t *testing.T, fx *fixture) {
			if err := os.WriteFile(fx.s.config.AbortFile, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, ByAbortFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t)
			e, err := fx.s.StartExperiment(WithCaller(t.Context(), "alice"), delayExp("steel-echo-v2-0", time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			tc.abort(t, fx)
			if _, err := fx.s.Wait(t.Context(), e.ID); err != nil {
				t.Fatal(err)
			}
			got := fx.s.Audit().Query(AuditFilter{Action: "abort"})
			if len(got) == 0 || got[0].UserID != tc.want {
				t.Errorf("abort audited as %+v, want by %q", got, tc.want)
			}
			if fin := fx.s.Audit().Query(AuditFilter{Action: "finish"}); len(fin) != 1 || fin[0].UserID != "alice" {
				t.Errorf("finish audited as %+v, want alice's", fin)
			}
		})
	}
}
