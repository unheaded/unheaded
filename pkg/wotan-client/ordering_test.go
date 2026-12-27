// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package wotanClient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// orderedClient is a client subscribed to topic on a server that hands each
// publish's body to handle.
func orderedClient(t *testing.T, topic string, handle func(body string)) *Client {
	t.Helper()
	_, c := newTestServer(t, map[string]http.HandlerFunc{
		"/api/v1/topics/" + topic + "/publish": func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			handle(string(b))
			w.WriteHeader(http.StatusCreated)
		},
	})
	c.mu.Lock()
	c.subscribers[topic] = &Subscriber{SubscriberID: "sub", Topic: topic, Status: "approved"}
	c.mu.Unlock()
	return c
}

func waitDepth(t *testing.T, op *OrderedPublisher, destination string, n int) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); op.QueueDepth(destination) != n; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("queue depth %d, want %d", op.QueueDepth(destination), n)
		}
	}
}

// Messages that wait behind a slow one go out one at a time, in the order
// they came.
func TestOrderedPublisher_FIFODelivery(t *testing.T) {
	const n = 6
	gate := make(chan struct{})
	var mu sync.Mutex
	var received []string
	var inFlight, most int
	op := NewOrderedPublisher(orderedClient(t, "ordered", func(body string) {
		mu.Lock()
		received = append(received, body)
		inFlight++
		most = max(most, inFlight)
		mu.Unlock()
		<-gate
		mu.Lock()
		inFlight--
		mu.Unlock()
	}))
	defer op.Close()

	errs := make(chan error, n)
	for i := range n {
		go func() {
			errs <- op.Publish(context.Background(), "service-x", "ordered", fmt.Appendf(nil, "msg-%d", i))
		}()
		if i == 0 { // until the queue has taken it out, a second would count as the first
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
				mu.Lock()
				got := len(received)
				mu.Unlock()
				if got == 1 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the first message never reached the server")
				}
			}
			continue
		}
		waitDepth(t, op, "service-x", i)
	}
	close(gate)
	for range n {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(received) != n || most != 1 {
		t.Fatalf("%d messages, %d at once; want %d, one at a time", len(received), most, n)
	}
	for i, body := range received {
		if want := fmt.Sprintf("msg-%d", i); !strings.Contains(body, want) {
			t.Errorf("message %d: %q, want %s", i, body, want)
		}
	}
}

func TestOrderedPublisher_DifferentDestinations_Independent(t *testing.T) {
	var callCount int64

	_, c := newTestServer(t, map[string]http.HandlerFunc{
		"/api/v1/topics/dest-a/publish": func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt64(&callCount, 1)
			w.WriteHeader(http.StatusCreated)
		},
		"/api/v1/topics/dest-b/publish": func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt64(&callCount, 1)
			w.WriteHeader(http.StatusCreated)
		},
	})

	c.mu.Lock()
	c.subscribers["dest-a"] = &Subscriber{
		SubscriberID: "sub-a",
		Topic:        "dest-a",
		Status:       "approved",
	}
	c.subscribers["dest-b"] = &Subscriber{
		SubscriberID: "sub-b",
		Topic:        "dest-b",
		Status:       "approved",
	}
	c.mu.Unlock()

	op := NewOrderedPublisher(c)
	defer op.Close()

	// Send to two different destinations concurrently.
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		for i := 0; i < 3; i++ {
			if err := op.Publish(context.Background(), "dest-a", "dest-a", []byte("a-msg")); err != nil {
				t.Error(err)
			}
		}
	}()

	go func() {
		defer wg.Done()
		for i := 0; i < 3; i++ {
			if err := op.Publish(context.Background(), "dest-b", "dest-b", []byte("b-msg")); err != nil {
				t.Error(err)
			}
		}
	}()

	wg.Wait()

	count := atomic.LoadInt64(&callCount)
	if count != 6 {
		t.Errorf("expected 6 total publishes, got %d", count)
	}
}

func TestOrderedPublisher_ContextCancellation(t *testing.T) {
	// Create a server that blocks forever.
	_, c := newTestServer(t, map[string]http.HandlerFunc{
		"/api/v1/topics/slow/publish": func(w http.ResponseWriter, r *http.Request) {
			// Until the client gives up; a bare Sleep held the test server's
			// Close for the full 10s. The server notices the client leaving
			// only once the body has been read.
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			w.WriteHeader(http.StatusCreated)
		},
	})

	c.mu.Lock()
	c.subscribers["slow"] = &Subscriber{
		SubscriberID: "sub-slow",
		Topic:        "slow",
		Status:       "approved",
	}
	c.mu.Unlock()

	op := NewOrderedPublisher(c)
	defer op.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := op.Publish(ctx, "slow-dest", "slow", []byte("data"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Publish past its deadline: %v, want DeadlineExceeded", err)
	}
}

// Close answers what still waits, and nothing is taken after it. A Publish
// after Close used to open a new queue and send.
func TestOrderedPublisher_CloseErrorsRemaining(t *testing.T) {
	arrived, gate := make(chan struct{}, 8), make(chan struct{})
	op := NewOrderedPublisher(orderedClient(t, "ordered", func(string) { arrived <- struct{}{}; <-gate }))
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- op.Publish(context.Background(), "d", "ordered", []byte("in flight")) }()
	<-arrived
	go func() { second <- op.Publish(context.Background(), "d", "ordered", []byte("waiting")) }()
	waitDepth(t, op, "d", 1)
	op.Close()
	op.Close() // twice is safe
	for _, destination := range []string{"d", "new"} {
		if err := op.Publish(context.Background(), destination, "ordered", []byte("late")); !errors.Is(err, ErrNotConnected) {
			t.Errorf("Publish to %q after Close: %v, want ErrNotConnected", destination, err)
		}
	}
	close(gate)
	if err := <-first; err != nil {
		t.Errorf("the message in flight at Close: %v", err)
	}
	// Which of two ready channels the queue takes first is not fixed: the
	// waiting message is sent or refused, never left without an answer.
	select {
	case err := <-second:
		if err != nil && !errors.Is(err, ErrNotConnected) {
			t.Errorf("the waiting message: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the waiting message never got an answer")
	}
}

// A message that goes into the queue after the last drain is answered: its
// Publish used to wait until its context ended.
func TestOrderedPublisher_PublishDuringCloseIsAnswered(t *testing.T) {
	op := NewOrderedPublisher(nil)
	q := &destinationQueue{destination: "d", ch: make(chan orderedMessage, 1), done: make(chan struct{}), finished: make(chan struct{})}
	op.queues["d"] = q
	close(q.finished)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := op.Publish(ctx, "d", "ordered", []byte("x")); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("Publish into a drained queue: %v, want ErrNotConnected", err)
	}
}
