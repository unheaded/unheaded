// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package cuirassdriver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func seedTwo(f *fakeCuirass) {
	f.seed(containerSpec{ID: "steel-echo-v1-0", Labels: map[string]string{"svc": "steel-echo", "ver": "v1"}, Proxy: testProxy})
	f.seed(containerSpec{ID: "steel-echo-v2-0", Labels: map[string]string{"svc": "steel-echo", "ver": "v2"}})
}

// Not knowing who could take the stable endpoint is not "nobody could": the
// holder used to be deleted, and the endpoint with it.
func TestDriver_DeleteKeepsTheProxyHolderWhenStateIsUnreadable(t *testing.T) {
	f, _ := newFakeCuirass(t)
	seedTwo(f)
	var blind atomic.Bool
	blind.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/state/actual" && blind.CompareAndSwap(true, false) {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	cb := callbacks(t, newTestDriver(t, srv.URL), "v2")
	if err := cb.OnInstanceDelete(context.Background(), "steel-echo-v1-0"); err == nil {
		t.Error("deleted the proxy holder without knowing who takes over")
	}
	if got := f.proxyHolders(); len(got) != 1 {
		t.Fatalf("proxy holders = %v, want one", got)
	}
}

// A switch whose second half is refused gives the endpoint back.
func TestDriver_FailedProxyMoveGivesItBack(t *testing.T) {
	f, srv := newFakeCuirass(t)
	seedTwo(f)
	f.failPut["steel-echo-v2-0"] = true
	cb := callbacks(t, newTestDriver(t, srv.URL), "v2")
	err := cb.OnInstanceDelete(context.Background(), "steel-echo-v1-0")
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v, want the refused PUT", err)
	}
	if got := f.proxyHolders(); len(got) != 1 || got[0] != "steel-echo-v1-0" {
		t.Fatalf("proxy holders after a failed move = %v, want the old holder", got)
	}
}
