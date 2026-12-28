// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package grpc

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	wotanClient "unheaded/pkg/wotan-client"
	"unheaded/pkg/wotan-client/wotantest"
	"unheaded/services/wotan/internal/member"
	"unheaded/services/wotan/internal/metrics"
	"unheaded/services/wotan/internal/room"
	"unheaded/services/wotan/internal/wotan"
	chatpb "unheaded/services/wotan/proto"
)

// serveTopics serves svc on a loopback port and counts the streams opened.
func serveTopics(t *testing.T, svc *TopicService) (addr string, opened func() int) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.StreamInterceptor(func(s any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		mu.Lock()
		n++
		mu.Unlock()
		return h(s, ss)
	}))
	chatpb.RegisterTopicStreamServer(srv, svc)
	healthpb.RegisterHealthServer(srv, health.NewServer()) // Client asks before it streams
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String(), func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// serviceClient is the client every service has; it joins over HTTP, which a
// fake answers, and streams from addr.
func serviceClient(t *testing.T, addr string) *wotanClient.Client {
	t.Helper()
	fake := wotantest.Reserve(t)
	fake.Start(t)
	c, err := wotanClient.NewClientWithGRPC(fake.Addr, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

type topicReader interface {
	Subscribe(ctx context.Context, topic, name string) (*wotanClient.Subscriber, error)
	StreamMessages(ctx context.Context, topic string) (<-chan *wotanClient.Message, error)
}

func openReader(t *testing.T, ctx context.Context, c topicReader, pattern string) <-chan *wotanClient.Message {
	t.Helper()
	if _, err := c.Subscribe(ctx, pattern, "reader"); err != nil {
		t.Fatal(err)
	}
	ch, err := c.StreamMessages(ctx, pattern)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// A client that stops reading for a while gets every message once it reads
// again, as long as Wotan holds them. Events past its buffer used to be
// dropped, and the next one it got moved its cursor over them, so that no
// reconnect fetched them. A second client that keeps up is not disturbed.
func TestStreamTopics_SlowReaderLosesNothingHeld(t *testing.T) {
	const n = 4000
	payload := []byte(strings.Repeat("x", 4096)) // more than the connection's own windows hold
	for name, open := range map[string]func(t *testing.T, addr string) topicReader{
		"Client": func(t *testing.T, addr string) topicReader { return serviceClient(t, addr) },
		"GRPCClient": func(t *testing.T, addr string) topicReader {
			c, err := wotanClient.NewGRPCClient(addr)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			return c
		},
		"TopicStreamClient": func(t *testing.T, addr string) topicReader {
			c, err := wotanClient.NewTopicStreamClient(addr)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			return c
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc := NewTopicService(room.NewManager(n), member.NewManager(), wotan.NewWotan())
			if _, err := svc.roomManager.Create("busy.a", "busy.a"); err != nil {
				t.Fatal(err)
			}
			addr, opened := serveTopics(t, svc)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			slow := openReader(t, ctx, open(t, addr), "busy.a")
			quick := openReader(t, ctx, open(t, addr), "busy.a")
			waitSubs(t, svc, 2)

			gone := metrics.StreamErrors.WithLabelValues("busy.a", "gone_before_read")
			before := gone.Value()
			for i := range n {
				if _, err := svc.PublishTopic(ctx, &chatpb.TopicPublishRequest{Topic: "busy.a", Payload: payload}); err != nil {
					t.Fatal(err)
				}
				select {
				case m := <-quick: // the quick one keeps up
					if m.Seq != int64(i+1) {
						t.Fatalf("the quick reader got %d after %d", m.Seq, i)
					}
				case <-ctx.Done():
					t.Fatalf("the quick reader stopped at %d", i)
				}
			}
			for want := int64(1); want <= n; want++ {
				select {
				case m, ok := <-slow:
					if !ok || m.Seq != want {
						t.Fatalf("after seq %d the slow reader got %+v (open %v): the messages between are held and lost to it", want-1, m, ok)
					}
				case <-ctx.Done():
					t.Fatalf("the slow reader stopped at %d of %d", want-1, n)
				}
			}
			if got := opened(); got < 3 || got > 6 {
				t.Errorf("%d streams were opened for two readers, want a few: one for the quick, two or so for the slow", got)
			}
			if got := gone.Value() - before; got != 0 {
				t.Errorf("counted %v messages gone; all were held", got)
			}
		})
	}
}

// slowRun reads pattern from since the way the client does, giving up the
// processor on each message, and reconnecting from the highest seq it saw
// when Wotan ends the stream. It returns how often each seq came.
func slowRun(t *testing.T, svc *TopicService, pattern string, since int64, want int, pace func(got int)) (seen map[int64]int, streams int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	seen, cursor := map[int64]int{}, since
	for len(seen) < want && ctx.Err() == nil {
		stream := newMockTopicStream(ctx)
		stream.sendFunc = func(ev *chatpb.TopicEvent) error {
			if ev.Seq == 0 {
				return nil
			}
			seen[ev.Seq]++
			cursor = max(cursor, ev.Seq)
			if len(seen) == want {
				cancel()
			}
			pace(len(seen))
			return nil
		}
		streams++
		err := svc.StreamTopics(&chatpb.TopicStreamRequest{TopicPattern: pattern, SinceSeq: cursor}, stream)
		if c := status.Code(err); c != codes.Unavailable && c != codes.Canceled {
			t.Fatalf("the stream ended with %v, want Unavailable", err)
		}
	}
	return seen, streams
}

// Many publishers on many topics: seqs reach a stream a little out of order,
// and one below the client's cursor may be the one that found the buffer
// full. It is sent before the stream ends.
func TestStreamTopics_SlowPatternReaderWithManyPublishers(t *testing.T) {
	const publishers, each = 16, 1500
	svc := NewTopicService(room.NewManager(publishers*each), member.NewManager(), wotan.NewWotan())
	for i := range 4 {
		if _, err := svc.roomManager.Create(fmt.Sprintf("many.%d", i), ""); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	for p := range publishers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			waitUntil(t, "the stream", func() bool { return svc.wotan.GetTotalSubscriptions() > 0 })
			publishN(t, svc, fmt.Sprintf("many.%d", p%6), each) // two topics are new
		}()
	}
	seen, streams := slowRun(t, svc, "many.*", 0, publishers*each, func(got int) {
		if got%64 == 0 {
			time.Sleep(time.Millisecond)
		}
	})
	missing, twice := 0, 0
	for seq := int64(1); seq <= publishers*each; seq++ {
		switch seen[seq] {
		case 0:
			missing++
		case 1:
		default:
			twice++
		}
	}
	if missing != 0 || twice != 0 {
		t.Fatalf("%d of %d messages never came, %d came twice (%d streams)", missing, publishers*each, twice, streams)
	}
	if streams < 2 {
		t.Fatalf("the reader was never too slow: nothing was tested")
	}
}

// Messages the room no longer holds when a reader comes back for them are
// counted, and only those.
func TestStreamTopics_MessagesGoneBeforeReadAreCounted(t *testing.T) {
	svc := setupTopicService() // 100 a room
	gone := metrics.StreamErrors.WithLabelValues("gone.a", "gone_before_read")
	read := func(since int64) (rose float64) {
		before := gone.Value()
		replayed(t, svc, "gone.*", since)
		return gone.Value() - before
	}
	seedTopic(svc, "gone.a", 100)
	if got := read(40); got != 0 {
		t.Errorf("nothing left the room, and the counter rose by %v", got)
	}
	seedTopic(svc, "gone.a", 50) // 1..50 have left
	if got := read(50); got != 0 {
		t.Errorf("the reader had 1..50, and the counter rose by %v", got)
	}
	if got := read(40); got != 1 {
		t.Errorf("41..50 left unread: the counter rose by %v, want 1", got)
	}
	if got := read(0); got != 0 {
		t.Errorf("a new reader missed nothing it had asked for, and the counter rose by %v", got)
	}
}

// A message that a later one overtook between its number and its publish,
// and that then found the buffer full, is below the client's cursor: it is
// sent before the stream ends, and nothing is sent twice.
func TestStreamTopics_AnOvertakenMessageIsSentBeforeTheEnd(t *testing.T) {
	svc := NewTopicService(room.NewManager(5000), member.NewManager(), wotan.NewWotan())
	rm, err := svc.roomManager.Create("over.a", "")
	if err != nil {
		t.Fatal(err)
	}
	stream := newMockTopicStream(context.Background())
	seen := map[int64]int{}
	stream.sendFunc = func(ev *chatpb.TopicEvent) error {
		if len(seen) == 0 {
			late, _ := rm.SendMessage(uuid.New(), "numbered, not yet published")
			publishN(t, svc, "over.a", 2*streamBuffer)
			svc.wotan.PublishMessageCreated(late)
		}
		seen[ev.Seq]++
		return nil
	}
	go func() {
		waitSubs(t, svc, 1)
		publishN(t, svc, "over.a", 1)
	}()
	err = svc.StreamTopics(&chatpb.TopicStreamRequest{TopicPattern: "over.*", SinceSeq: -1}, stream)
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("the stream ended with %v, want Unavailable", err)
	}
	for seq := int64(1); seq <= streamBuffer+2; seq++ {
		if seen[seq] != 1 {
			t.Errorf("seq %d came %d times, want once", seq, seen[seq])
		}
	}
	if len(seen) != streamBuffer+2 {
		t.Errorf("%d messages, want %d", len(seen), streamBuffer+2)
	}
}

// A reader that is always slower than its topic does not reconnect in a
// storm: each stream first gives it what is held and a full buffer. The
// client stays on gRPC, though it was sent away more often than its budget
// of 10 tries in a row.
func TestStreamTopics_AlwaysTooSlowIsNoStorm(t *testing.T) {
	svc := NewTopicService(room.NewManager(100000), member.NewManager(), wotan.NewWotan())
	publishN(t, svc, "always.slow", 1)
	addr, opened := serveTopics(t, svc)
	c := serviceClient(t, addr)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ch := openReader(t, ctx, c, "always.slow")
	payload := []byte(strings.Repeat("x", 8192))
	read, sent := 0, 1
	for opened() < 13 && ctx.Err() == nil {
		// A burst that no buffer on the way holds, then all of it is read.
		for range 1000 {
			if _, err := svc.PublishTopic(ctx, &chatpb.TopicPublishRequest{Topic: "always.slow", Payload: payload}); err != nil {
				t.Fatal(err)
			}
			sent++
		}
		for read < sent {
			select {
			case m := <-ch:
				if read++; m.Seq != int64(read) {
					t.Fatalf("seq %d after %d", m.Seq, read-1)
				}
			case <-ctx.Done():
				t.Fatalf("stopped at %d of %d", read, sent)
			}
		}
	}
	if n := opened(); read < n*streamBuffer {
		t.Errorf("%d streams for %d messages: less than a buffer each", n, read)
	}
	if h := c.Health(); h.Transport != "gRPC" {
		t.Errorf("the client left gRPC: %+v", h)
	}
}
