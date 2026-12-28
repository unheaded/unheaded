// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/crypto/mlsig/mlsigtest"

	"unheaded/pkg/metrics"
	"unheaded/pkg/wotansig"
)

type signedCall struct {
	topic  string
	signed bool
}

type fakeSigningPublisher struct {
	calls   []signedCall
	endless bool // a publish came without a deadline
}

func (f *fakeSigningPublisher) PublishWithSigner(ctx context.Context, topic string, _ []byte, signer *wotansig.TopicSigner) error {
	if _, ok := ctx.Deadline(); !ok {
		f.endless = true
	}
	f.calls = append(f.calls, signedCall{topic, signer != nil})
	return nil
}

// writeHealthKey writes a key generated at test run time (never committed).
func writeHealthKey(t *testing.T, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "akira-health.key")
	mlsigtest.WriteKey(t, p, mlsigtest.NewKey(t), mode)
	return p
}

// S-IRON-GATE Phase 9: without HEALTH_SIGNING_KEY_FILE Akira refuses its
// two signed topics (consensus, remediate) and still votes on
// system.health.reports; it never sends them unsigned.
func TestWotanPublisher_NoKeyRefusesSignedTopics(t *testing.T) {
	f := &fakeSigningPublisher{}
	reg := metrics.NewRegistry()
	p := newWotanPublisher(f, nil, reg)
	p.publish(topicConsensus, map[string]string{"band": "OK"})
	p.publish(topicRemediate, map[string]string{"service": "x"})
	p.publish(topicConsensus, map[string]string{"band": "WARN"})
	p.publish(topicReports, map[string]string{"service": "x"})
	if len(f.calls) != 1 || f.calls[0].topic != topicReports {
		t.Fatalf("calls %+v, want only the report", f.calls)
	}
	var b bytes.Buffer
	if err := reg.Gather(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		`akira_signed_publish_refused_total{topic="system.health.consensus"} 2`,
		`akira_signed_publish_refused_total{topic="system.health.remediate"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %s:\n%s", want, out)
		}
	}
}

func TestWotanPublisher_KeySignsConsensusAndRemediate(t *testing.T) {
	t.Setenv(wotansig.HealthKeyEnv, writeHealthKey(t, 0o400))
	signer, err := loadHealthSigner()
	if err != nil || signer == nil {
		t.Fatalf("loadHealthSigner: %v, %v", signer, err)
	}
	f := &fakeSigningPublisher{}
	p := newWotanPublisher(f, signer, metrics.NewRegistry())
	p.publish(topicConsensus, map[string]string{"band": "OK"})
	p.publish(topicRemediate, map[string]string{"service": "x"})
	p.publish(topicReports, map[string]string{"service": "x"})
	want := []signedCall{{topicConsensus, true}, {topicRemediate, true}, {topicReports, true}}
	if f.endless {
		t.Error("a publish has no deadline: a Wotan that does not answer holds the outbox for good")
	}
	if len(f.calls) != len(want) {
		t.Fatalf("calls %+v", f.calls)
	}
	for i := range want {
		if f.calls[i] != want[i] {
			t.Errorf("call %d = %+v, want %+v", i, f.calls[i], want[i])
		}
	}
}

func TestLoadHealthSigner(t *testing.T) {
	t.Setenv(wotansig.HealthKeyEnv, "")
	if s, err := loadHealthSigner(); s != nil || err != nil {
		t.Fatalf("unset: %v, %v; want nil, nil", s, err)
	}
	t.Setenv(wotansig.HealthKeyEnv, writeHealthKey(t, 0o644))
	if _, err := loadHealthSigner(); err == nil || !strings.Contains(err.Error(), wotansig.HealthKeyEnv) {
		t.Fatalf("a world-readable key: %v, want an error naming %s", err, wotansig.HealthKeyEnv)
	}
}

func TestWotanGRPCAddr(t *testing.T) {
	for _, c := range []struct{ http, grpc, want string }{
		{"wotan:18000", "", "wotan:18001"},
		{"http://localhost:18000", "", "localhost:18001"},
		{"https://wotan:18000", "", "wotan:18001"},
		{"localhost", "", "localhost:18001"},
		{"wotan:18000", "wotan-grpc:9001", "wotan-grpc:9001"},
		{"[::1]:18000", "", "[::1]:18001"},
	} {
		if got := wotanGRPCAddr(c.http, c.grpc); got != c.want {
			t.Errorf("wotanGRPCAddr(%q, %q) = %q, want %q", c.http, c.grpc, got, c.want)
		}
	}
}

// A Wotan that takes a message and does not answer holds nobody but the
// outbox: the sweep's publish returns, and what was queued goes out in order.
func TestOutbox_ASendThatHangsDoesNotHoldTheSweep(t *testing.T) {
	release := make(chan struct{})
	var sent []int
	o := newOutbox(func(_ string, v interface{}) error {
		<-release
		sent = append(sent, v.(int))
		return nil
	}, time.Hour, metrics.NewRegistry())
	const n = maxOutbox + 10
	for i := range n { // more than fit: the last ones are dropped, none waits
		o.publish(topicReports, i)
	}
	close(release)
	o.close()
	if len(sent) < maxOutbox || len(sent) > maxOutbox+1 {
		t.Fatalf("sent %d messages, want %d or one more", len(sent), maxOutbox)
	}
	for i := 1; i < len(sent); i++ { // one is dropped in the middle if the send began late
		if sent[i] <= sent[i-1] {
			t.Fatalf("message %d after %d: out of order", sent[i], sent[i-1])
		}
	}
}
