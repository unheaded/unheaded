// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package vex writes Tyrin's advisories as a CycloneDX 1.6 VEX document
// (ADR-113, accuracy requirement 1 and the daily run's step 3): for every
// advisory that touches a version develop pins, which component it touches
// and where its assessment stands. Field names and enum spellings follow
// bom-1.6.schema.json, the version the crypto inventory
// (compliance/crypto/cbom.cdx.json) is written in; the JSON is this
// package's own, there is no CycloneDX library.
//
// What it says and what it does not: every entry is "in_triage" (CycloneDX's
// name for under investigation). The enrichment matches a pinned version
// against an advisory's affected range; whether the Kingdom's use of the
// component is exploitable is a person's assessment, and no place to record
// one exists yet. An advisory is never reported as not affecting or fixed on
// the strength of a version match alone.
//
// A component is named as the repository's SBOM names it (sbom/*.json): the
// Go module path and the version with its leading v, the crate name, the
// Python package in PyPI's normal form. The SBOM writes no Package URL; the
// purl here is the standard one for the ecosystem and is also the bom-ref.
package vex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"unheaded/cmd/tyrin/internal/advisory"
	"unheaded/pkg/threatfeed/match"
	"unheaded/pkg/threatfeed/osv"
)

const (
	bomFormat   = "CycloneDX"
	specVersion = "1.6"

	// StateInTriage is the only analysis state this package writes.
	StateInTriage = "in_triage"

	// MaxVulnerabilities bounds a document: the advisories of one report.
	MaxVulnerabilities = 20_000
)

// Document is the part of a CycloneDX 1.6 BOM a VEX uses.
type Document struct {
	BOMFormat       string          `json:"bomFormat"`
	SpecVersion     string          `json:"specVersion"`
	SerialNumber    string          `json:"serialNumber"`
	Version         int             `json:"version"`
	Metadata        Metadata        `json:"metadata"`
	Components      []Component     `json:"components"`
	Vulnerabilities []Vulnerability `json:"vulnerabilities"`
}

// Metadata says when the document's facts were read, by what, about what.
type Metadata struct {
	Timestamp  string     `json:"timestamp"`
	Tools      Tools      `json:"tools"`
	Component  Component  `json:"component"`
	Properties []Property `json:"properties,omitempty"`
}

// Tools is CycloneDX 1.6's tools object.
type Tools struct {
	Components []Component `json:"components"`
}

// Component is a library an advisory touches, the tool, or the product.
type Component struct {
	Type       string     `json:"type"`
	BOMRef     string     `json:"bom-ref,omitempty"`
	Name       string     `json:"name"`
	Version    string     `json:"version,omitempty"`
	Purl       string     `json:"purl,omitempty"`
	Properties []Property `json:"properties,omitempty"`
}

// Property is a name and a value; ours start with "unheaded:".
type Property struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Source names where an identifier comes from.
type Source struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
}

// Reference is another identifier of the same vulnerability.
type Reference struct {
	ID     string `json:"id"`
	Source Source `json:"source"`
}

// Analysis is where the assessment of a vulnerability stands.
type Analysis struct {
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

// AffectedVersion is one version of a component and its status.
type AffectedVersion struct {
	Version string `json:"version"`
	Status  string `json:"status"`
}

// Affect names a component of this document by its bom-ref.
type Affect struct {
	Ref      string            `json:"ref"`
	Versions []AffectedVersion `json:"versions"`
}

// Vulnerability is one advisory and the components it touches.
type Vulnerability struct {
	ID             string      `json:"id"`
	Source         Source      `json:"source"`
	References     []Reference `json:"references,omitempty"`
	Description    string      `json:"description,omitempty"`
	Recommendation string      `json:"recommendation,omitempty"`
	Analysis       Analysis    `json:"analysis"`
	Affects        []Affect    `json:"affects"`
	Properties     []Property  `json:"properties,omitempty"`
}

// purlEscape percent-encodes a purl segment: unreserved characters stay
// (and '/' inside a namespace when slash is true), everything else is %XX.
func purlEscape(s string, slash bool) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_', c == '~', slash && c == '/':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// component is the library a finding is about, named as the SBOM names it.
func component(f match.Finding) (Component, error) {
	if f.Package == "" || f.Version == "" {
		return Component{}, fmt.Errorf("vex: finding %q has no package or version", f.ID)
	}
	c := Component{Type: "library", Name: f.Package, Version: f.Version}
	switch f.Ecosystem {
	case osv.EcoGo:
		// The inventory drops Go's leading v; the SBOM and the module
		// proxy write it.
		c.Version = "v" + strings.TrimPrefix(f.Version, "v")
		c.Purl = "pkg:golang/" + purlEscape(c.Name, true) + "@" + purlEscape(c.Version, false)
	case osv.EcoCrates:
		c.Purl = "pkg:cargo/" + purlEscape(c.Name, false) + "@" + purlEscape(c.Version, false)
	case osv.EcoPyPI:
		c.Name = osv.NormalizeName(osv.EcoPyPI, f.Package)
		c.Purl = "pkg:pypi/" + purlEscape(c.Name, false) + "@" + purlEscape(c.Version, false)
	default:
		return Component{}, fmt.Errorf("vex: finding %q: no component naming for ecosystem %q", f.ID, f.Ecosystem)
	}
	c.BOMRef = c.Purl
	return c, nil
}

// reference names where an alias is published, by its prefix.
func reference(alias string) Reference {
	switch {
	case strings.HasPrefix(alias, "CVE-"):
		return Reference{ID: alias, Source: Source{Name: "NVD", URL: "https://nvd.nist.gov/vuln/detail/" + alias}}
	case strings.HasPrefix(alias, "GHSA-"):
		return Reference{ID: alias, Source: Source{Name: "GitHub Advisories", URL: "https://github.com/advisories/" + alias}}
	}
	return Reference{ID: alias, Source: Source{Name: "OSV", URL: "https://osv.dev/vulnerability/" + alias}}
}

const triageDetail = "The pinned version is inside the advisory's affected version range (OSV). Nobody has assessed whether the Kingdom's use of the component is exploitable."

// Build makes the VEX document of an enrichment report. tool is Tyrin's
// version. The result depends on the report alone, never on the clock or
// the order of its findings.
func Build(r advisory.Report, tool string) (Document, error) {
	if r.ScannedAt.IsZero() {
		return Document{}, errors.New("vex: the report has no scan time")
	}
	product := Component{Type: "application", BOMRef: "unheaded", Name: "unheaded", Version: r.Commit}
	d := Document{
		BOMFormat: bomFormat, SpecVersion: specVersion, Version: 1,
		Metadata: Metadata{
			Timestamp: r.ScannedAt.UTC().Format(time.RFC3339),
			Tools:     Tools{Components: []Component{{Type: "application", Name: "tyrin", Version: tool}}},
			Component: product,
			Properties: []Property{
				{Name: "unheaded:components-scanned", Value: fmt.Sprint(r.Components)},
				{Name: "unheaded:ranges-not-compared", Value: fmt.Sprint(r.Unchecked)},
			},
		},
		Components:      []Component{},
		Vulnerabilities: []Vulnerability{},
	}
	comps := map[string]Component{} // by bom-ref
	vulns := map[string]*Vulnerability{}
	fixes := map[string][]string{} // vulnerability id -> one line per component
	kev := map[string]bool{}
	for _, f := range r.Findings {
		if f.ID == "" {
			return Document{}, errors.New("vex: a finding has no advisory id")
		}
		c, err := component(f.Finding)
		if err != nil {
			return Document{}, err
		}
		if have, ok := comps[c.BOMRef]; ok {
			c = have
		} else {
			c.Properties = []Property{{Name: "unheaded:source", Value: f.Source}}
		}
		if f.Item != "" && !hasProperty(c.Properties, "unheaded:tyrin-item") {
			c.Properties = append(c.Properties, Property{Name: "unheaded:tyrin-item", Value: f.Item})
		}
		comps[c.BOMRef] = c

		v := vulns[f.ID]
		if v == nil {
			if len(vulns) >= MaxVulnerabilities {
				return Document{}, fmt.Errorf("vex: more than %d advisories, limit %d", MaxVulnerabilities, MaxVulnerabilities)
			}
			v = &Vulnerability{
				ID:          f.ID,
				Source:      Source{Name: "OSV", URL: "https://osv.dev/vulnerability/" + f.ID},
				Description: f.Summary,
				Analysis:    Analysis{State: StateInTriage, Detail: triageDetail},
			}
			seen := map[string]bool{f.ID: true}
			for _, a := range f.Aliases {
				if a != "" && !seen[a] {
					seen[a] = true
					v.References = append(v.References, reference(a))
				}
			}
			sort.Slice(v.References, func(i, j int) bool { return v.References[i].ID < v.References[j].ID })
			vulns[f.ID] = v
		}
		kev[f.ID] = kev[f.ID] || f.KEV
		if !affects(v.Affects, c.BOMRef) {
			v.Affects = append(v.Affects, Affect{Ref: c.BOMRef, Versions: []AffectedVersion{{Version: c.Version, Status: "affected"}}})
			fix := "no fix released"
			if f.FixedIn != "" {
				fixed := f.FixedIn
				if f.Ecosystem == osv.EcoGo {
					fixed = "v" + strings.TrimPrefix(fixed, "v")
				}
				fix = "first fixed in " + fixed
			}
			fixes[f.ID] = append(fixes[f.ID], c.Name+" "+c.Version+": "+fix)
		}
	}
	for _, c := range comps {
		sort.Slice(c.Properties, func(i, j int) bool { return c.Properties[i].Name < c.Properties[j].Name })
		d.Components = append(d.Components, c)
	}
	sort.Slice(d.Components, func(i, j int) bool { return d.Components[i].BOMRef < d.Components[j].BOMRef })
	for id, v := range vulns {
		sort.Slice(v.Affects, func(i, j int) bool { return v.Affects[i].Ref < v.Affects[j].Ref })
		sort.Strings(fixes[id])
		v.Recommendation = strings.Join(fixes[id], "; ")
		v.Properties = []Property{{Name: "unheaded:kev", Value: fmt.Sprint(kev[id])}}
		d.Vulnerabilities = append(d.Vulnerabilities, *v)
	}
	sort.Slice(d.Vulnerabilities, func(i, j int) bool { return d.Vulnerabilities[i].ID < d.Vulnerabilities[j].ID })

	// The serial number is the content's own: the same report gives the
	// same document, byte for byte.
	body, err := json.Marshal(d)
	if err != nil {
		return Document{}, err
	}
	sum := sha256.Sum256(body)
	h := hex.EncodeToString(sum[:16])
	d.SerialNumber = "urn:uuid:" + h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
	return d, nil
}

func hasProperty(ps []Property, name string) bool {
	for _, p := range ps {
		if p.Name == name {
			return true
		}
	}
	return false
}

func affects(as []Affect, ref string) bool {
	for _, a := range as {
		if a.Ref == ref {
			return true
		}
	}
	return false
}

// JSON is the document's one encoding (compact, HTML characters as they
// are), checked against Validate before it is returned.
func (d Document) JSON() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return nil, err
	}
	out := bytes.TrimRight(b.Bytes(), "\n")
	if err := Validate(out); err != nil {
		return nil, err
	}
	return out, nil
}

var serialRe = regexp.MustCompile(`^urn:uuid:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// The enums of bom-1.6.schema.json this package's documents may use.
var (
	componentTypes = map[string]bool{"application": true, "framework": true, "library": true, "container": true, "platform": true,
		"operating-system": true, "device": true, "device-driver": true, "firmware": true, "file": true,
		"machine-learning-model": true, "data": true, "cryptographic-asset": true}
	analysisStates = map[string]bool{"resolved": true, "resolved_with_pedigree": true, "exploitable": true, "in_triage": true,
		"false_positive": true, "not_affected": true}
	versionStatuses = map[string]bool{"affected": true, "unaffected": true, "unknown": true}
)

// Validate checks b against what CycloneDX 1.6 requires of a VEX as Tyrin
// writes one: bomFormat, specVersion and a positive version; a well-formed
// serialNumber and metadata.timestamp; type and name on every component and
// a bom-ref no two share; on every vulnerability an id, a source name, an
// analysis state from the schema's list and at least one affects entry whose
// ref is a component of this document, with version statuses from the
// schema's list; an id and a source name on every reference. It is not the
// published JSON schema: it reads no schema file and asks nothing of the
// network.
func Validate(b []byte) error {
	var d struct {
		BOMFormat    string `json:"bomFormat"`
		SpecVersion  string `json:"specVersion"`
		SerialNumber string `json:"serialNumber"`
		Version      int    `json:"version"`
		Metadata     *struct {
			Timestamp string     `json:"timestamp"`
			Component *Component `json:"component"`
		} `json:"metadata"`
		Components      []Component `json:"components"`
		Vulnerabilities []struct {
			ID         string  `json:"id"`
			Source     *Source `json:"source"`
			References []struct {
				ID     string  `json:"id"`
				Source *Source `json:"source"`
			} `json:"references"`
			Analysis *Analysis `json:"analysis"`
			Affects  []Affect  `json:"affects"`
		} `json:"vulnerabilities"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return fmt.Errorf("vex: %w", err)
	}
	if d.BOMFormat != bomFormat {
		return fmt.Errorf("vex: bomFormat %q, want %q", d.BOMFormat, bomFormat)
	}
	if d.SpecVersion != specVersion {
		return fmt.Errorf("vex: specVersion %q, want %q", d.SpecVersion, specVersion)
	}
	if d.Version < 1 {
		return fmt.Errorf("vex: version %d, want 1 or more", d.Version)
	}
	if !serialRe.MatchString(d.SerialNumber) {
		return fmt.Errorf("vex: serialNumber %q is not urn:uuid:<uuid>", d.SerialNumber)
	}
	if d.Metadata == nil {
		return errors.New("vex: no metadata")
	}
	if _, err := time.Parse(time.RFC3339, d.Metadata.Timestamp); err != nil {
		return fmt.Errorf("vex: metadata.timestamp %q is not RFC 3339", d.Metadata.Timestamp)
	}
	refs := map[string]bool{}
	if c := d.Metadata.Component; c != nil {
		if !componentTypes[c.Type] || c.Name == "" {
			return fmt.Errorf("vex: metadata.component needs a type of the schema and a name (%q, %q)", c.Type, c.Name)
		}
		if c.BOMRef != "" {
			refs[c.BOMRef] = true
		}
	}
	for i, c := range d.Components {
		if !componentTypes[c.Type] {
			return fmt.Errorf("vex: component %d: type %q is not in the schema", i, c.Type)
		}
		if c.Name == "" {
			return fmt.Errorf("vex: component %d has no name", i)
		}
		if c.BOMRef == "" || refs[c.BOMRef] {
			return fmt.Errorf("vex: component %d (%s): bom-ref %q is empty or used twice", i, c.Name, c.BOMRef)
		}
		refs[c.BOMRef] = true
	}
	for i, v := range d.Vulnerabilities {
		if v.ID == "" {
			return fmt.Errorf("vex: vulnerability %d has no id", i)
		}
		if v.Source == nil || v.Source.Name == "" {
			return fmt.Errorf("vex: %s has no source name", v.ID)
		}
		if v.Analysis == nil || !analysisStates[v.Analysis.State] {
			return fmt.Errorf("vex: %s: analysis.state is missing or not in the schema", v.ID)
		}
		if len(v.Affects) == 0 {
			return fmt.Errorf("vex: %s affects nothing", v.ID)
		}
		for _, a := range v.Affects {
			if a.Ref == "" || !refs[a.Ref] {
				return fmt.Errorf("vex: %s affects %q, which is no component of the document", v.ID, a.Ref)
			}
			for _, av := range a.Versions {
				if av.Version == "" || !versionStatuses[av.Status] {
					return fmt.Errorf("vex: %s: version %q with status %q", v.ID, av.Version, av.Status)
				}
			}
		}
		for _, r := range v.References {
			if r.ID == "" || r.Source == nil || r.Source.Name == "" {
				return fmt.Errorf("vex: %s: a reference needs an id and a source name", v.ID)
			}
		}
	}
	return nil
}
