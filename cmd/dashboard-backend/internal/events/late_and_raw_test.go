// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package events

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wotanClient "unheaded/pkg/wotan-client"
)

// A message that is no JSON used to be kept as raw JSON: every answer that
// listed it (events, events/summary, aggregated) failed to encode until it
// left the buffer, up to an hour.
func TestParseMessage_AMessageThatIsNoJSONStillEncodes(t *testing.T) {
	s, err := NewStreamer(DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{"plain words", `{"half":`, "nul \x00 and \xff"} {
		ev := s.parseMessage(&wotanClient.Message{Topic: "tasks.created", Payload: payload})
		if _, err := json.Marshal(ev); err != nil {
			t.Errorf("payload %q: the event does not encode: %v", payload, err)
		}
	}
	ev := s.parseMessage(&wotanClient.Message{Topic: "tasks.created", Payload: `{"a":1}`})
	if string(ev.Raw) != `{"a":1}` {
		t.Errorf("raw = %s, want the payload as it came", ev.Raw)
	}
}

// One topic refused at the start is asked for again while the others stream;
// it used to wait until every other stream had ended.
func TestStreamer_ARefusedTopicIsJoinedLater(t *testing.T) {
	var refusals, polls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/subscribe"):
			if strings.Contains(r.URL.Path, "tasks") && refusals.Add(1) <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"subscriber":{"subscriber_id":"00000000-0000-0000-0000-000000000001","status":"approved"}}`))
		default:
			if strings.Contains(r.URL.Path, "tasks") {
				polls.Add(1)
			}
			_, _ = w.Write([]byte(`{"messages":[],"last_seq":0}`))
		}
	}))
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	client, err := wotanClient.NewClient(addr, wotanClient.WithHTTPPollStreams())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	s, err := NewStreamer(&Config{WotanAddr: addr, Client: client, Topics: []string{"timeline.*", "tasks.*"}, ReconnectInterval: time.Millisecond}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); polls.Load() == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("tasks.* never streamed; it was asked for %d times", refusals.Load())
		}
	}
	cancel()
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
}
