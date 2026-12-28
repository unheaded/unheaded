// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package wotanClient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// mute takes connections and says nothing on them, so that a gRPC connection to
// it is never made and no message can leave.
func mute(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	return lis.Addr().String()
}

// A deadline that passed while the connection was still being made: Wotan has
// nothing, so the message waits in the queue and arrives once, whether or not
// the client had joined over HTTP.
func TestPublishPreferGRPC_ADeadlineBeforeTheSend(t *testing.T) {
	for name, joined := range map[string]bool{"joined": true, "not joined": false} {
		t.Run(name, func(t *testing.T) {
			p := newPubWotan(t)
			c, err := newClientWithGRPC(p.httpAddr, p.grpcAddr, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { c.Close() })
			c.fallbackEvery = time.Hour // only an explicit flush runs
			if joined {
				if _, err := c.Subscribe(t.Context(), "traces.flow", "trace-collector"); err != nil {
					t.Fatal(err)
				}
			}
			gc, err := NewGRPCClient(mute(t), WithInsecureTransport())
			if err != nil {
				t.Fatal(err)
			}
			c.grpcMu.Lock()
			if c.grpcClient != nil {
				_ = c.grpcClient.Close()
			}
			c.grpcClient = gc
			c.grpcMu.Unlock()

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			err = c.PublishPreferGRPC(ctx, "traces.flow", "trace-collector", []byte("x"))
			if err == nil || errors.Is(err, ErrPublishUnconfirmed) {
				t.Errorf("err = %v, want one that says nothing was sent", err)
			}
			if st := c.FallbackStats(); st.Pending != 1 || st.Unconfirmed != 0 {
				t.Fatalf("stats %+v, want one that waits", st)
			}
			if n, err := c.FlushFallbackQueue(t.Context()); n != 1 || err != nil {
				t.Errorf("%d flushed, %v", n, err)
			}
			if g, j, h := p.counts(); g != 0 || j != 1 || h != 1 {
				t.Errorf("grpc=%d joins=%d http=%d, want 0 1 1", g, j, h)
			}
		})
	}
}

// Nobody joins for a control topic later: a late one is worse than none.
func TestPublishPreferGRPC_AControlTopicIsNotKept(t *testing.T) {
	c, err := NewClient(mute(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := c.PublishPreferGRPC(ctx, "chaos.abort", "x", []byte("x")); err == nil {
		t.Error("published to nobody")
	}
	if st := c.FallbackStats(); st.Pending != 0 {
		t.Errorf("%+v", st)
	}
}

// Every way to make a client sees whether its message left.
func TestSent_EveryConstructor(t *testing.T) {
	publish := map[string]func(string) error{
		"NewGRPCClient": func(addr string) error {
			gc, err := NewGRPCClient(addr, WithInsecureTransport())
			return publishOnce(t, gc, err)
		},
		"NewGRPCClientWithTLS": func(addr string) error {
			gc, err := NewGRPCClientWithTLS(addr, insecure.NewCredentials(), WithInsecureTransport())
			return publishOnce(t, gc, err)
		},
		"NewTopicStreamClient": func(addr string) error {
			tc, err := NewTopicStreamClient(addr, WithStreamInsecureTransport())
			return publishOnce(t, tc, err)
		},
		"NewTopicStreamClientWithTLS": func(addr string) error {
			tc, err := NewTopicStreamClientWithTLS(addr, insecure.NewCredentials(), WithStreamInsecureTransport())
			return publishOnce(t, tc, err)
		},
	}
	p, _ := answeringClient(t, status.Error(codes.DeadlineExceeded, "late"))
	dead := mute(t)
	for name, f := range publish {
		if err := f(p.grpcAddr); !errors.Is(err, ErrPublishUnconfirmed) {
			t.Errorf("%s: %v, want ErrPublishUnconfirmed", name, err)
		}
		if err := f(dead); err == nil || errors.Is(err, ErrPublishUnconfirmed) {
			t.Errorf("%s, never connected: %v", name, err)
		}
	}
}

func publishOnce(t *testing.T, c interface {
	Subscribe(context.Context, string, string) (*Subscriber, error)
	Publish(context.Context, string, []byte) error
	Close() error
}, err error) error {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := c.Subscribe(ctx, "traces.flow", "x"); err != nil {
		t.Fatal(err)
	}
	return c.Publish(ctx, "traces.flow", []byte("x"))
}

// A TopicStreamClient hands what never left to its HTTP client.
func TestTopicStreamClient_ADeadlineBeforeTheSend(t *testing.T) {
	httpc, _, published := fallbackWotan(t, http.StatusCreated)
	httpc.fallbackEvery = time.Hour
	tc, err := NewTopicStreamClient(mute(t), WithStreamInsecureTransport(), WithHTTPFallback(httpc))
	if err != nil {
		t.Fatal(err)
	}
	if err := publishOnce(t, tc, nil); err == nil || errors.Is(err, ErrPublishUnconfirmed) {
		t.Errorf("err = %v", err)
	}
	if n, err := httpc.FlushFallbackQueue(t.Context()); n != 1 || err != nil || published.Load() != 1 {
		t.Errorf("%d flushed, %v, %d arrived", n, err, published.Load())
	}
}

// A connection made past newConn would call every sent message unsent.
func TestSent_EveryConnectionIsMadeByNewConn(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if f != "sent.go" && !strings.HasSuffix(f, "_test.go") && strings.Contains(string(b), "grpc."+"NewClient(") {
			t.Errorf("%s calls grpc.NewClient", f)
		}
	}
}
