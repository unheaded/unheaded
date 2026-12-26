// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis. All rights reserved.

package crosswalk

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const hipaaID = "hipaa-security"

func repoCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := LoadFS(os.DirFS("../../.."), "compliance/catalog/frameworks", "compliance/catalog/controls.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var (
	hipaaMark = regexp.MustCompile(` \((Required|Addressable)\)$`)
	hipaaMean = map[string]string{"R": "Required", "A": "Addressable"}
	// hipaaUnprinted: Appendix A prints no mark on this row; the rule's own
	// heading, 164.308(a)(3)(ii)(B), says (Addressable).
	hipaaUnprinted = map[string]string{"workforce clearance procedure": "Addressable"}
)

// hipaaName folds the two differences between the rule's headings and its
// Appendix A: capitals, and a plural here and there.
func hipaaName(s string) string {
	words := strings.Fields(strings.ToLower(s))
	for i, w := range words {
		words[i] = strings.TrimRight(w, "s")
	}
	return strings.Join(words, " ")
}

// The framework file is read from the rule's text. Appendix A to Subpart C is
// the publisher's own table of the same standards and specifications: every
// row must be in the framework, in order, with the same mark, and the
// framework may add only 164.314 and 164.316, which the table leaves out.
func TestHIPAAMatchesAppendixA(t *testing.T) {
	raw, err := os.ReadFile("../../../compliance/catalog/references/hipaa-appendix-a.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Standards []struct {
			Safeguards     string `yaml:"safeguards"`
			Section        string `yaml:"section"`
			Standard       string `yaml:"standard"`
			Specifications []struct {
				Name string `yaml:"name"`
				Mark string `yaml:"mark"`
			} `yaml:"specifications"`
		} `yaml:"standards"`
	}
	if err := yaml.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}

	var want []string
	standards, required, addressable, unprinted := 0, 0, 0, 0
	for _, s := range table.Standards {
		standards++
		line := s.Section + " standard: " + hipaaName(s.Standard)
		if len(s.Specifications) == 1 && s.Specifications[0].Name == "" {
			want = append(want, line+" "+hipaaMean[s.Specifications[0].Mark])
			continue
		}
		want = append(want, line+" ")
		for _, sp := range s.Specifications {
			mark := hipaaMean[sp.Mark]
			if sp.Mark == "" {
				unprinted++
				mark = hipaaUnprinted[hipaaName(sp.Name)]
			}
			switch mark {
			case "Required":
				required++
			case "Addressable":
				addressable++
			default:
				t.Errorf("Appendix A: %s %q has no mark", s.Section, sp.Name)
			}
			want = append(want, hipaaName(sp.Name)+" "+mark)
		}
	}
	if standards != 18 || required != 14 || addressable != 22 || unprinted != 1 {
		t.Errorf("Appendix A: %d standards, %d required, %d addressable, %d without a printed mark; want 18, 14, 22, 1",
			standards, required, addressable, unprinted)
	}

	fw := repoCatalog(t).Framework(hipaaID)
	if fw == nil {
		t.Fatal("no framework " + hipaaID)
	}
	var got []string
	all := map[string]int{}
	for _, r := range fw.Requirements {
		mark := ""
		if m := hipaaMark.FindStringSubmatch(r.Title); m != nil {
			mark = m[1]
		}
		name, standard := strings.CutPrefix(hipaaMark.ReplaceAllString(r.Title, ""), "Standard: ")
		kind := "specification"
		if standard {
			kind = "standard"
		} else if mark == "" {
			t.Errorf("%s: specification %q is neither required nor addressable", r.ID, r.Title)
		}
		all[strings.TrimSpace(kind+" "+mark)]++
		if strings.HasPrefix(r.ID, "164.314") || strings.HasPrefix(r.ID, "164.316") {
			continue
		}
		line := hipaaName(name) + " " + mark
		if standard {
			line = r.ID + " standard: " + line
		}
		got = append(got, line)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the framework and Appendix A differ\nframework:\n%s\nAppendix A:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for kind, n := range map[string]int{
		"standard": 16, "standard Required": 6, // 18 of Appendix A, 4 of 164.314 and 164.316
		"specification Required": 19, "specification Addressable": 22,
	} {
		if all[kind] != n {
			t.Errorf("%d x %q, want %d", all[kind], kind, n)
		}
	}
}

var hipaaJudged = regexp.MustCompile(`HIPAA \((?:agent's judgement \d{4}-\d{2}-\d{2}, awaiting Stevie's reading|read by Stevie \d{4}-\d{2}-\d{2})\): `)

// A HIPAA mapping names its paragraph in the rationale and says who judged it,
// so an agent's reading is never shown as the author's.
func TestHIPAAMappingsSayWhoJudged(t *testing.T) {
	mapped := 0
	for _, ctl := range repoCatalog(t).Controls {
		ids := slices.Clone(ctl.Mappings[hipaaID])
		for _, e := range ctl.Evidence {
			ids = append(ids, e.Maps[hipaaID]...)
		}
		loc := hipaaJudged.FindStringIndex(ctl.Rationale)
		if len(ids) == 0 {
			if loc != nil {
				t.Errorf("%s: a HIPAA rationale and no HIPAA mapping", ctl.ID)
			}
			continue
		}
		if loc == nil {
			t.Errorf("%s maps %v and its rationale does not say who judged it", ctl.ID, ids)
			continue
		}
		for _, id := range ids {
			mapped++
			if !strings.Contains(ctl.Rationale[loc[1]:], id+" ") {
				t.Errorf("%s: the rationale gives no reason for %s", ctl.ID, id)
			}
		}
	}
	if mapped == 0 {
		t.Error("no HIPAA mapping")
	}
}

// Requirements no control maps to stay in the summary as UNMAPPED.
func TestHIPAAGapsAreShown(t *testing.T) {
	c := repoCatalog(t)
	mapped := map[string]bool{}
	for _, ctl := range c.Controls {
		for _, id := range ctl.Mappings[hipaaID] {
			mapped[id] = true
		}
	}
	for _, fw := range Summarize(c, nil, time.Now()).Frameworks {
		if fw.ID != hipaaID {
			continue
		}
		if len(fw.Requirements) != 63 || fw.Counts[ReqUnmapped] != 63-len(mapped) {
			t.Errorf("%d requirements, %d unmapped; want 63, %d", len(fw.Requirements), fw.Counts[ReqUnmapped], 63-len(mapped))
		}
		for _, r := range fw.Requirements {
			if (r.Status == ReqUnmapped) == mapped[r.ID] {
				t.Errorf("%s: %s", r.ID, r.Status)
			}
		}
		return
	}
	t.Error("no HIPAA summary")
}
