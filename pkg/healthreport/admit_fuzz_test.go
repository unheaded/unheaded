// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package healthreport

import (
	"strings"
	"testing"
)

// Kingdom audit 2026-12-02: every service's report reaches Akira's ballot
// through Admit, so a hostile payload must not buy a vote it does not own.
// Whatever the payload: a service sender votes only on a ballot it owns, as
// "<service>@<host>" with a valid host and nothing it chose; Akira votes as
// a valid node; with requireVerified, no sender, no vote.
func FuzzAdmit(f *testing.F) {
	for _, s := range []struct{ sender, payload string }{
		{"timeguru", `{"service":"timeguru","host":"west","reporter":"akira","status":"ok"}`},
		{"timeguru", `{"service":"wotan","host":"west"}`},
		{"unheaded-daemon", `{"service":"cuirass","host":"east"}`},
		{akiraIdentity, `{"service":"wotan","reporter":"west"}`},
		{"", `{"service":"x"}`},
		{"timeguru", `{"service":"timeguru","host":"we@st"}`},
		{"timeguru", `{"service":"timeguru","host":"` + strings.Repeat("a", 300) + `"}`},
	} {
		f.Add(s.sender, []byte(s.payload), true)
		f.Add(s.sender, []byte(s.payload), false)
	}
	f.Fuzz(func(t *testing.T, sender string, payload []byte, requireVerified bool) {
		r, err := Admit(sender, requireVerified, payload)
		if err != nil {
			return
		}
		if r.Service == "" {
			t.Fatal("admitted a report with no service")
		}
		switch sender {
		case "":
			if requireVerified {
				t.Fatal("admitted an unverified report while verification is required")
			}
		case akiraIdentity:
			if !validNode(r.Reporter) {
				t.Fatalf("akira voted as %q", r.Reporter)
			}
		default:
			if !ownsService(sender, r.Service) {
				t.Fatalf("%q voted on %q", sender, r.Service)
			}
			if !validNode(r.Host) || strings.Contains(r.Host, "@") {
				t.Fatalf("host %q admitted", r.Host)
			}
			if r.Reporter != r.Service+"@"+r.Host {
				t.Fatalf("reporter %q is the payload's, not %s@%s", r.Reporter, r.Service, r.Host)
			}
		}
	})
}
