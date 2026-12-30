// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tls_test

import (
	"strings"
	"testing"

	pqtls "unheaded/pkg/tls"
)

func TestClientNames(t *testing.T) {
	for _, c := range []struct {
		list string
		yes  []string
		no   []string
	}{
		{"", []string{"anything", "a.b.c", ""}, nil},
		{"web-01.example.com", []string{"web-01.example.com", "WEB-01.Example.com"}, []string{"web-02.example.com", "a.web-01.example.com", "example.com", ""}},
		{"*.example.com", []string{"web-01.example.com", "WEB-01.EXAMPLE.COM"}, []string{"a.b.example.com", "example.com", ".example.com", "*.example.com", "xexample.com", "a.example.com.evil.org"}},
		{" warden , *.lab.example.com,Prometheus", []string{"warden", "prometheus", "a.lab.example.com"}, []string{"lab.example.com", "victoria", "warden.example.com"}},
	} {
		n, err := pqtls.ParseClientNames(c.list)
		if err != nil {
			t.Errorf("%q: %v", c.list, err)
			continue
		}
		for _, name := range c.yes {
			if !n.Allows([]string{"other.invalid", name}) {
				t.Errorf("%q refuses %q", c.list, name)
			}
		}
		for _, name := range c.no {
			if n.Allows([]string{name}) {
				t.Errorf("%q allows %q", c.list, name)
			}
		}
		if got := n.Allows(nil); got != (c.list == "") {
			t.Errorf("%q: a certificate without a DNS name: %v", c.list, got)
		}
	}
	for _, bad := range []string{"*", "*.", "a*.example.com", "a.*.example.com", "*.*.example.com", "a,,b", ",", "a,", "a b", "https://a", "-a", "a..b", "[::1]", "a:1", "localhost", "a,LOCALHOST"} {
		if _, err := pqtls.ParseClientNames(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func FuzzClientNames(f *testing.F) {
	for _, s := range []string{"", "a", "*.example.com", "a,*.b", "*", ",", "*.a,b"} {
		f.Add(s, "web.example.com")
	}
	f.Fuzz(func(t *testing.T, list, name string) {
		n, err := pqtls.ParseClientNames(list)
		if err != nil {
			return
		}
		if n.Any() != (strings.TrimSpace(list) == "") {
			t.Fatalf("%q: allows everything: %v", list, n.Any())
		}
		if n.Any() || !n.Allows([]string{name}) {
			return
		}
		// What is allowed is written in the list, or its rest after one label is.
		low := strings.ToLower(name)
		_, rest, _ := strings.Cut(low, ".")
		for _, item := range strings.Split(strings.ToLower(list), ",") {
			if item = strings.TrimSpace(item); item == low || item == "*."+rest {
				return
			}
		}
		t.Fatalf("%q allows %q", list, name)
	})
}
