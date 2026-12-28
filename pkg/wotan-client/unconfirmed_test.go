// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package wotanClient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	chatpb "unheaded/services/wotan/proto"
)

// answeringWotan answers every gRPC publish with err, after it has recorded
// the message; a nil err never answers.
type answeringWotan struct {
	*pubWotan
	err error
}

func (a *answeringWotan) PublishTopic(ctx context.Context, req *chatpb.TopicPublishRequest) (*chatpb.TopicPublishResponse, error) {
	_, _ = a.pubWotan.PublishTopic(ctx, req)
	if a.err == nil {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, a.err
}

func answeringClient(t *testing.T, err error) (*pubWotan, *Client) {
	t.Helper()
	p := newPubWotan(t)
	p.refuse()
	p.server = &answeringWotan{pubWotan: p, err: err}
	p.accept()
	c, cerr := newClientWithGRPC(p.httpAddr, p.grpcAddr, time.Hour)
	if cerr != nil {
		t.Fatal(cerr)
	}
	t.Cleanup(func() { c.Close() })
	if !c.IsGRPCHealthy() {
		t.Fatal("gRPC not healthy with the fake accepting")
	}
	// Joined over HTTP already, so that nothing but the rule stops a second copy.
	if _, err := c.Subscribe(context.Background(), "traces.flow", "trace-collector"); err != nil {
		t.Fatal(err)
	}
	c.fallbackEvery = 10 * time.Millisecond
	return p, c
}

// ResourceExhausted is one topic too many, not a broken link.
func TestPublishPreferGRPC_AFullTopicIsNoBrokenLink(t *testing.T) {
	p, c := answeringClient(t, status.Error(codes.ResourceExhausted, "too many rooms"))
	err := c.PublishPreferGRPC(context.Background(), "traces.flow", "trace-collector", []byte("x"))
	if status.Code(err) != codes.ResourceExhausted {
		t.Errorf("err = %v, want Wotan's ResourceExhausted", err)
	}
	if !c.IsGRPCHealthy() {
		t.Error("one full topic dropped the client to HTTP")
	}
	if g, _, h := p.counts(); g != 1 || h != 0 {
		t.Errorf("grpc=%d http=%d, want 1 and 0", g, h)
	}
}

// Wotan may hold a message whose deadline passed, and cannot tell a second
// copy from a new message: neither HTTP nor the queue sends it again.
func TestPublishPreferGRPC_ADeadlineIsNoSecondSend(t *testing.T) {
	for name, answer := range map[string]error{
		"ours":       nil,
		"the server": status.Error(codes.DeadlineExceeded, "upstream deadline"),
	} {
		t.Run(name, func(t *testing.T) {
			p, c := answeringClient(t, answer)
			ctx := context.Background()
			if answer == nil {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 300*time.Millisecond)
				defer cancel()
			}
			err := c.PublishPreferGRPC(ctx, "traces.flow", "trace-collector", []byte("x"))
			if !errors.Is(err, ErrPublishUnconfirmed) {
				t.Errorf("err = %v, want ErrPublishUnconfirmed", err)
			}
			if st := c.FallbackStats(); st.Pending != 0 || st.Queued != 0 || st.Unconfirmed != 1 {
				t.Errorf("stats %+v, want one unconfirmed and none queued to be sent again", st)
			}
			time.Sleep(100 * time.Millisecond) // a queued copy would go now
			if g, _, h := p.counts(); g != 1 || h != 0 {
				t.Errorf("grpc=%d http=%d, want 1 and 0", g, h)
			}
			if c.IsGRPCHealthy() {
				t.Error("a link that does not answer is still in use")
			}
		})
	}
}

func TestTopicStreamClient_FallbackSendsNoSecondCopy(t *testing.T) {
	for _, code := range []codes.Code{codes.DeadlineExceeded, codes.ResourceExhausted} {
		srv := newMockServer()
		srv.publishErr = status.Error(code, "no")
		lis := startMockServer(t, srv)
		httpc, _, published := fallbackWotan(t, http.StatusCreated)
		client, err := newTopicStreamClientWithDialer(lis, WithHTTPFallback(httpc))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Close() })
		ctx := context.Background()
		if _, err := client.Subscribe(ctx, "traces.flow", "trace-collector"); err != nil {
			t.Fatal(err)
		}
		err = client.Publish(ctx, "traces.flow", []byte("x"))
		if status.Code(err) != code || errors.Is(err, ErrPublishUnconfirmed) != (code == codes.DeadlineExceeded) {
			t.Errorf("%v: err = %v", code, err)
		}
		if n := published.Load(); n != 0 {
			t.Errorf("%v: %d copies over HTTP", code, n)
		}
		if n := httpc.FallbackStats().Unconfirmed; (n == 1) != (code == codes.DeadlineExceeded) {
			t.Errorf("%v: %d counted as unconfirmed", code, n)
		}
	}
}

// slowWotan is flakyWotan behind a proxy that hands every publish on and then,
// for the payloads in late, does what late says instead of answering.
func slowWotan(t *testing.T, late func(http.ResponseWriter, *http.Request, string) bool) (*flakyWotan, *Client) {
	t.Helper()
	fw := newFlakyWotan(t)
	inner := fw.srv.Config.Handler
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/publish") {
			inner.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		inner.ServeHTTP(rec, r)
		if got := fw.accepted(); rec.Code == http.StatusCreated && late(w, r, got[len(got)-1]) {
			return
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(proxy.Close)
	c, err := NewClient(strings.TrimPrefix(proxy.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	c.fallbackEvery = time.Hour // only an explicit flush runs
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.Subscribe(context.Background(), "metrics.host", "svc"); err != nil {
		t.Fatal(err)
	}
	return fw, c
}

// hang does not answer "late" until the client has gone.
func hang(_ http.ResponseWriter, r *http.Request, payload string) bool {
	if payload != "late" {
		return false
	}
	<-r.Context().Done()
	return true
}

func gateway504(w http.ResponseWriter, _ *http.Request, payload string) bool {
	if payload != "late" {
		return false
	}
	w.WriteHeader(http.StatusGatewayTimeout)
	return true
}

func TestPublish_NotAnsweredInTimeIsNotSentAgain(t *testing.T) {
	for name, late := range map[string]func(http.ResponseWriter, *http.Request, string) bool{"hang": hang, "504": gateway504} {
		for _, ack := range []bool{false, true} {
			fw, c := slowWotan(t, late)
			c.controlClient.Timeout = 300 * time.Millisecond // the client's own limit; the caller has none
			publish := c.Publish
			if ack {
				publish = c.PublishWithAck
			}
			err := publish(context.Background(), "metrics.host", []byte("late"))
			if !errors.Is(err, ErrPublishUnconfirmed) {
				t.Errorf("%s ack=%v: err = %v, want ErrPublishUnconfirmed", name, ack, err)
			}
			if _, err := c.FlushFallbackQueue(context.Background()); err != nil {
				t.Errorf("%s ack=%v: flush: %v", name, ack, err)
			}
			if got := fw.accepted(); !slices.Equal(got, []string{"late"}) {
				t.Errorf("%s ack=%v: Wotan took %v, want one copy", name, ack, got)
			}
			if st := c.FallbackStats(); st.Unconfirmed != 1 || st.Queued != 0 {
				t.Errorf("%s ack=%v: stats %+v, want one unconfirmed and none queued", name, ack, st)
			}
		}
	}
}

// A deadline that passed before anything went out is a failed connection like
// another: the message is kept.
func TestPublish_ADeadlineBeforeTheSendIsBuffered(t *testing.T) {
	fw, c := slowWotan(t, hang)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Publish(ctx, "metrics.host", []byte("m1")); err == nil || errors.Is(err, ErrPublishUnconfirmed) {
		t.Errorf("err = %v, want a failure that says nothing was sent", err)
	}
	if _, err := c.FlushFallbackQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := fw.accepted(); !slices.Equal(got, []string{"m1"}) {
		t.Errorf("Wotan took %v, want m1", got)
	}
}

// A flush gives up the one message Wotan did not answer, and keeps the rest.
func TestFallback_AFlushNotAnsweredInTime(t *testing.T) {
	fw, c := slowWotan(t, hang)
	c.controlClient.Timeout = 300 * time.Millisecond
	fw.down.Store(true)
	for _, p := range []string{"m1", "late", "m3"} {
		_ = c.Publish(context.Background(), "metrics.host", []byte(p))
	}
	fw.down.Store(false)
	if n, err := c.FlushFallbackQueue(context.Background()); n != 1 || !errors.Is(err, ErrPublishUnconfirmed) {
		t.Errorf("first pass: %d flushed, %v; want 1 and ErrPublishUnconfirmed", n, err)
	}
	if n := c.FallbackQueueLen(); n != 1 {
		t.Errorf("%d left in the queue, want m3", n)
	}
	if n, err := c.FlushFallbackQueue(context.Background()); n != 1 || err != nil {
		t.Errorf("second pass: %d flushed, %v", n, err)
	}
	if got := fw.accepted(); !slices.Equal(got, []string{"m1", "late", "m3"}) {
		t.Errorf("Wotan took %v, want each once and in order", got)
	}
}
