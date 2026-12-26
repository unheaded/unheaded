// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

// The runbook_url gate (ADR-100 section 4, S-WELL-SPRING Step 173): every
// alert, generated or hand-written, carries annotations.runbook_url, and it
// names a file in this repository. Strict from the start, no baseline
// (Appendix A6: point the alert at a runbook, or write one).
//
//	runbooks/observe/x.yaml                                   repo path: must exist
//	wiki/Page.md#section                                      ... and the Markdown
//	                                                           page must have the section
//	https://github.com/unheaded/unheaded/blob/<ref>/<path>    <path> must exist
//	any other URL                                              its last segment
//	                                                           must name a file
//	                                                           under runbooks/ or
//	                                                           wiki/ (".md" optional)

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var blobRE = regexp.MustCompile(`^https://github\.com/[^/]+/[^/]+/blob/[^/]+/(.+)$`)

func checkRunbookURLs(root string) []error {
	files := handRuleFiles(root)
	if len(files) == 0 {
		return []error{fmt.Errorf("no rule files under %s", rulesDir)}
	}
	pages := map[string]bool{}
	for _, d := range []string{"runbooks", "wiki"} {
		_ = filepath.WalkDir(filepath.Join(root, d), func(_ string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				pages[e.Name()] = true
			}
			return nil
		})
	}
	exists := func(rel string) bool {
		if rel == "" || path.IsAbs(rel) || strings.Contains("/"+rel+"/", "/../") {
			return false
		}
		st, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		return err == nil && !st.IsDir()
	}
	var errs []error
	for _, f := range files {
		data, err := os.ReadFile(f) // #nosec G304 -- repo file
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var rf ruleFile
		if err := yaml.Unmarshal(data, &rf); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", rel(root, f), err))
			continue
		}
		for _, g := range rf.Groups {
			for _, r := range g.Rules {
				if r.Alert == "" {
					continue
				}
				u := strings.TrimSpace(r.Annotations["runbook_url"])
				var why string
				switch m := blobRE.FindStringSubmatch(u); {
				case u == "":
					why = "no annotations.runbook_url"
				case m != nil:
					if !exists(m[1]) {
						why = fmt.Sprintf("%s: %s is not in the repository", u, m[1])
					}
				case strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://"):
					seg := path.Base(strings.TrimRight(u, "/"))
					if !pages[seg] && !pages[seg+".md"] {
						why = fmt.Sprintf("%s: no file %q under runbooks/ or wiki/", u, seg)
					}
				default:
					why = repoPath(root, u, exists)
				}
				if why != "" {
					errs = append(errs, fmt.Errorf("%s: alert %s: %s", rel(root, f), r.Alert, why))
				}
			}
		}
	}
	return errs
}

// repoPath says what is wrong with a repo path, which may name a section of
// a Markdown page (wiki/Expectations.md#scrape): the file must exist and the
// page must have a heading with that anchor. Nothing is wrong: "".
func repoPath(root, u string, exists func(string) bool) string {
	file, section, has := strings.Cut(u, "#")
	if !has {
		if !exists(u) {
			return fmt.Sprintf("%s does not exist", u)
		}
		return ""
	}
	switch {
	case !exists(file):
		return fmt.Sprintf("%s: %s does not exist", u, file)
	case path.Ext(file) != ".md":
		return fmt.Sprintf("%s: only a Markdown page has sections", u)
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Sprintf("%s: %v", u, err)
	}
	defer func() { _ = dir.Close() }()
	data, err := fs.ReadFile(dir.FS(), file)
	if err != nil {
		return fmt.Sprintf("%s: %v", u, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if h := strings.TrimLeft(line, "#"); h != line && anchor(h) == section {
			return ""
		}
	}
	return fmt.Sprintf("%s: %s has no section #%s", u, file, section)
}

// anchor is GitHub's anchor of a heading: lower case, spaces to hyphens,
// letters, digits, hyphens and underscores kept.
func anchor(heading string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(strings.TrimSpace(heading)) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
			b.WriteRune(c)
		case c == ' ':
			b.WriteByte('-')
		}
	}
	return b.String()
}
