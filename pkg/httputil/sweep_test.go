// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package httputil

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A handler that panics has answered 500, or what it had written before. The
// request is counted and logged like any other: a service whose every request
// panics is not one without requests. The panic is still net/http's to see.
func TestSweep_APanicIsCounted(t *testing.T) {
	m := NewServiceMetrics("t_sweep_panic")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /none", func(http.ResponseWriter, *http.Request) { panic("x") })
	mux.HandleFunc("GET /half", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("half"))
		panic(http.ErrAbortHandler)
	})
	mux.HandleFunc("GET /good", func(http.ResponseWriter, *http.Request) {})
	var said []AccessRecord
	h := m.Instrument(mux, AccessLogFunc(mux, func(a AccessRecord) { said = append(said, a) }, AccessConfig{}))
	want := map[string]int{"/none": 500, "/half": 200, "/good": 200}
	for path, status := range want {
		said = nil
		func() {
			defer func() {
				if v := recover(); (v == nil) != (path == "/good") {
					t.Errorf("%s: recovered %v", path, v)
				}
			}()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		}()
		if len(said) != 1 || said[0].Status != status {
			t.Errorf("%s: logged %+v, want one line with %d", path, said, status)
		}
	}
	lines := scrapeService(t, "t_sweep_panic")
	for _, l := range []string{`path="GET /none",service="t_sweep_panic",status="500"} 1`, `path="GET /half",service="t_sweep_panic",status="200"} 1`} {
		if !strings.Contains(lines, l) {
			t.Errorf("no series %s in\n%s", l, lines)
		}
	}
}

// An informational answer (103, early hints) comes before the answer.
func TestSweep_AnInformationalAnswerIsNotTheAnswer(t *testing.T) {
	rec := &statusRecorder{ResponseWriter: httptest.NewRecorder(), status: http.StatusOK}
	rec.WriteHeader(http.StatusEarlyHints)
	rec.WriteHeader(http.StatusNotFound)
	if rec.status != http.StatusNotFound {
		t.Errorf("status %d, want 404", rec.status)
	}
	rec = &statusRecorder{ResponseWriter: httptest.NewRecorder(), status: http.StatusOK}
	rec.WriteHeader(http.StatusSwitchingProtocols)
	if rec.status != http.StatusSwitchingProtocols {
		t.Errorf("status %d, want 101", rec.status)
	}
}
