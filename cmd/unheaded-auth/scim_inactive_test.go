// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"unheaded/pkg/identity"
)

func inactiveBody(ext string) string {
	return strings.Replace(userBody(ext, ext+"@acme.example"), `"active":true`, `"active":false`, 1)
}

// A person never seen before who arrives inactive is made disabled whatever
// the hour's disables, and is not one of them: the provider's next real
// disable still goes through, and its writes do not pause.
func TestSCIMInactiveNewPersonIsNoDisable(t *testing.T) {
	r := newSCIMRig(t, scimTestPolicy) // two disables an hour
	ids := []string{}
	for _, who := range []string{"a", "b", "c"} {
		c := r.do(t, "POST", "/Users", r.token, userBody(who, who+"@acme.example"))
		if c.status != http.StatusCreated {
			t.Fatalf("create %s: %d %s", who, c.status, c.raw)
		}
		ids = append(ids, c.body["id"].(string))
	}
	disabled := func(who string) {
		t.Helper()
		if u, err := r.mem.Lookup(context.Background(), "fake", who); err != nil || u.Status != identity.StatusDisabled {
			t.Errorf("%s is stored as %q, %v; want disabled", who, u.Status, err)
		}
	}
	arrives := func(who string) {
		t.Helper()
		if c := r.do(t, "POST", "/Users", r.token, inactiveBody(who)); c.status != http.StatusCreated || c.body["active"] != false {
			t.Errorf("%s arrives inactive: %d %s; want 201 and not active", who, c.status, c.raw)
		}
		disabled(who)
	}
	arrives("gone1")
	arrives("gone2")
	arrives("gone3")
	for _, id := range ids[:2] {
		if d := r.do(t, "DELETE", "/Users/"+id, r.token, ""); d.status != http.StatusNoContent {
			t.Fatalf("a disable under the cap: %d %s", d.status, d.raw)
		}
	}
	arrives("gone4") // the hour's disables are used up
	if st, err := r.mem.ProviderState(context.Background(), "fake"); err != nil || !st.PausedAt.IsZero() {
		t.Errorf("paused at %v, %v by people who were never active", st.PausedAt, err)
	}
	if d := r.do(t, "DELETE", "/Users/"+ids[2], r.token, ""); d.status != http.StatusServiceUnavailable {
		t.Errorf("a disable past the cap: %d, want 503", d.status)
	}
	if u, _ := r.mem.Lookup(context.Background(), "fake", "c"); u.Status != identity.StatusActive {
		t.Errorf("c is %q past the cap, want active", u.Status)
	}
}
