// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package vex

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"unheaded/cmd/tyrin/internal/advisory"
	"unheaded/pkg/threatfeed/match"
	"unheaded/pkg/threatfeed/osv"
)

func report() advisory.Report {
	f := func(item, id, eco, pkg, ver, fixed, src string, kev bool, aliases ...string) advisory.Finding {
		return advisory.Finding{Item: item, Finding: match.Finding{KEV: kev, ID: id, Aliases: aliases, Ecosystem: eco, Package: pkg,
			Version: ver, FixedIn: fixed, Source: src, Summary: "summary of " + id}}
	}
	return advisory.Report{
		ScannedAt:  time.Date(2026, 12, 22, 7, 15, 3, 0, time.UTC),
		Commit:     strings.Repeat("ab", 20),
		OSV:        map[string]time.Time{osv.EcoGo: time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)},
		Components: 300,
		Findings: []advisory.Finding{
			f("Go_github.com-gorilla-websocket", "GO-2026-6278", osv.EcoGo, "github.com/gorilla/websocket", "1.5.3", "1.5.1", "go.mod", true, "CVE-2026-11111", "GHSA-aaaa-bbbb-cccc"),
			f("", "GO-2026-6278", osv.EcoGo, "github.com/gorilla/websocket", "1.4.2+incompatible", "", "tools/x/go.mod", true, "CVE-2026-11111", "GHSA-aaaa-bbbb-cccc"),
			f("Rust_tokio", "RUSTSEC-2026-0001", osv.EcoCrates, "tokio", "1.40.0", "1.41.1", "crates/zhend/Cargo.lock", false),
			f("Python_Flask_Login_raft-requirements.txt", "PYSEC-2026-7", osv.EcoPyPI, "Flask_Login", "0.6.3", "", "raft/requirements.txt", false, "CVE-2026-22222"),
		},
	}
}

func doc(t *testing.T, r advisory.Report) (Document, []byte) {
	t.Helper()
	d, err := Build(r, "tyrin-test")
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.JSON()
	if err != nil {
		t.Fatal(err)
	}
	return d, b
}

// The document carries the fields CycloneDX 1.6 requires of a VEX, by the
// names the schema gives them, and Validate accepts it.
func TestVEXHasTheProfilesRequiredFields(t *testing.T) {
	_, b := doc(t, report())
	if err := Validate(b); err != nil {
		t.Fatalf("the document does not validate: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["bomFormat"] != "CycloneDX" || m["specVersion"] != "1.6" || m["version"] != float64(1) {
		t.Fatalf("bomFormat %v, specVersion %v, version %v", m["bomFormat"], m["specVersion"], m["version"])
	}
	if sn, _ := m["serialNumber"].(string); !serialRe.MatchString(sn) {
		t.Fatalf("serialNumber %q", m["serialNumber"])
	}
	meta := m["metadata"].(map[string]any)
	if meta["timestamp"] != "2026-12-22T07:15:03Z" {
		t.Fatalf("metadata.timestamp = %v, want the scan's time", meta["timestamp"])
	}
	if c := meta["component"].(map[string]any); c["type"] != "application" || c["name"] != "unheaded" || c["version"] != strings.Repeat("ab", 20) {
		t.Fatalf("metadata.component = %v", c)
	}
	comps := m["components"].([]any)
	if len(comps) != 4 {
		t.Fatalf("%d components, want 4 (two versions of one module are two)", len(comps))
	}
	refs := map[string]bool{}
	for _, c := range comps {
		c := c.(map[string]any)
		for _, k := range []string{"type", "name", "version", "bom-ref", "purl"} {
			if s, _ := c[k].(string); s == "" {
				t.Fatalf("component %v has no %s", c, k)
			}
		}
		refs[c["bom-ref"].(string)] = true
	}
	vulns := m["vulnerabilities"].([]any)
	if len(vulns) != 3 {
		t.Fatalf("%d vulnerabilities, want 3 (one id on two components is one entry)", len(vulns))
	}
	for _, v := range vulns {
		v := v.(map[string]any)
		if v["id"] == "" || v["source"].(map[string]any)["name"] != "OSV" || !strings.HasPrefix(v["source"].(map[string]any)["url"].(string), "https://osv.dev/vulnerability/") {
			t.Fatalf("vulnerability id/source: %v", v)
		}
		if st := v["analysis"].(map[string]any)["state"]; st != "in_triage" {
			t.Fatalf("%v: analysis.state %v: nobody has assessed it, so it is in triage", v["id"], st)
		}
		aff := v["affects"].([]any)
		if len(aff) == 0 {
			t.Fatalf("%v affects nothing", v["id"])
		}
		for _, a := range aff {
			a := a.(map[string]any)
			if !refs[a["ref"].(string)] {
				t.Fatalf("%v affects %v, which is no component of the document", v["id"], a["ref"])
			}
			vs := a["versions"].([]any)[0].(map[string]any)
			if vs["status"] != "affected" || vs["version"] == "" {
				t.Fatalf("%v: affects.versions = %v", v["id"], vs)
			}
		}
	}
}

func TestVEXContent(t *testing.T) {
	d, _ := doc(t, report())
	byID := map[string]Vulnerability{}
	for _, v := range d.Vulnerabilities {
		byID[v.ID] = v
	}
	g := byID["GO-2026-6278"]
	if len(g.Affects) != 2 {
		t.Fatalf("GO-2026-6278 affects %d components, want both pinned versions", len(g.Affects))
	}
	if len(g.References) != 2 || g.References[0].ID != "CVE-2026-11111" || g.References[0].Source.Name != "NVD" ||
		g.References[1].ID != "GHSA-aaaa-bbbb-cccc" || g.References[1].Source.Name != "GitHub Advisories" {
		t.Fatalf("references = %+v", g.References)
	}
	prop := func(ps []Property, name string) string {
		for _, p := range ps {
			if p.Name == name {
				return p.Value
			}
		}
		return ""
	}
	if prop(g.Properties, "unheaded:kev") != "true" || prop(byID["RUSTSEC-2026-0001"].Properties, "unheaded:kev") != "false" {
		t.Fatalf("kev: %+v / %+v", g.Properties, byID["RUSTSEC-2026-0001"].Properties)
	}
	// The first fixed version is said per component; none is said plainly.
	if !strings.Contains(g.Recommendation, "github.com/gorilla/websocket v1.5.3: first fixed in v1.5.1") ||
		!strings.Contains(g.Recommendation, "v1.4.2+incompatible: no fix released") {
		t.Fatalf("recommendation = %q", g.Recommendation)
	}
	if byID["PYSEC-2026-7"].Recommendation != "flask-login 0.6.3: no fix released" {
		t.Fatalf("recommendation = %q", byID["PYSEC-2026-7"].Recommendation)
	}
	if !strings.Contains(g.Analysis.Detail, "version range") || g.Description != "summary of GO-2026-6278" {
		t.Fatalf("analysis %q, description %q", g.Analysis.Detail, g.Description)
	}
	comp := map[string]Component{}
	for _, c := range d.Components {
		comp[c.Name+"@"+c.Version] = c
	}
	// Tyrin's catalog item is on the component; a dependency the catalog
	// does not list has none.
	if c := comp["tokio@1.40.0"]; prop(c.Properties, "unheaded:tyrin-item") != "Rust_tokio" || prop(c.Properties, "unheaded:source") != "crates/zhend/Cargo.lock" {
		t.Fatalf("tokio = %+v", c)
	}
	if c := comp["github.com/gorilla/websocket@v1.4.2+incompatible"]; prop(c.Properties, "unheaded:tyrin-item") != "" || c.Purl != "pkg:golang/github.com/gorilla/websocket@v1.4.2%2Bincompatible" {
		t.Fatalf("uncatalogued component = %+v", c)
	}
	for name, purl := range map[string]string{
		"github.com/gorilla/websocket@v1.5.3": "pkg:golang/github.com/gorilla/websocket@v1.5.3",
		"tokio@1.40.0":                        "pkg:cargo/tokio@1.40.0",
		"flask-login@0.6.3":                   "pkg:pypi/flask-login@0.6.3", // PyPI's own normal form (PEP 503)
	} {
		if c, ok := comp[name]; !ok || c.Purl != purl || c.BOMRef != purl || c.Type != "library" {
			t.Fatalf("%s: %+v, want purl %s", name, c, purl)
		}
	}
}

// The same report gives the same bytes, so the document can be signed once
// and compared; another report gives another serial number.
func TestVEXIsDeterministic(t *testing.T) {
	_, a := doc(t, report())
	r := report()
	// The order of the findings does not matter.
	r.Findings[0], r.Findings[3] = r.Findings[3], r.Findings[0]
	_, b := doc(t, r)
	if !bytes.Equal(a, b) {
		t.Fatal("the same findings in another order give another document")
	}
	r.Findings = r.Findings[:2]
	d2, _ := doc(t, r)
	d1, _ := doc(t, report())
	if d1.SerialNumber == d2.SerialNumber {
		t.Fatal("two different reports share a serial number")
	}
}

func TestVEXEmptyAndBounds(t *testing.T) {
	r := report()
	r.Findings = nil
	d, b := doc(t, r)
	if err := Validate(b); err != nil {
		t.Fatalf("a report with no findings: %v", err)
	}
	if !bytes.Contains(b, []byte(`"vulnerabilities":[]`)) || !bytes.Contains(b, []byte(`"components":[]`)) || len(d.Vulnerabilities) != 0 {
		t.Fatalf("empty report: %s", b)
	}
	r = report()
	r.ScannedAt = time.Time{}
	if _, err := Build(r, "t"); err == nil {
		t.Fatal("a report with no scan time makes a document")
	}
	r = report()
	for i := 0; i <= MaxVulnerabilities; i++ {
		r.Findings = append(r.Findings, advisory.Finding{Finding: match.Finding{ID: "GO-X-" + strconv.Itoa(i), Ecosystem: osv.EcoGo, Package: "example.test/m", Version: "1.0.0"}})
	}
	if _, err := Build(r, "t"); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("over the bound: %v", err)
	}
	// A finding with no id, package or version, or of an ecosystem the
	// inventory does not read, is an error, not a silent gap.
	for _, bad := range []match.Finding{
		{ID: "", Ecosystem: osv.EcoGo, Package: "m", Version: "1"},
		{ID: "X-1", Ecosystem: osv.EcoGo, Package: "", Version: "1"},
		{ID: "X-1", Ecosystem: osv.EcoGo, Package: "m", Version: ""},
		{ID: "X-1", Ecosystem: "npm", Package: "m", Version: "1"},
	} {
		r := report()
		r.Findings = []advisory.Finding{{Finding: bad}}
		if _, err := Build(r, "t"); err == nil {
			t.Errorf("%+v: built", bad)
		}
	}
}

// Validate refuses a document that lacks a field the profile requires or
// breaks one of its rules.
func TestValidateRefuses(t *testing.T) {
	_, good := doc(t, report())
	edit := func(f func(m map[string]any)) []byte {
		var m map[string]any
		if err := json.Unmarshal(good, &m); err != nil {
			t.Fatal(err)
		}
		f(m)
		out, _ := json.Marshal(m)
		return out
	}
	vuln := func(m map[string]any) map[string]any { return m["vulnerabilities"].([]any)[0].(map[string]any) }
	comp := func(m map[string]any) map[string]any { return m["components"].([]any)[0].(map[string]any) }
	for name, bad := range map[string][]byte{
		"not json":                             []byte("vex"),
		"no bomFormat":                         edit(func(m map[string]any) { delete(m, "bomFormat") }),
		"another bomFormat":                    edit(func(m map[string]any) { m["bomFormat"] = "SPDX" }),
		"no specVersion":                       edit(func(m map[string]any) { delete(m, "specVersion") }),
		"another specVersion":                  edit(func(m map[string]any) { m["specVersion"] = "1.4" }),
		"version 0":                            edit(func(m map[string]any) { m["version"] = 0 }),
		"bad serialNumber":                     edit(func(m map[string]any) { m["serialNumber"] = "urn:uuid:nope" }),
		"no metadata":                          edit(func(m map[string]any) { delete(m, "metadata") }),
		"bad timestamp":                        edit(func(m map[string]any) { m["metadata"].(map[string]any)["timestamp"] = "yesterday" }),
		"component without type":               edit(func(m map[string]any) { delete(comp(m), "type") }),
		"component without name":               edit(func(m map[string]any) { delete(comp(m), "name") }),
		"component of a type the schema lacks": edit(func(m map[string]any) { comp(m)["type"] = "package" }),
		"two components, one ref": edit(func(m map[string]any) {
			// A second component under a ref that is taken: every
			// affects entry still finds one, so only this rule objects.
			cs := m["components"].([]any)
			m["components"] = append(cs, map[string]any{"type": "library", "name": "other", "bom-ref": cs[0].(map[string]any)["bom-ref"]})
		}),
		"vulnerability without id":        edit(func(m map[string]any) { delete(vuln(m), "id") }),
		"vulnerability without source":    edit(func(m map[string]any) { delete(vuln(m), "source") }),
		"vulnerability without analysis":  edit(func(m map[string]any) { delete(vuln(m), "analysis") }),
		"a state the schema lacks":        edit(func(m map[string]any) { vuln(m)["analysis"].(map[string]any)["state"] = "under_investigation" }),
		"vulnerability affecting nothing": edit(func(m map[string]any) { vuln(m)["affects"] = []any{} }),
		"affects without ref":             edit(func(m map[string]any) { delete(vuln(m)["affects"].([]any)[0].(map[string]any), "ref") }),
		"affects a component that is not there": edit(func(m map[string]any) {
			vuln(m)["affects"].([]any)[0].(map[string]any)["ref"] = "pkg:golang/example.test/gone@v1.0.0"
		}),
		"a version status the schema lacks": edit(func(m map[string]any) {
			vuln(m)["affects"].([]any)[0].(map[string]any)["versions"].([]any)[0].(map[string]any)["status"] = "vulnerable"
		}),
		"a reference without id": edit(func(m map[string]any) {
			for _, v := range m["vulnerabilities"].([]any) {
				if refs, ok := v.(map[string]any)["references"].([]any); ok && len(refs) > 0 {
					delete(refs[0].(map[string]any), "id")
				}
			}
		}),
		"a reference without source": edit(func(m map[string]any) {
			for _, v := range m["vulnerabilities"].([]any) {
				if refs, ok := v.(map[string]any)["references"].([]any); ok && len(refs) > 0 {
					delete(refs[0].(map[string]any), "source")
				}
			}
		}),
	} {
		if err := Validate(bad); err == nil {
			t.Errorf("%s: validates", name)
		}
	}
	if err := Validate(good); err != nil {
		t.Fatalf("the untouched document: %v", err)
	}
}

// The VEX names a component as the repository's SBOM does (sbom/*.json,
// scripts/generate-sbom.sh): the Go module path with the version's leading
// v (the inventory the advisories come from drops it), the crate name, each
// with the version as written there. A Python package is named in PyPI's
// normal form (PEP 503: lowercase, runs of - _ . as one -), which is what the
// inventory hands on; the SBOM spells the name as the requirements file does
// (Flask, PyYAML), so the two are equal once the SBOM's name is normalized.
func TestComponentsAreNamedAsTheSBOMNamesThem(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "sbom")
	same := func(s string) string { return s }
	for _, c := range []struct {
		file, nameKey, eco string
		strip, sbomName    func(string) string
	}{
		{"go-dependencies.json", "module", osv.EcoGo, func(v string) string { return strings.TrimPrefix(v, "v") }, same},
		{"rust-dependencies.json", "crate", osv.EcoCrates, same, same},
		{"python-dependencies.json", "package", osv.EcoPyPI, same, func(n string) string { return osv.NormalizeName(osv.EcoPyPI, n) }},
	} {
		b, err := os.ReadFile(filepath.Join(root, c.file))
		if err != nil {
			t.Fatal(err)
		}
		var sbom struct {
			Packages []map[string]any `json:"packages"`
		}
		if err := json.Unmarshal(b, &sbom); err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		n := 0
		for _, p := range sbom.Packages {
			name, _ := p[c.nameKey].(string)
			ver, _ := p["version"].(string)
			if name == "" || ver == "" {
				continue // the SBOM lists a requirement with no pin
			}
			// What the inventory hands the matcher: the name (normalized for
			// PyPI), and the version without Go's v.
			got, err := component(match.Finding{ID: "X", Ecosystem: c.eco, Package: osv.NormalizeName(c.eco, name), Version: c.strip(ver)})
			if err != nil {
				t.Fatalf("%s %s@%s: %v", c.file, name, ver, err)
			}
			if got.Name != c.sbomName(name) || got.Version != ver {
				t.Fatalf("%s: the SBOM says %s %s, the VEX %s %s", c.file, name, ver, got.Name, got.Version)
			}
			n++
		}
		if n == 0 {
			t.Fatalf("%s: no package with a %s and a version: has the SBOM's shape changed?", c.file, c.nameKey)
		}
	}
}
