// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package member

import (
	"testing"
	"time"
)

// What the manager hands out is a copy: the admin listing encodes members
// and ChatStream reads a status while another request approves the same one.
func TestReturnedMembersAreCopies(t *testing.T) {
	mgr := NewManager()
	created, err := mgr.RequestJoin("room1", "alice", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	got, err := mgr.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]*Member{
		"RequestJoin":   created,
		"Get":           got,
		"GetAllPending": mgr.GetAllPending()[0],
		"GetByRoom":     mgr.GetByRoom("room1", "")[0],
	}
	if err := mgr.Approve(created.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	for from, m := range held {
		if m.Status != StatusPending || m.ApprovedAt != nil {
			t.Errorf("%s: the member it returned changed under its holder: %s", from, m.Status)
		}
	}
	if !mgr.IsApproved(created.ID) {
		t.Error("the manager's own member was not approved")
	}
}
