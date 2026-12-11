// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package bff

import (
	"net/url"
	"strings"
	"testing"
)

// S-FEDERATE Step 43: no return path sends the browser off the front's
// own origin, however a browser reads it.
func FuzzReturnPath(f *testing.F) {
	for _, s := range []string{"/", "/board?x=1", "//evil.example", "/\\evil", "https://evil.example", "/%2F%2Fevil", "/\t/evil",
		"javascript:alert(1)", "/a/../..//evil", "\\/evil", "/;@evil.example", "/?next=//evil", "/@evil.example", "/ /evil"} {
		f.Add(s)
	}
	base, err := url.Parse("https://front.example.org/app/")
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, p string) {
		got := safeReturn(p)
		if got != "/" && got != p {
			t.Fatalf("safeReturn(%q) = %q: neither the path nor /", p, got)
		}
		if !strings.HasPrefix(got, "/") || strings.HasPrefix(got, "//") || strings.ContainsAny(got, "\\") {
			t.Fatalf("safeReturn(%q) = %q", p, got)
		}
		for i := 0; i < len(got); i++ {
			if got[i] < 0x20 || got[i] == 0x7f {
				t.Fatalf("safeReturn(%q) = %q holds a control character", p, got)
			}
		}
		// A browser strips tab and newline before resolving; none are left,
		// so this resolution is the browser's.
		ref, err := url.Parse(got)
		if err != nil {
			t.Fatalf("safeReturn(%q) = %q does not parse: %v", p, got, err)
		}
		if u := base.ResolveReference(ref); u.Host != base.Host || u.Scheme != base.Scheme || u.User != nil {
			t.Fatalf("safeReturn(%q) = %q resolves to %s", p, got, u)
		}
	})
}
