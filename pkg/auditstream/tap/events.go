// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

package tap

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"unheaded/pkg/audit/chain"
	"unheaded/pkg/auditstream"
)

// AuditEvents reads the Well's audit_events by their place in its chain
// (migration 078). A row is seen only when every row before it is, so none is
// missed; the rows from before the chain had places are not read.
//
// A row is sent as it is, or not at all: one with a secret in it would no longer
// give its own hash if the secret were blanked. Its place and hashes go then
// (auditstream.Withheld).
type AuditEvents struct {
	// Rows gives the rows from a place on, in order (WellRows).
	Rows func(ctx context.Context, from int64, most int) ([]*chain.Row, error)
	Poll time.Duration // DefaultEventsPoll when 0
}

// DefaultEventsPoll is how often the table is asked.
const DefaultEventsPoll = 2 * time.Second

const eventsBatch = 10 // a row may hold 4 MiB (migration 078)

// maxDetails is what of a row's JSON a line can hold; a variable for the test.
var maxDetails = 400 << 10

// Name implements Tap.
func (t *AuditEvents) Name() string { return auditstream.SourceAuditEvents }

func eventsPlace(place string) (seq int64, hash string) {
	s, h, ok := strings.Cut(place, ":")
	n, err := strconv.ParseInt(s, 10, 64)
	if !ok || err != nil {
		return 0, ""
	}
	return n, h
}

// Run implements Tap.
func (t *AuditEvents) Run(ctx context.Context, place string, put Put) error {
	seq, hash := eventsPlace(place)
	for {
		// The last row is read again each time: a table that was put back from a
		// copy has another one there, or none.
		rows, err := t.Rows(ctx, max(seq, 1), eventsBatch+1)
		if err != nil {
			return err
		}
		if seq > 0 {
			if len(rows) == 0 || rows[0].Seq == nil || *rows[0].Seq != seq || rows[0].ChainHash == nil || *rows[0].ChainHash != hash {
				rec := lost(auditstream.SourceAuditEvents, place, "", -1, "the table no longer has the row the tap had come to: it is read from its beginning").Record(time.Now())
				seq, hash, place = 0, "", "0:"
				if err := put(ctx, []auditstream.Record{rec}, place); err != nil {
					return err
				}
				continue
			}
			rows = rows[1:]
		}
		recs := make([]auditstream.Record, 0, len(rows))
		for _, r := range rows {
			rec, err := rowRecord(r)
			if err != nil {
				return err
			}
			recs = append(recs, rec)
			seq, hash, place = *r.Seq, *r.ChainHash, rec.Place
		}
		if len(recs) > 0 {
			if err := put(ctx, recs, place); err != nil {
				return err
			}
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(cmp.Or(t.Poll, DefaultEventsPoll)):
		}
	}
}

// maxRow leaves room for the rest of a line.
const maxRow = auditstream.MaxLine - 8<<10

var tagRE = regexp.MustCompile(`\[REDACTED:([a-z_]+)\]`)

// secretIn reports whether blanking would take something out of s. An address
// is no secret here: it would withhold every row that names a person by one.
func secretIn(s string) bool {
	count := func(s string) (n int) {
		for _, m := range tagRE.FindAllStringSubmatch(s, -1) {
			if m[1] != "email" {
				n++
			}
		}
		return n
	}
	return count(Text(s)) > count(s) // what was blanked before it was stored is no secret
}

func rowRecord(r *chain.Row) (auditstream.Record, error) {
	rec := auditstream.Record{Source: auditstream.SourceAuditEvents}
	if r.Seq == nil || r.ChainHash == nil {
		return rec, fmt.Errorf("a row of audit_events without a place")
	}
	rec.Place = strconv.FormatInt(*r.Seq, 10) + ":" + *r.ChainHash
	if r.OccurredAt != nil {
		rec.At = time.UnixMicro(*r.OccurredAt).UTC().Format(time.RFC3339Nano)
	}
	data, err := auditstream.Marshal(r)
	if err != nil {
		return rec, err
	}
	why := ""
	texts := []string{r.ID, r.Action, r.Details}
	for _, p := range []*string{r.ActorID, r.ActorType, r.ActorName, r.ResourceID, r.ResourceType, r.SourceIP, r.SourceService, r.RequestID} {
		if p != nil {
			texts = append(texts, *p)
		}
	}
	for _, s := range texts {
		if secretIn(s) || secretKey(s) {
			why = "it holds a secret"
		}
	}
	if r.Unreadable != "" {
		why = r.Unreadable
	}
	if len(data) > maxRow {
		why = "it is too long"
	}
	if why != "" {
		data, err = auditstream.Marshal(auditstream.Withheld{Withheld: why, Seq: *r.Seq, Previous: r.PreviousHash, Hash: *r.ChainHash})
	}
	rec.Data = data
	return rec, err
}

// secretKey reports whether s is JSON with a value under a key that names a
// secret.
func secretKey(s string) bool {
	var v any
	if !strings.HasPrefix(s, "{") || json.Unmarshal([]byte(s), &v) != nil {
		return false
	}
	return underSecret(v)
}

// WellRows reads audit_events from db, which is unheaded_ops as a login that may
// SELECT it (audit_verifier).
//
// The columns are pkg/audit/storage's, which has no way to ask from a place.
func WellRows(db *sql.DB) func(ctx context.Context, from int64, most int) ([]*chain.Row, error) {
	const query = `SELECT id, CASE WHEN isfinite(occurred_at) THEN (extract(epoch FROM occurred_at) * 1000000)::bigint END,
			event_type, severity, action, outcome,
			actor_id, actor_type, actor_name,
			resource_id, resource_type,
			source_ip, source_service, request_id,
			CASE WHEN octet_length(details::text) <= $3 THEN details::text ELSE '' END, previous_hash, hash, signature,
			CASE WHEN isfinite(recorded_at) THEN (extract(epoch FROM recorded_at) * 1000000)::bigint END,
			hash_version, chain_seq, chain_hash,
			CASE WHEN octet_length(details::text) <= $3 THEN '' ELSE 'it is too long' END
		FROM audit_events WHERE chain_seq >= $1 ORDER BY chain_seq LIMIT $2`
	return func(ctx context.Context, from int64, most int) ([]*chain.Row, error) {
		rows, err := db.QueryContext(ctx, query, from, most, maxDetails)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var out []*chain.Row
		for rows.Next() {
			var r chain.Row
			if err := rows.Scan(&r.ID, &r.OccurredAt, &r.Type, &r.Severity, &r.Action, &r.Outcome,
				&r.ActorID, &r.ActorType, &r.ActorName, &r.ResourceID, &r.ResourceType,
				&r.SourceIP, &r.SourceService, &r.RequestID,
				&r.Details, &r.PreviousHash, &r.Hash, &r.Signature,
				&r.RecordedAt, &r.Version, &r.Seq, &r.ChainHash, &r.Unreadable); err != nil {
				return nil, err
			}
			out = append(out, &r)
		}
		return out, rows.Err()
	}
}
