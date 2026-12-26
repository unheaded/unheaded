// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package main

import (
	"context"

	"unheaded/pkg/httputil"
)

// watchReady starts the daemon's readiness gauge on the default registry
// (ADR-116). It is not what /ready answers. /ready is one answer for vor and
// for the model, and the model runs only by hand or at night (ruling), so
// /ready is 503 most of the day with nothing wrong. The gauge is vor alone:
// what the daemon needs whenever it runs. The model has a unit row of its own
// in the registry (west/unit/unheaded-llama, started by hand).
func watchReady(ctx context.Context, rt *readyTracker) error {
	return httputil.WatchReady(ctx, "zhen-agentd", nil, vorReady(rt))
}

// vorReady reports whether vor answers. The tracker's own limits (two
// seconds a dependency, a five-second cache) keep it inside the check's.
func vorReady(rt *readyTracker) httputil.ReadyProbe {
	return func(ctx context.Context) (ready, known bool) {
		return rt.Status(ctx).Vor, true
	}
}
