// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/advisory"
	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/gungnir"
)

// check says what it did not read, and does not pass on it.
func TestCheckDoesNotPassOnWhatItDidNotRead(t *testing.T) {
	log := filepath.Join(t.TempDir(), "none.jsonl")
	empty := t.TempDir()
	if code, _, errs := check(t, "-root", empty, "-log", log); code != 1 || !strings.Contains(errs, "nothing was checked") {
		t.Errorf("no manifest: exit %d, stderr %q", code, errs)
	}
	big := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":           "module m\n",
		"requirements.txt": strings.Repeat("# filler\n", 600_000),
	} {
		if err := os.WriteFile(filepath.Join(big, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, errs := check(t, "-root", big, "-log", log); code != 1 || !strings.Contains(errs, "requirements.txt") {
		t.Errorf("manifest too large: exit %d, stderr %q", code, errs)
	}
	if err := os.WriteFile(filepath.Join(big, "requirements.txt"), []byte("# nothing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := check(t, "-root", big, "-log", log); code != 0 {
		t.Errorf("all read: exit %d, stderr %q", code, errs)
	}
	// One line that was not read is a dependency nobody judged.
	for body, at := range map[string]string{"good==1\n./x.whl\n": `"requirements.txt":2:`, strings.Repeat("a", 9000) + "\n": `"requirements.txt":1:`} {
		if err := os.WriteFile(filepath.Join(big, "requirements.txt"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, errs := check(t, "-root", big, "-log", log); code != 1 || !strings.Contains(errs, at) || !strings.Contains(errs, "1 places not read") {
			t.Errorf("a line not read: exit %d, stderr %q", code, errs)
		}
	}
}

// stalled is a client that takes nothing until released.
type stalled struct {
	*httptest.ResponseRecorder
	in, release chan struct{}
}

func (s *stalled) Write(b []byte) (int, error) {
	close(s.in)
	<-s.release
	return s.ResponseRecorder.Write(b)
}

func TestReportHandlers_SlowClientHoldsNobodyUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "advisories.json")
	if err := advisory.Write(path, advisoryReport()); err != nil {
		t.Fatal(err)
	}
	priv, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	sg, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		t.Fatal(err)
	}
	v := newVEXServer(path, sg)
	for name, h := range map[string]http.Handler{
		"advisories": advisoriesHandler(path), "vex": http.HandlerFunc(v.plain), "vex.signed": http.HandlerFunc(v.signed),
	} {
		slow := &stalled{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
		slowDone, done := make(chan struct{}), make(chan int, 1)
		go func() {
			defer close(slowDone)
			h.ServeHTTP(slow, httptest.NewRequest(http.MethodGet, "/", nil))
		}()
		<-slow.in
		go func() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
			done <- w.Code
		}()
		select {
		case code := <-done:
			if code != http.StatusOK {
				t.Errorf("%s: %d", name, code)
			}
		case <-time.After(20 * time.Second):
			t.Errorf("%s: held up by a client that does not read", name)
		}
		close(slow.release)
		<-slowDone
	}
}
