// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package server

import (
	"fmt"
	"net/http"
	"os"

	"unheaded/pkg/httputil"
)

// A host may run no Wotan by plan (east). The dashboard is told so with
// DASHBOARD_WOTAN=absent; it then builds no client, subscribes to nothing,
// says so once at start, and /ready names the bus "absent" without failing
// for it. An address that is empty or does not answer never means this: a
// bus that is configured and down is an outage and stays one.
const (
	// EnvWotan is the setting; its one value is WotanAbsentValue.
	EnvWotan         = "DASHBOARD_WOTAN"
	WotanAbsentValue = "absent"

	wotanAbsentError  = "wotan absent"
	wotanAbsentDetail = "This host runs no Wotan (" + EnvWotan + "=" + WotanAbsentValue + "): events, eBPF flows and traces are off here."
)

// WotanAbsentFromEnv reads the setting: unset or empty is a host with a bus,
// "absent" one without, and anything else is refused, so that a typing
// mistake cannot pass for either.
func WotanAbsentFromEnv() (bool, error) {
	switch v := os.Getenv(EnvWotan); v {
	case "":
		return false, nil
	case WotanAbsentValue:
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q: the only value is %q (leave it unset on a host with Wotan)", EnvWotan, v, WotanAbsentValue)
	}
}

// busAbsent answers for a route that only the bus feeds, on a host that has
// none: 503 with the reason, as a metric route does without VictoriaMetrics,
// and no empty list that would read as "nothing happened". It reports
// whether it answered.
func (s *Server) busAbsent(w http.ResponseWriter) bool {
	if !s.config.WotanAbsent {
		return false
	}
	httputil.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error":  wotanAbsentError,
		"detail": wotanAbsentDetail,
		"wotan":  WotanAbsentValue,
	})
	return true
}

// absentPart is the bus-fed part of an answer made of several sources.
func absentPart() map[string]string { return map[string]string{"wotan": WotanAbsentValue} }
