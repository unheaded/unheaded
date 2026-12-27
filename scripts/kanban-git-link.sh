#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
# kanban-git-link.sh — files commits under the Kanban cards they name (ADR-038).
#
# A commit names a card with a line of its own in the message,
#     Task: <the card's GUID>
# which scripts/git-hooks/commit-msg writes as a trailer when the author
# states a card. This script reads those lines from `git log --all` (it only
# reads git) and appends {hash, message, date} to that card's `commits` in
# kanban_tasks, once per commit: a second run links nothing twice. The card's
# modal on the board lists them.
#
# Usage: scripts/kanban-git-link.sh [--since=<when>] [--print]
#   --since=<when>  how far back to look, as git's --since (default: 1 month ago)
#   --print         print what would be linked, one line per card and commit
#                   (guid, hash, author date, subject; tab-separated), and
#                   touch no database
#
# The database is reached through psql, as:
#   KANBAN_LINK_PSQL   the command (words split on spaces), when set;
#   else               docker exec -i $DOCKER_PG_CONTAINER psql -U $WELL_USER -d $WELL_DB
#                      (defaults: unheaded-postgres, unheaded, unheaded_app)
# No value from a commit is ever written into SQL text: the statement is one
# constant, and guid, hash, date and subject are psql variables (-v), which
# psql quotes (:'name'). A subject is cut to 200 characters. Before
# 2026-12-22 the subject was pasted into the statement, so a commit subject
# with a quote in it broke the statement or became part of it.
#
# Exit: 0 when every statement ran (linked or not), 1 when psql or git failed, 2 on
# a usage mistake.
set -uo pipefail

SINCE='1 month ago'
PRINT=0
while (($#)); do
	case "$1" in
	--since=*) SINCE="${1#--since=}" ;;
	--since)
		if (($# < 2)); then
			echo "kanban-git-link: --since needs a value" >&2
			exit 2
		fi
		SINCE="$2"
		shift
		;;
	--print) PRINT=1 ;;
	*)
		echo "kanban-git-link: unknown option '$1'" >&2
		echo "usage: scripts/kanban-git-link.sh [--since=<when>] [--print]" >&2
		exit 2
		;;
	esac
	shift
done

top="$(git rev-parse --show-toplevel)" || exit 1
cd "$top" || exit 1

if [[ -n "${KANBAN_LINK_PSQL:-}" ]]; then
	read -r -a PSQL <<<"$KANBAN_LINK_PSQL"
else
	PSQL=(docker exec -i "${DOCKER_PG_CONTAINER:-unheaded-postgres}"
		psql -U "${WELL_USER:-unheaded}" -d "${WELL_DB:-unheaded_app}")
fi

# One statement for every link. RETURNING answers a row only when the card
# exists and did not have the commit yet.
SQL="UPDATE kanban_tasks
   SET commits = COALESCE(commits, '[]'::jsonb)
       || jsonb_build_array(jsonb_build_object(
              'hash', :'hash'::text, 'message', :'message'::text, 'date', :'date'::text))
 WHERE guid = :'guid'::uuid
   AND NOT COALESCE(commits, '[]'::jsonb)
           @> jsonb_build_array(jsonb_build_object('hash', :'hash'::text))
RETURNING id;"

GUID_LINE='^[Tt]ask:[[:space:]]*([0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12})[[:space:]]*$'

hashes="$(git log --all --since="$SINCE" --format=%H)" || { echo "kanban-git-link: git log failed" >&2; exit 1; }

linked=0
skipped=0
failed=0
while IFS= read -r hash; do
	[[ "$hash" =~ ^[0-9a-f]{40,64}$ ]] || continue
	subject="$(git log -1 --format=%s "$hash")"
	date="$(git log -1 --format=%aI "$hash")"
	subject="${subject:0:200}"
	# Every card the message names, each once.
	guids="$(git log -1 --format=%B "$hash" | while IFS= read -r line; do
		if [[ "$line" =~ $GUID_LINE ]]; then
			echo "${BASH_REMATCH[1],,}"
		fi
	done | sort -u)"
	[[ -n "$guids" ]] || continue
	while IFS= read -r guid; do
		if ((PRINT)); then
			printf '%s\t%s\t%s\t%s\n' "$guid" "$hash" "$date" "$subject"
			continue
		fi
		if out="$(printf '%s\n' "$SQL" | "${PSQL[@]}" -X -q -t -A -v ON_ERROR_STOP=1 \
			-v "guid=$guid" -v "hash=$hash" -v "date=$date" -v "message=$subject")"; then
			if [[ -n "$out" ]]; then
				linked=$((linked + 1))
				echo "  Linked: $hash -> $guid ($subject)"
			else
				skipped=$((skipped + 1))
			fi
		else
			failed=$((failed + 1))
			echo "kanban-git-link: psql failed for $hash -> $guid" >&2
		fi
	done <<<"$guids"
done <<<"$hashes"

((PRINT)) && exit 0
echo "Done. Linked: $linked, already linked or no such card: $skipped"
if ((failed)); then
	echo "kanban-git-link: psql failed $failed time(s)" >&2
	exit 1
fi
