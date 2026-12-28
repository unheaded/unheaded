// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package websocket

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gorillaWS "github.com/gorilla/websocket"
	"unheaded/pkg/logger"
)

// ---------- helpers ----------

func discardLogger() *logger.Logger { return logger.New(io.Discard) }

// startTestServer creates a Server, starts its run loop, and returns an
// httptest.Server plus a cleanup function the caller must defer.
func startTestServer(t *testing.T, cfg *Config) (*Server, *httptest.Server, func()) {
	t.Helper()
	if cfg == nil {
		cfg = DefaultConfig()
	}
	srv, err := NewServer(cfg, discardLogger())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Start(ctx); err != nil {
		cancel()
		t.Fatalf("Start: %v", err)
	}
	hs := httptest.NewServer(http.HandlerFunc(srv.HandleWebSocket))
	cleanup := func() {
		hs.Close()
		srv.Shutdown(context.Background())
		cancel()
	}
	return srv, hs, cleanup
}

func wsURL(hs *httptest.Server) string {
	return "ws" + strings.TrimPrefix(hs.URL, "http")
}

func dialWS(t *testing.T, url string) *gorillaWS.Conn {
	t.Helper()
	conn, dialResp, err := gorillaWS.DefaultDialer.Dial(url, testOriginHeader(url))
	if dialResp != nil {
		_ = dialResp.Body.Close()
	}
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	return conn
}

// waitForCount polls ConnectionCount until it equals want or times out.
func waitForCount(srv *Server, want int) bool {
	return eventually(func() bool { return srv.ConnectionCount() == want })
}

// eventually polls ok, for as long as a slow machine may need.
func eventually(ok func() bool) bool {
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

// ---------- Config.Validate ----------

func TestConfig_Validate_Defaults(t *testing.T) {
	c := &Config{MaxConnections: 5}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if c.ReadTimeout == 0 {
		t.Error("ReadTimeout not defaulted")
	}
	if c.WriteTimeout == 0 {
		t.Error("WriteTimeout not defaulted")
	}
	if c.PingInterval == 0 {
		t.Error("PingInterval not defaulted")
	}
	if c.BufferSize == 0 {
		t.Error("BufferSize not defaulted")
	}
	if c.MaxMessageSize == 0 {
		t.Error("MaxMessageSize not defaulted")
	}
}

func TestConfig_Validate_NegativeMaxConnections(t *testing.T) {
	c := &Config{MaxConnections: -1}
	if err := c.Validate(); err == nil {
		t.Error("expected error for negative MaxConnections")
	}
}

// ---------- Callbacks ----------

func TestOnConnect_OnDisconnect_Callbacks(t *testing.T) {
	srv, hs, cleanup := startTestServer(t, nil)
	defer cleanup()

	connected, disconnected := make(chan string, 4), make(chan string, 4)
	srv.OnConnect(func(c *Client) { connected <- c.ID() })
	srv.OnDisconnect(func(c *Client) { disconnected <- c.ID() })

	conn := dialWS(t, wsURL(hs))
	id := <-connected
	conn.Close()
	if got := <-disconnected; got != id {
		t.Errorf("connected as %q, disconnected as %q", id, got)
	}
	if len(connected)+len(disconnected) != 0 {
		t.Error("a callback ran twice")
	}
}

func TestOnMessage_Callback(t *testing.T) {
	srv, hs, cleanup := startTestServer(t, nil)
	defer cleanup()

	received := make(chan []byte, 1)
	srv.OnMessage(func(c *Client, data []byte) {
		received <- data
	})

	conn := dialWS(t, wsURL(hs))
	defer conn.Close()

	if !waitForCount(srv, 1) {
		t.Fatal("client did not register")
	}

	// Send a valid JSON text message from client
	msg := []byte(`{"action":"ping"}`)
	if err := conn.WriteMessage(gorillaWS.TextMessage, msg); err != nil {
		t.Fatalf("WriteMessage: %v", err)
	}

	select {
	case got := <-received:
		if string(got) != string(msg) {
			t.Errorf("got %q, want %q", got, msg)
		}
	case <-time.After(20 * time.Second):
		t.Error("onMessage not called within timeout")
	}
}

// ---------- IsRunning ----------

func TestIsRunning(t *testing.T) {
	cfg := DefaultConfig()
	srv, err := NewServer(cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}

	if srv.IsRunning() {
		t.Error("IsRunning before Start should be false")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.Start(ctx)

	if !srv.IsRunning() {
		t.Error("IsRunning after Start should be true")
	}

	srv.Shutdown(context.Background())
	if srv.IsRunning() {
		t.Error("IsRunning after Shutdown should be false")
	}
}

// ---------- Start twice ----------

func TestStart_AlreadyRunning(t *testing.T) {
	cfg := DefaultConfig()
	srv, err := NewServer(cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	if err := srv.Start(ctx); err == nil {
		t.Error("expected error starting server twice")
	}
}

// ---------- Origin / CORS ----------

func TestIsOriginAllowed(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AllowedOrigins = []string{"https://example.com", "https://test.com"}
	srv, _ := NewServer(cfg, discardLogger())

	if !srv.isOriginAllowed("https://example.com") {
		t.Error("expected allowed origin to pass")
	}
	if srv.isOriginAllowed("https://evil.com") {
		t.Error("expected disallowed origin to fail")
	}
}

// ---------- headerContainsToken ----------

func TestHeaderContainsToken(t *testing.T) {
	tests := []struct {
		header string
		token  string
		want   bool
	}{
		{"Upgrade", "Upgrade", true},
		{"keep-alive, Upgrade", "Upgrade", true},
		{"keep-alive, upgrade", "Upgrade", true},
		{"keep-alive", "Upgrade", false},
		{"", "Upgrade", false},
		{"Upgrade, keep-alive", "Upgrade", true},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s/%s", tt.header, tt.token), func(t *testing.T) {
			got := headerContainsToken(tt.header, tt.token)
			if got != tt.want {
				t.Errorf("headerContainsToken(%q, %q) = %v, want %v", tt.header, tt.token, got, tt.want)
			}
		})
	}
}

// ---------- upgradeConnection error paths ----------

func TestUpgrade_MethodNotAllowed(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	req := httptest.NewRequest(http.MethodPost, "/ws", nil)
	w := httptest.NewRecorder()
	_, err := srv.upgradeConnection(w, req)
	if err == nil {
		t.Error("expected error for POST")
	}
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("got status %d, want %d", w.Code, http.StatusMethodNotAllowed)
	}
}

func TestUpgrade_OriginRejected(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AllowedOrigins = []string{"https://good.com"}
	srv, _ := NewServer(cfg, discardLogger())

	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("Origin", "https://evil.com")
	w := httptest.NewRecorder()
	_, err := srv.upgradeConnection(w, req)
	if err == nil {
		t.Error("expected error for rejected origin")
	}
	if w.Code != http.StatusForbidden {
		t.Errorf("got status %d, want %d", w.Code, http.StatusForbidden)
	}
}

func TestUpgrade_MissingUpgradeHeader(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set("Origin", "http://example.com")
	// No Upgrade header
	w := httptest.NewRecorder()
	_, err := srv.upgradeConnection(w, req)
	if err == nil {
		t.Error("expected error for missing Upgrade header")
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("got status %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestUpgrade_InvalidConnectionHeader(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "keep-alive") // missing "Upgrade" token
	w := httptest.NewRecorder()
	_, err := srv.upgradeConnection(w, req)
	if err == nil {
		t.Error("expected error for invalid Connection header")
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("got status %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestUpgrade_MissingWebSocketKey(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	// No Sec-WebSocket-Key
	w := httptest.NewRecorder()
	_, err := srv.upgradeConnection(w, req)
	if err == nil {
		t.Error("expected error for missing Sec-WebSocket-Key")
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("got status %d, want %d", w.Code, http.StatusBadRequest)
	}
}

func TestUpgrade_HijackNotSupported(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==") // gitleaks:allow RFC 6455 sample nonce

	// httptest.ResponseRecorder does NOT implement http.Hijacker
	w := httptest.NewRecorder()
	_, err := srv.upgradeConnection(w, req)
	if err == nil {
		t.Error("expected error for non-hijackable response writer")
	}
}

// ---------- HandleWebSocket: shutdown path ----------

func TestHandleWebSocket_ServerShutdown(t *testing.T) {
	cfg := DefaultConfig()
	srv, err := NewServer(cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv.Start(ctx)

	hs := httptest.NewServer(http.HandlerFunc(srv.HandleWebSocket))
	defer hs.Close()

	// Shutdown the server
	srv.Shutdown(context.Background())
	cancel()

	// Attempt a new WS connection — should be rejected
	_, resp, err := gorillaWS.DefaultDialer.Dial(wsURL(hs), testOriginHeader(wsURL(hs)))
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err == nil {
		t.Error("expected dial to fail after shutdown")
	}
	if resp != nil && resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("got status %d, want %d", resp.StatusCode, http.StatusServiceUnavailable)
	}
}

// ---------- Broadcast paths ----------

func TestBroadcast_ShutdownDrop(t *testing.T) {
	cfg := DefaultConfig()
	srv, err := NewServer(cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv.Start(ctx)
	srv.Shutdown(context.Background())
	cancel()

	// Broadcast after shutdown — should not panic, message is dropped.
	srv.Broadcast([]byte(`{"dropped":true}`))
}

func TestBroadcast_ChannelFull(t *testing.T) {
	cfg := DefaultConfig()
	srv, err := NewServer(cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	// Don't start the run loop so nobody drains the broadcast channel, and
	// register a client so Broadcast does not return early.
	srv.clients[&Client{id: "c"}] = true
	for i := 0; i < cap(srv.broadcast); i++ {
		srv.broadcast <- []byte("fill")
	}
	// This call should hit the default (drop) branch — no panic.
	srv.Broadcast([]byte("overflow"))
	if n := srv.broadcastDrops.Load(); n != 1 {
		t.Errorf("drops = %d, want 1", n)
	}
}

// With no clients connected, Broadcast queues nothing and drops nothing.
func TestBroadcast_NoClientsIsNoop(t *testing.T) {
	srv, err := NewServer(DefaultConfig(), discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10000; i++ { // run loop not started: nothing would drain
		srv.Broadcast([]byte("x"))
	}
	if n, q := srv.broadcastDrops.Load(), len(srv.broadcast); n != 0 || q != 0 {
		t.Errorf("drops=%d queued=%d, want 0/0", n, q)
	}
}

// ---------- Client.Send: closed and buffer-full ----------

func TestClient_Send_Closed(t *testing.T) {
	srv, hs, cleanup := startTestServer(t, nil)
	defer cleanup()

	conn := dialWS(t, wsURL(hs))
	if !waitForCount(srv, 1) {
		t.Fatal("client did not register")
	}
	conn.Close()
	if !waitForCount(srv, 0) {
		t.Fatal("client did not unregister")
	}

	// Test the Send path directly with a synthetic client.
	// Need a real conn for Close() to work.
	pipeServer, pipeClient := net.Pipe()
	defer pipeServer.Close()
	defer pipeClient.Close()

	c := &Client{
		id:   "test-closed",
		conn: pipeServer,
		send: make(chan []byte, 1),
	}
	c.Close()

	err := c.Send([]byte("hello"))
	if err != ErrConnectionClosed {
		t.Errorf("Send on closed client: got %v, want ErrConnectionClosed", err)
	}
}

func TestClient_Send_BufferFull(t *testing.T) {
	c := &Client{
		id:   "test-full",
		send: make(chan []byte, 1),
	}
	// Fill the buffer
	c.send <- []byte("first")

	err := c.Send([]byte("second"))
	if err == nil {
		t.Error("expected buffer full error")
	}
}

// ---------- readFrame / writeFrame via real connection ----------

func TestReadFrame_And_WriteFrame_TextMessage(t *testing.T) {
	srv, hs, cleanup := startTestServer(t, nil)
	defer cleanup()

	conn := dialWS(t, wsURL(hs))
	defer conn.Close()

	if !waitForCount(srv, 1) {
		t.Fatal("client did not register")
	}

	// Server broadcasts, client reads — exercises writeFrame text path.
	msg := []byte(`{"hello":"world"}`)
	srv.Broadcast(msg)

	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	if string(data) != string(msg) {
		t.Errorf("got %q, want %q", data, msg)
	}
}

func TestWriteFrame_LargePayload(t *testing.T) {
	// Exercises the 126+ length branch in writeFrame
	srv, hs, cleanup := startTestServer(t, nil)
	defer cleanup()

	conn := dialWS(t, wsURL(hs))
	defer conn.Close()

	if !waitForCount(srv, 1) {
		t.Fatal("client did not register")
	}

	// Build a message > 125 bytes to trigger 2-byte extended length
	bigMsg := []byte(`{"data":"` + strings.Repeat("A", 200) + `"}`)
	srv.Broadcast(bigMsg)

	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("ReadMessage: %v", err)
	}
	if string(data) != string(bigMsg) {
		t.Errorf("payload mismatch (len got=%d, want=%d)", len(data), len(bigMsg))
	}
}

// ---------- clientReadPump: oversized and malformed JSON ----------

func TestReadPump_OversizedMessage(t *testing.T) {
	big := `"` + strings.Repeat("x", 2000) + `"` // valid JSON: refused for its size alone
	if got := firstTaken(t, big, `{"ok":true}`); got != `{"ok":true}` {
		t.Errorf("a message of %d bytes was taken", len(got))
	}
}

// firstTaken sends both texts on one connection and returns the first the
// server hands on.
func firstTaken(t *testing.T, texts ...string) string {
	t.Helper()
	srv, hs, cleanup := startTestServer(t, nil)
	defer cleanup()
	taken := make(chan string, len(texts))
	srv.OnMessage(func(_ *Client, data []byte) { taken <- string(data) })
	conn := dialWS(t, wsURL(hs))
	defer conn.Close()
	for _, text := range texts {
		if err := conn.WriteMessage(gorillaWS.TextMessage, []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case got := <-taken:
		return got
	case <-time.After(20 * time.Second):
		t.Fatal("no message was taken: the connection did not outlive the refusal")
		return ""
	}
}

func TestReadPump_MalformedJSON(t *testing.T) {
	if got := firstTaken(t, `{bad json`, `{"valid":true}`); got != `{"valid":true}` {
		t.Errorf("malformed text was taken: %q", got)
	}
}

func TestReadPump_BinaryMessage(t *testing.T) {
	srv, hs, cleanup := startTestServer(t, nil)
	defer cleanup()

	received := make(chan []byte, 1)
	srv.OnMessage(func(_ *Client, data []byte) {
		received <- data
	})

	conn := dialWS(t, wsURL(hs))
	defer conn.Close()

	if !waitForCount(srv, 1) {
		t.Fatal("client did not register")
	}

	// Binary frames skip JSON validation
	binData := []byte{0x00, 0x01, 0x02, 0xFF}
	conn.WriteMessage(gorillaWS.BinaryMessage, binData)

	select {
	case got := <-received:
		if len(got) != len(binData) {
			t.Errorf("binary payload len = %d, want %d", len(got), len(binData))
		}
	case <-time.After(20 * time.Second):
		t.Error("onMessage not called for binary message")
	}
}

// ---------- Ping / Pong ----------

func TestPingPong(t *testing.T) {
	cfg := DefaultConfig()
	cfg.PingInterval = 20 * time.Millisecond
	srv, hs, cleanup := startTestServer(t, cfg)
	defer cleanup()

	conn := dialWS(t, wsURL(hs))
	defer conn.Close()
	pings, pongs := make(chan struct{}, 100), make(chan string, 1)
	conn.SetPingHandler(func(string) error { pings <- struct{}{}; return nil })
	conn.SetPongHandler(func(data string) error { pongs <- data; return nil })
	if err := conn.WriteControl(gorillaWS.PingMessage, []byte("are you there"), time.Now().Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	go func() { _, _, _ = conn.ReadMessage() }() // runs the handlers
	for range 2 {
		select {
		case <-pings:
		case <-time.After(20 * time.Second):
			t.Fatal("the server does not ping")
		}
	}
	select {
	case got := <-pongs:
		if got != "are you there" {
			t.Errorf("the pong carries %q", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a client's ping is not answered")
	}
	if srv.ConnectionCount() != 1 {
		t.Error("connection dropped after ping cycle, expected it alive")
	}
}

// A client that is gone without a word sends nothing, no pong either: its
// place is free once ReadTimeout is over.
func TestASilentClientIsLetGo(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ReadTimeout = 50 * time.Millisecond
	srv, hs, cleanup := startTestServer(t, cfg)
	defer cleanup()
	gone := make(chan struct{})
	srv.OnDisconnect(func(*Client) { close(gone) })
	conn := dialWS(t, wsURL(hs))
	defer conn.Close() // never read: gorilla answers no ping
	select {
	case <-gone:
	case <-time.After(20 * time.Second):
		t.Fatalf("a silent client is still held; %d connections", srv.ConnectionCount())
	}
}

// With no list of origins, the page's own is the only one let in.
func TestOriginPermitted_SameOriginOnly(t *testing.T) {
	srv, err := NewServer(DefaultConfig(), discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	for origin, want := range map[string]bool{
		"https://dash.example": true, "http://DASH.example": true,
		"https://evil.example": false, "https://dash.example.evil": false, "https://dash.example:8443": false, "null": false, "": false,
	} {
		r := httptest.NewRequest(http.MethodGet, "http://dash.example/ws", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if got := srv.OriginPermitted(r); got != want {
			t.Errorf("origin %q: %v, want %v", origin, got, want)
		}
	}
}

// ---------- Close frame ----------

func TestClientCloseFrame(t *testing.T) {
	srv, hs, cleanup := startTestServer(t, nil)
	defer cleanup()

	conn := dialWS(t, wsURL(hs))
	if !waitForCount(srv, 1) {
		t.Fatal("client did not register")
	}

	// Send close frame
	conn.WriteMessage(gorillaWS.CloseMessage,
		gorillaWS.FormatCloseMessage(gorillaWS.CloseNormalClosure, "bye"))
	conn.Close()

	if !waitForCount(srv, 0) {
		t.Error("client not unregistered after close frame")
	}
}

// ---------- computeAcceptKey ----------

func TestComputeAcceptKey(t *testing.T) {
	// RFC 6455 section 4.2.2 example
	key := "dGhlIHNhbXBsZSBub25jZQ==" // gitleaks:allow RFC 6455 sample nonce
	want := "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	got := computeAcceptKey(key)
	if got != want {
		t.Errorf("computeAcceptKey(%q) = %q, want %q", key, got, want)
	}
}

// ---------- Shutdown with context timeout ----------

func TestShutdown_ContextTimeout(t *testing.T) {
	srv, err := NewServer(DefaultConfig(), discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv.wg.Add(1) // a pump that does not end
	defer srv.wg.Done()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := srv.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown = %v, want the context's end", err)
	}
}

// ---------- Context cancellation stops run loop ----------

func TestContextCancelStopsRunLoop(t *testing.T) {
	cfg := DefaultConfig()
	srv, err := NewServer(cfg, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv.Start(ctx)

	hs := httptest.NewServer(http.HandlerFunc(srv.HandleWebSocket))
	defer hs.Close()

	conn := dialWS(t, wsURL(hs))
	defer conn.Close()
	if !waitForCount(srv, 1) {
		t.Fatal("client did not register")
	}

	cancel() // cancel the context

	if !waitForCount(srv, 0) {
		t.Error("the end of the context left a client connected")
	}
	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Error("the connection still delivers")
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Error(err)
	}
}

// ---------- NewServer with nil logger ----------

func TestNewServer_NilLogger(t *testing.T) {
	srv, err := NewServer(DefaultConfig(), nil)
	if err != nil {
		t.Fatalf("NewServer with nil logger: %v", err)
	}
	if srv == nil {
		t.Error("expected non-nil server")
	}
}

// ---------- writeFrame with broken connection ----------

func TestWriteFrame_BrokenConn(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	// Create a client with an already-closed connection
	server, client := net.Pipe()
	client.Close()
	server.Close()

	c := &Client{
		id:   "broken",
		conn: server,
		send: make(chan []byte, 1),
	}

	err := srv.writeFrame(c, opcodeText, []byte("hello"))
	if err == nil {
		t.Error("expected error writing to broken connection")
	}
}

// ---------- readFrame extended lengths ----------

func TestReadFrame_UnmaskedSmallPayload(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	// Build a simple unmasked text frame: FIN=1, opcode=1, mask=0, len=5
	// then payload "hello"
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	go func() {
		frame := []byte{
			0x81, // FIN + opcode text
			0x05, // no mask, length 5
			'h', 'e', 'l', 'l', 'o',
		}
		client.Write(frame)
	}()

	r := newBufioReader(server)
	opcode, payload, err := srv.readFrame(r)
	if err != nil {
		t.Fatalf("readFrame: %v", err)
	}
	if opcode != opcodeText {
		t.Errorf("opcode = %d, want %d", opcode, opcodeText)
	}
	if string(payload) != "hello" {
		t.Errorf("payload = %q, want %q", payload, "hello")
	}
}

func TestReadFrame_MaskedPayload(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	// Build a masked frame
	maskKey := []byte{0x12, 0x34, 0x56, 0x78}
	data := []byte("test")
	masked := make([]byte, len(data))
	for i := range data {
		masked[i] = data[i] ^ maskKey[i%4]
	}

	go func() {
		frame := []byte{
			0x81,        // FIN + opcode text
			0x80 | 0x04, // masked, length 4
		}
		frame = append(frame, maskKey...)
		frame = append(frame, masked...)
		client.Write(frame)
	}()

	r := newBufioReader(server)
	opcode, payload, err := srv.readFrame(r)
	if err != nil {
		t.Fatalf("readFrame: %v", err)
	}
	if opcode != opcodeText {
		t.Errorf("opcode = %d, want %d", opcode, opcodeText)
	}
	if string(payload) != "test" {
		t.Errorf("payload = %q, want %q", payload, "test")
	}
}

func TestReadFrame_Extended16BitLength(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	payload := strings.Repeat("A", 200) // > 125, uses 16-bit length

	go func() {
		frame := []byte{
			0x81,                     // FIN + opcode text
			126,                      // 16-bit extended length follows
			0x00, byte(len(payload)), // 200 in big-endian uint16
		}
		frame = append(frame, []byte(payload)...)
		client.Write(frame)
	}()

	r := newBufioReader(server)
	_, got, err := srv.readFrame(r)
	if err != nil {
		t.Fatalf("readFrame: %v", err)
	}
	if string(got) != payload {
		t.Errorf("payload len = %d, want %d", len(got), len(payload))
	}
}

func TestReadFrame_Extended64BitLength(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxMessageSize = 100000
	srv, _ := NewServer(cfg, discardLogger())

	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	payload := strings.Repeat("B", 70000) // > 65535, uses 64-bit length

	go func() {
		frame := []byte{
			0x81,                         // FIN + opcode text
			127,                          // 64-bit extended length follows
			0, 0, 0, 0, 0, 1, 0x11, 0x70, // 70000 in big-endian uint64
		}
		frame = append(frame, []byte(payload)...)
		client.Write(frame)
	}()

	r := newBufioReader(server)
	_, got, err := srv.readFrame(r)
	if err != nil {
		t.Fatalf("readFrame: %v", err)
	}
	if len(got) != 70000 {
		t.Errorf("payload len = %d, want 70000", len(got))
	}
}

func TestReadFrame_MessageTooLarge(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxMessageSize = 10
	srv, _ := NewServer(cfg, discardLogger())

	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	go func() {
		frame := []byte{
			0x81, // FIN + text
			20,   // length 20 > MaxMessageSize 10
		}
		frame = append(frame, make([]byte, 20)...)
		client.Write(frame)
	}()

	r := newBufioReader(server)
	_, _, err := srv.readFrame(r)
	if err == nil {
		t.Error("expected error for oversized message")
	}
}

func TestReadFrame_EmptyPayload(t *testing.T) {
	cfg := DefaultConfig()
	srv, _ := NewServer(cfg, discardLogger())

	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	go func() {
		frame := []byte{
			0x81, // FIN + text
			0x00, // length 0
		}
		client.Write(frame)
	}()

	r := newBufioReader(server)
	opcode, payload, err := srv.readFrame(r)
	if err != nil {
		t.Fatalf("readFrame: %v", err)
	}
	if opcode != opcodeText {
		t.Errorf("opcode = %d, want %d", opcode, opcodeText)
	}
	if len(payload) != 0 {
		t.Errorf("payload len = %d, want 0", len(payload))
	}
}

// ---------- writeFrame length branches ----------

func TestWriteFrame_LengthForms(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxMessageSize = 100000
	srv, _ := NewServer(cfg, discardLogger())
	for _, n := range []int{0, 1, 125, 126, 200, 65535, 65536, 70000} {
		server, client := net.Pipe()
		c := &Client{id: "test", conn: server}
		want := strings.Repeat("L", n)
		sent := make(chan error, 1)
		go func() { sent <- srv.writeFrame(c, opcodeText, []byte(want)); server.Close() }()
		opcode, got, err := srv.readFrame(newBufioReader(client))
		if err != nil || opcode != opcodeText || string(got) != want {
			t.Errorf("%d bytes: read back %d, opcode %d, %v", n, len(got), opcode, err)
		}
		client.Close()
		if err := <-sent; err != nil {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
}

// newBufioReader wraps io.Reader for readFrame tests.
func newBufioReader(r io.Reader) *bufio.Reader {
	return bufio.NewReader(r)
}

// ---------- IsClientAddr ----------

// IsClientAddr knows a connected client by the TCP peer address the server
// sees, and forgets it on disconnect: the dashboard leaves packets on these
// connections out of the live view (the viewer feedback loop).
func TestIsClientAddr(t *testing.T) {
	srv, hs, cleanup := startTestServer(t, nil)
	defer cleanup()

	conn := dialWS(t, wsURL(hs))
	if !waitForCount(srv, 1) {
		t.Fatal("client did not register")
	}
	peer := conn.LocalAddr().String() // the server's view of the peer
	if !srv.IsClientAddr(peer) {
		t.Fatalf("IsClientAddr(%s) = false for a connected client", peer)
	}
	if srv.IsClientAddr("127.0.0.1:1") {
		t.Error("IsClientAddr true for an address with no client")
	}

	conn.Close()
	for i := 0; i < 100 && srv.IsClientAddr(peer); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.IsClientAddr(peer) {
		t.Error("IsClientAddr still true after the client disconnected")
	}
}

// The frame check reads the limit as unsigned, so a limit below zero would admit
// any length. It takes the default instead.
func TestConfig_Validate_LimitBelowZeroTakesTheDefault(t *testing.T) {
	c := &Config{MaxConnections: 1, MaxMessageSize: -1}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.MaxMessageSize != 65536 {
		t.Errorf("MaxMessageSize = %d, want 65536", c.MaxMessageSize)
	}
}
