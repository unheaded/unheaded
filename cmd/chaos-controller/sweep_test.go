// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/pkg/critalert"
	"unheaded/pkg/database"
	"unheaded/pkg/logger"
	"unheaded/pkg/statefile"
	wotanClient "unheaded/pkg/wotan-client"
	"unheaded/services/yaldabaoth"
	"unheaded/services/yaldabaoth/packet"
)

// ctxBackend is recBackend with tc as the kernel's real one runs it: under
// the caller's context. onTC, when set, runs before each command.
type ctxBackend struct {
	*recBackend
	onTC func()
}

func (b *ctxBackend) TC(ctx context.Context, argv []string) error {
	if b.onTC != nil {
		b.onTC()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.recBackend.TC(ctx, argv)
}

func journalEntries(t *testing.T, dir string) []packetJournalItem {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, packetJournal))
	if err != nil {
		t.Fatal(err)
	}
	var j packetJournalFile
	if err := json.Unmarshal(raw, &j); err != nil {
		t.Fatal(err)
	}
	return j.Entries
}

// Ctrl-C ends the fault, whether it comes while the fault stands or in the
// middle of putting it there: the revert is not under the signal's context.
func TestPacketChaos_ASignalNeverCutsTheRevertShort(t *testing.T) {
	for name, afterTC := range map[string]int{"while it is put in place": 2, "while it stands": 0} {
		ctx, cancel := context.WithCancel(t.Context())
		be := &ctxBackend{recBackend: newRecBackend()}
		n := 0
		be.onTC = func() {
			if n++; n == afterTC {
				cancel()
			}
		}
		if afterTC == 0 {
			go func() {
				for !be.has("attach") && t.Context().Err() == nil {
					time.Sleep(time.Millisecond)
				}
				cancel()
			}()
		}
		dir := t.TempDir()
		var out bytes.Buffer
		code := runPacketChaos(ctx, []string{"--iface", "steel0-h", "--flow-label", "0x5EE1", "--loss", "50", "--duration", "5m",
			"--state-dir", dir, "--abort-file", filepath.Join(dir, "none")}, &out, be, noEnv)
		cancel()
		if code != 0 || be.qdisc["steel0-h"] || len(be.pinned) != 0 || len(journalEntries(t, dir)) != 0 {
			t.Errorf("%s: exit %d, the fault in place: %v, pins %v\n%s", name, code, be.qdisc["steel0-h"], be.pinned, out.String())
		}
	}
}

// With a fault of an earlier run that will not go, no new one is started.
func TestPacketChaos_AFaultThatStaysStopsTheNext(t *testing.T) {
	be, dir := newRecBackend(), t.TempDir()
	pin := packet.DefaultPinRoot + "/0123456789abcdef"
	be.pinned[pin], be.linked[pin] = true, true
	be.fail["detach"] = errors.New("busy")
	it := packetJournalItem{Recipe: yaldabaoth.Recipe{"iface": "steel0-h", "pin_dir": pin, "flow_labels": "0x5ee1", "mode": "marker", "qdisc": ""}}
	if err := statefile.In(dir, packetJournal).Save(packetJournalFile{Version: 1, Entries: []packetJournalItem{it}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := runPacketChaos(t.Context(), []string{"--iface", "steel0-h", "--flow-label", "0x5EE2", "--duration", "10ms",
		"--state-dir", dir, "--abort-file", filepath.Join(dir, "none")}, &out, be, noEnv)
	if code != 1 || be.has("attach") || len(journalEntries(t, dir)) != 1 {
		t.Errorf("exit %d, attached %v: %s", code, be.has("attach"), out.String())
	}
}

// silentBackend says a detach worked, and it did not.
type silentBackend struct{ *recBackend }

func (b silentBackend) Detach(string) error { return nil }

// A revert is believed when the fault is gone, not when it says so.
func TestPacketChaos_ARevertThatOnlySaysSo(t *testing.T) {
	be, dir := silentBackend{newRecBackend()}, t.TempDir()
	pin := packet.DefaultPinRoot + "/0123456789abcdef"
	be.pinned[pin], be.linked[pin] = true, true
	it := packetJournalItem{Recipe: yaldabaoth.Recipe{"iface": "steel0-h", "pin_dir": pin, "flow_labels": "0x5ee1", "mode": "marker", "qdisc": ""}}
	if err := statefile.In(dir, packetJournal).Save(packetJournalFile{Version: 1, Entries: []packetJournalItem{it}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code := runPacketChaos(t.Context(), []string{"--iface", "steel0-h", "--flow-label", "0x5EE2", "--duration", "10ms",
		"--state-dir", dir, "--abort-file", filepath.Join(dir, "none")}, &out, be, noEnv)
	if code != 1 || be.has("attach") || len(journalEntries(t, dir)) != 1 {
		t.Errorf("exit %d, attached %v: %s", code, be.has("attach"), out.String())
	}
}

// Nothing is injected that could not be journaled, and an abort file that
// cannot be looked at is an abort.
func TestPacketChaos_NoJournalNoFault(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"no state directory":       {"--state-dir", ""},
		"a file for a directory":   {"--state-dir", file, "--abort-file", filepath.Join(dir, "none")},
		"an unreadable abort file": {"--state-dir", dir, "--abort-file", filepath.Join(file, "ABORT")},
	} {
		be := newRecBackend()
		var out bytes.Buffer
		code := runPacketChaos(t.Context(), append([]string{"--iface", "steel0-h", "--flow-label", "1", "--duration", "10ms"}, args...), &out, be, noEnv)
		if code == 0 || len(be.ops) != 0 {
			t.Errorf("%s: exit %d, did %v: %s", name, code, be.ops, out.String())
		}
	}
}

func TestPacketParams(t *testing.T) {
	c, err := parsePacketFlags([]string{"--iface", "steel0-h", "--flow-label", "1", "--delay-ms", "20", "--jitter-ms", "5", "--duplicate", "3", "--state-dir", "/x"}, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	if p := c.params(); p["delay_ms"] != 20.0 || p["jitter_ms"] != 5.0 || p["duplicate_percent"] != 3.0 || p["loss_percent"] != nil {
		t.Errorf("%v", p)
	}
}

// memJournal is the store the file's entries are moved to.
type memJournal struct {
	items []packetJournalItem
	err   error
}

func (m *memJournal) mode() string                                            { return "mem" }
func (m *memJournal) load(context.Context) ([]packetJournalItem, error)       { return m.items, nil }
func (m *memJournal) remove(context.Context, packetJournalItem, string) error { return nil }
func (m *memJournal) add(_ context.Context, it packetJournalItem) error {
	m.items = append(m.items, it)
	return m.err
}

// The file is emptied only when the Well has every entry: one that is in
// neither would never be reverted.
func TestMovePacketFile(t *testing.T) {
	items := []packetJournalItem{{Recipe: yaldabaoth.Recipe{"pin_dir": "a"}}, {ID: "kept", Recipe: yaldabaoth.Recipe{"pin_dir": "b"}}}
	for name, tc := range map[string]struct {
		err  error
		ok   bool
		left int
	}{
		"moved":            {nil, true, 0},
		"there already":    {fmt.Errorf("x: %w", database.ErrDuplicate), true, 0},
		"the Well refuses": {errors.New("read-only"), false, 2},
	} {
		dir, to := t.TempDir(), &memJournal{err: tc.err}
		if err := statefile.In(dir, packetJournal).Save(packetJournalFile{Version: 1, Entries: items}); err != nil {
			t.Fatal(err)
		}
		err := movePacketFile(t.Context(), dir, to)
		if (err == nil) != tc.ok || len(journalEntries(t, dir)) != tc.left {
			t.Errorf("%s: %v, %d left in the file", name, err, len(journalEntries(t, dir)))
		}
		if tc.ok && (len(to.items) != 2 || to.items[0].ID == "" || to.items[1].ID != "kept") {
			t.Errorf("%s: %+v", name, to.items)
		}
	}
}

// One entry reverted leaves the others in the file.
func TestFilePacketJournalKeepsTheOthers(t *testing.T) {
	dir := t.TempDir()
	js, _, err := openPacketJournal(t.Context(), dir, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	for _, pin := range []string{"a", "b"} {
		if err := js.add(t.Context(), packetJournalItem{Recipe: yaldabaoth.Recipe{"pin_dir": pin}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := js.remove(t.Context(), packetJournalItem{Recipe: yaldabaoth.Recipe{"pin_dir": "a"}}, "t"); err != nil {
		t.Fatal(err)
	}
	if e := journalEntries(t, dir); len(e) != 1 || e[0].Recipe["pin_dir"] != "b" {
		t.Errorf("%+v", e)
	}
}

// started is what the engine does with an experiment under a configuration.
func started(t *testing.T, c config) (error, *testInjector) {
	t.Helper()
	inj := &testInjector{active: map[string]bool{}}
	withInjector(t, inj)
	s, err := build(c, logger.New(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	var e yaldabaoth.Experiment
	if err := json.Unmarshal([]byte(body("50ms")), &e); err != nil {
		t.Fatal(err)
	}
	got, err := s.StartExperiment(t.Context(), &e)
	if err != nil {
		return err, inj
	}
	if _, err := s.Wait(t.Context(), got.ID); err != nil {
		t.Fatal(err)
	}
	return nil, inj
}

// Every part of the fence that build is given reaches the engine.
func TestBuild_TheFenceIsWired(t *testing.T) {
	firing := critalert.Attach(t.Context(), nil, "t")
	firing.Handle(&wotanClient.Message{Payload: `{"fingerprint":"f","alertname":"WotanDown","severity":"critical","status":"firing","host":"h"}`})
	for name, tc := range map[string]struct {
		mod  func(*config)
		want yaldabaoth.RefusalReason
	}{
		"as it is":         {func(*config) {}, ""},
		"no SLO guard":     {func(c *config) { c.vmURL = "" }, yaldabaoth.RefuseNoGuard},
		"a critical alert": {func(c *config) { c.crit = firing }, yaldabaoth.RefuseCriticalAlert},
		"the abort file":   {func(c *config) { _ = os.WriteFile(c.abortFile, nil, 0o600) }, yaldabaoth.RefuseAbortFile},
	} {
		c := lab(t)
		tc.mod(&c)
		err, _ := started(t, c)
		var r *yaldabaoth.Refusal
		if (err == nil) != (tc.want == "") || (err != nil && (!errors.As(err, &r) || r.Reason != tc.want)) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestRefusalStatus(t *testing.T) {
	for reason, want := range map[yaldabaoth.RefusalReason]int{
		yaldabaoth.RefuseInvalid: 400, yaldabaoth.RefuseAllowlist: 403, yaldabaoth.RefuseLimits: 403, yaldabaoth.RefuseConcurrency: 409,
		yaldabaoth.RefuseAbortFile: 409, yaldabaoth.RefuseCriticalAlert: 409, yaldabaoth.RefuseAborted: 409, yaldabaoth.RefuseNoInjector: 501,
		yaldabaoth.RefuseNoGuard: 503,
	} {
		if got := refusalStatus(&yaldabaoth.Refusal{Reason: reason}); got != want {
			t.Errorf("%s: %d, want %d", reason, got, want)
		}
	}
}

func TestInject_ADurationOutOfRange(t *testing.T) {
	h := newHarness(t, true)
	for _, d := range []string{"-1", "86401", "9223372036854775807"} {
		if rec := h.do(http.MethodPost, "/api/v1/chaos/inject", `{"src_svc":1,"dst_svc":2,"fault_type":"DELAY","duration":`+d+`}`); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", d, rec.Code, rec.Body)
		}
	}
	if b := h.do(http.MethodGet, "/health", "").Body.String(); !strings.Contains(b, `"critical_alerts":{`) {
		t.Errorf("/health: %s", b)
	}
}

// http_error is refused with what to do instead, not for want of an injector.
func TestBuild_HTTPErrorSaysWhatToDo(t *testing.T) {
	s, err := build(lab(t), logger.New(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	var e yaldabaoth.Experiment
	if err := json.Unmarshal([]byte(strings.Replace(body("50ms"), "network_delay", "http_error", 1)), &e); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartExperiment(t.Context(), &e); err == nil || !strings.Contains(err.Error(), "deploy a faulty build") {
		t.Errorf("err = %v", err)
	}
}

// Each WELL_ key reaches its own part of the journal's connection. An sslmode
// that is set and not used would be a connection less checked than asked for.
func TestWellConfig(t *testing.T) {
	if got, want := wellConfig(noEnv), database.OpsWriterConfig(); got.User != want.User || got.SSLMode != want.SSLMode || got.DBName != "" {
		t.Errorf("nothing set: user %q sslmode %q database %q", got.User, got.SSLMode, got.DBName)
	}
	c := wellConfig(func(k string) string { return "v-" + k })
	for key, got := range map[string]string{"WELL_DB": c.DBName, "WELL_HOST": c.Host, "WELL_PORT": c.Port, "WELL_USER": c.User,
		"WELL_PASSWORD": c.Password, "WELL_SSLMODE": c.SSLMode, "WELL_SSLROOTCERT": c.SSLRootCert} {
		if got != "v-"+key {
			t.Errorf("%s reached the connection as %q", key, got)
		}
	}
}
