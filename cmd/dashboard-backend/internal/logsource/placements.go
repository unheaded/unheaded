// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package logsource

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// MaxPlacements is the most rows one Placements read returns: the reader's
// ClickHouse profile refuses a result over 1000 rows
// (config/clickhouse/dashboard-logs-user.sh, max_result_rows).
const MaxPlacements = 1000

// Placement says that a unit logged on a host: how many lines since the time
// asked, and when the last one was. No line is read for it.
type Placement struct {
	Host  string
	Unit  string
	Lines uint64
	Last  time.Time
}

// Placer is a log store that can say which unit logged on which host: the
// topology's view over Vector's rows (ADR-076, re-scoped 2026-10-27). It is
// beside Source, not in it: the log viewer does not need it.
type Placer interface {
	// Placements returns at most limit rows (and never over MaxPlacements),
	// ordered by host and unit, for what has logged since the given time.
	Placements(ctx context.Context, since time.Time, limit int) ([]Placement, error)
}

// One read of the table the reader may read, as its read-only user: no view
// or other object is made in the store for it.
const queryPlacements = `SELECT host, unit, toString(count()) AS lines, toString(toUnixTimestamp64Milli(max(timestamp))) AS last
FROM unheaded_logs.logs
WHERE timestamp >= fromUnixTimestamp64Milli({from:Int64})
GROUP BY host, unit
ORDER BY host, unit
LIMIT {limit:UInt32}
FORMAT JSONEachRow`

// Placements implements Placer.
func (c *ClickHouse) Placements(ctx context.Context, since time.Time, limit int) ([]Placement, error) {
	b, err := c.do(ctx, queryPlacements, map[string]string{
		"from":  strconv.FormatInt(since.UnixMilli(), 10),
		"limit": strconv.Itoa(max(1, min(limit, MaxPlacements))),
	})
	if err != nil {
		return nil, err
	}
	rs, err := rows[struct {
		Host  string `json:"host"`
		Unit  string `json:"unit"`
		Lines string `json:"lines"`
		Last  string `json:"last"`
	}](b)
	if err != nil {
		return nil, err
	}
	out := make([]Placement, 0, len(rs))
	for _, r := range rs {
		lines, err1 := strconv.ParseUint(r.Lines, 10, 64)
		ms, err2 := strconv.ParseInt(r.Last, 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("%w: an answer that is not rows", ErrUnavailable)
		}
		if r.Host == "" || r.Unit == "" {
			continue
		}
		out = append(out, Placement{Host: r.Host, Unit: r.Unit, Lines: lines, Last: time.UnixMilli(ms).UTC()})
	}
	return out, nil
}
