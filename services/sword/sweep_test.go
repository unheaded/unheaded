// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package sword

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// A release whose own health path is wrong must not take the previous version
// down with it: the rollback brings v1 back with v1's health check, not with
// the one that just failed. With recreate the old instances are gone by then,
// so a rollback that cannot get healthy is an outage.
func TestSword_RollbackUsesTheSpecOfTheVersionItGoesBackTo(t *testing.T) {
	fx := newFixtureWithin(t, failFast)
	fx.f.Mu.Lock()
	fx.f.WrongPath = "/nope"
	fx.f.Mu.Unlock()
	fx.deploy(t, "v1", "recreate")

	body := strings.Replace(reqBody("v2", "recreate"), `"path":"/health"`, `"path":"/nope"`, 1)
	rec := fx.do(t, http.MethodPost, "/api/v1/deployments", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body.String())
	}
	d := fx.wait(t, fx.s.List()[1].ID)
	if d.Status != StatusRolledBack || d.RolledBackTo != "v1" {
		t.Fatalf("after a v2 with a wrong health path: %s: %s", d.Status, d.Message)
	}
	assertOnly(t, fx.f, "v1", 3)
	fx.f.Mu.Lock()
	defer fx.f.Mu.Unlock()
	for id, s := range fx.f.Desired {
		if s.Health == nil || s.Health.Path != "/health" {
			t.Errorf("%s came back with health %+v, want v1's", id, s.Health)
		}
	}
}

// 0 (or a missing error_rate_threshold) used to switch the check off, so a
// canary failing every request was promoted.
func TestSword_CanaryWithoutAnErrorThresholdStillHasOne(t *testing.T) {
	sp := StrategySpec{Type: "canary", Steps: []StepSpec{{Weight: 50, Analysis: true}, {Weight: 100}},
		Analysis: &AnalysisSpec{MinSampleSize: 10, Interval: Duration(time.Second)}}
	c, err := sp.config(true)
	if err != nil {
		t.Fatal(err)
	}
	if c.Analysis.ErrorRateThreshold != 0.01 {
		t.Fatalf("error rate threshold = %v, want the default 0.01", c.Analysis.ErrorRateThreshold)
	}
}

// What the strategy or Cuirass would refuse later is refused at the request:
// later means after a recreate deleted the old instances, or as a "failed"
// deployment that rolls the service back.
func TestSword_BadRequestsAreRefusedBeforeAnythingRuns(t *testing.T) {
	fx := newFixture(t)
	good := reqBody("v1", "canary")
	for name, body := range map[string]string{
		"error rate over 1": strings.Replace(good, `"error_rate_threshold":0.01`, `"error_rate_threshold":1.5`, 1),
		"negative rate":     strings.Replace(good, `"error_rate_threshold":0.01`, `"error_rate_threshold":-1`, 1),
		"health port":       strings.Replace(good, `"port":8080`, `"port":0`, 1),
		"health path":       strings.Replace(good, `"path":"/health"`, `"path":"health"`, 1),
		"proxy not tcp":     strings.Replace(good, `"listen":"tcp:`, `"listen":"udp:`, 1),
	} {
		if rec := fx.do(t, http.MethodPost, "/api/v1/deployments", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if n := len(fx.s.List()); n != 0 {
		t.Errorf("%d refused requests are in the history", n)
	}
}

// Stopping Sword in the middle of a deployment begins no rollback: it would
// be cut off with the process. The record says so.
func TestSword_StoppingBeginsNoRollback(t *testing.T) {
	fx := newFixture(t)
	fx.deploy(t, "v1", "recreate")
	fx.f.Mu.Lock()
	fx.f.NeverHealthy["steel-echo-v2"] = true
	fx.f.Mu.Unlock()
	rec := fx.do(t, http.MethodPost, "/api/v1/deployments", reqBody("v2", "rolling"))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body.String())
	}
	fx.s.Close()
	d := fx.s.List()[1]
	if d.Status != StatusFailed || !strings.Contains(d.Message, "nothing was rolled back") {
		t.Fatalf("after a stop mid-deployment: %s: %s", d.Status, d.Message)
	}
	for _, topic := range fx.pub.topics() {
		if topic == TopicRolledBack {
			t.Error("a rollback was reported")
		}
	}
}
