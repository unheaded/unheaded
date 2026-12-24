// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (c) 2026 Stevie Bellis.

// Package zhenmemory is how a stored memory is matched: one statement for the
// web UI's side note (cmd/zhen-app) and zhen-agentd's recall, so both rank
// alike. A match is shown to a person and never enters a prompt.
package zhenmemory

// MaxQueryBytes is the longest question that is matched. The daemon refuses a
// longer one; the web UI shows no side note for it.
const MaxQueryBytes = 512

// RecallSQL finds the memories whose question and answer together hold every
// word of $1 (plainto_tsquery joins them with AND and reads no operator), best
// rank first, then newest, at most $2. Database unheaded_zhen, role app_zhen.
const RecallSQL = `
		SELECT id, question, answer, COALESCE(source, ''), COALESCE(model, ''), created_at,
		       ts_rank(to_tsvector('english', question || ' ' || answer), plainto_tsquery('english', $1)) AS score
		  FROM zhen_memories
		 WHERE to_tsvector('english', question || ' ' || answer) @@ plainto_tsquery('english', $1)
		 ORDER BY score DESC, created_at DESC
		 LIMIT $2`
