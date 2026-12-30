// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls

import (
	"errors"
	"fmt"
	"strings"
)

// ClientNames are the patterns of UNHEADED_TLS_CLIENT_NAMES (ADR-168 D9):
// which of the deployment CA's certificates a service takes from a caller.
// The zero value takes every one.
type ClientNames struct {
	exact    map[string]bool
	suffixes []string // "*.example.com" as ".example.com"
}

// ParseClientNames reads a comma-separated list of patterns. A pattern is a
// DNS name, or "*." and a DNS name: the star stands for one whole first label.
// "" is every certificate; an empty item, a star anywhere else and anything
// that is no DNS name is an error.
func ParseClientNames(s string) (ClientNames, error) {
	var n ClientNames
	if strings.TrimSpace(s) == "" {
		return n, nil
	}
	for _, item := range strings.Split(s, ",") {
		p := strings.ToLower(strings.TrimSpace(item))
		if p == "" {
			return ClientNames{}, errors.New("an empty item in the list")
		}
		base, wild := strings.CutPrefix(p, "*.")
		if base == "localhost" {
			// Every certificate of cert-gen and of the runbook names it, for the
			// server's side: as a caller's name it would allow them all.
			return ClientNames{}, fmt.Errorf("%q: every certificate carries this name, so it chooses none", item)
		}
		if !dnsName(base) {
			return ClientNames{}, fmt.Errorf("%q: want a DNS name such as web-01.example.com, or *.example.com", item)
		}
		if wild {
			n.suffixes = append(n.suffixes, "."+base)
			continue
		}
		if n.exact == nil {
			n.exact = map[string]bool{}
		}
		n.exact[base] = true
	}
	return n, nil
}

// Any reports whether no pattern is set.
func (n ClientNames) Any() bool { return len(n.exact) == 0 && len(n.suffixes) == 0 }

// Allows reports whether one of a certificate's DNS names matches a pattern.
// A certificate with no DNS name matches none; so does a name that is itself a
// wildcard: it names no one caller.
func (n ClientNames) Allows(dns []string) bool {
	if n.Any() {
		return true
	}
	for _, name := range dns {
		name = strings.ToLower(name)
		if !dnsName(name) {
			continue
		}
		if n.exact[name] {
			return true
		}
		for _, suffix := range n.suffixes {
			if label, ok := strings.CutSuffix(name, suffix); ok && label != "" && !strings.Contains(label, ".") {
				return true
			}
		}
	}
	return false
}

// dnsName reports whether s, in lower case, is a DNS name as a certificate
// carries one: labels of letters, digits, inner hyphens and underscores.
func dnsName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
				return false
			}
		}
	}
	return true
}
