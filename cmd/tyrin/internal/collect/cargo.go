// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"unheaded/pkg/cargotoml"
)

// cargoScopes maps a dependency table to the Finding scope.
var cargoScopes = map[string]string{
	"dependencies":           "",
	"dev-dependencies":       "dev",
	"build-dependencies":     "build",
	"workspace.dependencies": "workspace",
}

// parseCargo records the dependencies of a Cargo.toml (pkg/cargotoml).
// Path dependencies are our own code and skipped.
func (s *scanner) parseCargo(p string, lines []line) {
	text := make([]string, 0, len(lines))
	for _, l := range lines {
		for len(text) < l.n-1 {
			text = append(text, "")
		}
		text = append(text, l.text)
	}
	deps, warns := cargotoml.Dependencies(text)
	for _, w := range warns {
		s.warn(p, w.Line, "%s", w.Msg)
	}
	for _, d := range deps {
		if d.Path != "" {
			continue
		}
		ver := d.Version
		switch {
		case d.Workspace:
			ver = "workspace"
		case ver == "" && d.Git != "":
			ver = "git+" + d.Git
		}
		s.add(Finding{Ecosystem: EcoRust, Name: d.Crate(), Version: ver, Path: p, Line: d.Line, Scope: cargoScopes[d.Table]})
	}
}
