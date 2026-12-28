// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package anomaly

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"unheaded/pkg/logger"
)

func flow(port, score int) *FlowScore {
	return &FlowScore{FlowKey: FlowKey{SrcIP: "192.0.2.1", DstIP: "192.0.2.2", SrcPort: uint16(port)}, AnomalyScore: score, ServiceID: "cartridge:1"}
}

func TestRecordFlowScore_TheTableIsBounded(t *testing.T) {
	s := NewService(logger.New(io.Discard), nil)
	s.MaxFlows = 50
	s.RecordFlowScore(flow(1, 99))
	for i := 2; i < 1000; i++ {
		s.RecordFlowScore(flow(i, i%50))
	}
	got := s.GetFlowScores("")
	if len(got) != 50 {
		t.Fatalf("%d flows kept, want 50", len(got))
	}
	found := false
	for _, f := range got {
		found = found || f.AnomalyScore == 99
	}
	if !found {
		t.Error("a flood of ordinary flows pushed out the suspicious one")
	}
	if n := s.flowsEvicted.Load(); n != 949 {
		t.Errorf("%d evictions counted, want 949", n)
	}
}

func TestExpireFlows(t *testing.T) {
	s := NewService(logger.New(io.Discard), nil)
	s.RecordFlowScore(flow(1, 10))
	s.expireFlows(time.Now().Add(DefaultFlowTTL - time.Minute))
	if len(s.GetFlowScores("")) != 1 {
		t.Fatal("a flow went before its time")
	}
	s.expireFlows(time.Now().Add(DefaultFlowTTL + time.Minute))
	if len(s.GetFlowScores("")) != 0 {
		t.Fatal("an old flow stayed")
	}
}

func TestLearnBaselines_ServiceNamesAreBounded(t *testing.T) {
	s := NewService(logger.New(io.Discard), nil)
	for i := range maxServices + 10 {
		f := flow(i+1, 1)
		f.ServiceID = fmt.Sprint("s", i)
		s.RecordFlowScore(f)
	}
	s.learnBaselinesFromFlows()
	if n := s.baselineCount(); n != maxServices {
		t.Fatalf("%d baselines, want %d", n, maxServices)
	}
}

func TestLearnBaseline_SamplesInAnyOrder(t *testing.T) {
	now := time.Now()
	b := learnBaseline("x", []FlowScore{{LastSeen: now}, {LastSeen: now.Add(-10 * time.Second)}, {LastSeen: now.Add(-5 * time.Second)}})
	if b.ConnRatePerSec < 0.29 || b.ConnRatePerSec > 0.31 {
		t.Fatalf("rate %v, want 3 in 10 s", b.ConnRatePerSec)
	}
}

// Two overrides at once: the answer was read from the map outside its lock.
func TestThresholdOverride_Race(t *testing.T) {
	s := NewService(logger.New(io.Discard), nil)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 50 {
				w := httptest.NewRecorder()
				s.handleThresholdOverride(w, httptest.NewRequest(http.MethodPost, fmt.Sprint("/api/v1/anomalies/threshold/s", i), strings.NewReader(`{"threshold":5}`)))
			}
		})
	}
	wg.Wait()
}

func TestStart_FailsWhenThePortIsTaken(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewService(logger.New(io.Discard), nil)
	s.ListenAddr = ln.Addr().String()
	if err := s.Start(ctx); err == nil {
		t.Fatal("started without its API")
	}
}

func TestMetrics_AlertsCountOnAndTheBridgeShows(t *testing.T) {
	s := NewService(logger.New(io.Discard), nil)
	s.MaxFlows = 10
	for i := range 10005 {
		s.RecordFlowScore(flow(i+1, 90))
	}
	page := func() string {
		w := httptest.NewRecorder()
		s.handleMetrics(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return w.Body.String()
	}
	if n := len(s.GetAlerts()); n != 10000 {
		t.Errorf("%d alerts kept, want 10000", n)
	}
	if p := page(); !strings.Contains(p, "\nanomaly_alerts_total 10005\n") || strings.Contains(p, "bridge_up") {
		t.Errorf("alerts or bridge wrong:\n%s", p)
	}
	s.SetBridge(true)
	if p := page(); !strings.Contains(p, "\nanomaly_cartridge_bridge_up 1\n") {
		t.Errorf("no bridge:\n%s", p)
	}
	s.SetBridge(false)
	w := httptest.NewRecorder()
	s.handleHealth(w, nil)
	if p := page(); !strings.Contains(p, "\nanomaly_cartridge_bridge_up 0\n") || !strings.Contains(w.Body.String(), `"cartridge_bridge":"down"`) {
		t.Errorf("a bridge that ended does not show:\n%s\n%s", p, w.Body)
	}
}

func TestRecordFlowScore_ALowScoreTakesNoHigherOnesPlace(t *testing.T) {
	s := NewService(logger.New(io.Discard), nil)
	s.MaxFlows = 10
	for i := range 10 {
		s.RecordFlowScore(flow(i+1, 60))
	}
	for i := range 100 {
		s.RecordFlowScore(flow(i+100, 1))
	}
	for _, f := range s.GetFlowScores("") {
		if f.AnomalyScore != 60 {
			t.Fatalf("score %d is in the table", f.AnomalyScore)
		}
	}
}
