// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package collect

import (
	"math"
	"strconv"
	"testing"
	"time"
)

// A mark whose end is so far away that seconds do not fit a time.Duration is
// outside every window.
func TestAlertRouteMarkFarAhead(t *testing.T) {
	const now = 1_800_000_000
	out := "prometheus=200\nalertmanager=000\nalert-mailer=200\nwell=1\nnow=1800000000\nmark=all "
	for _, until := range []int64{now + math.MaxInt64/int64(time.Second) + 1, now + 1<<55 + 60, math.MaxInt64} {
		if pass, detail := judgeAlertRoute(out+strconv.FormatInt(until, 10)+"\n", ProbeEnv{PlannedStopMax: 2 * time.Hour}); pass {
			t.Errorf("mark until %d excused a link that is down: %s", until, detail)
		}
	}
}
