// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"testing"

	"unheaded/cmd/dashboard-backend/internal/names"
	"unheaded/pkg/logger"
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
	t.Setenv("DASHBOARD_NAMES_MAX", "0")
	if _, err := flowNames(t.Context(), nil, hosts, logger.New(t.Output())); err == nil {
		t.Error("a setting that cannot be used")
	}
}
