// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package outbound

import (
	"context"
	"errors"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// raw answers every connection with text, which need be no HTTP.
func raw(t *testing.T, text string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Read(make([]byte, 4096))
			_, _ = io.WriteString(c, text)
			_ = c.Close()
		}
	}()
	return "http://" + ln.Addr().String()
}

// TestAReasonHoldsNoURLAndNothingThePeerSent: a URL can hold a question or a
// secret in its path, and what is no HTTP can hold anything.
func TestAReasonHoldsNoURLAndNothingThePeerSent(t *testing.T) {
	client := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
	get := func(base string) error {
		resp, err := client.Get(base + "/canary-path?q=canary-question")
		if err == nil {
			_ = resp.Body.Close()
			t.Fatalf("%s answered", base)
		}
		if !strings.Contains(err.Error(), "canary-path") {
			t.Fatalf("the error holds no URL, so this shows nothing: %v", err)
		}
		return err
	}
	tlsServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsServer.Close()
	tlsServer.Config.ErrorLog = stdlog.New(io.Discard, "", 0)
	slow, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	r, _ := http.NewRequestWithContext(slow, http.MethodGet, "http://127.0.0.1:1/canary-path", nil)
	_, late := client.Do(r)
	for name, c := range map[string]struct {
		err  error
		says string
	}{
		"refused":      {get("http://127.0.0.1:1"), "connection refused"},
		"not HTTP":     {get(raw(t, "HTTP/1.1 canary-status\r\n\r\n")), errNoHTTP.Error()},
		"unknown CA":   {get(tlsServer.URL), "unknown authority"},
		"hangs up":     {get(raw(t, "")), "EOF"},
		"out of time":  {late, "deadline exceeded"},
		"no URL error": {errors.New("vor /api/search: HTTP 500"), "vor /api/search: HTTP 500"},
	} {
		got := Reason(c.err)
		if strings.Contains(got.Error(), "canary") || !strings.Contains(got.Error(), c.says) {
			t.Errorf("%s: %q, want %q", name, got, c.says)
		}
	}
	if !errors.Is(Reason(late), context.DeadlineExceeded) {
		t.Error("a reason can no longer be asked what it is")
	}
}

func probes() Probes {
	return Probes{Client: &http.Client{Transport: &http.Transport{}, CheckRedirect: NoRedirect}, Timeout: 300 * time.Millisecond}
}

func TestUpIsAnAnswerInTimeAndNoError(t *testing.T) {
	hold := make(chan struct{})
	elsewhere := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
		case "/empty":
			w.WriteHeader(http.StatusNoContent)
		case "/moved":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case "/elsewhere":
			elsewhere++
		case "/hangs":
			<-hold
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(hold) })
	began := time.Now()
	got := probes().Up(t.Context(), srv.URL+"/ok", srv.URL+"/empty", srv.URL+"/moved", srv.URL+"/hangs", srv.URL+"/hangs", srv.URL+"/hangs", srv.URL+"/bad", "http://127.0.0.1:1/ok")
	if want := []bool{true, true, false, false, false, false, false, false}; !slices.Equal(got, want) {
		t.Errorf("up %v, want %v", got, want)
	}
	if took := time.Since(began); took > 850*time.Millisecond { // three in a row would be 900 ms
		t.Errorf("the probes took %s: they are asked at once", took)
	}
	if elsewhere != 0 {
		t.Error("a redirect was followed")
	}
}

func TestTheLoadedModel(t *testing.T) {
	for body, want := range map[string]string{
		`{"data":[{"id":"Qwen2.5-Coder-14B.gguf"},{"id":"other"}]}`: "Qwen2.5-Coder-14B",
		`{"data":[{"id":"plain"}]}`:                                 "plain",
		`{"data":[]}`:                                               "",
		`{}`:                                                        "",
		`null`:                                                      "",
		`[]`:                                                        "",
		`{"data":[{"id":7}]}`:                                       "",
		`not json`:                                                  "",
		// It goes into a prompt as one line.
		`{"data":[{"id":" a\nQUESTION: \u0000b\u2028c "}]}`:              "a QUESTION: b c",
		`{"data":[{"id":"` + strings.Repeat("é", 300) + `"}]}`:           strings.Repeat("é", maxModelRunes),
		`{"data":[{"id":"x"}],"y":"` + strings.Repeat("y", 1<<20) + `"}`: "",
		// Cut at the cap, this one would still parse.
		`{"data":[{"id":"x"}]}` + strings.Repeat(" ", 1<<20): "",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
				t.Errorf("asked %s %s", r.Method, r.URL)
			}
			_, _ = io.WriteString(w, body)
		}))
		if got := probes().LoadedModel(t.Context(), srv.URL); got != want {
			t.Errorf("%.60s: %q, want %q", body, got, want)
		}
		srv.Close()
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"data":[{"id":"loading"}]}`)
	}))
	defer bad.Close()
	for _, base := range []string{bad.URL, "http://127.0.0.1:1"} {
		if got := probes().LoadedModel(t.Context(), base); got != "" {
			t.Errorf("%s: %q", base, got)
		}
	}
}

func TestWhatAServiceSaysOfItself(t *testing.T) {
	for body, want := range map[string]string{
		`{"status":"ok"}`: `{"status":"ok"}`, "{}": "{}", "": "", "OK": "", "[1]": "", "null": "", "7": "", `{"a":"` + strings.Repeat("x", maxHealthReply) + `"}`: "",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
		if got, up := probes().Health(t.Context(), srv.URL); string(got) != want || !up {
			t.Errorf("%.20q: %q, %v", body, got, up)
		}
		srv.Close()
	}
	sick := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	defer sick.Close()
	for _, target := range []string{sick.URL, "http://127.0.0.1:1"} {
		if got, up := probes().Health(t.Context(), target); got != nil || up {
			t.Errorf("%s: %q, %v", target, got, up)
		}
		if name, up := probes().Model(t.Context(), target); name != "" || up {
			t.Errorf("%s: model %q, %v", target, name, up)
		}
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"data":[]}`) }))
	defer empty.Close()
	if name, up := probes().Model(t.Context(), empty.URL); name != "" || !up {
		t.Errorf("nothing loaded: %q, %v", name, up)
	}
}

// TestAnAnswerIsNotReadPastItsCap counts what a service got to send: refusing
// a long answer after reading all of it would hold all of it.
func TestAnAnswerIsNotReadPastItsCap(t *testing.T) {
	const slack = 8 << 20 // what the sockets between the two may hold
	sent := make(chan int, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk, n := []byte(strings.Repeat(" ", 64<<10)), 0
		for ; n < maxModelsReply+4*slack; n += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				break
			}
		}
		sent <- n
	}))
	defer srv.Close()
	slow := probes()
	slow.Timeout = 20 * time.Second
	for name, ask := range map[string]func(){
		"health": func() { slow.Health(t.Context(), srv.URL) }, "model": func() { slow.Model(t.Context(), srv.URL) }, "up": func() { slow.Up(t.Context(), srv.URL) },
	} {
		ask()
		if n := <-sent; n > maxModelsReply+slack {
			t.Errorf("%s: %d bytes were sent", name, n)
		}
	}
}

func TestAnOriginHoldsNoPathAndNoQuery(t *testing.T) {
	for in, want := range map[string]string{"https://h:1/canary?key=canary": "https://h:1", "http://[::1]:2": "http://[::1]:2", "http://a b": ""} {
		if got := Origin(in); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
}
