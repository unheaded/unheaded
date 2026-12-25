// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.

package main

import "slices"

const (
	dbApp  = "unheaded_app"
	dbOps  = "unheaded_ops"
	dbZhen = "unheaded_zhen" // Zhen's own database since ADR-149 (migration 052)
)

// target is everything well-retention may do to one table, as fixed SQL.
// classes.yaml picks a target and an age; it never supplies SQL or a
// name that reaches a query. Each statement here matches a grant in
// migrations 042/043, 052 and 057, and nothing else is granted.
//
// Placeholders: $1 the cutoff (rows older than it are eligible), $2 the
// batch size.
type target struct {
	db      string
	actions []string
	// fixedDays: the database enforces this age itself (fixedBy says
	// where); the class must agree.
	fixedDays int
	fixedBy   string

	// purge, archive-purge, purge-function: rows eligible now.
	count string
	// archive-purge: rows past the cutoff the purge keeps (held).
	held string
	// purge: one batch.
	purge string
	// archive-purge: one batch, returning (key, row as JSON).
	archive string
	// purge-function: returns the number of rows deleted.
	purgeFn string
	// blank-function: blanks one batch ($1 the cutoff, $2 the batch size)
	// and returns the number of rows blanked.
	blankFn string
	// blank-function: marks lapsed rows decided ($1 the batch size) before the
	// blank, and the count of rows waiting for it. A dry run only counts.
	expireFn    string
	expireCount string
	// heldCards: count and held take the cards a Zhen run names as $2, the
	// archive batch as $3 (read from unheaded_zhen first, heldCards in
	// run.go): one database per statement (ADR-149).
	heldCards bool

	// partition-check: the oldest value of the table's age column.
	oldest string
	// partition-check, a partitioned table: whether its default partition
	// holds a row.
	stray string
}

func (t target) allows(action string) bool { return slices.Contains(t.actions, action) }

var targets = map[string]target{
	// Operator-typed text; no archive (policy §3.9).
	"zhen_conversations": {
		db:      dbZhen,
		actions: []string{actionPurge},
		count:   `SELECT count(*) FROM zhen_conversations WHERE created_at < $1`,
		purge: `DELETE FROM zhen_conversations WHERE id IN (
		            SELECT id FROM zhen_conversations WHERE created_at < $1 ORDER BY created_at LIMIT $2)`,
	},
	// 033: purge_after = captured_at + 180 days, and zhen_captures_purge()
	// is the only delete path (quarantined captures go at once; a promoted
	// one stays while an export names it). The cutoff is informational.
	"zhen_captures": {
		db:        dbZhen,
		actions:   []string{actionPurgeFunction},
		fixedDays: 180,
		fixedBy:   "033's insert trigger sets purge_after",
		count:     `SELECT count(*) FROM zhen_captures WHERE quarantined OR (NOT promoted AND purge_after <= now())`,
		purgeFn:   `SELECT zhen_captures_purge()`,
	},
	// Soft-deleted cards (ADR-011 Q4 amendment). A card any agent run names
	// is held: runs are never deleted (032, 052). The runs are in
	// unheaded_zhen (ADR-149), so the held cards come in as a parameter.
	// Archived cards (archived_at) are not deleted cards.
	"kanban_tasks": {
		db:        dbApp,
		actions:   []string{actionArchivePurge},
		heldCards: true,
		count: `SELECT count(*) FROM kanban_tasks k
		         WHERE k.deleted_at < $1
		           AND NOT (k.id = ANY($2::text[]))`,
		held: `SELECT count(*) FROM kanban_tasks k
		        WHERE k.deleted_at < $1
		          AND k.id = ANY($2::text[])`,
		archive: `DELETE FROM kanban_tasks t WHERE t.id IN (
		              SELECT k.id FROM kanban_tasks k
		               WHERE k.deleted_at < $1
		                 AND NOT (k.id = ANY($3::text[]))
		               ORDER BY k.deleted_at LIMIT $2)
		          RETURNING t.id, to_jsonb(t)`,
	},
	// Zhen's confirmation queue: the row is the record of what was approved
	// and stays (031's triggers refuse a delete); a decided row's call text
	// goes. 057's trigger holds what may be blanked: decided at least a day
	// ago, never pending, nothing else on the row changed.
	"zhen_pending_confirmations": {
		db:      dbZhen,
		actions: []string{actionBlankFunction},
		// A pending row past expires_at counts from that moment (060).
		count: `SELECT count(*) FROM zhen_pending_confirmations
		         WHERE call_blanked_at IS NULL
		           AND ((status <> 'pending' AND decided_at < $1) OR (status = 'pending' AND expires_at < $1))`,
		expireCount: `SELECT count(*) FROM zhen_pending_confirmations WHERE status = 'pending' AND expires_at <= now()`,
		expireFn:    `SELECT zhen_confirm_expire($1)`,
		blankFn:     `SELECT zhen_confirm_blank($1, $2)`,
	},
	// The archive's own age (policy §3.4: one year).
	"retention_archive": {
		db:      dbOps,
		actions: []string{actionPurge},
		count:   `SELECT count(*) FROM retention_archive WHERE archived_at < $1`,
		purge: `DELETE FROM retention_archive WHERE id IN (
		            SELECT id FROM retention_archive WHERE archived_at < $1 ORDER BY archived_at LIMIT $2)`,
	},

	// Append-only history: rows are never deleted (015, 030, 032, 039);
	// retention for these is time partitions, detached and archived, once
	// ERDA 5.4's trigger fires. The job measures the trigger.
	"llm_requests": {
		db: dbOps, actions: []string{actionPartitionCheck},
		oldest: `SELECT min(occurred_at) FROM llm_requests`,
	},
	// By month since 061; 063's function moves a past month to the archive.
	"service_health_transitions": {
		db: dbOps, actions: []string{actionPartitionCheck},
		oldest: `SELECT min(transition_at) FROM service_health_transitions`,
		stray:  `SELECT EXISTS (SELECT transition_at FROM service_health_transitions_default)`,
	},
	"audit_events": {
		db: dbOps, actions: []string{actionPartitionCheck},
		oldest: `SELECT min(occurred_at) FROM audit_events`,
	},
	"compliance_findings_history": {
		db: dbOps, actions: []string{actionPartitionCheck},
		oldest: `SELECT min(changed_at) FROM compliance_findings_history`,
	},
	"deploy_history_transitions": {
		db: dbOps, actions: []string{actionPartitionCheck},
		oldest: `SELECT min(occurred_at) FROM deploy_history_transitions`,
	},
	"chaos_journal": {
		db: dbOps, actions: []string{actionPartitionCheck},
		oldest: `SELECT min(created_at) FROM chaos_journal`,
	},
	"zhen_agent_runs": {
		db: dbZhen, actions: []string{actionPartitionCheck},
		oldest: `SELECT min(claimed_at) FROM zhen_agent_runs`,
	},
	// 077: expected signals that stayed missing (ADR-116 R9). An audit
	// record: the grant is on seen_at alone, and no action deletes.
	"expectation_findings": {
		db: dbOps, actions: []string{actionPartitionCheck},
		oldest: `SELECT min(seen_at) FROM expectation_findings`,
	},
}

// sizeQuery reads a table's estimated live rows and total size; neither
// needs a grant on the table. $1 is the table name (from targets only).
// A partitioned table holds no rows itself: its partitions are summed.
const sizeQuery = `SELECT coalesce(sum(s.n_live_tup), 0)::bigint, coalesce(sum(pg_total_relation_size(t.relid)), 0)::bigint,
       c.relkind = 'p'
  FROM pg_class c
 CROSS JOIN LATERAL (SELECT c.oid AS relid WHERE c.relkind <> 'p'
                     UNION ALL
                     SELECT i.inhrelid FROM pg_inherits i WHERE i.inhparent = c.oid AND c.relkind = 'p') t
  LEFT JOIN pg_stat_user_tables s ON s.relid = t.relid
 WHERE c.oid = to_regclass('public.' || $1)
 GROUP BY c.oid, c.relkind`

// partitionsQuery lists a table's partitions: name, whether it is the default
// one, and the end of a timestamp range (NULL when the bound is anything else).
const partitionsQuery = `SELECT p.relname, pg_get_expr(p.relpartbound, p.oid) = 'DEFAULT',
       substring(pg_get_expr(p.relpartbound, p.oid) FROM $re$^FOR VALUES FROM \('[^']+'\) TO \('([0-9: +-]+)'\)$$re$)::timestamptz
  FROM pg_inherits i JOIN pg_class p ON p.oid = i.inhrelid
 WHERE i.inhparent = to_regclass('public.' || $1)
 ORDER BY p.relname`
