// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// yamlDocs parses a file's documents. A file that does not parse is a
// warning at the line the parser names.
func (s *scanner) yamlDocs(p string, lines []line) []*yaml.Node {
	text := make([]string, len(lines))
	for i, l := range lines {
		text[i] = l.text
	}
	d := yaml.NewDecoder(strings.NewReader(strings.Join(text, "\n")))
	var docs []*yaml.Node
	for {
		var n yaml.Node
		err := d.Decode(&n)
		if errors.Is(err, io.EOF) {
			return docs
		}
		if err != nil {
			at := 1
			if m := yamlErrorLine.FindStringSubmatch(err.Error()); m != nil {
				at, _ = strconv.Atoi(m[1])
			}
			s.warn(p, max(at, 1), "the YAML does not read: %v", err)
			return docs
		}
		docs = append(docs, n.Content...)
	}
}

var yamlErrorLine = regexp.MustCompile(`line ([0-9]+):`)

// resolve follows an alias to what it stands for.
func resolve(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// entries calls f for every key of a mapping, those it merges from others
// (<<) among them.
func entries(n *yaml.Node, f func(key string, value *yaml.Node)) {
	seen := map[*yaml.Node]bool{}
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		n = resolve(n)
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		switch n.Kind {
		case yaml.SequenceNode: // << takes a list too
			for _, c := range n.Content {
				walk(c)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				if k.Value == "<<" && k.Tag == "!!merge" {
					walk(v)
					continue
				}
				f(k.Value, v)
			}
		}
	}
	if n = resolve(n); n != nil && n.Kind == yaml.MappingNode {
		walk(n)
	}
}

// everyKey calls f for each value under key, wherever it stands. What an
// alias stands for is visited where it is written.
func everyKey(n *yaml.Node, key string, f func(value *yaml.Node)) {
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 1 && resolve(n.Content[i-1]).Value == key {
			f(c)
		}
		everyKey(c, key, f)
	}
}

// yamlText is the text of a scalar. ok is false for a mapping or a list;
// no value, or one a compose override takes away (!reset), is "".
func yamlText(n *yaml.Node) (v string, ok bool) {
	n = resolve(n)
	switch {
	case n == nil || n.Kind != yaml.ScalarNode:
		return "", false
	case n.Tag == "!!null" || n.Tag == "!reset":
		return "", true
	}
	return strings.TrimSpace(n.Value), true
}

func noVars(string) (string, bool) { return "", false }

// yamlImage records the image a value names.
func (s *scanner) yamlImage(p string, n *yaml.Node, scope, what string) {
	switch v, ok := yamlText(n); {
	case !ok:
		s.warn(p, n.Line, "%s is not the name of an image: not read", what)
	case v != "":
		s.imageRef(p, n.Line, strings.TrimPrefix(v, "docker://"), scope, nil, noVars)
	}
}

// parseCompose reads the images of a compose file: every "image" key, a
// service's volumes of type image, and what its build takes from elsewhere.
func (s *scanner) parseCompose(p string, lines []line) {
	for _, doc := range s.yamlDocs(p, lines) {
		everyKey(doc, "image", func(v *yaml.Node) {
			if _, ok := yamlText(v); ok {
				s.yamlImage(p, v, "compose", "image")
			}
		})
		entries(doc, func(k string, v *yaml.Node) {
			switch k {
			case "include":
				s.composeFiles(p, v)
			case "services":
				if v := resolve(v); v.Kind != yaml.MappingNode && v.Tag != "!!null" {
					s.warn(p, v.Line, "services is not a mapping: not read")
				}
				entries(v, func(name string, svc *yaml.Node) { s.composeService(p, name, svc) })
			}
		})
	}
}

func (s *scanner) composeService(p, name string, svc *yaml.Node) {
	if n := resolve(svc); n.Kind != yaml.MappingNode && n.Tag != "!!null" {
		s.warn(p, svc.Line, "service %q is not a mapping: not read", name)
	}
	entries(svc, func(k string, v *yaml.Node) {
		switch k {
		case "image":
			if _, ok := yamlText(v); !ok { // the others are recorded already
				s.yamlImage(p, v, "compose", "image")
			}
		case "extends": // its short form is a service of this file
			if resolve(v).Kind == yaml.MappingNode {
				s.composeFiles(p, v)
			}
		case "volumes":
			for _, vol := range resolve(v).Content {
				kind, source := "", (*yaml.Node)(nil)
				entries(vol, func(k string, v *yaml.Node) {
					switch k {
					case "type":
						kind, _ = yamlText(v)
					case "source", "src":
						source = v
					}
				})
				if kind == "image" && source != nil {
					s.yamlImage(p, source, "compose", "the source of an image volume")
				}
			}
		case "build":
			if ctx, ok := yamlText(v); ok {
				s.buildContext(p, v, ctx)
				return
			}
			entries(v, func(k string, v *yaml.Node) {
				switch k {
				case "context":
					ctx, _ := yamlText(v)
					s.buildContext(p, v, ctx)
				case "additional_contexts": // a mapping, or a list of name=where
					entries(v, func(_ string, v *yaml.Node) {
						ctx, _ := yamlText(v)
						s.buildContext(p, v, ctx)
					})
					if l := resolve(v); l.Kind == yaml.SequenceNode {
						for _, c := range l.Content {
							text, _ := yamlText(c)
							_, ctx, _ := strings.Cut(text, "=")
							s.buildContext(p, c, ctx)
						}
					}
				case "dockerfile_inline":
					s.warn(p, v.Line, "a Dockerfile inside a compose file is not read: give it a file of its own")
				}
			})
		}
	})
}

// buildContext records an image used as a build context. A directory is our
// own; anything else fetched from elsewhere is not read.
func (s *scanner) buildContext(p string, at *yaml.Node, ctx string) {
	if img, ok := strings.CutPrefix(ctx, "docker-image://"); ok {
		s.imageRef(p, at.Line, img, "compose", nil, noVars)
		return
	}
	if strings.HasPrefix(ctx, "service:") || strings.HasPrefix(ctx, "target:") {
		return
	}
	if strings.Contains(ctx, "://") || strings.HasPrefix(ctx, "git@") || strings.HasPrefix(ctx, "github.com/") {
		s.warn(p, at.Line, "a build context from elsewhere is not read")
	}
}

// composeFiles warns of every other compose file that is named and that this
// scan does not take for one. v is a path, a list, or a mapping with path or
// file.
func (s *scanner) composeFiles(p string, v *yaml.Node) {
	v = resolve(v)
	switch v.Kind {
	case yaml.ScalarNode:
		if f, _ := yamlText(v); f != "" && classify(besides(p, f)) != kindCompose {
			s.warn(p, v.Line, "%q is not read: its name is not that of a compose file", f)
		}
	case yaml.SequenceNode:
		for _, c := range v.Content {
			s.composeFiles(p, c)
		}
	case yaml.MappingNode:
		entries(v, func(k string, v *yaml.Node) {
			if k == "file" || k == "path" {
				s.composeFiles(p, v)
			}
		})
	}
}

// parseWorkflow reads the "uses" of a workflow, and each job's container and
// service containers. Local actions (./path) are skipped; docker://
// references are recorded as containers.
func (s *scanner) parseWorkflow(p string, lines []line) {
	for _, doc := range s.yamlDocs(p, lines) {
		everyKey(doc, "uses", func(v *yaml.Node) { s.workflowUses(p, v) })
		entries(doc, func(k string, jobs *yaml.Node) {
			if k != "jobs" {
				return
			}
			entries(jobs, func(_ string, job *yaml.Node) {
				entries(job, func(k string, v *yaml.Node) {
					switch k {
					case "container":
						s.jobImage(p, v, "container")
					case "services":
						if v := resolve(v); v.Kind != yaml.MappingNode && v.Tag != "!!null" {
							s.warn(p, v.Line, "services is not a mapping: not read")
						}
						entries(v, func(_ string, v *yaml.Node) { s.jobImage(p, v, "service") })
					}
				})
			})
		})
	}
}

// jobImage reads a job's container or one of its services: an image, or a
// mapping with one.
func (s *scanner) jobImage(p string, v *yaml.Node, scope string) {
	if _, ok := yamlText(v); ok {
		s.yamlImage(p, v, scope, scope)
		return
	}
	found := false
	entries(v, func(k string, v *yaml.Node) {
		if k == "image" {
			found = true
			s.yamlImage(p, v, scope, "image")
		}
	})
	if !found {
		s.warn(p, v.Line, "%s without an image: not read", scope)
	}
}

func (s *scanner) workflowUses(p string, n *yaml.Node) {
	v, ok := yamlText(n)
	switch {
	case !ok:
		s.warn(p, n.Line, "unparsed uses reference")
		return
	case v == "" || strings.HasPrefix(v, "./") || strings.HasPrefix(v, "../"):
		return
	case strings.HasPrefix(v, "docker://"):
		s.yamlImage(p, n, "uses", "uses")
		return
	}
	name, ref, ok := strings.Cut(v, "@")
	if !ok || ref == "" || strings.Count(name, "/") < 1 || strings.Contains(v, "${{") {
		s.warn(p, n.Line, "unparsed uses reference")
		return
	}
	name = strings.TrimSuffix(name, "/")
	s.add(Finding{Ecosystem: EcoGitHub, Name: name, Version: ref, Path: p, Line: n.Line,
		Scope: "uses", Pinned: isSHA1Hex(ref)})
}

// isSHA1Hex reports whether ref is a full 40-character hex commit SHA.
func isSHA1Hex(ref string) bool {
	if len(ref) != 40 {
		return false
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}
