// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"unheaded/pkg/cryptopolicy"
)

// The Grafana board "Crypto" and the front page's tile show the same facts
// (ADR-160, "Views"; ADR-076: one number everywhere). These tests hold the
// provisioned file to its neighbours' conventions, to the tile's
// expressions, to the crypto policy's thresholds and to series that exist.

var repoRoot = filepath.Join("..", "..", "..", "..")

const cryptoBoardFile = "config/grafana/provisioning/dashboards/kingdom/10_crypto.json"

type boardTarget struct {
	Datasource struct{ Type, UID string } `json:"datasource"`
	Expr       string                     `json:"expr"`
	RefID      string                     `json:"refId"`
}

type boardPanel struct {
	ID          int                         `json:"id"`
	Type        string                      `json:"type"`
	Title       string                      `json:"title"`
	Description string                      `json:"description"`
	Datasource  *struct{ Type, UID string } `json:"datasource"`
	GridPos     struct{ H, W, X, Y int }    `json:"gridPos"`
	Targets     []boardTarget               `json:"targets"`
	FieldConfig struct {
		Defaults struct {
			Thresholds struct {
				Steps []struct {
					Color string   `json:"color"`
					Value *float64 `json:"value"`
				} `json:"steps"`
			} `json:"thresholds"`
		} `json:"defaults"`
	} `json:"fieldConfig"`
}

type board struct {
	UID           string       `json:"uid"`
	Title         string       `json:"title"`
	SchemaVersion int          `json:"schemaVersion"`
	Tags          []string     `json:"tags"`
	Panels        []boardPanel `json:"panels"`
}

func readBoard(t *testing.T, rel string) board {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot, rel))
	if err != nil {
		t.Fatal(err)
	}
	var b board
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return b
}

func (b board) exprs() []string {
	var out []string
	for _, p := range b.Panels {
		for _, tg := range p.Targets {
			out = append(out, tg.Expr)
		}
	}
	return out
}

func (b board) panel(t *testing.T, title string) boardPanel {
	t.Helper()
	for _, p := range b.Panels {
		if p.Title == title {
			return p
		}
	}
	t.Fatalf("no panel %q", title)
	return boardPanel{}
}

func steps(p boardPanel) string {
	var out []string
	for _, s := range p.FieldConfig.Defaults.Thresholds.Steps {
		if s.Value == nil {
			out = append(out, s.Color)
			continue
		}
		out = append(out, s.Color+"@"+strconv.FormatFloat(*s.Value, 'f', -1, 64))
	}
	return strings.Join(out, " ")
}

// As its neighbours: the datasource by its fixed uid, a uid of its own in
// the unheaded- scheme, panel ids that are its own, panels inside the grid.
func TestCryptoBoardFollowsTheProvisionedBoards(t *testing.T) {
	b := readBoard(t, cryptoBoardFile)
	if b.UID != "unheaded-crypto" || b.SchemaVersion != 39 || b.Title == "" || !slices.Contains(b.Tags, "unheaded") {
		t.Errorf("uid %q, schema %d, title %q, tags %v", b.UID, b.SchemaVersion, b.Title, b.Tags)
	}
	files, err := filepath.Glob(filepath.Join(repoRoot, filepath.Dir(cryptoBoardFile), "*.json"))
	if err != nil || len(files) < 9 {
		t.Fatalf("%d boards beside it: %v", len(files), err)
	}
	seen := map[string]string{}
	for _, f := range files {
		rel, _ := filepath.Rel(repoRoot, f)
		o := readBoard(t, rel)
		if was, ok := seen[o.UID]; ok {
			t.Errorf("uid %q is in %s and %s", o.UID, was, rel)
		}
		seen[o.UID] = rel
		if !strings.HasPrefix(o.UID, "unheaded-") {
			t.Errorf("%s: uid %q is outside the unheaded- scheme", rel, o.UID)
		}
	}
	ids, queries := map[int]bool{}, 0
	for _, p := range b.Panels {
		if ids[p.ID] || p.ID == 0 {
			t.Errorf("panel id %d (%q) is missing or used twice", p.ID, p.Title)
		}
		ids[p.ID] = true
		if p.GridPos.W < 1 || p.GridPos.X+p.GridPos.W > 24 || p.GridPos.H < 1 {
			t.Errorf("%q is outside the 24-column grid: %+v", p.Title, p.GridPos)
		}
		if p.Type == "row" {
			continue
		}
		if p.Description == "" {
			t.Errorf("%q says nothing about what it shows", p.Title)
		}
		if p.Datasource == nil || p.Datasource.Type != "prometheus" || p.Datasource.UID != "victoriametrics" || len(p.Targets) == 0 {
			t.Errorf("%q: datasource %+v, %d targets", p.Title, p.Datasource, len(p.Targets))
		}
		for _, tg := range p.Targets {
			queries++
			if tg.Datasource.Type != "prometheus" || tg.Datasource.UID != "victoriametrics" || strings.TrimSpace(tg.Expr) == "" || tg.RefID == "" {
				t.Errorf("%q target %q: %+v", p.Title, tg.RefID, tg)
			}
		}
	}
	if queries < 8 {
		t.Errorf("%d queries on the board", queries)
	}
}

// The tile and the board read the same expressions: a number on one is the
// number on the other.
func TestCryptoBoardRunsTheTilesQueries(t *testing.T) {
	exprs := readBoard(t, cryptoBoardFile).exprs()
	for _, q := range []string{qCryptoCertEnds, qCryptoKeyAges, qCryptoDrift, qCryptoDriftChecked, qCryptoSSHClassical, qCryptoTLSClassical, qCryptoTLSAll} {
		if !slices.ContainsFunc(exprs, func(e string) bool { return strings.Contains(e, q) }) {
			t.Errorf("no panel runs the tile's %s", q)
		}
	}
}

// A threshold is written once, in the crypto policy: the board's colours and
// its key limits are the shipped policy's, and the two ages are the ones the
// generated alerts call stale.
func TestCryptoBoardThresholdsAreThePolicys(t *testing.T) {
	p, err := cryptopolicy.Load(filepath.Join(repoRoot, "config", "crypto-policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b := readBoard(t, cryptoBoardFile)
	urgent, warn := int(p.Thresholds.CertExpiringUrgent)*86400, int(p.Thresholds.CertExpiringWarn)*86400
	want := fmt.Sprintf("red orange@%d green@%d", urgent, warn)
	for _, title := range []string{"First certificate to end, per host", "Certificates on disk: time left", "Certificates a service has loaded: time left"} {
		if got := steps(b.panel(t, title)); got != want {
			t.Errorf("%q: thresholds %q, want %q (cert_expiring_urgent, cert_expiring_warn)", title, got, want)
		}
	}

	kinds := make([]string, 0, len(p.Thresholds.KeyMaxAge))
	for kind := range p.Thresholds.KeyMaxAge {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	var parts []string
	for _, kind := range kinds {
		sel := fmt.Sprintf(`kind=%q`, kind)
		if kind == "signing_key" { // "other" is held to it, as KeyOverAge does
			sel = `kind=~"signing_key|other"`
		}
		parts = append(parts, fmt.Sprintf("(time() - min by (host, path_class, kind) (unheaded_crypto_key_oldest_seconds{%s})) / %d", sel, int(p.Thresholds.KeyMaxAge[kind])*86400))
	}
	share := b.panel(t, "Key age as a share of its limit")
	if got, want := share.Targets[0].Expr, strings.Join(parts, "\n  or "); got != want {
		t.Errorf("key share:\n%s\nwant, from thresholds.key_max_age:\n%s", got, want)
	}
	if got := steps(share); got != "green orange@0.8 red@1" {
		t.Errorf("key share thresholds %q: red begins at the limit", got)
	}

	rules, err := os.ReadFile(filepath.Join(repoRoot, "monitoring", "prometheus", "rules", "crypto.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for title, c := range map[string]struct{ steps, rule string }{
		"Since the last comparison":       {"green red@259200", "time() - unheaded_crypto_inventory_checked_seconds > 259200"},
		"Age of each host's crypto facts": {"green red@2700", "time() - unheaded_crypto_facts_last_run_seconds > 2700"},
	} {
		if got := steps(b.panel(t, title)); got != c.steps {
			t.Errorf("%q: thresholds %q, want %q", title, got, c.steps)
		}
		if !strings.Contains(string(rules), c.rule) {
			t.Errorf("the generated alert rules no longer say %q: the board's %q has another idea of stale", c.rule, title)
		}
	}
}

var reMetric = regexp.MustCompile(`\b(?:unheaded|huginn)_[a-z0-9_]+\b`)

// No metric is invented: every series the board and the tile name is one a
// program in this repository writes.
func TestCryptoBoardNamesOnlySeriesThatExist(t *testing.T) {
	want := map[string]bool{}
	for _, e := range append(readBoard(t, cryptoBoardFile).exprs(), qCryptoCertEnds, qCryptoKeyAges, qCryptoDrift, qCryptoDriftChecked, qCryptoSSHClassical, qCryptoTLSClassical, qCryptoTLSAll) {
		for _, m := range reMetric.FindAllString(e, -1) {
			want[m] = true
		}
	}
	if len(want) < 7 {
		t.Fatalf("%d series named: %v", len(want), want)
	}
	for _, dir := range []string{"cmd", "pkg"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if n := d.Name(); n == "testdata" || n == "node_modules" || n == "vendor" || n == "static" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, filepath.Join("cmd", "dashboard-backend")) {
				return nil // the dashboard reads series; it writes none of these
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for m := range want {
				if strings.Contains(string(src), m) {
					delete(want, m)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for m := range want {
		t.Errorf("%s is written by no program under cmd/ or pkg/", m)
	}
}
