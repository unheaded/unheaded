// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"net/netip"
	"testing"
	"time"

	"unheaded/cmd/dashboard-backend/internal/names"
	"unheaded/pkg/discovery"
	"unheaded/pkg/logger"
	wotanClient "unheaded/pkg/wotan-client"
	"unheaded/pkg/wotan-client/wotantest"
)

// The hosts of the environment reach the resolver, and a setting that cannot
// be used stops the start.
func TestFlowNamesKnowsTheHosts(t *testing.T) {
	t.Setenv(names.EnvHosts, "west=192.0.2.2,east=192.0.2.1")
	hosts, err := names.HostsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	r, err := flowNames(t.Context(), nil, hosts, logger.New(t.Output()))
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Names(t.Context(), []string{"192.0.2.1", "192.0.2.9"}); got["192.0.2.1"].Name != "east" || got["192.0.2.9"] != names.Unknown {
		t.Errorf("%+v", got)
	}
	nets := []netip.Prefix{netip.MustParsePrefix("172.28.1.0/24")}
	a := flowAdmit(names.Config{Networks: nets})
	if got, err := a.Resolve(t.Context(), "secret.attacker.example"); err == nil || got != nil || len(a.AllowSubnets) != 1 {
		t.Errorf("a hostname is looked up: %v %v", got, a)
	}
	t.Setenv("DASHBOARD_NAMES_MAX", "0")
	if _, err := flowNames(t.Context(), nil, hosts, logger.New(t.Output())); err == nil {
		t.Error("a setting that cannot be used")
	}
}

// system.discovery is asked for only when DASHBOARD_NAMES_NETWORKS is set: in
// the compose stack nobody needs it, and Wotan does not allow it there.
func TestAnnouncementsAreAnOption(t *testing.T) {
	fake := wotantest.Reserve(t)
	fake.Start(t)
	wc, err := wotanClient.NewClient(fake.Addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wc.Close() }()
	if _, err := flowNames(t.Context(), wc, nil, logger.New(t.Output())); err != nil {
		t.Fatal(err)
	}
	if wotantest.WaitFor(300*time.Millisecond, func() bool { return len(fake.Joins(discovery.DiscoveryTopic)) > 0 }) {
		t.Error("joined system.discovery without being told to")
	}
	t.Setenv("DASHBOARD_NAMES_NETWORKS", "10.9.0.0/24")
	if _, err := flowNames(t.Context(), wc, nil, logger.New(t.Output())); err != nil {
		t.Fatal(err)
	}
	if !wotantest.WaitFor(5*time.Second, func() bool { return len(fake.Joins(discovery.DiscoveryTopic)) > 0 }) {
		t.Error("did not join system.discovery")
	}
}
