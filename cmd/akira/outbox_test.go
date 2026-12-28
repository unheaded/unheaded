// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/health"
	"unheaded/pkg/metrics"
	"unheaded/pkg/wotansig"
)

// bus is a Wotan that can refuse; it keeps what it took and counts the tries.
type bus struct {
	mu    sync.Mutex
	down  bool
	began int // sends that came
	tries int // sends that were answered
	took  []string
	hold  chan struct{} // when set, a send waits for it
}

func (b *bus) send(topic string, v interface{}) error {
	b.mu.Lock()
	b.began++
	hold, down := b.hold, b.down // as the send finds it
	b.mu.Unlock()
	if hold != nil {
		<-hold
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tries++
	if down {
		return errors.New("wotan down")
	}
	switch m := v.(type) {
	case consensusMessage:
		b.took = append(b.took, m.Service+"="+string(m.Severity))
	case remediateSuggestion:
		b.took = append(b.took, "restart "+m.Service)
	default:
		b.took = append(b.took, fmt.Sprint(v))
	}
	return nil
}

func (b *bus) set(down bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.down, b.tries = down, 0
}

func (b *bus) seen() (tries int, took []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.tries, slices.Clone(b.took)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not within 10 s: %s", what)
		}
	}
}

func change(service string, s health.Severity) consensusMessage {
	return consensusMessage{Verdict: health.Verdict{Service: service, Severity: s}}
}

// A change of severity whose publish failed is sent again until Wotan has it,
// the newest per service only.
func TestOutbox_AChangeThatFailedIsSentAgain(t *testing.T) {
	b := &bus{down: true}
	reg := metrics.NewRegistry()
	o := newOutbox(b.send, 5*time.Millisecond, reg)
	o.publish(topicConsensus, change("timeguru", health.SeverityPanic))
	o.publish(topicConsensus, change("wiki", health.SeverityWarn))
	eventually(t, "the changes are tried more than once", func() bool { n, _ := b.seen(); return n > 4 })
	var m bytes.Buffer
	if err := reg.Gather(&m); err != nil || !strings.Contains(m.String(), "akira_unsent_changes 2") {
		t.Errorf("metrics (%v) do not show two unsent changes:\n%s", err, m.String())
	}
	o.publish(topicConsensus, change("timeguru", health.SeverityOK))
	b.set(false)
	eventually(t, "Wotan has everything", func() bool { return o.unsent() == 0 })
	time.Sleep(30 * time.Millisecond) // a second copy would go now
	o.close()
	_, took := b.seen()
	slices.Sort(took)
	if want := []string{"timeguru=OK", "wiki=WARN"}; !slices.Equal(took, want) {
		t.Errorf("Wotan took %v, want %v", took, want)
	}
}

// The newer change comes while the older one is being sent, and that send
// fails: the older one is gone for good.
func TestOutbox_AnOldChangeNeverFollowsANewOne(t *testing.T) {
	b := &bus{down: true, hold: make(chan struct{})}
	o := newOutbox(b.send, 5*time.Millisecond, metrics.NewRegistry())
	o.publish(topicConsensus, change("timeguru", health.SeverityPanic))
	eventually(t, "the send has begun", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.began == 1 })
	o.publish(topicConsensus, change("timeguru", health.SeverityOK))
	b.set(false)
	close(b.hold) // PANIC fails, what follows does not
	eventually(t, "Wotan has the newest", func() bool { return o.unsent() == 0 })
	o.close()
	if _, took := b.seen(); len(took) == 0 || took[len(took)-1] != "timeguru=OK" || len(took) > 1 {
		t.Errorf("Wotan took %v, want timeguru=OK alone", took)
	}
}

// A suggestion to restart a service that has recovered meanwhile is not sent;
// one for a service that has not is.
func TestOutbox_ASuggestionEndsWithTheOutage(t *testing.T) {
	b := &bus{down: true}
	o := newOutbox(b.send, 5*time.Millisecond, metrics.NewRegistry())
	for _, s := range []string{"timeguru", "wiki"} {
		o.publish(topicRemediate, remediateSuggestion{Service: s})
		o.publish(topicConsensus, change(s, health.SeverityCritical))
	}
	o.publish(topicConsensus, change("timeguru", health.SeverityWarn))
	b.set(false)
	eventually(t, "Wotan has everything", func() bool { return o.unsent() == 0 })
	o.close()
	_, took := b.seen()
	slices.Sort(took)
	if want := []string{"restart wiki", "timeguru=WARN", "wiki=CRITICAL"}; !slices.Equal(took, want) {
		t.Errorf("Wotan took %v, want %v", took, want)
	}
}

// A queue full of reports takes no change of severity with it, and the names
// that wait are bounded.
func TestOutbox_ChangesDoNotWaitBehindReports(t *testing.T) {
	b := &bus{hold: make(chan struct{})}
	o := newOutbox(b.send, time.Hour, metrics.NewRegistry())
	for i := range maxOutbox + 10 {
		o.publish(topicReports, i)
	}
	o.publish(topicConsensus, change("timeguru", health.SeverityPanic))
	close(b.hold)
	o.close()
	_, took := b.seen()
	if i := slices.Index(took, "timeguru=PANIC"); i < 0 || i > 2 {
		t.Errorf("the change went out at place %d of %d", i, len(took))
	}

	b = &bus{down: true}
	o = newOutbox(b.send, time.Hour, metrics.NewRegistry())
	for i := range maxOutbox + 10 {
		o.publish(topicConsensus, change(fmt.Sprint("s", i), health.SeverityWarn))
	}
	if n := o.unsent(); n != maxOutbox {
		t.Errorf("%d changes wait, want at most %d", n, maxOutbox)
	}
	o.close()
}

// failingPublisher refuses every publish.
type failingPublisher struct{}

func (failingPublisher) PublishWithSigner(context.Context, string, []byte, *wotansig.TopicSigner) error {
	return errors.New("wotan down")
}

// Only what another try may help is an error: without a key a signed topic is
// refused here for good.
func TestWotanPublisher_SaysWhatToSendAgain(t *testing.T) {
	p := newWotanPublisher(failingPublisher{}, nil, metrics.NewRegistry())
	if err := p.publish(topicConsensus, change("x", health.SeverityOK)); err != nil {
		t.Errorf("no key: %v, want nil", err)
	}
	if err := p.publish(topicReports, 1); err == nil {
		t.Error("a publish that failed is no error")
	}
}

// TestMainProcess is main itself, run by the tests below.
func TestMainProcess(t *testing.T) {
	args := os.Getenv("AKIRA_TEST_MAIN_ARGS")
	if args == "" {
		t.Skip("run by other tests")
	}
	os.Args = append([]string{"akira"}, strings.Split(args, " ")...)
	main()
}

// Without its listener Akira cannot be asked, scraped or found unready: it
// ends with an error, and its unit or compose starts it again.
func TestMain_ALostListenerEndsTheProgram(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	cfg := filepath.Join(t.TempDir(), "akira.yaml")
	if err := os.WriteFile(cfg, []byte("targets:\n  - {name: nobody, host: 127.0.0.1, port: 1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMainProcess$")
	cmd.Env = append(os.Environ(), "AUTH_ENABLED=false", "UNHEADED_TLS_ENABLED=false",
		fmt.Sprintf("AKIRA_TEST_MAIN_ARGS=--wotan= --config=%s --port=%d", cfg, ln.Addr().(*net.TCPAddr).Port))
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "listen failed") {
		t.Fatalf("akira with its port taken: %v (%v), want exit 1 at once:\n%s", err, ctx.Err(), out)
	}
}
