#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# maintenance.sh — silence every notifying alert while you work on purpose
# (ADR-100). A reboot or a stack restart burns error budget like an outage
# does; telling yourself about it by mail is the self-made spam the policy
# exists to prevent.
#
#   scripts/monitoring/maintenance.sh 30m "reboot west for the kernel"
#   scripts/monitoring/maintenance.sh --planned 30m "reboot west"         # also a planned-stop mark, scope all
#   scripts/monitoring/maintenance.sh --planned=wotan 1h "wotan upgrade"  # mark one SLO or container
#   scripts/monitoring/maintenance.sh --list
#   scripts/monitoring/maintenance.sh --end      # end every maintenance silence (and planned-stop mark) now
#
# A silence only stops mail; the SLO budgets still burn. --planned also
# writes a planned-stop mark for the work's duration (planned-stop.sh,
# ADR-147 decision 4): every SLO counts those minutes as good, and
# ContainerStopped stays quiet for the marked scope.
#
# Silences urgency page and ticket (urgency none notifies no one anyway).
# Alerts still fire and show in Alertmanager and Grafana; only mail stops.
# The delivery canary (canary.alert of the policy) is left out: it is in no
# mail, and silenced it would read as a broken ticket route.
# Alertmanager's API is on 127.0.0.1:9093 on west (AM_URL to override).
#
# The duration is how long the work takes. A burn-rate tier keeps firing
# until its short window is clean again, so each silence runs a tail past
# it: pages 30m (medium tier), tickets 6h (steady tier). Ending the silence
# with the work mailed about the planned outage once it was over.
set -euo pipefail

AM_URL="${AM_URL:-http://127.0.0.1:9093}"
PREFIX="maintenance:"
# Longest short window per urgency (cmd/alert-policy tiers; its tests check).
PAGE_TAIL_MIN=30
TICKET_TAIL_MIN=360
# The canary's name, as the policy beside this script has it; "" without one.
CANARY="$(sed -n '/^canary:/,/^[^ #]/s/^  alert: *\([A-Za-z_][A-Za-z0-9_]*\).*/\1/p' \
	"$(dirname "$0")/../../observability/alerting/policy.yaml" 2>/dev/null | head -1)"
die() { echo "[FAIL] $*" >&2; exit 1; }
command -v curl >/dev/null || die "curl is required"
command -v python3 >/dev/null || die "python3 is required"

silences() { curl -fsS -m 5 "$AM_URL/api/v2/silences"; }

case "${1:-}" in
--list)
	silences | python3 -c '
import json, sys
for s in json.load(sys.stdin):
    if s["status"]["state"] == "active" and s["comment"].startswith(sys.argv[1]):
        print(s["id"], "until", s["endsAt"], "by", s["createdBy"], "-", s["comment"])' "$PREFIX"
	;;
--end)
	"$(dirname "$0")/planned-stop.sh" --end >/dev/null 2>&1 && echo "[ok] ended every planned-stop mark" ||
		echo "[warn] planned-stop marks not ended (planned-stop.sh --end needs sudo)"
	ids="$(silences | python3 -c '
import json, sys
for s in json.load(sys.stdin):
    if s["status"]["state"] == "active" and s["comment"].startswith(sys.argv[1]):
        print(s["id"])' "$PREFIX")"
	for id in $ids; do
		curl -fsS -m 5 -X DELETE "$AM_URL/api/v2/silence/$id" >/dev/null
		echo "[ok] ended $id"
	done
	[[ -n "$ids" ]] || echo "[ok] no maintenance silence active"
	;;
"" | -h | --help)
	sed -n '5,30p' "$0"
	;;
*)
	planned=""
	case "$1" in
	--planned) planned=all; shift ;;
	--planned=*) planned="${1#--planned=}"; shift ;;
	esac
	duration="${1:-}"
	reason="${2:-}"
	[[ "$duration" =~ ^[0-9]{1,6}[mh]$ ]] || die "duration like 30m or 2h, got '$duration'"
	[[ -n "$reason" ]] || die "say why: maintenance.sh $duration \"reason\""
	n=$((10#${duration%[mh]}))
	[[ "$duration" == *h ]] && secs=$((n * 3600)) || secs=$((n * 60))
	((secs <= 24 * 3600)) || die "at most 24h: a longer silence is a policy change (observability/alerting/policy.yaml)"
	if [[ -n "$planned" ]]; then # before anything is silenced
		"$(dirname "$0")/planned-stop.sh" --check "$duration" || die "no planned-stop mark can be that long; nothing silenced"
	fi
	silence() { # urgency, seconds
		body="$(python3 - "$1" "$2" "$PREFIX $reason" "${USER:-unknown}" "$CANARY" <<'PY'
import datetime, json, sys
urgency, secs, comment, who = sys.argv[1], int(sys.argv[2]), sys.argv[3], sys.argv[4]
canary = sys.argv[5]
matchers = [{"name": "urgency", "value": urgency, "isRegex": False, "isEqual": True}]
if canary and urgency == "ticket":
    matchers.append({"name": "alertname", "value": canary, "isRegex": False, "isEqual": False})
now = datetime.datetime.now(datetime.timezone.utc)
print(json.dumps({
    "matchers": matchers,
    "startsAt": now.isoformat(),
    "endsAt": (now + datetime.timedelta(seconds=secs)).isoformat(),
    "createdBy": who,
    "comment": comment,
}))
PY
)"
		curl -fsS -m 5 -X POST -H 'Content-Type: application/json' "$AM_URL/api/v2/silences" -d "$body" |
			python3 -c 'import json,sys; print(json.load(sys.stdin)["silenceID"])'
	}
	pid="$(silence page $((secs + PAGE_TAIL_MIN * 60)))"
	tid="$(silence ticket $((secs + TICKET_TAIL_MIN * 60)))" || die "pages are silenced ($pid), tickets are not: end it with $0 --end, or try again"
	echo "[ok] silenced for $duration of work: pages +${PAGE_TAIL_MIN}m ($pid), tickets +$((TICKET_TAIL_MIN / 60))h ($tid): $reason"
	if [[ -n "$planned" ]]; then
		"$(dirname "$0")/planned-stop.sh" "$planned" "$duration" ||
			die "silenced, but the planned-stop mark was not written: the SLO budgets will burn (run planned-stop.sh with sudo)"
	fi
	echo "     end early: $0 --end"
	;;
esac
