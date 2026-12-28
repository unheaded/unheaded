// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"unheaded/pkg/logger"
	"unheaded/services/yaldabaoth"
)

// However serve ends, what runs is reverted before it returns; only a listener
// that failed is an exit code that has the unit started again.
func TestServe_RevertsAndSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		fails bool
		code  int
	}{"the listener fails": {true, 1}, "a stop": {false, 0}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, true)
			var e yaldabaoth.Experiment
			if err := json.Unmarshal([]byte(body("30s")), &e); err != nil {
				t.Fatal(err)
			}
			if _, err := h.s.StartExperiment(t.Context(), &e); err != nil {
				t.Fatal(err)
			}
			for end := time.Now().Add(10 * time.Second); h.inj.count() != 1; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the fault was never put there")
				}
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			ended := make(chan struct{})
			defer close(ended)
			listen := func() error {
				if tc.fails {
					return errors.New("accept: too many open files")
				}
				stop()
				<-ended
				return http.ErrServerClosed
			}
			if code := serve(ctx, &http.Server{ReadHeaderTimeout: time.Second}, h.a, logger.New(io.Discard), listen); code != tc.code {
				t.Errorf("exit %d, want %d", code, tc.code)
			}
			if n := h.inj.count(); n != 0 {
				t.Errorf("%d faults are left in place", n)
			}
		})
	}
}
