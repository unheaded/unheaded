#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# test-alert-path.sh — the alert path end to end on throwaway containers
# (ADR-100, FND-001): Prometheus with the repo's prometheus.yml sends to
# Alertmanager with the generated alertmanager.yml, which hands pages and
# tickets to alert-mailer (built from this tree), which mails an SMTP sink
# (Mailpit). Pins the promises that keep the inbox small:
#
#   1. urgency none reaches no one
#   2. a page is mailed, once, with the SLO in the subject
#   3. a ticket is not mailed (it waits for the daily digest)
#   4. past the mailer's cap nothing is mailed; the cap is reported
#   5. a firing Prometheus rule reaches Alertmanager at all
#   6. a run day (mailer.run_days) raises the cap
#   7. the pipeline heartbeat reaches the mailer (policy.yaml pipeline:)
#   8. without Alertmanager's token nobody pages (WEBHOOK_TOKEN_FILE)
#   9. the delivery canary crosses the ticket route, is listed nowhere, and
#      leaves a receipt once the relay took the digest (policy.yaml canary:)
#  10. what a warden's beat says is missing is named in that digest, and a beat
#      that is old or never came is never "all present" (BEAT_HOSTS)
#
# The only edits to the repo's configs: Alertmanager's page group_wait and
# group_interval are shortened so this runs in minutes, and the policy's mode, caps and
# digest hour are set for the test (send, cap 2). Needs docker. Nothing touches the
# monitoring stack.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
AM_IMAGE="$(awk '/image: *prom\/alertmanager/ {print $2; exit}' "$REPO_ROOT/monitoring/docker-compose.yml")"
PROM_IMAGE="$(awk '/image: *prom\/prometheus/ {print $2; exit}' "$REPO_ROOT/monitoring/docker-compose.yml")"
SINK_IMAGE="axllent/mailpit:v1.27.10"
CURL_IMAGE="curlimages/curl:8.11.1"
[[ -n "$AM_IMAGE" && -n "$PROM_IMAGE" ]] || { echo "[FAIL] no prom/alertmanager or prom/prometheus image in monitoring/docker-compose.yml" >&2; exit 1; }
command -v docker >/dev/null || { echo "[FAIL] docker is required; this test does not pass by skipping" >&2; exit 2; }

# The mailer counts its cap by the day in the policy's timezone: a run (7
# minutes) across that midnight starts the count again and finds nothing held.
left=$(($(TZ=America/Chicago date -d 'tomorrow 00:00' +%s) - $(date +%s)))
if ((left < 600)); then
	echo "[wait] ${left}s to the mailer's midnight; starting after it"
	sleep $((left + 5))
fi

T="$(mktemp -d)"
NET="uh-alert-path-$$"
MAILER_IMAGE="unheaded/alert-mailer:path-test-$$" # its own: another run may build another tree
BUILD_IMAGE="unheaded/alert-mailer:path-test-build-$$"
cleanup() {
	docker rm -f "$NET-am" "$NET-sink" "$NET-mailer" "$NET-mailer2" "$NET-prom" \
		"$NET-warden-west" "$NET-warden-east" "$NET-mailer-east" "$NET-mailer-absent" >/dev/null 2>&1 || true
	docker network rm "$NET" >/dev/null 2>&1 || true
	docker volume rm "$NET-webhook" "$NET-beat" "$NET-state" "$NET-state-east" >/dev/null 2>&1 || true
	docker image rm "$MAILER_IMAGE" "$BUILD_IMAGE" >/dev/null 2>&1 || true
	rm -rf "$T"
}
trap cleanup EXIT
fail() { echo "[FAIL] $*" >&2; exit 1; }
api() { docker run --rm --network "$NET" "$CURL_IMAGE" -fsS "$@"; }
wait_for() { for _ in $(seq 1 60); do api "$1" >/dev/null 2>&1 && return 0; sleep 1; done; fail "$1 never answered"; }
mails() { api "http://$NET-sink:8025/api/v1/messages"; }

docker run --rm -v "$REPO_ROOT/monitoring/alertmanager:/c:ro" --entrypoint amtool "$AM_IMAGE" check-config /c/alertmanager.yml >/dev/null ||
	fail "the generated alertmanager.yml does not load"
echo "[ok] generated alertmanager.yml loads in $AM_IMAGE"

docker build -q -f "$REPO_ROOT/docker/alert-mailer/Dockerfile" -t "$MAILER_IMAGE" "$REPO_ROOT" >/dev/null
# The same build's first stage: it has the tree and a warm cache for the warden.
docker build -q --target builder -f "$REPO_ROOT/docker/alert-mailer/Dockerfile" -t "$BUILD_IMAGE" "$REPO_ROOT" >/dev/null

mkdir -p "$T/am" "$T/mailer" "$T/prom/rules" "$T/registry"
# Every route whose receiver is page gets the short timing, not only the first
# one: the generator puts per-rule routes ahead of the urgency="page" catch-all
# (2026-10-27), and a page route left at group_interval 5m holds the second
# batch below past this test's wait.
# Whatever its timing: the intrusion route waits 10s and 1m, the others 2m and 5m.
awk '/^    - receiver: /{rcv=$3} rcv=="page" && /^      group_wait: [0-9]+[smh]$/{sub(/[0-9]+[smh]$/,"1s")} rcv=="page" && /^      group_interval: [0-9]+[smh]$/{sub(/[0-9]+[smh]$/,"2s")} {print}' \
	"$REPO_ROOT/monitoring/alertmanager/alertmanager.yml" >"$T/am/alertmanager.yml"
pages="$(grep -c '^    - receiver: page$' "$T/am/alertmanager.yml")"
{ [[ "$pages" -ge 1 ]] && [[ "$(grep -c '^      group_wait: 1s$' "$T/am/alertmanager.yml")" -eq "$pages" ]] &&
	[[ "$(grep -c '^      group_interval: 2s$' "$T/am/alertmanager.yml")" -eq "$pages" ]]; } ||
	fail "page timing anchors missing in alertmanager.yml (want a group_wait and a group_interval on each of $pages page routes)"
# The urgency none alert of check 1 must fall to the default route, so its
# name is one the policy cannot promote: a promoted name has a route of its own
# to page or ticket whatever its urgency label says. Until 2026-11-18 this was
# HostDiskFull, which the policy promoted to a page on 2026-11-15.
NONE_ALERT="UhPathTestCause"
grep -q "alertname=\"$NONE_ALERT\"" "$T/am/alertmanager.yml" &&
	fail "$NONE_ALERT has a route of its own in alertmanager.yml; check 1 needs a name that only the default route takes"
# The policy refuses an hourly cap above the daily one (DP-710), so both go to
# 2. The hourly cap is read first; which of the two holds a mail back is
# cmd/alert-mailer's unit tests. Here: two mails leave, the rest are held.
# This test is of the page path (rule, Alertmanager, webhook, relay), so the
# copy runs with delivery: immediate whatever the repository's policy says;
# delivery: digest (one mail a day) is cmd/alert-mailer's unit tests.
# The digest goes every day (daily_line: always), so its hour is moved out of
# the way: after noon it would be a mail more than each check counts. Checks 9
# and 10 set it to 00:00, which is always past, and start the mailers again.
sed -e 's/^  mode: dry-run$/  mode: send/' -e 's/^  max_per_day: [0-9]*$/  max_per_day: 2/' \
	-e 's/^  max_per_hour: [0-9]*$/  max_per_hour: 2/' -e 's/^  delivery: [a-z]*$/  delivery: immediate/' \
	-e 's/^  digest_at: "[0-9:]*"$/  digest_at: "23:59"/' -e 's/^  daily_line: [a-z-]*$/  daily_line: always/' \
	"$REPO_ROOT/observability/alerting/policy.yaml" >"$T/mailer/policy.yaml"
{ grep -q '^  mode: send$' "$T/mailer/policy.yaml" && grep -q '^  max_per_day: 2$' "$T/mailer/policy.yaml" &&
	grep -q '^  max_per_hour: 2$' "$T/mailer/policy.yaml" && grep -q '^  delivery: immediate$' "$T/mailer/policy.yaml" &&
	grep -q '^  digest_at: "23:59"$' "$T/mailer/policy.yaml" && grep -q '^  daily_line: always$' "$T/mailer/policy.yaml"; } ||
	fail "policy anchors missing (want mode, max_per_day, max_per_hour, delivery, digest_at and daily_line lines in the mailer block)"
# The canary as the policy names it, at the urgency its generated rule fires with.
CANARY="$(awk '/^canary:/{c=1; next} /^[^ #]/{c=0} c && $1=="alert:"{print $2; exit}' "$REPO_ROOT/observability/alerting/policy.yaml")"
CANARY_RULE="$REPO_ROOT/monitoring/prometheus/rules/delivery-canary.yml"
canary_urgency="$(awk '$1=="urgency:"{print $2; exit}' "$CANARY_RULE")"
{ [[ -n "$CANARY" && -n "$canary_urgency" ]] && grep -q "alert: $CANARY\$" "$CANARY_RULE"; } ||
	fail "promise 9 (the delivery canary): policy.yaml names no canary.alert, or delivery-canary.yml is not its rule"
# A registry of three signals on west, two of which nobody writes, and one on
# east that is there. The wardens of check 10 look at them.
cat >"$T/registry/expectations.yaml" <<'REGISTRY'
schema: unheaded.monitoring.expectations/v1
defaults:
  heartbeat_max_silence: 10m
  timer_factor: 2
  daily_max_silence: 26h
  ready_max_silence: 5m
  gap_max_age: 30d
  review_after: 90d
  host_up_limit: 14d
  ceilings: {scrape: 1d, series: 1d, unit: 1d, container: 1d, artifact: 30d, ready: 1d, page: 1d, log-source: 14d, volume: 1d, job: 14d, heartbeat: 1d, delivery: 3d, stated: 7d}
  volume: {below: 0.10, of: median, over: 7d, min_days: 4}
hosts:
  west: {warden: live}
  east: {warden: live}
include: {log_sources: sources.yaml}
expectations:
  - {signal: west/file/uh-there, host: west, kind: file, match: /beat/watched/there, cadence: 1d, max_silence: 2d, produced_by: uh-path-test, absence: the file that is there is gone, owner: stevie, runbook: wiki/Alerting.md#the-daily-line}
  - {signal: west/file/uh-gone-one, host: west, kind: file, match: /beat/watched/one, cadence: 1d, max_silence: 2d, produced_by: uh-path-test, absence: the first file is written by nobody, owner: stevie, runbook: wiki/Alerting.md#the-daily-line}
  - {signal: west/file/uh-gone-two, host: west, kind: file, match: /beat/watched/two, cadence: 1d, max_silence: 2d, produced_by: uh-path-test, absence: the second file is written by nobody, owner: stevie, runbook: wiki/Alerting.md#the-daily-line}
  - {signal: east/file/uh-there, host: east, kind: file, match: /beat/watched/there, cadence: 1d, max_silence: 2d, produced_by: uh-path-test, absence: the file that is there is gone, owner: stevie, runbook: wiki/Alerting.md#the-daily-line}
REGISTRY
cat >"$T/registry/sources.yaml" <<'SOURCES'
schema: unheaded.logging.sources/v1
sources:
  - {id: west/uh-none, host: west, kind: file, match: /var/log/uh-none, retention: operational, max_silence: 1h, canary: logger, owner: stevie, status: "excluded:no log is read in this test", since: "2026-12-28"}
SOURCES
chmod -R a+rX "$T"

docker network create "$NET" >/dev/null
# The webhook token as the stack's volume-init makes it: one random token, two
# copies, the mailer's readable by the mailer alone. The generated
# alertmanager.yml reads its copy at /run/alert-webhook/alertmanager.token; with
# no such file Alertmanager hands nothing over and no page is ever mailed.
TOK="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
[[ "${#TOK}" -eq 64 ]] || fail "no random token"
docker volume create "$NET-webhook" >/dev/null
docker run --rm --user 0 --network none -e TOK="$TOK" -v "$NET-webhook:/w" --entrypoint sh "$CURL_IMAGE" -ec \
	'umask 077; printf "%s\n" "$TOK" >/w/alertmanager.token; printf "%s\n" "$TOK" >/w/mailer.token
	chmod 0444 /w/alertmanager.token; chmod 0400 /w/mailer.token; chown 16710:16710 /w/mailer.token' ||
	fail "the webhook token volume could not be made"
authed() { api -H "Authorization: Bearer $TOK" "$@"; }
# What a beat needs (check 10): the warden and the tools that make its key and
# the certificates of the listener and of the wardens, all from this tree; the
# state of the two mailers
# that are started again, so it is on a volume and not on a tmpfs.
docker volume create "$NET-beat" >/dev/null
docker volume create "$NET-state" >/dev/null
docker volume create "$NET-state-east" >/dev/null
docker run --rm --network none -v "$NET-beat:/beat" -v "$NET-state:/state" -v "$NET-state-east:/state-east" --entrypoint sh "$BUILD_IMAGE" -ec \
	'mkdir /beat/bin /beat/watched; echo there >/beat/watched/there
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /beat/bin/ ./cmd/warden ./cmd/unheaded-keygen ./cmd/cert-gen
	for h in west east; do /beat/bin/unheaded-keygen -dir /beat/keys -trust-dir /beat/trust "warden-$h"; done
	/beat/bin/cert-gen -out /beat/tls -services alert-mailer,warden; rm /beat/tls/*ca-key.pem
	chown -R 16710:16710 /beat /state /state-east' >"$T/beat.log" 2>&1 ||
	fail "the wardens, their keys and the beats' certificate could not be made: $(tail -5 "$T/beat.log")"
# beats HOST: the settings of a mailer on HOST that hears HOST's warden.
beats() {
	BEATS=(-e ALERT_MAILER_HOST="$1" -e BEAT_HOSTS="$1" -e AUTH_ALLOW_CALLERS="warden-$1" -e AUTH_TRUST_DIR=/beat/trust
		-e UNHEADED_TLS_CA_CERT=/beat/tls/ca.pem -e BEAT_TLS_CERT=/beat/tls/alert-mailer.pem -e BEAT_TLS_KEY_FILE=/beat/tls/alert-mailer-key.pem
		-e BEAT_INTERVAL=10s -e BEAT_MIN_INTERVAL=5s
		-e ALERT_MAILER_REGISTRY=/registry/expectations.yaml -e ALERT_MAILER_LOG_SOURCES=/registry/sources.yaml
		-v "$NET-beat:/beat:ro" -v "$T/registry:/registry:ro")
}
# warden HOST MAILER: HOST's warden, on the loopback of its own host's mailer.
warden() {
	docker run -d --name "$NET-warden-$1" --network "container:$2" --read-only --tmpfs /var/lib/unheaded:uid=16710 \
		-v "$NET-beat:/beat:ro" -v "$T/registry:/registry:ro" --entrypoint /beat/bin/warden "$MAILER_IMAGE" run --host "$1" --interval 1s \
		--registry /registry/expectations.yaml --log-sources /registry/sources.yaml --file-roots /beat/watched \
		--state-dir /var/lib/unheaded --textfile-dir /var/lib/unheaded --user-units "" --relay-metrics "" \
		--beat-to "$1=127.0.0.1:19133" --beat-interval 10s --beat-timeout 1s --beat-again 1s \
		--beat-key "/beat/keys/warden-$1.key" --ca /beat/tls/ca.pem \
		--cert /beat/tls/warden.pem --key /beat/tls/warden-key.pem >/dev/null
}
docker run -d --name "$NET-sink" --network "$NET" "$SINK_IMAGE" >/dev/null
# Plaintext, no login: the sink has no TLS. STARTTLS and the login are the
# default and are covered by cmd/alert-mailer's tests.
beats west
docker run -d --name "$NET-mailer" --network "$NET" --network-alias alert-mailer --read-only -v "$NET-state:/var/lib/alert-mailer" "${BEATS[@]}" \
	-e SMTP_SMARTHOST="$NET-sink:1025" -e SMTP_STARTTLS=false -e ALERT_MAIL_FROM=alerts@example.org -e ALERT_MAIL_TO=ops@example.org \
	-e WEBHOOK_TOKEN_FILE=/run/alert-webhook/mailer.token -v "$NET-webhook:/run/alert-webhook:ro" \
	-v "$T/mailer/policy.yaml:/etc/alert-mailer/policy.yaml:ro" "$MAILER_IMAGE" >/dev/null
# East's mailer takes no alert here. Its digest goes to an address of its own.
beats east
docker run -d --name "$NET-mailer-east" --network "$NET" --read-only -v "$NET-state-east:/var/lib/alert-mailer" "${BEATS[@]}" \
	-e SMTP_SMARTHOST="$NET-sink:1025" -e SMTP_STARTTLS=false -e ALERT_MAIL_FROM=alerts@example.org -e ALERT_MAIL_TO=east@example.org \
	-v "$T/mailer/policy.yaml:/etc/alert-mailer/policy.yaml:ro" "$MAILER_IMAGE" >/dev/null
docker run -d --name "$NET-am" --network "$NET" --network-alias alertmanager -v "$T/am:/etc/alertmanager:ro" \
	-v "$NET-webhook:/run/alert-webhook:ro" "$AM_IMAGE" \
	--config.file=/etc/alertmanager/alertmanager.yml --storage.path=/tmp >/dev/null
wait_for "http://$NET-sink:8025/api/v1/messages"
wait_for "http://$NET-mailer:19130/health"
wait_for "http://$NET-am:9093/-/ready"

# 10, first part: while east's beat is fresh its mailer says "all present", so
# that these words are what an old beat takes away. Then the warden is killed:
# it says no goodbye.
wait_for "http://$NET-mailer-east:19130/health"
warden east "$NET-mailer-east"
line=""
for _ in $(seq 1 30); do
	line="$(api "http://$NET-mailer-east:19130/v1/line" 2>/dev/null || true)"
	grep -q 'Checked 1 expected signals on east\. All present\.' <<<"$line" && break
	sleep 1
done
grep -q 'Checked 1 expected signals on east\. All present\.' <<<"$line" ||
	fail "promise 10 (the beat's line): a fresh beat with nothing missing does not read as all present: $line; the warden: $(docker logs "$NET-warden-east" 2>&1 | tail -3)"
docker rm -f "$NET-warden-east" >/dev/null

post() { api -X POST -H 'Content-Type: application/json' "http://$NET-am:9093/api/v2/alerts" -d "$1" >/dev/null; }
now="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
alert() { printf '{"labels":{"alertname":"%s","slo":"%s","urgency":"%s","tier":"fast"},"annotations":{"summary":"%s"},"startsAt":"%s"}' "$1" "$2" "$3" "$1 $2" "$now"; }
post "[$(alert "$NONE_ALERT" "" none),$(alert ErrorBudgetBurn wotan page),$(alert ErrorBudgetBurn overlay ticket),$(alert "$CANARY" "" "$canary_urgency")]"
canary_fired="$(date -d "$now" +%s)"

msgs=""
for _ in $(seq 1 60); do
	msgs="$(mails 2>/dev/null || true)"
	grep -q 'error budget burning' <<<"$msgs" && break
	sleep 1
done
grep -q '"Subject":"\[page\] wotan: error budget burning"' <<<"$msgs" || fail "no page mail for wotan within 60s: $msgs"
grep -q '"Address":"ops@example.org"' <<<"$msgs" || fail "mail not addressed to ops@example.org"
sleep 8
msgs="$(mails)"
[[ "$(grep -o '"Subject":"[^"]*"' <<<"$msgs" | wc -l)" -eq 1 ]] || fail "expected exactly one mail (the page): $(grep -o '"Subject":"[^"]*"' <<<"$msgs")"
grep -q "$NONE_ALERT" <<<"$msgs" && fail "an urgency none alert was mailed"
# Tickets go to the mailer after their own group_wait (1m).
for _ in $(seq 1 90); do
	status="$(authed "http://$NET-mailer:19130/v1/status")"
	grep -q '"open_tickets":[1-9]' <<<"$status" && break
	sleep 1
done
grep -q '"open_tickets":2' <<<"$status" && fail "promise 9 (the delivery canary): it is counted as an open ticket: $status"
grep -q '"open_tickets":1' <<<"$status" || fail "the ticket is not waiting for the digest: $status"
subjects="$(mails | grep -o '"Subject":"[^"]*"')"
[[ "$(wc -l <<<"$subjects")" -eq 1 ]] || fail "mails besides the page (a ticket or an urgency none alert): $subjects"
echo "[ok] one page mailed; urgency none mailed to no one; the ticket waits for the digest"

# 8. The same page, straight to the mailer with no token or a wrong one, is
# refused and mails no one.
for hdr in "X-None: 1" "Authorization: Bearer $(printf '%064d' 0)"; do
	code="$(docker run --rm --network "$NET" "$CURL_IMAGE" -s -o /dev/null -w '%{http_code}' -X POST -H "$hdr" -H 'Content-Type: application/json' \
		"http://$NET-mailer:19130/v1/alerts/page" -d "{\"version\":\"4\",\"alerts\":[{\"status\":\"firing\",\"labels\":{\"alertname\":\"UhNoToken\",\"urgency\":\"page\"},\"annotations\":{\"summary\":\"no token\"},\"startsAt\":\"$now\"}]}")"
	[[ "$code" == 401 ]] || fail "a page without Alertmanager's token got $code, want 401"
done
sleep 2
msgs="$(mails)" || fail "the sink does not say what was mailed"
grep -q UhNoToken <<<"$msgs" && fail "a page without Alertmanager's token was mailed"
echo "[ok] without Alertmanager's token the mailer refuses a page"

# Two more SLOs start burning: the cap (2) lets one through and holds one.
post "[$(alert ErrorBudgetBurn wotan page),$(alert ErrorBudgetBurn well page)]"
sleep 3
post "[$(alert ErrorBudgetBurn wotan page),$(alert ErrorBudgetBurn well page),$(alert ErrorBudgetBurn dashboard page)]"
for _ in $(seq 1 30); do
	status="$(authed "http://$NET-mailer:19130/v1/status")"
	grep -q '"held_today":[1-9]' <<<"$status" && break
	sleep 1
done
grep -q '"held_today":[1-9]' <<<"$status" || fail "nothing held back by the cap: $status"
n="$(mails | grep -o '"Subject":"[^"]*"' | wc -l)"
[[ "$n" -eq 2 ]] || fail "$n mails with max_per_day 2 and max_per_hour 2"
echo "[ok] the cap holds: 2 mails, the rest held back and counted"

# 9 and 10: the day's digest. The mailers are started again with the digest
# due, each with what it remembers. A mailer that takes beats and has heard none
# since its start waits for them until its next tick, a minute on; checks 5 and 7
# run in that minute. West hears its warden, east's was killed above, and the
# third mailer is east's too and never had one.
docker exec "$NET-mailer" test ! -e /var/lib/alert-mailer/receipts.jsonl || fail "promise 9 (the delivery canary): a receipt before any digest"
sed 's/^  digest_at: "23:59"$/  digest_at: "00:00"/' "$T/mailer/policy.yaml" >"$T/mailer/policy-digest.yaml"
grep -q '^  digest_at: "00:00"$' "$T/mailer/policy-digest.yaml" || fail "the digest hour was not set"
cat "$T/mailer/policy-digest.yaml" >"$T/mailer/policy.yaml" # in place: the mailers mount this file
docker restart "$NET-mailer" "$NET-mailer-east" >/dev/null
beats east
docker run -d --name "$NET-mailer-absent" --network "$NET" --read-only --tmpfs /var/lib/alert-mailer:uid=16710 "${BEATS[@]}" \
	-e SMTP_SMARTHOST="$NET-sink:1025" -e SMTP_STARTTLS=false -e ALERT_MAIL_FROM=alerts@example.org -e ALERT_MAIL_TO=absent@example.org \
	-v "$T/mailer/policy.yaml:/etc/alert-mailer/policy.yaml:ro" "$MAILER_IMAGE" >/dev/null
wait_for "http://$NET-mailer:19130/health"
warden west "$NET-mailer"

# Prometheus -> Alertmanager with the repo's prometheus.yml.
cp "$REPO_ROOT/monitoring/prometheus/prometheus.yml" "$T/prom/"
cp "$REPO_ROOT/monitoring/prometheus/rules/alert-pipeline-heartbeat.yml" "$T/prom/rules/"
cat >"$T/prom/rules/uh-path-test.yml" <<'RULES'
groups:
  - name: uh-path-test
    interval: 5s
    rules:
      - alert: UhPromToAlertmanager
        expr: vector(1)
        labels:
          urgency: none
RULES
chmod -R a+rX "$T/prom"
docker run -d --name "$NET-prom" --network "$NET" -v "$T/prom:/etc/prometheus:ro" "$PROM_IMAGE" \
	--config.file=/etc/prometheus/prometheus.yml --storage.tsdb.path=/tmp >/dev/null
got=""
for _ in $(seq 1 60); do
	got="$(api "http://$NET-am:9093/api/v2/alerts" 2>/dev/null || true)"
	grep -q UhPromToAlertmanager <<<"$got" && break
	sleep 1
done
grep -q UhPromToAlertmanager <<<"$got" || fail "a firing rule never reached Alertmanager: monitoring/prometheus/prometheus.yml must send alerts to alertmanager:9093"
echo "[ok] a firing rule in monitoring/prometheus reaches Alertmanager"

# 7. The route reaches the mailer (ADR-116 R4, policy.yaml pipeline:): the
# repo's AlertPipelineHeartbeat, through the generated pipeline route, sets
# the mailer's receipt gauge. The silent and back mails are cmd/alert-mailer's
# unit tests and the live drill (Step 332).
seen=""
for _ in $(seq 1 150); do
	seen="$(api "http://$NET-mailer:19130/metrics" 2>/dev/null | awk '/^unheaded_alert_mailer_pipeline_last_seen_timestamp_seconds / {print $2}')"
	[[ -n "$seen" && "$seen" != "0" ]] && break
	sleep 1
done
[[ -n "$seen" && "$seen" != "0" ]] || fail "no pipeline receipt reached the mailer within 150s (gauge: ${seen:-absent}): check the pipeline route in alertmanager.yml"
echo "[ok] AlertPipelineHeartbeat reaches the mailer's pipeline receipt"

# digest_to ADDRESS: the digest mailed to it, as the relay was given it.
digest_to() {
	local id=""
	for _ in $(seq 1 100); do
		id="$(api "http://$NET-sink:8025/api/v1/search?query=to:$1%20subject:digest" 2>/dev/null | grep -o '"ID":"[^"]*"' | cut -d'"' -f4 || true)"
		[[ -n "$id" ]] && break
		sleep 1
	done
	[[ -n "$id" && "$id" != *$'\n'* ]] || { echo "no digest, or more than one, to $1 (ids: ${id:-none})"; return 1; }
	api "http://$NET-sink:8025/api/v1/message/$id/raw" | tr -d '\r'
}

# 9. The canary came with the ticket above, by the same route. The digest lists
# the ticket and says nothing of the canary; the receipt holds the digest's own
# Message-ID and the canary's times.
p9="promise 9 (the delivery canary)"
digest="$(digest_to ops@example.org)" || fail "$p9: $digest"
grep -q 'ErrorBudgetBurn overlay' <<<"$digest" || fail "$p9: the ticket that came with it is not in the digest: $digest"
grep -qi canary <<<"$digest" && fail "$p9: the digest speaks of it: $digest"
id="$(sed -n 's/^Message-ID: <\([0-9a-f]*\)@.*/\1/p' <<<"$digest")"
receipts=""
for _ in $(seq 1 10); do # the receipt is written after the relay's yes
	receipts="$(docker exec "$NET-mailer" cat /var/lib/alert-mailer/receipts.jsonl 2>/dev/null || true)"
	[[ -n "$receipts" ]] && break
	sleep 1
done
[[ -n "$id" && "$(wc -l <<<"$receipts")" -eq 1 && "$receipts" == *"\"message_id\":\"$id\""* ]] ||
	fail "$p9: the relay took the digest ${id:-with no id} and there is no one receipt of it: ${receipts:-none}"
grep -Eq "\"canary_fired\":$canary_fired,\"canary_seen\":[1-9]" <<<"$receipts" ||
	fail "$p9: the receipt does not say that it came by the ticket route (fired $canary_fired): $receipts"
echo "[ok] the delivery canary crosses the ticket route, is listed nowhere and is in the digest's receipt"

# 10. The same digest names what west's warden found missing. East's two say
# that nothing is known, and why, and not that all is present.
p10="promise 10 (the beat's line)"
for want in '^Subject: \[digest\] .*, 2 missing' '^Checked 3 expected signals on west\. 2 missing\.$' '^- west/file/uh-gone-one, since ' '^- west/file/uh-gone-two, since '; do
	grep -q "$want" <<<"$digest" || fail "$p10: two signals are missing on west and the digest has no line '$want': $digest"
done
for case in "east|has not reported since" "absent|has not reported yet"; do
	digest="$(digest_to "${case%%|*}@example.org")" || fail "$p10: $digest"
	grep -qi 'all present' <<<"$digest" && fail "$p10: \"all present\" over a beat that ${case#*|}: $digest"
	{ grep -q "^east's warden ${case#*|}.*: nothing is known about east's signals\.$" <<<"$digest" && grep -q '^Subject: .*, east not known' <<<"$digest"; } ||
		fail "$p10: the digest does not say that east's warden ${case#*|}: $digest"
done
echo "[ok] two missing signals are named in the digest; an old beat and none at all are never \"all present\""

# 6. A run day raises the cap (ADR-147 decision 2, mailer.run_days): a second
# mailer, cap 2, with today listed at 3, takes three distinct pages straight
# on its webhook and mails all three.
today="$(TZ=America/Chicago date +%F)"
sed -e 's/^  mode: dry-run$/  mode: send/' -e 's/^  max_per_day: [0-9]*$/  max_per_day: 2/' -e 's/^  max_per_hour: [0-9]*$/  max_per_hour: 2/' \
	-e 's/^    max_per_day: [0-9]*$/    max_per_day: 3/' -e 's/^    max_per_hour: [0-9]*$/    max_per_hour: 3/' \
	-e "s/^    dates: \[\]\$/    dates: [\"$today\"]/" -e 's/^  delivery: [a-z]*$/  delivery: immediate/' \
	-e 's/^  digest_at: "[0-9:]*"$/  digest_at: "23:59"/' \
	"$REPO_ROOT/observability/alerting/policy.yaml" >"$T/mailer/policy-runday.yaml"
{ grep -q '^  mode: send$' "$T/mailer/policy-runday.yaml" && grep -q '^  max_per_day: 2$' "$T/mailer/policy-runday.yaml" &&
	grep -q '^  delivery: immediate$' "$T/mailer/policy-runday.yaml" && grep -q '^  digest_at: "23:59"$' "$T/mailer/policy-runday.yaml" &&
	grep -q '^    max_per_day: 3$' "$T/mailer/policy-runday.yaml" && grep -q "^    dates: \[\"$today\"\]\$" "$T/mailer/policy-runday.yaml"; } ||
	fail "run_days anchors missing in policy.yaml (want mode send, run_days max_per_day and dates: [])"
chmod a+r "$T/mailer/policy-runday.yaml"
docker run -d --name "$NET-mailer2" --network "$NET" --read-only --tmpfs /var/lib/alert-mailer:uid=16710 \
	-e SMTP_SMARTHOST="$NET-sink:1025" -e SMTP_STARTTLS=false -e ALERT_MAIL_FROM=alerts@example.org -e ALERT_MAIL_TO=ops@example.org \
	-v "$T/mailer/policy-runday.yaml:/etc/alert-mailer/policy.yaml:ro" "$MAILER_IMAGE" >/dev/null
wait_for "http://$NET-mailer2:19130/health"
before="$(mails | grep -o '"Subject":"[^"]*"' | wc -l)"
for i in 1 2 3 4; do
	api -X POST -H 'Content-Type: application/json' "http://$NET-mailer2:19130/v1/alerts/page" \
		-d "{\"version\":\"4\",\"alerts\":[{\"status\":\"firing\",\"labels\":{\"alertname\":\"UhRunDay$i\",\"urgency\":\"none\"},\"annotations\":{\"summary\":\"run day $i\"},\"startsAt\":\"$now\"}]}" >/dev/null
done
sleep 3
after="$(mails | grep -o '"Subject":"[^"]*"' | wc -l)"
[[ $((after - before)) -eq 3 ]] || fail "run day: $((after - before)) mails from cap 2 raised to 3 on $today (want 3)"
grep -q '"max_per_day":3' <<<"$(api "http://$NET-mailer2:19130/v1/status")" || fail "run day: /v1/status does not show the raised cap"
echo "[ok] a run day raises the cap: 3 mails with max_per_day 2 and run_days.max_per_day 3"
echo "[PASS] alert path: 10 checks"
