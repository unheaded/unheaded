// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis.

package lichtools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// unconfined is a netnsSandbox whose unshare only runs the command, so what
// Exec itself does is tested where no namespace may be made.
func unconfined(t *testing.T) *netnsSandbox {
	t.Helper()
	fake := filepath.Join(t.TempDir(), "unshare")
	script := `#!/bin/sh
while [ "$1" != "--" ]; do shift; done
shift
if [ "$2" = "-c" ] && [ "$4" = "sh" ]; then shift 4; fi
exec "$@"
`
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return &netnsSandbox{unshareBin: fake, prlimitBin: fake, shBin: "/bin/sh"}
}

// gone reports whether pid ends soon; a zombie nobody reaped has ended.
func gone(pid int) bool {
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil || strings.Contains(string(b), ") Z ") {
			return true
		}
	}
	return false
}

func TestExec_TimeoutEndsTheWholeTree(t *testing.T) {
	h := &Handle{Limits: Limits{WallTimeout: 2 * time.Second}}
	res, err := unconfined(t).Exec(t.Context(), h, []string{"sh", "-c", "sleep 300 & echo $!; wait"})
	if err != nil || !res.TimedOut || res.Duration > 20*time.Second {
		t.Fatalf("got %+v, %v, want a timeout after 2 s", res, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(res.Stdout))
	if err != nil {
		t.Fatalf("no pid in %q", res.Stdout)
	}
	if !gone(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Error("a child of the command outlived the timeout")
	}
}

// destroyWhileRunning destroys h under a running command, which must end.
func destroyWhileRunning(t *testing.T, s Sandbox, h *Handle) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = s.Exec(context.Background(), h, []string{"sh", "-c", "sleep 300"})
	}()
	running := func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.proc != nil }
	for deadline := time.Now().Add(20 * time.Second); !running(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the command did not start")
		}
	}
	if err := s.Destroy(h); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the command ran on after Destroy")
	}
	if _, err := s.Exec(context.Background(), h, []string{"true"}); err == nil {
		t.Error("a destroyed handle ran another command")
	}
}

func TestExec_DestroyEndsTheCommand(t *testing.T) {
	destroyWhileRunning(t, unconfined(t), &Handle{Limits: Limits{WallTimeout: time.Minute}})
}

func TestExec_OutputIsBounded(t *testing.T) {
	res, err := unconfined(t).Exec(t.Context(), &Handle{}, []string{"sh", "-c", "head -c 300000 /dev/zero"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stdout) != maxExecOutputBytes || !res.Truncated {
		t.Errorf("%d bytes kept, truncated=%v", len(res.Stdout), res.Truncated)
	}
}

// The bootstrap's own exit code means the command never ran.
func TestExec_NoConfinementIsAnError(t *testing.T) {
	if res, err := unconfined(t).Exec(t.Context(), &Handle{}, []string{"sh", "-c", "exit " + roRootFailExit}); err == nil {
		t.Errorf("got %+v and no error", res)
	}
}

// watchedSandbox records what run_harness asks of it.
type watchedSandbox struct {
	fakeSandbox
	lim    Limits
	argv   []string
	onExec func(*Handle)
}

func (w *watchedSandbox) Spawn(_ context.Context, _ Target, lim Limits) (*Handle, error) {
	w.lim = lim
	return &Handle{ID: "h"}, nil
}

func (w *watchedSandbox) Exec(_ context.Context, h *Handle, argv []string) (ExecResult, error) {
	w.argv = argv
	if w.onExec != nil {
		w.onExec(h)
	}
	return ExecResult{}, nil
}

func TestRunHarness_HoldsTheServersLimits(t *testing.T) {
	sb := &watchedSandbox{}
	sem := NewSemaphore(1)
	ks := NewKillSwitch("", time.Millisecond, sb, nil)
	p := testProvider(t).WithConfinement(sb, sem, ks)
	p.cfg.MaxDailyFuzzSeconds = p.cfg.MaxFuzzSeconds + p.cfg.MinFuzzSeconds - 1
	runs := 0
	sb.onExec = func(h *Handle) {
		runs++
		if ks.handles[h.ID] != h || sem.Live() != 1 {
			t.Error("a run the kill switch or the sandbox limit does not know of")
		}
	}
	call := func(in string) string {
		res, err := p.Call(t.Context(), ToolRunHarness, json.RawMessage(in))
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			return res.Text
		}
		return ""
	}
	if msg := call(`{"harness_id":"001","duration_seconds":999999}`); msg != "" {
		t.Fatal(msg)
	}
	if want := strconv.Itoa(p.cfg.MaxFuzzSeconds) + "s"; !slices.Contains(sb.argv, want) {
		t.Errorf("ran %q, want the longest run, %s", sb.argv, want)
	}
	if want := time.Duration(p.cfg.MaxFuzzSeconds+harnessOverheadSeconds) * time.Second; sb.lim.WallTimeout != want {
		t.Errorf("wall timeout %v, want %v", sb.lim.WallTimeout, want)
	}
	if sb.destroyed != 1 || len(ks.handles) != 0 || sem.Live() != 0 {
		t.Errorf("after the run: destroyed %d times, %d handles, %d slots held", sb.destroyed, len(ks.handles), sem.Live())
	}
	if msg := call(`{"harness_id":"001"}`); !strings.Contains(msg, "budget") || runs != 1 {
		t.Errorf("past the daily seconds: %q after %d runs", msg, runs)
	}
}

func TestTriage_NeedsASandboxAndNoHalt(t *testing.T) {
	in := json.RawMessage(`{"results_dir":"run1"}`)
	p, _ := richProvider(t)
	if res, _ := p.Call(t.Context(), ToolTriage, in); !res.IsError || !strings.Contains(res.Text, "fail-closed") {
		t.Errorf("no sandbox: %+v", res)
	}
	sb := &watchedSandbox{}
	ks := NewKillSwitch("", time.Millisecond, sb, nil)
	ks.Trip("test")
	if res, _ := p.WithConfinement(sb, nil, ks).Call(t.Context(), ToolTriage, in); !res.IsError || sb.argv != nil {
		t.Errorf("halted: %+v, ran %q", res, sb.argv)
	}
}

func TestKillSwitch_WatchTripsOnTheHaltFile(t *testing.T) {
	halt := filepath.Join(t.TempDir(), "halt")
	ks := NewKillSwitch(halt, time.Millisecond, &fakeSandbox{}, nil)
	ks.poll = time.Millisecond
	done := make(chan struct{})
	go func() { ks.Watch(t.Context()); close(done) }()
	if err := os.WriteFile(halt, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the halt file was not seen")
	}
	if !ks.Tripped() {
		t.Error("not tripped")
	}
}

// fakeSandbox kills nothing, so only the trip's own SIGTERM ends the command.
func TestKillSwitch_AsksBeforeItKills(t *testing.T) {
	cmd := startSleep(t)
	ks := NewKillSwitch("", time.Millisecond, &fakeSandbox{}, nil)
	ks.Register(&Handle{ID: "a", proc: cmd.Process})
	ks.Trip("test")
	stop := time.AfterFunc(20*time.Second, func() { _ = cmd.Process.Kill() })
	defer stop.Stop()
	_ = cmd.Wait()
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGTERM {
		t.Errorf("ended with %v, want SIGTERM", cmd.ProcessState)
	}
}

func TestLoadConfig_Refuses(t *testing.T) {
	for name, c := range map[string]struct {
		yaml string
		want error // nil: any
	}{
		"a credential":        {"token: x\n", ErrSecretInConfig},
		"a key it lacks":      {"max_live_sandbox: 1\n", nil},
		"min longer than max": {"min_fuzz_seconds: 9\nmax_fuzz_seconds: 8\n", nil},
	} {
		f := filepath.Join(t.TempDir(), "lich.yaml")
		if err := os.WriteFile(f, []byte(c.yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(f, t.TempDir()); err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestSeedGen_BatchIsBounded(t *testing.T) {
	srv, _ := fakeLlama(t, twentyHex(1))
	res, err := providerWithLocal(t, srv.URL, 0).GenerateSeeds(t.Context(), SeedSpec{Campaign: "c", Count: MaxSeedBatch + 1})
	if err != nil || res.Requested != MaxSeedBatch {
		t.Errorf("requested %d, %v", res.Requested, err)
	}
}

// Two callers can both find an approval before either has used it.
func TestPending_OneApprovalOneUse(t *testing.T) {
	s := newTestStore(t)
	for range 50 {
		tk, err := s.Park(ToolFileFinding, "x", json.RawMessage(`{"summary":"x"}`), confirmRoot)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.MarkUsed(tk.ID); err == nil {
			t.Fatal("a ticket nobody approved was used")
		}
		if _, err := s.Approve(tk.ID); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Go(func() { errs[i] = s.MarkUsed(tk.ID) })
		}
		wg.Wait()
		used := 0
		for _, err := range errs {
			if err == nil {
				used++
			}
		}
		if used != 1 {
			t.Fatalf("one approval was used %d times", used)
		}
		if got, err := s.Get(tk.ID); err != nil || got.Status != StatusUsed {
			t.Fatalf("after use: %+v, %v", got, err)
		}
		// A caller that saw the approval and comes after the others.
		if err := s.take(tk.ID); err == nil {
			t.Fatal("a used approval was used again")
		}
	}
}

// A driver sends what the schema names: a field that only the decoder knows
// is one no driver ever fills in.
func TestSchemasNameEveryField(t *testing.T) {
	for name, c := range map[string]struct {
		schema json.RawMessage
		in     any
	}{
		ToolShowCampaign: {schemaShowCampaign, showCampaignInput{}},
		ToolRunHarness:   {schemaRunHarness, runHarnessInput{}},
		ToolReadCrash:    {schemaReadCrash, readCrashInput{}},
		ToolTriage:       {schemaTriage, triageInput{}},
		ToolFileFinding:  {schemaFileFinding, fileFindingInput{}},
		ToolLocalLLM:     {schemaLocalLLM, localLLMInput{}},
	} {
		var s struct {
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(c.schema, &s); err != nil {
			t.Fatal(err)
		}
		typ := reflect.TypeOf(c.in)
		if typ.NumField() != len(s.Properties) {
			t.Errorf("%s: %d fields, %d in the schema", name, typ.NumField(), len(s.Properties))
		}
		for i := range typ.NumField() {
			if f := typ.Field(i).Tag.Get("json"); s.Properties[f] == nil {
				t.Errorf("%s: the schema lacks %s", name, f)
			}
		}
	}
}
