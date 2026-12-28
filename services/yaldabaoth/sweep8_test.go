// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package yaldabaoth

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/logger"
)

// LXD puts an instance's bandwidth limit on its veth as the root qdisc.
// Replacing it and deleting ours afterwards leaves the instance unlimited.
func TestNetem_SomebodyElsesRootQdiscIsNotReplaced(t *testing.T) {
	for name, tc := range map[string]struct {
		show string
		err  error
		ok   bool
	}{
		"the kernel's default": {show: `[{"kind":"noqueue","handle":"0:","root":true}]`, ok: true},
		"no qdisc at all":      {show: `[]`, ok: true},
		"our own leftover":     {show: `[{"kind":"netem","handle":"c4a0:","root":true}]`, ok: true},
		"an htb limit":         {show: `[{"kind":"htb","handle":"1:","root":true},{"kind":"fq","handle":"8001:","parent":"1:10"}]`},
		"packet chaos":         {show: `[{"kind":"prio","handle":"c4a0:","root":true}]`},
		"cannot be read":       {err: errors.New("exit status 1")},
	} {
		run := &fakeRunner{showJSON: tc.show, showErr: tc.err}
		inj := netemInjector(t, NetemDelay, run, vethResolver{veth: "vethsteel"})
		_, err := inj.Plan(t.Context(), ResolvedTarget{Kind: KindLXD, ID: "x"}, Params{"delay_ms": 10.0})
		if (err == nil) != tc.ok {
			t.Errorf("%s: Plan = %v, want ok=%v", name, err, tc.ok)
		}
	}
}

// The revert starts the unit, so a unit an operator had stopped would run
// after the experiment.
func TestSystemd_AStoppedUnitIsNoTarget(t *testing.T) {
	for _, inj := range []*SystemdInjector{sysdStop(&fakeRunner{}, east), sysdKill(&fakeRunner{}, east)} {
		if _, err := inj.Plan(t.Context(), ResolvedTarget{Kind: KindSystemd, ID: timeguru}, nil); err == nil {
			t.Errorf("%s: planned against a unit that does not run", inj.verb)
		}
	}
}

// A Cuirass that has just started lists nothing: that is no word on the
// instance, and must not close the journal entry of a killed one.
func TestContainer_AnEmptyStateIsNotAGoneTarget(t *testing.T) {
	for _, body := range []string{`{}`, `null`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		cc, err := NewContainerChaosClient(srv.URL, "")
		if err != nil {
			t.Fatal(err)
		}
		inj := NewContainerInjector(cc, "kill", time.Second, nil)
		if gone, err := inj.Reverted(t.Context(), Recipe{"id": "steel-echo-v2-0"}); gone || err == nil {
			t.Errorf("%s: Reverted = %v, %v; want false and an error", body, gone, err)
		}
		srv.Close()
	}
}

// The unit sets the deployment CA; the resolver used it and this client did
// not, so no container could be killed through a Cuirass on https.
func TestContainer_TheClientTrustsTheDeploymentCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"enforce":true,"chaos":true}`))
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UNHEADED_TLS_ENABLED", "true")
	t.Setenv("UNHEADED_TLS_CA_CERT", ca)
	t.Setenv("UNHEADED_TLS_MTLS_ENABLED", "false")
	cc, err := NewContainerChaosClient(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if enforce, chaos, err := cc.Modes(t.Context()); err != nil || !enforce || !chaos {
		t.Errorf("Modes = %v, %v, %v", enforce, chaos, err)
	}
}

// Between two stages no experiment runs, and an abort found nothing to stop:
// the next stage started all the same.
func TestGameDay_AnAbortBetweenStagesEndsIt(t *testing.T) {
	fx := newFixture(t)
	g := scheduler(fx)
	fx.s.OnAbort(g.Cancel)
	later := stageOf("later", *delayExp("steel-echo-v2-0", time.Second))
	later.Delay = time.Hour
	if err := g.Schedule(context.Background(), GameDayScenario{Name: "a", Duration: 2 * time.Hour, Stages: []Stage{later}}); err != nil {
		t.Fatal(err)
	}
	fx.s.Abort(context.Background(), "wotan", "enough")
	waitState(t, g, StateAborted)
	if n := fx.inj.injectedCount(); n != 0 {
		t.Errorf("%d fault(s) after the abort", n)
	}
}

// The trail in memory goes with the process; the log line is what stays, and
// it did not say what was started against what.
func TestAudit_TheLogLineSaysWhatWasDone(t *testing.T) {
	var buf bytes.Buffer
	at := NewAuditTrail(logger.New(&buf), 10)
	at.Record(AuditEntry{Action: "start", RuleSpec: "type=network_delay target=lxd/steel-echo-v2-0"})
	at.Record(AuditEntry{Action: "refuse", RuleSpec: strings.Repeat("x", 1<<20)})
	if !strings.Contains(buf.String(), "target=lxd/steel-echo-v2-0") {
		t.Errorf("the log does not name the target: %.300s", buf.String())
	}
	if buf.Len() > 4<<10 {
		t.Errorf("%d bytes logged for two entries", buf.Len())
	}
}
