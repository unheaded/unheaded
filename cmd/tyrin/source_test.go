// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/collect"
	"unheaded/cmd/tyrin/internal/signed"
	"unheaded/cmd/tyrin/internal/verdict"
	"unheaded/pkg/crypto/mlsig"
	"unheaded/pkg/gungnir"
)

// The fixture checkout uses two modules. The seed built into the binary says
// cut for the first and has no verdict on the second, so which verdict set
// the gate read shows in what it reports.
const (
	seedCut     = "Go_github.com-BurntSushi-toml" // the seed: cut
	seedUnruled = "Go_example.test-unruled"       // the seed: nothing (not in the catalog)
)

func checkout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gomod := "module example.test/fixture\n\ngo 1.26\n\nrequire (\n\tgithub.com/BurntSushi/toml v1.5.0\n\texample.test/unruled v1.0.0\n)\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// stubWell replaces the gate's reader of the Well for one test.
func stubWell(t *testing.T, configured bool, read func(context.Context) (map[string]string, uint64, error)) {
	t.Helper()
	oldR, oldC := wellReader, wellConfigured
	wellReader, wellConfigured = read, func() bool { return configured }
	t.Cleanup(func() { wellReader, wellConfigured = oldR, oldC })
}

func check(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(append([]string{"check"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestSeedHoldsWhatTheFixtureAssumes(t *testing.T) {
	cat, err := verdict.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	st, err := verdict.Open(cat, "")
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := st.Snapshot()
	if snap[seedCut].V != verdict.VerdictCut || cat.Known(seedUnruled) {
		t.Fatalf("the seed changed: %s is %q, %s known=%v", seedCut, snap[seedCut].V, seedUnruled, cat.Known(seedUnruled))
	}
}

// The gate reads the Well when it answers: the Well's verdicts decide, not
// the seed's, and it says so.
func TestCheckReadsTheWell(t *testing.T) {
	dir := checkout(t)
	asked := 0
	stubWell(t, true, func(context.Context) (map[string]string, uint64, error) {
		asked++
		// The Well has moved on from the seed: toml is kept, unruled is cut.
		return map[string]string{seedCut: "keep", seedUnruled: "cut"}, 77, nil
	})
	code, out, errs := check(t, "-root", dir)
	if asked != 1 {
		t.Fatalf("the Well was asked %d times", asked)
	}
	if !strings.Contains(errs, "verdicts from the Well") || !strings.Contains(errs, "seq 77") || strings.Contains(errs, "seed") {
		t.Fatalf("stderr does not name the Well as the source: %q", errs)
	}
	if code != 1 || !strings.Contains(out, seedUnruled) || strings.Contains(out, seedCut) {
		t.Fatalf("code %d, violations %q: want the Well's cut (%s) and not the seed's (%s)", code, out, seedUnruled, seedCut)
	}
	// And a Well that cuts nothing here passes, where the seed would fail.
	stubWell(t, true, func(context.Context) (map[string]string, uint64, error) {
		return map[string]string{seedCut: "keep"}, 78, nil
	})
	if code, out, _ := check(t, "-root", dir); code != 0 || out != "" {
		t.Fatalf("code %d, violations %q: the Well keeps everything used", code, out)
	}
}

// When the Well cannot be read the gate falls back to the seed built into
// the binary, and names the fallback and the reason.
func TestCheckFallsBackToTheSeedAndSaysSo(t *testing.T) {
	dir := checkout(t)
	stubWell(t, true, func(context.Context) (map[string]string, uint64, error) {
		return nil, 0, errors.New("dial tcp 127.0.0.1:5432: connect: connection refused")
	})
	code, out, errs := check(t, "-root", dir)
	if !strings.Contains(errs, "verdicts from the seed built into the binary") || !strings.Contains(errs, "the Well was not read") || !strings.Contains(errs, "connection refused") {
		t.Fatalf("stderr does not name the seed fallback and its reason: %q", errs)
	}
	if strings.Contains(errs, "verdicts from the Well") {
		t.Fatalf("stderr claims the Well: %q", errs)
	}
	if code != 1 || !strings.Contains(out, seedCut) || strings.Contains(out, seedUnruled) {
		t.Fatalf("code %d, violations %q: want the seed's cut (%s)", code, out, seedCut)
	}
	// A Well that is not configured at all (CI) is the seed too, said so,
	// and nothing is dialled.
	stubWell(t, false, func(context.Context) (map[string]string, uint64, error) {
		t.Error("the Well was dialled with no configuration")
		return nil, 0, nil
	})
	code, _, errs = check(t, "-root", dir)
	if code != 1 || !strings.Contains(errs, "verdicts from the seed built into the binary") || !strings.Contains(errs, "TYRIN_WELL_PASSWORD") {
		t.Fatalf("unconfigured: code %d, stderr %q", code, errs)
	}
	// A Well that hangs is cut off at -well-timeout.
	stubWell(t, true, func(ctx context.Context) (map[string]string, uint64, error) {
		<-ctx.Done()
		return nil, 0, ctx.Err()
	})
	start := time.Now()
	code, _, errs = check(t, "-root", dir, "-well-timeout", "50ms")
	if time.Since(start) > 5*time.Second || code != 1 || !strings.Contains(errs, "the Well was not read") {
		t.Fatalf("a hanging Well: %s, code %d, stderr %q", time.Since(start), code, errs)
	}
	for _, bad := range []string{"0", "-1s", "11m"} {
		if code, _, _ := check(t, "-root", dir, "-well-timeout", bad); code != 2 {
			t.Fatalf("-well-timeout %s: code %d, want 2", bad, code)
		}
	}
}

// With -json the violations stay one JSON array on stdout; the source line
// is on stderr.
func TestCheckJSONKeepsItsShape(t *testing.T) {
	dir := checkout(t)
	stubWell(t, true, func(context.Context) (map[string]string, uint64, error) {
		return map[string]string{seedUnruled: "cut"}, 1, nil
	})
	code, out, errs := check(t, "-root", dir, "-json")
	var vs []collect.Violation
	if err := json.Unmarshal([]byte(out), &vs); err != nil {
		t.Fatalf("stdout is not the violations array: %v\n%s", err, out)
	}
	if code != 1 || len(vs) != 1 || vs[0].ID != seedUnruled || !strings.Contains(errs, "verdicts from the Well") {
		t.Fatalf("code %d, %+v, stderr %q", code, vs, errs)
	}
}

func exportKey(t *testing.T) (*gungnir.Signer, string) {
	t.Helper()
	priv, err := mlsig.GenerateKey(mlsig.MLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	s, err := gungnir.NewSignerWithID(priv)
	if err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(t.TempDir(), "tyrin-export.pub")
	if err := os.WriteFile(pub, priv.Public().Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return s, pub
}

func signedExport(t *testing.T, s *gungnir.Signer, verdicts map[string]verdict.Verdict) string {
	t.Helper()
	ex := verdict.Export{Format: verdict.ExportFormat, GeneratedAt: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC), Source: "well", Seq: 91}
	for _, id := range []string{seedCut, seedUnruled} {
		if v, ok := verdicts[id]; ok {
			ex.Verdicts = append(ex.Verdicts, verdict.ExportVerdict{ID: id, V: v, At: ex.GeneratedAt})
		}
	}
	payload, err := ex.JSON()
	if err != nil {
		t.Fatal(err)
	}
	env, err := signed.Sign(s, signed.PurposeVerdicts, payload)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "third-party-verdicts.json")
	if err := os.WriteFile(p, env, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Where the Well cannot be reached (CI), the gate reads the signed export:
// the signature first, then the content. An export that is there and does
// not verify fails the gate; it is never a reason to use the seed.
func TestCheckReadsASignedExport(t *testing.T) {
	dir := checkout(t)
	stubWell(t, true, func(context.Context) (map[string]string, uint64, error) {
		t.Error("the Well was dialled though an export was named")
		return nil, 0, nil
	})
	s, pub := exportKey(t)
	file := signedExport(t, s, map[string]verdict.Verdict{seedCut: verdict.VerdictKeep, seedUnruled: verdict.VerdictCut})
	code, out, errs := check(t, "-root", dir, "-export", file, "-export-key", pub)
	if !strings.Contains(errs, "verdicts from the signed export") || !strings.Contains(errs, "seq 91") || !strings.Contains(errs, "2026-12-22T12:00:00Z") || !strings.Contains(errs, "ml-dsa-87") {
		t.Fatalf("stderr does not name the export, its sequence, time and algorithm: %q", errs)
	}
	if code != 1 || !strings.Contains(out, seedUnruled) || strings.Contains(out, seedCut) {
		t.Fatalf("code %d, violations %q: want the export's verdicts", code, out)
	}

	// One byte changed: the gate fails, reports no violation from any other
	// source and does not mention the seed.
	env, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(env, []byte("unruled"))
	mut := bytes.Clone(env)
	mut[at] ^= 0x01
	bad := filepath.Join(t.TempDir(), "changed.json")
	if err := os.WriteFile(bad, mut, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs = check(t, "-root", dir, "-export", bad, "-export-key", pub)
	if code != 1 || out != "" || strings.Contains(errs, "verdicts from") || !strings.Contains(errs, "export") {
		t.Fatalf("a changed export: code %d, stdout %q, stderr %q", code, out, errs)
	}
	// Signed by another key.
	other, _ := exportKey(t)
	forged := signedExport(t, other, map[string]verdict.Verdict{seedCut: verdict.VerdictKeep})
	if code, out, errs := check(t, "-root", dir, "-export", forged, "-export-key", pub); code != 1 || out != "" || strings.Contains(errs, "verdicts from") {
		t.Fatalf("an export signed by another key: code %d, stdout %q, stderr %q", code, out, errs)
	}
	// Signed, but for another purpose.
	vexEnv, err := signed.Sign(s, signed.PurposeVEX, []byte(`{"bomFormat":"CycloneDX"}`))
	if err != nil {
		t.Fatal(err)
	}
	vexFile := filepath.Join(t.TempDir(), "vex.json")
	_ = os.WriteFile(vexFile, vexEnv, 0o600)
	if code, _, errs := check(t, "-root", dir, "-export", vexFile, "-export-key", pub); code != 1 || strings.Contains(errs, "verdicts from") {
		t.Fatalf("a VEX envelope as the verdict set: code %d, stderr %q", code, errs)
	}
	// Signed by the right key, but not a verdict set this gate can read.
	junk, err := signed.Sign(s, signed.PurposeVerdicts, []byte(`{"format":"tyrin-verdicts/v1","generated_at":"2026-12-22T12:00:00Z","source":"well","seq":1,"catalog_snapshot":"","rubric":"","items":0,"verdicts":[{"id":"x","v":"nuke","at":"2026-12-22T12:00:00Z"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	junkFile := filepath.Join(t.TempDir(), "junk.json")
	_ = os.WriteFile(junkFile, junk, 0o600)
	if code, _, errs := check(t, "-root", dir, "-export", junkFile, "-export-key", pub); code != 1 || strings.Contains(errs, "verdicts from") || !strings.Contains(errs, "nuke") {
		t.Fatalf("a signed export with an unknown verdict: code %d, stderr %q", code, errs)
	}
	// An export with no key to check it against is not trusted.
	t.Setenv("TYRIN_EXPORT_PUBKEY", "")
	if code, out, errs := check(t, "-root", dir, "-export", file, "-export-key", filepath.Join(t.TempDir(), "none.pub")); code != 1 || out != "" || strings.Contains(errs, "verdicts from") {
		t.Fatalf("no public key: code %d, stdout %q, stderr %q", code, out, errs)
	}
	// The key may come from the environment.
	t.Setenv("TYRIN_EXPORT_PUBKEY", pub)
	if code, _, errs := check(t, "-root", dir, "-export", file); code != 1 || !strings.Contains(errs, "verdicts from the signed export") {
		t.Fatalf("key from TYRIN_EXPORT_PUBKEY: code %d, stderr %q", code, errs)
	}

	// No export at the path (not exported yet): the seed, said so.
	code, out, errs = check(t, "-root", dir, "-export", filepath.Join(t.TempDir(), "absent.json"), "-export-key", pub)
	if code != 1 || !strings.Contains(out, seedCut) || !strings.Contains(errs, "verdicts from the seed built into the binary") || !strings.Contains(errs, "no export at") {
		t.Fatalf("no export file: code %d, stdout %q, stderr %q", code, out, errs)
	}
}

// -log still reads a JSONL log, and says so; one that is not there is the seed.
func TestCheckReadsALog(t *testing.T) {
	dir := checkout(t)
	stubWell(t, true, func(context.Context) (map[string]string, uint64, error) {
		t.Error("the Well was dialled though a log was named")
		return nil, 0, nil
	})
	logFile := filepath.Join(t.TempDir(), "verdicts.jsonl")
	line := `{"id":"` + seedCut + `","v":"keep","note":"","by":"t","at":"2026-12-22T12:00:00Z"}` + "\n"
	if err := os.WriteFile(logFile, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := check(t, "-root", dir, "-log", logFile)
	if code != 0 || out != "" || !strings.Contains(errs, "verdicts from the log "+logFile) {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errs)
	}
	code, _, errs = check(t, "-root", dir, "-log", filepath.Join(t.TempDir(), "absent.jsonl"))
	if code != 1 || !strings.Contains(errs, "verdicts from the seed built into the binary") || !strings.Contains(errs, "no log at") {
		t.Fatalf("absent log: code %d, stderr %q", code, errs)
	}
	if code, _, _ := check(t, "-root", dir, "-log", logFile, "-export", logFile); code != 2 {
		t.Fatalf("-log with -export: code %d, want 2", code)
	}
}

func TestVerifyCommand(t *testing.T) {
	s, pub := exportKey(t)
	file := signedExport(t, s, map[string]verdict.Verdict{seedCut: verdict.VerdictKeep})
	var out, errb bytes.Buffer
	if code := run([]string{"verify", "-key", pub, file}, &out, &errb); code != 0 {
		t.Fatalf("verify: code %d, stderr %q", code, errb.String())
	}
	for _, want := range []string{"ok", signed.PurposeVerdicts, "ml-dsa-87", "1 verdicts", "seq 91", "2026-12-22T12:00:00Z"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("verify says %q, want it to hold %q", out.String(), want)
		}
	}
	// -print writes the document itself, exactly.
	out.Reset()
	if code := run([]string{"verify", "-key", pub, "-print", file}, &out, &errb); code != 0 {
		t.Fatalf("verify -print: %d", code)
	}
	if ex, err := verdict.ParseExport(out.Bytes()); err != nil || ex.Seq != 91 {
		t.Fatalf("verify -print wrote %q (%v)", out.String(), err)
	}
	// One byte changed: exit 1, nothing printed as verified.
	env, _ := os.ReadFile(file)
	env[bytes.Index(env, []byte("toml"))] ^= 0x01
	bad := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(bad, env, 0o600)
	out.Reset()
	errb.Reset()
	if code := run([]string{"verify", "-key", pub, "-print", bad}, &out, &errb); code != 1 || out.Len() != 0 || !strings.Contains(errb.String(), "tyrin:") {
		t.Fatalf("a changed file: code %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	for _, args := range [][]string{{"verify", file}, {"verify", "-key", pub}, {"verify", "-key", pub, file, file}} {
		t.Setenv("TYRIN_EXPORT_PUBKEY", "")
		if code := run(args, &out, &errb); code == 0 {
			t.Errorf("%v: code 0", args)
		}
	}
}

// A source that answers with no verdict at all would pass everything. An
// empty Well (migrated, never seeded) is the seed, said so; an empty export
// is an error, as any export that cannot be used.
func TestCheckTakesNoVerdictsForNoAnswer(t *testing.T) {
	dir := checkout(t)
	stubWell(t, true, func(context.Context) (map[string]string, uint64, error) {
		return map[string]string{}, 0, nil
	})
	code, out, errs := check(t, "-root", dir)
	if code != 1 || !strings.Contains(out, seedCut) || !strings.Contains(errs, "the Well holds no verdict yet") || !strings.Contains(errs, "verdicts from the seed") {
		t.Fatalf("an empty Well: code %d, violations %q, stderr %q; want the seed's", code, out, errs)
	}
	s, pub := exportKey(t)
	file := signedExport(t, s, nil)
	if code, out, errs := check(t, "-root", dir, "-export", file, "-export-key", pub); code != 1 || out != "" || !strings.Contains(errs, "holds no verdict") || strings.Contains(errs, "verdicts from") {
		t.Fatalf("an empty export: code %d, violations %q, stderr %q; want an error and no other source", code, out, errs)
	}
}
