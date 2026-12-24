<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# S-ADMIN-PAGE BATTLE PLAN: 14 Phases, 296 Steps

**Date**: 2026-12-24
**Status**: Not to be executed. ADR-112's plan freeze holds and ADR-139 stays Proposed. Stevie asked on 2026-12-24 for this plan to be written so the work is ready the day the freeze lifts for it. Phase 0 re-reads the state before anything is built.
**Sprint**: S-ADMIN-PAGE. ADR-139 (his pitches of 2026-11-11 and 2026-11-27): one administration page, reached from the dashboard, Kanban and Zhen, for users, roles, password resets and mail settings shared with the alert mailer; Kanban's "Request changes" then tells the card's owner; a card is Done only after a review by an admin or its owner.
**Prerequisite**: his word that the freeze lifts for this plan (Step 1); develop clean; sessions in the Well on every front that will link to the page (ADR-114 N5; `feat/r5-sessions` merged); S-KEY-GATE's drill done before Phase 12's attended steps (Q2). Rounds 1 to 3 of the asks answered or taken on their recommendations.
**Target**:
- An admin opens one page on the dashboard's origin and creates, disables and re-enables people, gives and takes roles, sets a contact address and starts a password reset. Kanban and Zhen link to that page. The page holds no power: each change is a call to a small admin API on the service that owns the thing, which checks the caller, the person, a fresh touch of the security key, and writes who, what, before and after.
- Mail has one place: the relay account, recipients, the dry-run switch and the caps are read and set on the page, stored in the Well, used by the alert mailer. The relay password is never shown, never stored in the Well, and never set from the page.
- A person can change their own password; an admin can reset another's; a reset by mail exists, off as shipped.
- A Kanban card reaches Done only from Review, through Approve, by an admin or the card's owner. The Well refuses any other writer. "Request changes" reaches the owner in the day's mail.
- Nothing above weakens a rule that already has a home: the first admin and the second factor stay on the host, and every page action has a host command that does the same.
**Estimated duration**: 10 agent-nights of building (5 nights of wall time with two lanes), 1 night for the whole attack and the last merge, 1 night of the coordinator's root steps on west, 3 days in which the review rule only warns, then two sittings, about 2.5 hours of Stevie's time. Teams (Phase 9) are 1 of the 10 and can be left out. Appendix D has the nights.
**Agent strategy**: one coordinator; nine build agents, one phase each, at most two at a time, each in its own worktree; one fresh reviewer per phase, never beside a heavy run; the coordinator alone merges, runs the whole suite and touches a host.
**Commit cadence**: at every exit gate and every 5 steps; signed, or `--no-gpg-sign` when gpg is locked (listed for a re-sign before the push); files by name; never pushed.
**Stuck protocol**: skip after three times a step's estimate or two failed debug attempts; mark `[STUCK]`, commit, go on with the next independent phase. On a host, stuck means the step's undo first, then the mark.

Everything merges dark. With no new key set, the issuer serves no admin route, the mailer opens no new listener, and an existing board's review rule is `off`.

## Sources read

| Source | What it gave |
|---|---|
| `docs/adr/ADR-139-shared-admin-page.md` | the pitch, four addenda, questions 1 to 10, the two answers of 2026-12-02 |
| ADR-140 | what comes after: `notify.*` on Wotan carrying ids only, a relay to the browser; mail "configured on ADR-139's admin page" |
| ADR-114 | decisions of 2026-11-03 (parked but N5); first admin on the host; recovery on the host; N5 as built and its nine choices |
| ADR-103 | the issuer, service tokens, the `act` claim, API keys, the BFF |
| ADR-157, `cmd/unheaded-auth/mfa_assert.go`, `cmd/zhen-agentd/revert_api.go` | the key gate as built; a touch for one action asked by a named service; the check "a named front, acting for an admin with `hwk`" |
| ADR-158, migrations 068 to 070 and 073 | the `identity` schema in `unheaded_config`; local users stay in the file; e-mail is never an identity |
| ADR-165 | one implementation per security decision, one home per fact |
| ADR-038, `cmd/kanban-app`, `pkg/zhenagent`, `cmd/zhen-agentd`, `cmd/zhen-claude/review_cmd.go` | the card, its writers, how Done is set today |
| `cmd/dashboard-backend`, `pkg/bff`, `cmd/zhen-ui-front` | sessions, CSRF, the role table, the executor proxy, the menu |
| `cmd/alert-mailer`, `observability/alerting/policy.yaml`, `wiki/Alerting.md` | where mail settings come from, the caps, the digest rule |
| `pkg/auth/rbac.go`, `pkg/audit/storage`, migration 022 | the roles in code; `audit_events` |
| `db/migrations/MANIFEST`, `wiki/The-Well.md`, `scripts/well/` | how a migration, a role and a proof script are added |
| `~/.local/state/unheaded/round5/r5-sessions-report.md` | migration 076; the Zhen front logs people in through `pkg/bff` |

## State found (2026-12-24, develop `14a48116f`; read, not run)

| # | Reading | Value |
|---|---|---|
| F1 | The issuer's routes (`cmd/unheaded-auth/issuer.go:394-420`) | login, key step, enrolment, `/mfa/assert/begin\|verify`, `/authorize`, `/token`, federation, SCIM. No route creates or changes a local user |
| F2 | The host commands (`usercmd.go`, `keycmd.go`) | `user add`, `list`, `del`, `key list\|del\|enrol-code`, `mfa reset`. No `passwd`, no `disable`, no `roles`. A password is reset today by `user del` then `user add`, which drops the person's enrolled keys |
| F3 | Local users | the users file only: JSON, 0600, `username`, `argon2id_hash`, `roles`, `webauthn[]`, `mfa_reset_at`; unknown fields refused; no address, no disabled mark; at most 1000 |
| F4 | Federated users | the Well, `unheaded_config.identity` (`users`, `user_roles`, `user_keys`, `provider_state`, `events`), login role `identity_svc`; opened only when a providers file exists |
| F5 | Roles in code (`pkg/auth/rbac.go:17-24`) | `admin`, `operator`, `observer`, `service`, `guest`, `viewer`. A person may hold five; `service` is refused for a person. The ADR's "viewer, operator, admin" is older than the code |
| F6 | The key gate | built, merged, installed nowhere until his drill. One route checks `hwk` (the executor revert). A front keeps a session's `amr` in memory: after a restart it reads password-only |
| F7 | Sessions | in the Well for dashboard, Kanban, wiki (live); Tyrin and the Zhen front on `feat/r5-sessions` (migration 076, not merged). `unheaded session revoke-all --subject` exists. The issuer can end a federated person's sessions (070) and nobody else's |
| F8 | Audit | the issuer writes no row to `audit_events` and publishes nothing on Wotan. `ops.login_events`, which ADR-139 question 5 names, does not exist. `identity.events` holds a hashed subject and nine kinds, for federated people only |
| F9 | Lockout (`lockout.go`) | 12 failures per name and address, 30 per address, 10 minutes, in memory; no lock on a name across addresses; no unlock command; a restart clears it |
| F10 | Mail settings | relay host, account, sender and recipients from the environment (`monitoring/.env`); mode, caps and the digest from `observability/alerting/policy.yaml`, read at start only, mounted read-only. In the repository: `mode: send`, `max_per_day: 6`, `max_per_hour: 3`, `digest_at: "09:00"`, ten alerts in `immediate:` |
| F11 | The relay password | one file, `/etc/unheaded/alert-mailer/smtp-password`, 0400, uid 16710, mounted read-only, read at each send |
| F12 | The mailer's reach | the `monitoring` network only; two plain-HTTP listeners on loopback behind a bearer token; no Well connection; all sending private to `package main`; a message has no recipient field; `Mailer.mu` is held across the SMTP conversation |
| F13 | CSRF in `pkg/bff` | `SameSite=Strict` and `X-Requested-With: unheaded` on writes. No `Origin` or `Sec-Fetch-Site` check; ADR-114 N6 is not built |
| F14 | The dashboard | page shells are open, data is guarded; roles per path in `dashboardRBAC()`; `executor_proxy.go` carries a person to another service with a touch per action; JS tested by `cmd/dashboard-backend/jstest` |
| F15 | The menu (`pkg/bff/nav.go`) | links to an origin, not to a path |
| F16 | The card | `unheaded_app.kanban_tasks`; statuses `todo`, `in-progress`, `review`, `done` checked in Go only; no CHECK in the Well; `owner` is free text; nothing records who changed a card; no history table |
| F17 | How Done is set | any writer's `PUT` with `status: done`; a card can be created Done; Approve is that same `PUT`. No transition is checked anywhere |
| F18 | The board's memory | cards are read from the Well once; a write saves the whole card from memory (`pkg/database/kanban_store.go:114`), so a status another program set in the Well is written back stale |
| F19 | Other writers | Zhen's worker as `app_zhen`: `in-progress`, `review`, back to `todo`; never `done`. `zhen-claude review accept` as `app_zhen`: `done`. The scheduler, through `app_kanban`'s login held by zhen-agentd: its own `sched-*` cards to `done`. The Champion's `kanban_update`: any status string |
| F20 | Timeline cards | `tl-*`, in memory only, never in `kanban_tasks`; a `PUT` to one answers 404 |
| F21 | The Well | 50 connections, 47 usable; a new role is a migration routed to `postgres`, a line in `db/init.sh` and one in `scripts/well/set-role-passwords.sh`; highest migration 075 on develop, 076 on `feat/r5-sessions` |
| F22 | Secrets in the Well | hashes only. Nothing stores a secret encrypted there and no API takes a secret it cannot give back |

## Rulings that already cover this plan

| From | Ruling | Used by |
|---|---|---|
| Stevie, 2026-12-24 | this plan is written, not run; LDAP and Active Directory stay out | Status; "Deliberately out" |
| ADR-139, 2026-11-11 | Request changes tells the owner by mail and inside the apps; the in-app side is ADR-140 | Phase 8 |
| ADR-139, 2026-12-02, answer 9 | the permission inventory is generated from the code; a test refuses an admin API that declares none | Phase 1 |
| ADR-139, 2026-12-02, answer 10 | trace data on disk goes to ClickHouse, retention a key, default 1 day | left out here and in ADR-155's plan (`S-TRACE-GRANT`), which builds the API a later section calls |
| ADR-114, 2026-11-03 | the first admin is made on the host, never through a page; a lost second factor is reset on the host | Phases 2, 4 |
| ADR-114 N5, 2026-11-18 | sessions in the Well, revocable; a changed role is a revocation | Phases 2, 4 |
| ADR-157, 2026-12-08 | an admin's login needs a security key; a fresh touch for each sensitive action; a first key needs a code read on the host | Phases 1, 3 |
| ADR-158, 2026-12-08 | federated people live in the Well; the break-glass admin stays local; e-mail never identifies or links | Phases 2, 6 |
| Standing | one digest mail a day; only intrusion signs mail at once | Phase 6, "Mail under the one-digest rule" |
| 2026-11-03, answer 2; DP-710 | the mailer becomes a host unit (not carried out; `S-MONITOR-MONITORS` plans it); outbound mail is send-only, capped per hour, every send logged, with a volume alert | H21, D19; Step 145 case 8 |
| Standing | no new third-party code; every service its own nologin account and Well role; no database means read-only; nothing an adopter may change is hard-coded; no secret in the repository or a log | every phase |
| Round 5, 2026-12-24 | merge after a clean whole run, roll on west with a backup and a rollback copy; east and anything that can lock him out wait for him; never a push | Phases 10, 12 |

ADR-165 is Proposed. Its rule is followed here because the brief for this plan asks it: no check below gets a second copy.

## ADR-139, line by line

| ADR-139 | Carried by |
|---|---|
| Idea 1: create and disable users, give roles | Phase 2 (Steps 45-72), Phase 3 (the page) |
| Idea 2: reset a password | Phase 4; by mail, Phase 6 (Steps 152-159) |
| Idea 2: reset a second factor | **not from the page** (D5); the page shows a person's keys and the host command |
| Idea 3: mail, the sending account and recipients, shared with the alert mailer | Phase 5 |
| Q1: where it lives | D1, "Where the page lives"; ask Q1 |
| Q2: resets by mail | D5, D6; ask Q4 |
| Q3: the first admin stays on the host | Phase 2, Step 49 case 9; a file user is read-only on the page |
| Q4: mail settings in a page; file or database | D7; Phase 5; ask Q5 |
| Q5: every change audited | Phase 1 (Steps 32-37); D4; ask Q15 |
| Addendum: Request changes contacts the owner | Phase 8 (Steps 201-205) |
| Addendum Q1: a Zhen card sent back goes to Backlog with the note as its next instruction | D13; Step 178 case 2, Step 198 cases 4 and 5; ask Q11 |
| Addendum Q2: who else hears | D14: nobody else; ask Q14 |
| Addendum Q3: mail and in-app | mail here; in-app is ADR-140, kept open by Step 201's seam |
| Addendum 2, the rule: Done only from Review by Approve, by an admin or the owner | Phase 7 |
| Addendum 2, "could come first, without teams" | Phases 7 and 8 need no team |
| Addendum 2: the owner as a team; Q4 members on the page or the host; Q5 several teams | Phase 9; D15; ask Q12 |
| Addendum 2 Q6: timeline cards | D12: they are not in the table, so the rule never meets them; ask Q10 |
| Addendum 3: LDAP, Active Directory, PAM; Q7, Q8 | **out** |
| Addendum 4: every control behind RBAC, the page shows only what a role allows | Phase 1 (the inventory), Phase 3 (Step 83 case 2) |
| Addendum 4: each service keeps a small admin API; the page only calls | D1; Phases 1, 2, 5 |
| Addendum 4: a settings page per service, the trace collector first | **out**: `S-TRACE-GRANT` builds the collector's grant API and leaves the page to this ADR; the section is a later, small plan on Phase 1's frame |
| Answer 9 | Phase 1, Steps 26, 38, 39 |
| Answer 10 | **out**: nobody's yet; it follows the collector's section |

**Deliberately out.** Each is named so nobody builds it by drift.

- LDAP, Active Directory and PAM (Addendum 3): a later ADR of its own; its first question is the client library.
- ADR-140: the notification mark, the messages page, `notify.*` on Wotan. Step 201 leaves the seam.
- The rest of ADR-114: the gate in front of every page, the passport, TOTP, single sign-on, pushed revocation. The page works without them and sits behind the gate unchanged when it comes.
- The trace collector's section and trace data on disk. `S-TRACE-GRANT` (ADR-155) leaves both to this ADR; this plan builds the frame they need and not them.
- Roles an adopter defines, and editing which role holds which permission. The six roles in code stay; the inventory shows what each may do.
- Editing federated people (their provider or SCIM owns them): the page lists them and can disable one, nothing else.
- API keys and a session list on the page: `unheaded apikey` and `unheaded session` stay host commands.
- A person changing their own contact address; per-person mail preferences.
- East: no key is set there; its dashboard says the page is not configured.

## Where the page lives

Three places were weighed.

| | In the issuer | A view on the dashboard (taken, D1) | A new small service |
|---|---|---|---|
| What it adds to the binary that holds the password hashes and the signing key | a browser session, a page, static files, every later section (mail, Kanban, tracing) | a JSON API of about a dozen named actions, called only by listed services | the same JSON API |
| Who can reach the hashes if the page's code has a flaw | the page's own process | nobody: the dashboard holds no hash and no Well role over users | nobody |
| What a taken-over front can do | everything an admin can | read what an admin can read; change nothing without a touch the issuer itself verifies | the same, on a smaller binary |
| New account, port, certificate, login front, scrape job, unit | none | none | all of them, and a fourth login budget |
| Fits ADR-139 Addendum 4 ("the page holds no power of its own", "no new service") | no | yes | half |

The issuer already serves a login page, so a page there is possible; it is refused because mail, Kanban and later tracing settings are not the issuer's business, and each would widen the one binary that must stay small. A new service buys a smaller front for the price of a whole service, and ADR-147 asks every service to earn its place. The dashboard is already the logged-in front with the role table, the key relay and the JS test harness. What makes it safe enough is that it is not trusted: the owning service checks everything again.

The handlers and static files sit in one directory of the dashboard, so moving the page to its own origin later is a `main.go` and a unit, not a rewrite.

```
browser: an admin, logged in with a security key
  |  TLS 1.3 (Browser profile).  GET /admin: the shell, open like every page shell.
  |  fetch /api/v1/admin/<target>/...: session cookie + X-Requested-With + same-origin check
  v
dashboard-backend   session: role admin, amr hwk.  Holds no key, no Well role and no rule about users or mail.
  |  a 5-minute service token for the target, the person signed in as act{sub, roles, amr};
  |  Strict TLS, deployment CA; the target is a fixed table of two names, never a URL from the browser
  |
  +--> unheaded-auth  /admin/v1/...      callers: AUTH_ADMIN_FRONTS
  |      1 the caller is a listed front   2 the person is an enabled admin in the issuer's own store
  |      3 the action's permission        4 a touch bound to this action and this body, verified in-process
  |      5 the rules (no self-edit, an admin always left)   6 the change and its log row, one transaction
  |      --> users file (read only)
  |      --> the Well: unheaded_config.identity (as identity_svc); unheaded_app (one function: end a person's sessions)
  |
  +--> alert-mailer   /admin/v1/mail/... callers: MAIL_ADMIN_FRONTS
         1, 3 as above   2 the person's roles from the front's signed act   4 the touch, verified by asking the issuer
         --> the Well: unheaded_config.mail (as mail_svc)
         --> the relay password: a file on the host; its presence and date are read, its value never leaves the send
```

Each new link is encrypted the same way as its neighbours: front to service is service tokens over Strict TLS with the deployment CA (ADR-103); service to the Well is `hostssl`, `verify-full`. Kanban and Zhen carry a menu entry to the page's address (`ADMIN_PAGE_URL`), shown to an admin; they embed nothing (`frame-ancestors 'none'` stays).

**How ADR-157's key gate guards the page.** Three layers, each in one place:
1. Reading any admin data needs a session with role `admin` and `hwk` in its `amr`, checked by the dashboard's role table and again by the owning service from the signed `act` (`auth.PersonViaFront`, moved out of zhen-agentd in Step 21 so there is one copy).
2. Every change needs a fresh touch. The owning service draws the challenge from the action's name, the exact body and a nonce; the browser signs it; the service has the issuer verify it (`/mfa/assert/begin|verify`, which exists; the issuer calls the same function in-process for its own actions). A stolen cookie changes nothing, and a body altered between the touch and the call fails.
3. Where an adopter runs without keys (`AUTH_MFA_ROLES=none`), the step is the person's password again, checked by the issuer under the lockout. The mode is a key (`AUTH_ADMIN_STEP_UP`), and it cannot be weaker than the login.

A new admin made on the page cannot act until a key is enrolled, and the first key needs a code read on the host (ADR-157). So the page alone never makes a working admin.

## The data model

Migrations are numbered `NNN+0` to `NNN+8`; the coordinator assigns `NNN` (076 is taken by `feat/r5-sessions`). Each has a proof script in `scripts/well/` that starts its own throwaway container.

| File | Database | Phase | What |
|---|---|---|---|
| `NNN+0_ops_admin_audit.sql` | `unheaded_ops` | 1 | function `admin_audit_append(...)`, `SECURITY DEFINER`: one row into `audit_events`, `source_service` taken from the calling role, never from an argument. `identity_svc` gets `CONNECT` and `EXECUTE` |
| `NNN+1_config_identity_local.sql` | `unheaded_config` | 2 | local people in `identity`: provider `local` admitted, `name` without a colon; `users.contact_address`, `contact_set_by`, `contact_set_at`; `identity.local_credentials(user_id, argon2id_hash, changed_at, must_change)`; `identity.admin_log` (below); new kinds in `identity.events` |
| `NNN+2_app_revoke_subject_admin.sql` | `unheaded_app` | 2 | function `bff_revoke_subject_admin(subject, by)`, `SECURITY DEFINER`, beside 070's: ends every session of one person on every front; `EXECUTE` to `identity_svc` |
| `NNN+3_config_identity_resets.sql` | `unheaded_config` | 4 | `identity.password_resets(id, user_id, token_sha256, kind, created_by, created_at, expires_at, used_at)`; at most one open row per person; an owner-run purge function |
| `NNN+4_mail_role.sql` | `postgres` | 5 | login role `mail_svc`, connection limit 2 |
| `NNN+5_config_mail.sql` | `unheaded_config` | 5 | schema `mail`, owner `mail_owner`: `mail.settings` (one row per version, the newest wins), `mail.settings_log`; grants to `mail_svc`; `EXECUTE` on `admin_audit_append` |
| `NNN+6_kanban_roles.sql` | `postgres` | 7 | login role `app_zhen_sched`, connection limit 2 |
| `NNN+7_app_kanban_review.sql` | `unheaded_app` | 7 | owners, reviews, the rule's switch and its trigger (see "The Kanban rule") |
| `NNN+8_config_identity_teams.sql` | `unheaded_config` | 9 | `identity.teams`, `identity.team_members` |

**People.** One table for everyone the Well knows: `identity.users`, as ADR-158 made it. A person made on the page is a row with provider `local`, and its `name` is the plain user name, so the name in a token, a session and a card does not change if a person is later moved from the file. The password hash sits in `identity.local_credentials`, a table no view shows and only `identity_svc` reads. Keys go to `identity.user_keys`, roles to `identity.user_roles`, both as they are.

**What moves from the users file to the Well.** Nothing by itself. The file keeps every person made on the host, and it wins: a name in the file cannot be made in the Well, and a Well row with a file name is ignored and counted (`unheaded_auth_local_name_shadowed`). `unheaded-auth user move-to-well <name>` moves one person with hash, roles and keys, keeps a copy of the file, and refuses the last admin in the file. The first admin and the break-glass admin are file users for good; on the page a file user is read-only and carries the words "managed on the host".

**Without the Well.** `AUTH_USERS_WELL` unset: the users file and the host commands, as today, plus the new `user passwd`, `user contact` and `user roles`. The admin API answers reads from the file and every write with 503 `read-only: no database`; the page says so in one line. Mail settings come from the file and the environment; Kanban is read-only as it already is. No account mail is sent.

**The log of changes.** `identity.admin_log`, `mail.settings_log` and `kanban_reviews` are each written in the transaction of the change they record, so a change without its row cannot exist. Columns: `id`, `at`, `who` (the person), `via` (the front, or `host:<user>` for a command), `action`, `target`, `before` and `after` as JSON holding only the fields the action names, `request_id`. A relay in each service (`pkg/adminlog`) copies every row once to `unheaded_ops.audit_events` through `admin_audit_append` and publishes a signed `audit.admin.<service>` event on Wotan with ids and the action name, no values. A hash, a password, a token, a reset code and the relay password are in no log row: the writer takes a struct per action, not a map, and a test plants canary values and searches every row and log line for them. A contact address is stored masked (`s***@example.org`).

**Roles and grants.**

| Role | New rights | Not given |
|---|---|---|
| `identity_svc` (the issuer) | `INSERT`, `UPDATE` on `local_credentials`; `INSERT` on `admin_log`; `SELECT`, `INSERT`, `UPDATE (used_at)` on `password_resets`; `EXECUTE` on the two functions; `CONNECT` on `unheaded_ops` | `DELETE` on any of them; anything on `audit_events` itself |
| `mail_svc` (the mailer) | `SELECT`, `INSERT` on `mail.settings`; `INSERT` on `mail.settings_log`; `EXECUTE` on `admin_audit_append` | anything in `identity`: it asks the issuer for an address |
| `app_kanban` (the board) | `INSERT` on `kanban_reviews`; `SELECT` on the rule's switch; `EXECUTE` on `admin_audit_append` | `UPDATE` of the switch |
| `app_zhen` (the worker) | `SELECT` on `kanban_reviews` (it reads a reviewer's note) | `INSERT` on `kanban_reviews` |
| `app_zhen_sched` (the scheduler and the Champion's card tools) | `SELECT`, `INSERT`, `UPDATE (title, description, status, progress, updated_at)` on `kanban_tasks`; `EXECUTE` on `kanban_close_run_record` | `kanban_reviews`; `DELETE` |

Three new pools of one connection each to `unheaded_ops`, two logins for `mail_svc`, two for `app_zhen_sched`: seven connections against F21's budget. Step 10 does the sum before anything is built.

**The relay password.** It stays where it is (F11): a file on the host, owned by the mailer's account. The page reads two facts about it from the mailer, that it is set and when the file last changed. The settings API has no field for it; a body that names one is refused. Beside the file the host command writes `smtp-password.bound`, the relay host and account the password belongs to. The mailer sends the password only to that host and account. So an admin, or a thief with an admin's session and key, can change the recipients, the sender, the mode and the caps from the page, and can type a new relay host, but mail then stops with "the password is bound to another relay" until someone at the host runs `alert-mailer secret set`. The password cannot be sent to a relay the host did not name.

## The Kanban rule

```
              +-------------------------- Request changes (reviewer, note) --------------+
              v                                                                          |
  todo  <-->  in-progress  <-->  review  -- Approve (an admin, or the owner) -->  done   |
   ^   (Backlog)                    |                                               |    |
   |                                +-- Request changes, "hand back to Zhen" -------+----+
   +------------------------------- Reopen (an admin, or the owner) ----------------+
```

| Move | Who | How |
|---|---|---|
| among `todo`, `in-progress`, `review` | admin, operator; a service token within its grant | `PUT`, as today |
| `review` to `done` | an admin, or the card's owner (a member of the owning team, Phase 9); always a person with a session | `POST /api/v1/tasks/{id}/review` `{action: approve}`; nothing else reaches Done |
| `review` to `in-progress`, or to `todo` for a Zhen card | the same people | the same route, `{action: request_changes, note, hand_back}` |
| `done` to anything | an admin or the owner | `PUT`; the card needs a new review to come back |
| create as `done`; any `PUT` naming `done`; an inbound `tasks.updated` naming `done` | nobody | 409 `review_required` |

An owner approving their own card is a review: ADR-139 says "an admin or the card's owner". A service is never a reviewer. An API key is not a person here, as `humanOperator` already has it.

**Two places, two questions, held together by a test.** Who may approve is decided by one Go function (`pkg/kanbanrule.Decide`), called by the board's route. That a Done card has a review is kept by the Well, because four of the writers in F19 never pass through the board's code: a trigger on `kanban_tasks` refuses a change to `done` unless `review_id` names an `approve` row for that card made in the same transaction. Only `app_kanban` can insert that row. The trigger does not know roles and the function does not trust the caller's SQL; a proof script holds the two to the same table of cases.

**The switch.** One row, `kanban_review_rule(mode)`: `off`, `warn` (the change goes through and is written to `kanban_review_would_refuse`), `enforce`. The board reads the same row, so the mode has one home. Only the table's owner can change it: `sudo scripts/kanban/review-rule.sh set <mode>`, a host step, which writes its own log row. The migration sets `enforce` on an empty board and `off` on a board that has cards: a migration never changes how a running board behaves.

**Cards that are Done today.** They stay Done. The migration gives each a `kanban_reviews` row with action `before_rule` and marks nothing as reviewed; the board shows "Done before the review rule" on them. A card moved out of Done and back needs a review like any other. The 54 he checked on 2026-12-24 are not reopened.

**Owners.** `owner` stays as the text it is. Two columns join it: `owner_kind` (`none`, `user`, `team`, `service`) and `owner_subject` (the person's name as their token carries it, or a team's id). A card whose owner was never matched to a person has kind `none` and can be approved by an admin only. The board's owner field becomes a picker fed by the issuer's directory (names and display names, no addresses).

**Zhen.**

| Writer | Today | Under the rule |
|---|---|---|
| The overnight worker (`app_zhen`) | `todo` to `in-progress`, then `review` with a branch, or back to `todo` | unchanged. It never wrote `done`, and now cannot: it holds no right to insert a review |
| `zhen-claude review accept` (a person at the terminal, same login `app_zhen`) | sets the card `done` | marks the run accepted and leaves the card in Review with "run accepted by <who>"; Approve on the board closes it (D11). On west the worker and this command run as one operating-system user, so the Well cannot tell them apart; the board's session can |
| The scheduler's `sched-*` cards | made `in-progress`, set `done` by the scheduler itself | records of a run, not work to review: closed through `kanban_close_run_record(card)`, which accepts only type `scheduled-run` owned by `zhen-scheduler` and writes a review row with action `run_record` (D12). zhen-agentd moves to `app_zhen_sched` and gives up `app_kanban`'s login |
| The Champion's `kanban_update` | any status string | the four statuses only, and never `done` |
| Request changes on a card Zhen worked | to In Progress, where the worker never looks | with "hand back to Zhen" ticked: to Backlog, the note stored on the review row, and the reviewer recorded as the one who opted the card in again. The worker reads the newest note as part of the card |

## Mail under the one-digest rule

The standing rule: one digest mail a day, and only intrusion signs mail at once. Every mail this plan can cause, argued against it:

| Mail | Caused by | When | Why that is within the rule | Cap |
|---|---|---|---|---|
| Changes requested on your card | a reviewer | in the day's mail at `digest_at`: a section of the alert digest for a recipient who gets that digest, a mail of its own for anyone else; nothing on a day with none | it is not an intrusion sign, so it does not mail at once; for him it adds no mail at all (D9) | one mail a day per person |
| Reset your password | the person's own request, or an admin's for them | at once | it is not an alert: it answers an action a person just took, goes to that person's own address, and is worthless later (the code lives 15 minutes). Off as shipped | 3 a day per account; 5 an hour per client address at the front; the account budget |
| Your password was changed | a finished reset or change | at once | for the person whose account it is, an unexpected one is an intrusion sign | one per change; the account budget |
| A test mail | an admin, on the page | at once, to that admin's own address | asked for by hand, with a touch | the account budget |

The account budget is its own: `account.max_per_day` 6 and `account.max_per_hour` 3 as shipped, both policy keys under a ceiling the file states. It never draws on the alert budget, so no flood of reset requests can use up the six mails an intrusion needs. Past the budget a mail is dropped, counted (`unheaded_alert_mailer_account_total{outcome="capped"}`) and named in the next digest. The address is never given by the caller: the mailer takes a person's name and asks the issuer, so no card text and no reset code can go to an address outside the user table. Card text does not go at all as shipped: the mail says which card, who asked and where to read it (`KANBAN_MAIL_CARD_TEXT=none`; `title` adds the title).

## Threat cases, each a test

| # | Attack | Closed by | Test (written first) | Step |
|---|---|---|---|---|
| T1 | An operator edits their own role | only `admin` reaches a write; nobody, admin included, changes their own roles | `TestRules_NoSelfRoleChange`, `TestAdminAPI_OperatorRefused` | 49, 51 |
| T2 | The last admin removes, demotes or disables themselves | no self-disable; after any change at least `AUTH_ADMIN_MIN_ADMINS` enabled admins who can pass the key gate must remain, file and Well counted together, inside the change's transaction | `TestRules_AnAdminAlwaysLeft` (also two admins demoting each other at once) | 49 |
| T3 | A reset code used twice | spent by one `UPDATE ... WHERE used_at IS NULL ... RETURNING`; a new code ends the old one | `TestReset_SingleUse`, `TestReset_RaceOneWinner` | 100 |
| T4 | A reset code guessed | 32 random bytes; stored as SHA-256; wrong codes count against the name and the client, and answer as an expired one does | `TestReset_GuessBudget`, `TestReset_StoredHashedOnly` | 100 |
| T5 | The reset form says which names exist | one answer, one status, the work done after the answer; the same for unknown, disabled, no address, role refused, over budget | `TestResetRequest_OneAnswer` (six cases, bodies compared byte for byte; timing within a bound) | 153 |
| T6 | A page on another site makes the admin's browser act | `SameSite=Strict`, `X-Requested-With`, and `http.CrossOriginProtection` on the admin and review routes; then the touch, which another site cannot ask for | `TestAdminRoutes_CrossSiteRefused` (four header sets), `TestBFF_OriginCheckNamedPrefixes` | 79, 75 |
| T7 | A session stolen before a reset keeps working | a finished reset, a disable and a role change each end every session of the person on every front, in the Well; the next request is refused | `TestReset_EndsSessions`, `TestDisable_EndsSessions`; the stream already open is ADR-114's known gap and the test says so | 53, 100 |
| T8 | A display name or address carries `\r\nBcc:` | one function builds headers; names never enter a header; an address is one `net/mail` address with no name part, no control byte, at most 254 bytes | `TestHeaders_NoInjection` (name, address, subject, card id), `FuzzAddress` | 121 |
| T9 | The only admin is locked out | the lockout is per name and address, so another address still works; `user.unlock`; and the host | `TestLockout_OtherAddressStillIn`; Appendix A1, rehearsed in Step 274 | 55, 274 |
| T10 | A taken-over front claims to be an admin | the issuer looks the person up in its own store; the touch is verified by the issuer and bound to the body | `TestAdminAPI_ActNotBelieved`, `TestStepUp_BodyBound`, `TestStepUp_Replay` | 23, 29 |
| T11 | The relay host is changed to capture the relay password | the password is bound to a host and account by a file only the host writes | `TestSecret_NotSentToUnboundRelay` | 129 |
| T12 | Card text or a reset code mailed to an outside address | callers pass a name, the mailer resolves it at the issuer; no address parameter exists | `TestAccountMail_NoAddressFromCaller`, `TestAccountMail_UnknownPersonDropped` | 145, 205 |
| T13 | Zhen, or any SQL writer, marks its own card Done | the trigger; the worker's role cannot insert a review | `scripts/well/test-kanban-review.sh` (each role of F19 tries); `TestDecide_ServiceNeverReviews` | 169, 171 |
| T14 | A secret in a log row or line | a struct per action; canary values searched for | `TestAdminLog_NoSecrets`, `TestMail_NoSecretInLogs` | 33, 129 |
| T15 | A reset used to get past the key gate | a reset replaces the password only; by mail it is refused for every role in `AUTH_MFA_ROLES`; the second factor is reset on the host only | `TestReset_KeepsKeys`, `TestResetRequest_KeyedRoleRefused` | 100, 153 |
| T16 | A name or address runs as script in the page | `textContent` only; the CSP stays `script-src 'self'` | `jstest/admin.cjs` case 1 | 83 |
| T17 | A write with no database | 503 `read-only: no database` from every write route of every admin API | `TestAdminAPI_NoDatabaseReadOnly` (walks the inventory) | 23 |
| T18 | A caller not on the list, or a person's own token | 403 before the body is read | `TestAdminAPI_CallerList` | 23 |
| T19 | A change with no log row | one transaction; a mutant that drops the row must go red | `TestAdminLog_SameTransaction` | 33 |
| T20 | A file user changed from the page | file users are read-only to every route | `TestAdminAPI_FileUserReadOnly` | 51 |

## Decisions taken unless Stevie says otherwise

These are my calls, not his rulings. Each is a `[DECIDE]` and names what would flip it.

| # | Taken | Why | Flip it if |
|---|---|---|---|
| D1 | The page is a view of the dashboard; each owning service gets a small admin API | "Where the page lives" | he wants the page on its own origin: Phase 3 gains a `main.go` and a unit, nothing else changes |
| D2 | The plan needs ADR-114's N5 and ADR-157's key gate, not the rest of ADR-114 | the gate, the passport and TOTP change where a session comes from, not what the admin API checks | he reads "after ADR-114" as all of it: the plan waits |
| D3 | People made on the page live in the Well's `identity` schema; the file stays for host-made people and wins on a name | no database means read-only; the break-glass admin must not depend on the Well | he will not have password hashes in the Well and its backups: the page then manages roles and addresses of file users through a file writer in the issuer, and Phase 2 is rewritten |
| D4 | Each change is logged in its own transaction and mirrored to `audit_events`; `ops.login_events` is not created | atomic, and one audit table for the Kingdom | he wants `ops.login_events`: the mirror's target changes, one function |
| D5 | The second factor is never reset from the page or by mail | ADR-114 item 7, ADR-157 section 2 | never by an agent |
| D6 | An admin resets another person's password from the page; a reset by mail is built, off as shipped, and refused for key-gated roles | the first needs no mail account to exist; the second reverses ADR-114's "no SMTP account to steal" only for an adopter who turns it on | he wants no mail reset in the tree at all: drop Steps 152 to 159 |
| D7 | The policy file gives the shipped values and the ceilings; the Well holds what was chosen; the mailer keeps the last good copy on disk | the file stays reviewed; the alert path never waits for the Well | he wants the file alone to rule: the page's mail section is read-only |
| D8 | The relay password is set on the host only and bound to a relay | T11 | he wants to type it on the page: a write-only field, still bound, and the dashboard's memory sees it once |
| D9 | "Changes requested" goes in the day's mail, folded into his digest; no card text | the one-digest rule | he wants it at once: `account.work_mail: at-once`, capped at 3 a day per person |
| D10 | Reset and "password changed" mails go at once on the account budget | "Mail under the one-digest rule" | he reads the rule as covering these too: both wait for the digest and the code's life becomes 26 hours, which I would not ship |
| D11 | One road to Done: Approve on the board. `zhen-claude review accept` no longer closes a card | one decision, one home; the Well cannot tell the worker from the terminal | he wants the terminal to close cards: a function that takes his device signature, and a second road to keep in step |
| D12 | Timeline cards are outside the rule (they are not in the table); `sched-*` cards are run records and close themselves, marked | F19, F20 | he wants run records reviewed: they end in Review and the scheduler stops closing them |
| D13 | A Zhen card sent back goes to Backlog only when the reviewer ticks "hand back to Zhen", and that tick is the new opt-in | a person hands every card to the worker, as ADR-106 has it | he wants every sent-back Zhen card to return by itself |
| D14 | Nobody but the owner hears of a change request | watchers belong to ADR-140 | he names someone |
| D15 | Teams are the last build phase, one owner per card, members managed on the page and by a host command | the rule works without them; one more person is what makes them useful | he says leave them out: Phase 9 is skipped whole |
| D16 | A touch for every change, none for reading | ADR-157 Q3 | he wants a window: `AUTH_ADMIN_TOUCH_TTL`, 0 as shipped |
| D17 | The page offers `admin`, `operator`, `observer`; `viewer` and `guest` are shown where held and can be taken away | the list comes from `pkg/auth`, one home; tidying two near-equal roles is not this plan | he wants all five offered |
| D18 | `http.CrossOriginProtection` is switched on for the admin and review routes only | it is the part of ADR-114's N6 this page needs | he wants it on every route now: one key, `AUTH_BFF_CROSS_ORIGIN=all` |
| D19 | The mailer joins the stack's `data` network for one TLS listener and two logins to the Well | it must hear the issuer and the board and reach the Well; the alert path keeps working with all three gone | H12 is false, or the mailer is a host unit by then (H21): no join; it listens on the overlay address and reaches the issuer and the Well where a host unit already can |
| D20 | An admin-typed contact address counts as confirmed | the admin is the authority and the change is logged; no confirming mail is needed | he wants the person to confirm: one more mail kind |

## Asks for Stevie

Four at a time, each with a recommendation. Rounds 1 to 3 shape the build; 4 and 5 can be answered while it runs.

| Round | # | Question | Recommendation |
|---|---|---|---|
| 1 | Q1 | Where the page lives: a view of the dashboard with an admin API on each owning service, inside the issuer, or a new small service? | the dashboard (D1) |
| 1 | Q2 | ADR-139 says "after ADR-114". All of it, or sessions in the Well plus the key gate drilled? | the second (D2); the drill before Phase 12 |
| 1 | Q3 | People made on the page live in the Well, so their password hashes are in the Well and in its backups on the other disk and on east. The file stays for the host's people | yes (D3) |
| 1 | Q4 | Resets: an admin resets another from the page; by mail built but off, never for a key-gated role; the second factor on the host only | all three (D5, D6) |
| 2 | Q5 | Mail settings: the file as shipped values and ceilings, the Well as what was chosen? | yes (D7) |
| 2 | Q6 | The relay password: host only and bound to its relay, or a write-only field on the page? | host only (D8) |
| 2 | Q7 | "Changes requested": in the day's mail without card text, or at once; the title in it or not? | the day's mail, no text (D9) |
| 2 | Q8 | Reset and "password changed" mails at once on a budget of their own (6 a day, 3 an hour, 3 a day per account): inside the one-digest rule? | yes (D10) |
| 3 | Q9 | One road to Done, the board's Approve; `zhen-claude review accept` leaves the card in Review marked accepted? | yes (D11) |
| 3 | Q10 | Timeline cards outside the rule; the scheduler's run cards close themselves, marked as records? | yes (D12) |
| 3 | Q11 | A Zhen card sent back returns to Backlog only when the reviewer ticks "hand back to Zhen"? | yes (D13) |
| 3 | Q12 | Teams: built last with one owner per card, or left out until there is a second person? | built last; say "out" and Phase 9 is skipped (D15) |
| 4 | Q13 | A touch of the key for every change, or a window after one touch? | every change (D16) |
| 4 | Q14 | Who else hears of a change request? | nobody; watchers with ADR-140 (D14) |
| 4 | Q15 | `audit_events` as the one audit table, and `ops.login_events` never made? | yes (D4) |
| 4 | Q16 | Cards Done today stay Done, marked "before the review rule"; a fresh board ships with the rule on? | yes |
| 5 | Q17 | Roles offered on the page: `admin`, `operator`, `observer`; `viewer` and `guest` only where already held? | yes (D17) |
| 5 | Q18 | Federated people on the page: listed, and can be disabled, nothing else? | yes |
| 5 | Q19 | API keys and a session list on the page: later? | later |
| 5 | Q20 | The same-origin check (ADR-114 N6) on the admin and review routes now, everywhere later? | yes (D18) |

Left in the ADR for a later sitting: Addendum 3's questions 7 and 8 (the directory).

## Preflight hypotheses

Twenty-one, checked in Step 7. A false one is written to `$S/amend.md` with the phase it changes before any agent starts.

| # | Hypothesis | Check | If false |
|---|---|---|---|
| H1 | ADR-139 is still Proposed and no ruling was added after 2026-12-24 | `cd $R && git log --oneline 14a48116f..develop -- docs/adr/ADR-139-shared-admin-page.md docs/adr/ADR-140-notifications-and-messages.md` | read the new text; a ruling beats a D |
| H2 | `feat/r5-sessions` is merged: 076 on develop, the Zhen front on `pkg/bff` | `grep -c 076_app_bff_front_roles db/migrations/MANIFEST; grep -l 'pkg/bff' cmd/zhen-ui-front/*.go` | Step 88 leaves the Zhen menu entry out and says so |
| H3 | The Zhen chat is `raft/zhen_app.py` or `cmd/zhen-app` (S-ZHEN-GO), and either way the front owns the menu | `ls cmd/zhen-app 2>/dev/null; grep -n KingdomNav cmd/zhen-ui-front/*.go` | the menu entry goes where the menu is |
| H4 | The issuer still has no admin route and no `user passwd` | `grep -n -E '"/admin\|case "passwd"' cmd/unheaded-auth/*.go` | drop what exists from Phase 2 |
| H5 | `whoAsks` is still the only "person through a front" check | `grep -rn 'act_amr' --include=*.go cmd pkg \| grep -v _test` | Step 21 moves every copy |
| H6 | A session's `amr` is still only in the front's memory | `grep -n -i amr db/migrations/05[56]*.sql db/migrations/076*.sql` | Step 79's restart case changes |
| H7 | `/mfa/assert/begin\|verify` exists and takes callers from `AUTH_MFA_VERIFIERS` | `grep -n AUTH_MFA_VERIFIERS cmd/unheaded-auth/*.go` | Phase 1 builds the touch itself: one more night |
| H8 | `audit_events`' hash chain can be filled by a function in the Well | read `pkg/audit/storage/database.go:40-110` | Step 36 |
| H9 | `identity.users` admits a provider `local` with a plain name by a new CHECK, with no change to federated rows | read `069_config_identity.sql:34-52` | a table `identity.local_users` instead; D3 stands |
| H10 | The Well has seven connections to spare at its busiest | `docs/architecture/THE_WELL_OPERATIONS.md` "Connection Budget"; `scripts/well/set-role-limits.sh` | lower two limits to 1, or raise `max_connections` in the PostgreSQL 18 sitting; ask |
| H11 | The mailer's lock is still held across a send | `grep -n 'mu.Lock' cmd/alert-mailer/mailer.go` | Steps 118 to 120 are already done |
| H12 | A container on `monitoring` can also join `data` and reach `auth:19020` and `postgres:5432` by name | `grep -n -A6 'alert-mailer:' monitoring/docker-compose.yml; grep -n 'external' docker-compose.yml monitoring/docker-compose.yml` | D19's flip |
| H13 | West's mailer runs `mode: send` | `curl -s 127.0.0.1:19130/v1/status` with the token, as root, mode only | the rollout's mail steps start from what is true |
| H14 | Every card's status is one of the four | Step 9's count through the board's API | the CHECK stays `NOT VALID`; list the strays |
| H15 | Nothing but F19's writers touches `kanban_tasks.status` | `grep -rn 'kanban_tasks' --include=*.go --include=*.sh --include=*.py . \| grep -i -E 'update\|insert'` | add the writer to the proof script and to "Zhen" above |
| H16 | zhen-agentd on west holds `app_kanban`'s login as `WELL_KANBAN_DSN` | the key's name in `~/.config/unheaded/zhen-agentd.env`, value unread | Step 267 changes |
| H17 | The board is the only publisher of `tasks.*` | `grep -n -B2 -A6 'tasks' configs/wotan.yaml` | the inbound path is tested for each publisher |
| H18 | The users file west's issuer reads is under `/etc/unheaded` and has one admin | `sudo docker inspect -f '{{json .Config.Cmd}}' unheaded-auth`; `sudo unheaded-auth user list` names and roles only | Phase 12 names the real path |
| H19 | An older issuer refuses a users file with a field it does not know | read `cmd/unheaded-auth/users.go:227-231` | Step 253's copy is still taken; the warning in Step 59 goes |
| H20 | `pkg/ports` has 19132 free and `pkg/uids` needs no new account | `grep -n 1913 pkg/ports/ports.go` | take the next free in 19130 to 19139 |
| H21 | The mailer is still a compose service of the monitoring project (`S-MONITOR-MONITORS` has not moved it to a host unit) | `ls deploy/systemd/unheaded-alert-mailer.service 2>/dev/null; systemctl is-active unheaded-alert-mailer` | Steps 137, 264 and 270 are rewritten for a unit: its env file in place of `monitoring/.env`, `systemctl restart` in place of compose, a binary copy as the rollback |

## Known failures baseline

Today on develop, and the only reds a run may show: gosec 27 findings; `pkg/cartridge` `TestLoad_VerifierBudget` as root; the meta-gate's `check-sbom-trend`. Suite: 252 ok, 0 FAIL (`rc3live.out`). Step 12 takes it again; what it finds replaces this paragraph for the run.

## LEGEND

[B] bash · [V] verification · [D] debug, only if the step before failed · [W] write · [R] read · [S] sudo · [C] commit · [LIVE] changes west, names its undo · [TEST] written first, seen red · [DECIDE] my call with its reason and what flips it · [STEVIE] his hands or his word · [PREFLIGHT] a hypothesis checked · [DOC-UPDATE] records

A `[V]` that fails and has no `[D]` after it: two tries at the cause, then the stuck protocol. A `[LIVE]` step that fails: its undo first.

```
R=$HOME/tmp/unheaded                         # the main checkout, on develop
S=$HOME/.local/state/unheaded/admin-page     # state, logs, reports, reviews
C=$HOME/tmp/wt/admin-verify                  # the clean worktree for whole runs
W=$HOME/tmp/wt/admin-$LANE                   # one per build agent, branch feat/admin-$LANE
B=/var/backups/admin-page                    # rollback copies on west
RUN='systemd-run --user --scope -q -p MemoryHigh=1800M -p MemoryMax=2200M -p MemorySwapMax=512M'
GT="$RUN go test -race -count=1 -p 2"
```

**Rules every build agent gets with its phase** (the round's `rules.md`, in short): work only in `$W`; no `sudo`, no `ssh`, no `docker exec` into a running `unheaded-*` container, no write to a live store; read a script before running it, and run only one that starts its own throwaway container; run only the packages touched, never `./...`, never `ci-local.sh`; tests first, each seen red; a mutant for every behaviour, counted; no new module, package, library, image or tool: if the work seems to need one, stop that part and say so; a new key gets a default and a line in the wiki page that owns the service; SPDX header as the neighbours; shell text by the Write tool, never a heredoc; stage files by name; never push, merge or rebase; no credential, no MAC address, nothing of the author's employer in any file.

---

## PHASE 0: PREFLIGHT (Steps 1-16)

**Goal**: the freeze is lifted for this plan in his words, "State found" still holds or its changes are written down, and the baseline is taken. **Time**: 2 hours, 45 minutes of it the whole run. **Agent**: coordinator.

- [ ] **Step 1** [STEVIE]: his word that ADR-112's freeze lifts for S-ADMIN-PAGE, copied with its date into `$S/word.txt`. No word: STOP. This plan is not a reason to ask for it.
- [ ] **Step 2** [B]: `mkdir -p $S && cd $R && git status --short && git log -1 --format='%h %G? %s' && git rev-list --count origin/develop..develop`
- [ ] **Step 3** [B]: gpg: `cd $R && git commit-tree -S 'HEAD^{tree}' -m probe </dev/null >/dev/null 2>&1 && echo GPG_OK || echo GPG_LOCKED`. Locked: every commit below goes `--no-gpg-sign` and is listed in the hand-off.
- [ ] **Step 4** [B]: `~/tmp/west-hold/west-hold --status`. Expect `hold=true`. Never changed here.
- [ ] **Step 5** [B] ~5m: what moved since this plan was written: `cd $R && git diff --stat 14a48116f..develop -- cmd/unheaded-auth cmd/kanban-app cmd/alert-mailer cmd/dashboard-backend cmd/zhen-ui-front cmd/zhen-app cmd/zhen-agentd cmd/zhen-claude pkg/bff pkg/auth pkg/identity pkg/zhenagent db/migrations/MANIFEST observability/alerting/policy.yaml | tail -40 > $S/drift.txt; cat $S/drift.txt`
- [ ] **Step 6** [R] ~30m: every file `$S/drift.txt` names, against the row of "State found" it touches. Write `$S/state-now.md`: one line per F row, `holds` or what is true now.
- [ ] **Step 7** [PREFLIGHT] ~30m: H1 to H21, each by its check, each result to `$S/hyp.txt` as `H<n> true|false <evidence>`.
- [ ] **Step 8** [V]: every hypothesis has a line. For each `false`, `$S/amend.md` names the phase, the step and the change, and the amended step text is what that phase's agent is given.
- [ ] **Step 9** [B] ~10m: west, read only, names and counts, never a value from `/etc/unheaded`: `sudo docker ps --format '{{.Names}} {{.Status}}' | sort > $S/west.containers; sudo docker inspect -f '{{json .Config.Cmd}}' unheaded-auth > $S/west.auth-cmd.json; curl -sk https://127.0.0.1:20001/api/v1/tasks | jq -r '.[].status' | sort | uniq -c > $S/west.card-status.txt; curl -s http://127.0.0.1:19130/metrics | grep -E '^unheaded_alert_mailer_(max_per_day|sent_today) ' > $S/west.mailer.txt`
- [ ] **Step 10** [B] ~10m: the Well's connections: the table under "Connection Budget" in `docs/architecture/THE_WELL_OPERATIONS.md` plus 076's two roles plus this plan's seven, to `$S/connections.txt` with the sum against 47.
- [ ] **Step 11** [D] ~10m: the sum is over 47: lower `mail_svc` and `app_zhen_sched` to 1 each and share one audit pool per service with its main pool's login; still over: Q for Stevie (H10), and Phases 5 and 7 wait while 1 to 4 go on.
- [ ] **Step 12** [B] ~45m: the baseline. `cd $R && git worktree add --detach $C develop && TAG=baseline; systemd-run --user --scope --quiet -p MemoryHigh=6G -p MemoryMax=7G -p MemorySwapMax=1G -p CPUWeight=20 -p IOWeight=20 env V_DIR=$S ~/.local/state/unheaded/run-verify.sh $C $TAG; tail -30 $S/$TAG.out`. Nothing else heavy runs beside it.
- [ ] **Step 13** [V]: the reds are the known three and nothing else; write them to `$S/baseline.txt`. Another red: it is not this plan's; name it in the hand-off and take it into the baseline only with the coordinator's word.
- [ ] **Step 14** [STEVIE] ~20m: rounds 1 to 3 of the asks, four at a time (AskUserQuestion), answers to `$S/answers.md`. An unanswered ask stands on its recommendation and is listed as such. An answer that flips a D: the "Flip it if" column says what changes; write it into `$S/amend.md`.
- [ ] **Step 15** [W] ~10m: the block of nine migration numbers from the coordinator to `$S/numbers.txt`; `$S/nights.md`: the lanes of Appendix D with Phase 9 in or out per Q12.
- [ ] **Step 16** [V]: **PHASE 0 EXIT GATE**: `word.txt`, `state-now.md`, `hyp.txt`, `amend.md` (may be empty), `connections.txt`, `baseline.txt`, `answers.md`, `numbers.txt` and `nights.md` exist. Any missing → do not start an agent.

## PHASE 1: THE ADMIN API'S FRAME (Steps 17-44)

**Goal**: one package every admin API is built from: who may call, which person, which permission, a touch bound to the action, read-only without a database, and a log row in the change's own transaction. The permission inventory comes out of it. **Prerequisite**: Phase 0. **Time**: one night. **Agent**: `LANE=frame`.

- [ ] **Step 17** [B]: `cd $R && git worktree add -b feat/admin-frame $W develop`
- [ ] **Step 18** [R] ~30m: `cmd/zhen-agentd/revert_api.go` (`whoAsks`, the challenge, the call to the issuer); `cmd/unheaded-auth/mfa_assert.go`; `pkg/bff/bff.go:895-925` (`AuthorizeOutgoing`); `pkg/auth/service_handler.go`; `pkg/auth/rbac.go`; `pkg/audit/storage/database.go`; `db/migrations/022_ops_audit_events_one_taxonomy.sql`; `scripts/well/test-identity.sh`; `scripts/check-gates-can-fail.sh` (how a gate is registered).
- [ ] **Step 19** [TEST] ~20m: `pkg/auth/person_via_front_test.go`: `PersonViaFront(id, fronts, needRole, needAMR)` refuses, each with its own reason: no identity; a caller that is not a service; a front not on the list; no `act`; `act_roles` without the role; `act_amr` without the method when one is asked. It accepts the one good case and returns front and person.
- [ ] **Step 20** [B][V]: `cd $W && $GT ./pkg/auth/ -run PersonViaFront` is red (does not compile).
- [ ] **Step 21** [W] ~20m: `pkg/auth/person_via_front.go`, the body of `whoAsks`; `cmd/zhen-agentd/revert_api.go` calls it and keeps no copy.
- [ ] **Step 22** [B][V][C]: `$GT ./pkg/auth/ ./cmd/zhen-agentd/` green; commit `refactor(auth): one check for a person acting through a named front`.
- [ ] **Step 23** [TEST] ~60m: `pkg/adminapi/adminapi_test.go`, against a registry with three sample actions:
  1. registering an action with no permission, no name or a name used twice fails (`TestRegistry_RefusesUndeclared`);
  2. a caller not on the list, a person's own token and an API key get 403 before the body is read (`TestAdminAPI_CallerList`, T18);
  3. the person in `act` is looked up through the service's `PersonLookup`; an `act` naming an admin the lookup calls disabled or unknown is refused (`TestAdminAPI_ActNotBelieved`, T10);
  4. a person whose roles lack the action's permission gets 403; the role-to-permission table is `pkg/auth`'s;
  5. a body over 64 KiB, an unknown field, or bytes after the value is 400;
  6. with `Database: nil` every action marked as a write answers 503 `read-only: no database`, every read still answers (`TestAdminAPI_NoDatabaseReadOnly`, T17, walking the registry);
  7. the order is fixed: caller, person, permission, body, database, touch, handler; a test with a counting fake at each stage proves no later stage runs after a refusal.
- [ ] **Step 24** [B][V]: `$GT ./pkg/adminapi/` red.
- [ ] **Step 25** [W] ~90m: `pkg/adminapi`: `Action{Name, Permission, Write, StepUp, Service}`, `Registry`, `Handle`, the chain. No route is added to any binary yet.
- [ ] **Step 26** [W] ~30m: `pkg/auth/permissions.go`: the permissions (`users:read`, `users:write`, `roles:write`, `mail:read`, `mail:write`, `cards:review`, ...) and which role holds which; `PersonRoles()`, the list a person may hold, moved from `cmd/unheaded-auth/users.go:65-70` so the issuer and the page read one list. `Registry.Inventory()` returns every action with its permission and the roles that hold it.
- [ ] **Step 27** [B][V][C]: `$GT ./pkg/adminapi/ ./pkg/auth/ ./cmd/unheaded-auth/` green; commit.
- [ ] **Step 28** [DECIDE] D16: a touch for every action marked `Write`; none for a read. `AUTH_ADMIN_STEP_UP` is `key` when `admin` is in `AUTH_MFA_ROLES`, else `password`; `AUTH_ADMIN_TOUCH_TTL` is 0. Rationale: ADR-157 Q3. Flip: his answer to Q13.
- [ ] **Step 29** [TEST] ~45m: `pkg/adminapi/stepup_test.go`, with a fake verifier:
  1. `prepare` returns a nonce and the key options; the challenge is SHA-256 of `"unheaded-admin-v1"`, the action name, the canonical body and the nonce;
  2. the action with the same body and a good assertion runs; with one byte of the body changed it is refused (`TestStepUp_BodyBound`);
  3. the same assertion a second time is refused (`TestStepUp_Replay`); after two minutes it is refused;
  4. an assertion begun for another person or by another caller is refused;
  5. `password` mode: a wrong password counts against the lockout and answers as a wrong login does; `key` mode never accepts a password.
- [ ] **Step 30** [W] ~60m: `pkg/adminapi/stepup.go`: the `Verifier` interface with two implementations, one calling the issuer's `/mfa/assert/begin|verify` with a service token (for the mailer), one taking a function (for the issuer, in-process). The canonical body is the decoded struct marshalled again, never the bytes as sent.
- [ ] **Step 31** [B][V]: `$GT ./pkg/adminapi/` green.
- [ ] **Step 32** [R] ~15m (H8): how `pkg/audit/storage/database.go` fills `previous_hash`, `hash` and `signature`, and whether a function in the Well can do the same. Write the answer to `$S/audit-chain.txt`.
- [ ] **Step 33** [TEST] ~60m: `pkg/adminlog/adminlog_test.go` (memory store) and `adminlog_wellint_test.go` (tag `wellint`, run only by the proof script):
  1. `Write(tx, Entry)` takes a transaction; there is no way to write a row outside one, and a rolled-back change leaves no row (`TestAdminLog_SameTransaction`, T19);
  2. `Entry.Before` and `.After` are a struct per action; planted canary values for a password, a hash, a token, a reset code and a relay password appear in no row and no log line; an address is masked (`TestAdminLog_NoSecrets`, T14);
  3. the relay copies each row to the audit function once, in order, and after an outage of the audit database goes on from the last row copied, with nothing twice (`TestRelay_OnceInOrder`);
  4. the Wotan event carries the id, the action and the service, and no value.
- [ ] **Step 34** [B][V]: red.
- [ ] **Step 35** [W] ~90m: `pkg/adminlog`; `db/migrations/NNN+0_ops_admin_audit.sql` with its `MANIFEST` line (`unheaded_ops ... superuser`); `scripts/well/test-admin-audit.sh` in the shape of `test-identity.sh`: its own throwaway container, the function called as `identity_svc`, refused as any other role, `source_service` not forgeable, `audit_events` still append-only.
- [ ] **Step 36** [D] ~30m: Step 32 said the chain needs Go: the function stores `previous_hash` and `hash` from the last row under an advisory lock, in SQL, with the same bytes `pkg/audit` hashes, and a test compares the two for ten rows. Not the same bytes after two tries → the relay writes through `pkg/audit/storage` with a login role per service that holds `INSERT` only, three more roles; `[STUCK]` the function, tell the coordinator, go on.
- [ ] **Step 37** [B][V] ~15m: `$GT ./pkg/adminlog/`; `scripts/check-well-migrations.sh && scripts/check-well-lint.sh`; read `scripts/well/test-admin-audit.sh` once more, then run it under `$RUN`. All green.
- [ ] **Step 38** [W] ~30m: `scripts/gen-admin-inventory.sh [--check]`: runs each binary that has a registry with `--admin-inventory` (a flag the frame adds through `pkg/cmdline`) and writes `wiki/Admin-Permissions.md`; `--check` fails on a difference. Its case in `scripts/check-gates-can-fail.sh`.
- [ ] **Step 39** [B][V]: an action added to the sample registry without regenerating makes `--check` fail; regenerated, it passes.
- [ ] **Step 40** [B][V] ~30m: mutants, each seen red and restored, to `$S/frame-mutants.txt`: the caller list skipped; the lookup skipped; the permission check inverted; the database check skipped; the body left out of the challenge; the nonce reused; the log write moved out of the transaction; the mask removed; the relay's cursor not advanced. At least nine.
- [ ] **Step 41** [B][C]: `gofmt -l pkg/adminapi pkg/adminlog pkg/auth; go vet ./pkg/adminapi/... ./pkg/adminlog/... ./pkg/auth/...; scripts/check-spdx.sh; scripts/check-nosec-ratchet.sh`; a paragraph in `wiki/Service-Auth.md` ("The admin API's frame"); commit.
- [ ] **Step 42** [B] ~40m: a fresh reviewer, Appendix B with `LANE=frame`, writes `$S/review-frame.md`.
- [ ] **Step 43** [D]: medium and above fixed with a test each; a low under 15 minutes fixed, the rest listed; a high brings a second reviewer.
- [ ] **Step 44** [V]: **PHASE 1 EXIT GATE**: Steps 22, 27, 31, 37 and 39 hold; the review's last line is `VERDICT: ready`; no binary serves a new route (`git diff develop --stat -- cmd/` shows zhen-agentd and the issuer's role list only).

## PHASE 2: PEOPLE AND ROLES IN THE ISSUER (Steps 45-72)

**Goal**: the issuer's admin API creates, disables and enables people held in the Well, sets roles and a contact address, and unlocks a name; the host can do each of these too; a file user is read-only. **Prerequisite**: Phase 1 merged. **Time**: one night. **Agent**: `LANE=users`.

- [ ] **Step 45** [B]: `cd $R && git worktree add -b feat/admin-users $W develop`
- [ ] **Step 46** [R] ~30m: `cmd/unheaded-auth/{users,usercmd,usersync,keycmd,lockout,issuer,mfa_login,fedcmd}.go`; `pkg/identity/store.go`; migrations 068, 069, 070, 073; `scripts/well/test-identity.sh`; `wiki/Service-Auth.md`.
- [ ] **Step 47** [W] ~60m: `NNN+1_config_identity_local.sql` and `NNN+2_app_revoke_subject_admin.sql` as "The data model" has them, both `superuser` in `MANIFEST`; `scripts/well/test-identity-local.sh`: a local row cannot carry a colon in its name; `local_credentials` is readable by `identity_svc` and by no other login role; `admin_log` refuses `UPDATE` and `DELETE`; the revoke function ends the sessions of a local name on two fronts and of nobody else; federated rows from 069 are untouched.
- [ ] **Step 48** [B][V]: `scripts/check-well-migrations.sh && scripts/check-well-lint.sh`; the proof script, read first, run under `$RUN`.
- [ ] **Step 49** [TEST] ~60m: `cmd/unheaded-auth/adminrules_test.go`, a table over `adminRules(actor, action, target, people)`:
  1. nobody changes their own roles, up or down (`TestRules_NoSelfRoleChange`, T1);
  2. nobody disables or removes themselves;
  3. after the change at least `AUTH_ADMIN_MIN_ADMINS` enabled admins remain who hold `AUTH_MFA_MIN_KEYS` keys when the gate is on, file and Well counted together (`TestRules_AnAdminAlwaysLeft`, T2); two admins demoting each other in two transactions at once: one wins;
  4. `service` is never given to a person; a role outside `auth.PersonRoles()` is refused;
  5. a name with a colon, a control byte or over 64 bytes is refused; a name the file holds is refused;
  6. a federated person can be disabled and enabled and nothing else;
  7. a disabled person cannot log in, by password or by a provider, and the answer is the wrong-password answer;
  8. granting `admin` succeeds and the new admin's next token has no role until a key is enrolled (the behaviour of `needsKey`, asserted, not rebuilt);
  9. with no admin at all, every write is refused: no route makes the first admin.
- [ ] **Step 50** [B][V]: `$GT ./cmd/unheaded-auth/ -run 'Rules'` red.
- [ ] **Step 51** [TEST] ~60m: `cmd/unheaded-auth/adminapi_test.go`, the routes through the frame with a fake front: `GET /admin/v1/users` (file and Well people, each marked with where it lives); `POST /admin/v1/users`; `POST /admin/v1/users/{name}/disable|enable`; `PUT /admin/v1/users/{name}/roles`; `PUT /admin/v1/users/{name}/contact`; `POST /admin/v1/users/{name}/unlock`; `GET /admin/v1/inventory`. An operator through a listed front is refused on every write (`TestAdminAPI_OperatorRefused`, T1). Every write on a file user answers 409 `managed on the host` (`TestAdminAPI_FileUserReadOnly`, T20). Each write leaves one `admin_log` row with who, the front, before and after. With `AUTH_ADMIN_FRONTS` empty no `/admin/` route exists (404).
- [ ] **Step 52** [B][V]: red.
- [ ] **Step 53** [TEST] ~30m: `TestDisable_EndsSessions`, `TestRoleChange_EndsSessions` (T7): the change and the call to `bff_revoke_subject_admin` succeed together or the change is not made; the revocation's `revoked_by` names the admin.
- [ ] **Step 54** [W] ~120m: where local people are read from: with `AUTH_USERS_WELL=on` the issuer opens `unheaded_config` for local people even with no providers file; a login looks in the file first, then the Well; a Well row whose name the file holds is skipped and counted. Unset: as today.
- [ ] **Step 55** [TEST] ~20m: `TestLockout_OtherAddressStillIn` (T9): thirty failures for the admin's name from one address leave a login from another address open; `user.unlock` clears every counter for one name and logs it.
- [ ] **Step 56** [W] ~120m: `adminrules.go`, `adminapi.go`, the unlock; the routes registered through `pkg/adminapi` with their permissions; `AUTH_ADMIN_FRONTS`, `AUTH_ADMIN_MIN_ADMINS` read and checked at start (a front named there that has no key in `trust.d` refuses the start).
- [ ] **Step 57** [B][V][C]: `$GT ./cmd/unheaded-auth/ ./pkg/identity/` green; commit.
- [ ] **Step 58** [TEST] ~30m: the host commands, in `usercmd_test.go`: `user passwd <name> [--password-stdin]` keeps roles and keys (today's `del` and `add` loses the keys); `user contact <name> <address|none>`; `user roles <name> <r,r>` refuses to leave no admin; `user disable|enable <name>` for Well people; `user move-to-well <name>` copies hash, roles and keys, keeps `users.json.before-move-<date>`, and refuses the last admin in the file. Each writes a log row with `via` `host:<user>` when the Well is there, and a journal line always.
- [ ] **Step 59** [W] ~90m: the commands. The users file gains one optional field, `contact`. **Trap (H19):** an issuer older than this refuses a file that has it, so the wiki and `user contact`'s help say: keep the copy from before the first use, and do not set it while a rollback to the old image is still possible.
- [ ] **Step 60** [B][V]: green; `scripts/gen-man.sh` and `scripts/check-version-flag.sh` pass for `unheaded-auth`.
- [ ] **Step 61** [TEST] ~30m: `GET /admin/v1/directory` answers names, display names and kind to a caller in `AUTH_DIRECTORY_CALLERS` and never an address or a role; `POST /admin/v1/contacts/resolve` answers addresses for names to a caller in `AUTH_CONTACT_RESOLVERS` only, leaves out disabled people and people with no address, and takes at most 50 names.
- [ ] **Step 62** [W] ~45m: both routes; both lists empty as shipped.
- [ ] **Step 63** [B][V][C]: green; commit.
- [ ] **Step 64** [W] ~45m: metrics `unheaded_auth_admin_actions_total{action,outcome}`, `unheaded_auth_local_name_shadowed`; one alert rule, `AuthAdminGranted` (an `admin` role given; to the digest), with its rule test and its link written as the neighbour `AuthMFAReset` has them. **Trap:** if the neighbour's link is a file under `runbooks/`, adding one rewrites `runbooks/MANIFEST.sha256` and voids his seal: link the wiki section instead, and if the gate refuses that, leave the alert out and name it for a sitting.
- [ ] **Step 65** [B][V]: the rule's unit test passes with the repository's own tool; `scripts/check-prometheus-rules.sh` is the coordinator's (8 minutes, Phase 10).
- [ ] **Step 66** [B][V] ~30m: mutants to `$S/users-mutants.txt`: each of the nine rules of Step 49 removed in turn; the file-user guard; the session revocation dropped; the directory answering an address; the resolver answering a disabled person. At least thirteen.
- [ ] **Step 67** [W] ~30m: `wiki/Service-Auth.md`: "People in the Well", "The admin API", "The same from the host", every new key with its default; the two stale lines there corrected in passing (the lockout is 12 and 30).
- [ ] **Step 68** [B]: gofmt, vet, `check-spdx.sh`, `check-nosec-ratchet.sh`, `gen-admin-inventory.sh --check`.
- [ ] **Step 69** [C]: commit.
- [ ] **Step 70** [B] ~40m: a fresh reviewer, Appendix B with `LANE=users`, writes `$S/review-users.md`.
- [ ] **Step 71** [D]: as Step 43.
- [ ] **Step 72** [V]: **PHASE 2 EXIT GATE**: Steps 48, 57, 60, 63 and 66 hold; `VERDICT: ready`; with no new key set the issuer's route list is F1's (a test asserts it).

## PHASE 3: THE PAGE (Steps 73-95)

**Goal**: `/admin` on the dashboard: an admin sees people, roles and what each control needs; every change goes through the touch; Kanban and Zhen link to it. **Prerequisite**: Phase 2 merged. **Time**: one night. **Agent**: `LANE=page`.

- [ ] **Step 73** [B]: `cd $R && git worktree add -b feat/admin-page $W develop`
- [ ] **Step 74** [R] ~30m: `cmd/dashboard-backend/internal/server/{auth_bff,executor_proxy,server}.go`; `static/executor.html`, `static/js/executor.js`; `jstest/harness.cjs` and `jstest/verdicts_table.cjs`; `pkg/bff/{bff,nav,mfa}.go`, `static/{auth,nav}.js`; `scripts/check-js-lint.sh`.
- [ ] **Step 75** [TEST] ~45m: `pkg/bff`: `TestBFF_OriginCheckNamedPrefixes` (T6): with `AUTH_BFF_CROSS_ORIGIN=admin` a write under a named prefix is refused when `Sec-Fetch-Site` is `cross-site` or `same-site`, or `Origin` is another origin, even with the cookie and `X-Requested-With`; a request with neither header from a non-browser client still needs the session and the header; other prefixes behave as before. `TestNav_PathEntry`: a menu entry may carry a path; an entry marked `admin` is drawn only when `/auth/me` lists the role.
- [ ] **Step 76** [B][V]: `$GT ./pkg/bff/` red.
- [ ] **Step 77** [W] ~60m: `http.CrossOriginProtection` from the standard library wrapped as one option of `pkg/bff` (D18); `NavApp.Path` and `.Role`; `nav.js` reads them; `ADMIN_PAGE_URL` adds the entry, unset adds none.
- [ ] **Step 78** [B][V][C]: green, with `pkg/bff/authjs_test.go`; commit.
- [ ] **Step 79** [TEST] ~60m: `cmd/dashboard-backend/internal/server/admin_proxy_test.go`, against a fake issuer that checks the service token and the `act`: `TestAdminRoutes_CrossSiteRefused` (T6, four header sets); a session without `admin`, without `hwk`, an API key and a service token are each refused by the dashboard before any call leaves; after a restart the session reads password-only and the answer says to log in again with the key (H6); the target is chosen from a table of two names and a path the browser sends cannot reach another host or another prefix; `ADMIN_AUTH_URL` unset answers 503 `the admin API is not configured`; a slow target ends at `ADMIN_TIMEOUT` (5 s); an answer over 1 MiB is refused; the target's status and JSON pass through unchanged.
- [ ] **Step 80** [B][V]: red.
- [ ] **Step 81** [W] ~90m: `admin_proxy.go` on the pattern of `executor_proxy.go` (`auth.LoadServiceTokenMinter`, `pqtls.TransportTrustingDeploymentCA`, `bff.AuthorizeOutgoing`); the row in `dashboardRBAC()`; `ADMIN_AUTH_URL`, `ADMIN_MAIL_URL`, `ADMIN_TLS_SERVER_NAME`, `ADMIN_TIMEOUT` checked at start.
- [ ] **Step 82** [B][V][C]: `$GT ./cmd/dashboard-backend/internal/server/` green; commit.
- [ ] **Step 83** [TEST] ~60m: `cmd/dashboard-backend/jstest/admin.cjs`:
  1. a name, a display name and an address holding `<img onerror>` show as text (T16);
  2. only the controls the inventory allows this person are drawn; an operator sees the words "admins only" and no table;
  3. a file user's row has no buttons and says "managed on the host", with the command;
  4. a change runs prepare, `navigator.credentials.get`, then the action with the same body; a cancelled touch changes nothing and says so;
  5. the 503 states ("not configured", "read-only: no database") each show their one line and disable the forms;
  6. one's own row has no role control and no disable button;
  7. the role list comes from the inventory, not from the script;
  8. a refusal shows the service's words (`an admin must remain`), not a status number;
  9. the History view lists who, what, before and after, newest first, 50 a page.
- [ ] **Step 84** [B][V]: `$GT ./cmd/dashboard-backend/jstest/` red.
- [ ] **Step 85** [W] ~150m: `static/admin.html`, `static/js/admin.js`, styles from the design tokens; state in one object, one render function, handlers bound once; no inline script or style; the page route beside the others in `server.go`.
- [ ] **Step 86** [B][V]: jstest green.
- [ ] **Step 87** [B][V]: `scripts/check-js-lint.sh`.
- [ ] **Step 88** [W] ~30m: the menu entry on the dashboard, Kanban and the wiki (`data-kingdom-nav`), and on the Zhen front where H2 and H3 say its menu is; `ADMIN_PAGE_URL` in each service's compose block, empty.
- [ ] **Step 89** [B][V]: the menu tests of each front; `docker compose config >/dev/null` renders; `scripts/check-compose-secrets.sh`.
- [ ] **Step 90** [R] ~10m: the dashboard's CSP and the served-files test still hold with the new page (`served_test.go`, `static_assets_test.go`); `navigator.credentials` needs nothing the policy lacks.
- [ ] **Step 91** [B][V] ~30m: mutants to `$S/page-mutants.txt`: the `hwk` check; the session-only check; the fixed target table; the origin option; `textContent` swapped for `innerHTML` (the jstest must go red); the body sent to the action differing from the prepared one. At least eight.
- [ ] **Step 92** [W][C]: `wiki/Service-Dashboard-Backend.md` ("The admin page": the request path, the keys); gofmt, vet, SPDX, nosec ratchet; commit.
- [ ] **Step 93** [B] ~40m: a fresh reviewer, Appendix B with `LANE=page`, writes `$S/review-page.md`.
- [ ] **Step 94** [D]: as Step 43.
- [ ] **Step 95** [V]: **PHASE 3 EXIT GATE**: Steps 78, 82, 86, 87 and 89 hold; `VERDICT: ready`.

## PHASE 4: PASSWORDS: AN ADMIN'S RESET, A PERSON'S OWN CHANGE (Steps 96-115)

**Goal**: an admin starts a reset for another person and is shown a code once; the person sets a new password with it; a logged-in person changes their own. No mail yet. **Prerequisite**: Phase 2 merged. **Time**: one night. **Agent**: `LANE=reset`.

- [ ] **Step 96** [B]: `cd $R && git worktree add -b feat/admin-reset $W develop`
- [ ] **Step 97** [R] ~20m: `cmd/unheaded-auth/{issuer,lockout,enrol}.go` (how the password is asked again); `pkg/bff/{bff,mfa,failures}.go`; `pkg/bff/sessions/well.go` (`RevokeSubject`).
- [ ] **Step 98** [W] ~30m: `NNN+3_config_identity_resets.sql`, its `MANIFEST` line, `scripts/well/test-identity-resets.sh`: one open row per person (a second insert closes the first); `token_sha256` is 32 bytes and unique; `identity_svc` cannot delete; the purge function removes rows ended more than 7 days ago and nothing else.
- [ ] **Step 99** [B][V]: the two Well gates; the proof script under `$RUN`.
- [ ] **Step 100** [TEST] ~90m: `cmd/unheaded-auth/reset_test.go`:
  1. the code is 32 random bytes, shown once, and only its SHA-256 is stored (`TestReset_StoredHashedOnly`, T4);
  2. a code works once; two requests racing with one code: one wins (`TestReset_SingleUse`, `TestReset_RaceOneWinner`, T3);
  3. a new code for a person ends the open one; a code ends at `AUTH_RESET_ADMIN_TTL` (1 h);
  4. wrong codes count against the name and the client address and, past the budget, answer 429; a wrong, an expired and a spent code get one answer (`TestReset_GuessBudget`, T4);
  5. the new password meets the one rule the host command uses (15 characters; one function);
  6. a finished reset ends every session of the person on every front and clears the name's lockout counters (`TestReset_EndsSessions`, T7); the sessions and the password change together or not at all;
  7. keys, roles and the address are untouched; nothing here resets a second factor (`TestReset_KeepsKeys`, T15);
  8. a file user cannot be reset from the API (409, with the host command in the answer);
  9. an admin cannot start a reset for themselves; they change their password as anyone does (Step 104);
  10. the log row says who started it and that it finished, never the code.
- [ ] **Step 101** [B][V]: red.
- [ ] **Step 102** [W] ~120m: `reset.go`: `POST /admin/v1/users/{name}/reset` through the frame (a write, with a touch) and the open `POST /reset/complete` under the budgets; `AUTH_RESET_ADMIN_TTL`.
- [ ] **Step 103** [B][V][C]: `$GT ./cmd/unheaded-auth/` green; commit.
- [ ] **Step 104** [TEST] ~40m: `POST /password/change`: called by a listed front for the person in its `act`, with the current and the new password; a wrong current password counts against the lockout; success ends every session of the person, this one too; a federated person and a file user are refused with the reason.
- [ ] **Step 105** [W] ~45m: the route.
- [ ] **Step 106** [B][V]: green.
- [ ] **Step 107** [TEST] ~60m: `pkg/bff`: `POST /auth/reset/complete` and `POST /auth/password` relayed to the issuer with the front's own budget per client address (`failures.go`'s unit, not a second one); the page `/auth/reset` reads the code from the URL's fragment, so the code is in no request line, no access log and no `Referer` (a test serves the page, follows a link carrying a code, and searches the fake server's requests and logs for it); the page sets `Referrer-Policy: no-referrer`; `testdata/reset.cjs`: the form, the two-password match, the answers as text.
- [ ] **Step 108** [W] ~90m: the two relays, `static/reset.html`, `static/reset.js`, served by every front that uses `pkg/bff`.
- [ ] **Step 109** [B][V][C]: `$GT ./pkg/bff/`; `scripts/check-js-lint.sh`; commit.
- [ ] **Step 110** [W] ~40m: the page: "Start a reset" on a Well person's row shows the code and the link once, with a copy button and the words that it will not be shown again (`jstest/admin.cjs` case 10); "Change my password" in the badge's menu.
- [ ] **Step 111** [B][V] ~30m: jstest green; mutants to `$S/reset-mutants.txt`: the hash replaced by the code itself; `used_at` not checked; the session revocation dropped; the budget skipped; the code read from the query string; the file-user guard. At least eight.
- [ ] **Step 112** [W][C]: `wiki/Service-Auth.md` ("Passwords: change and reset", with what stays on the host); gofmt, vet, SPDX, nosec, `gen-admin-inventory.sh --check`; commit.
- [ ] **Step 113** [B] ~40m: a fresh reviewer, Appendix B with `LANE=reset`, writes `$S/review-reset.md`.
- [ ] **Step 114** [D]: as Step 43.
- [ ] **Step 115** [V]: **PHASE 4 EXIT GATE**: Steps 99, 103, 106, 109 and 111 hold; `VERDICT: ready`.

## PHASE 5: MAIL SETTINGS IN ONE PLACE (Steps 116-142)

**Goal**: the mailer reads its relay, sender, recipients, mode and caps from the Well under the file's ceilings, keeps a last good copy, and serves a small admin API for them; the page has a mail section; the password stays on the host, bound to its relay. **Prerequisite**: Phase 1 merged. **Time**: a night and a half. **Agent**: `LANE=mail`.

- [ ] **Step 116** [B]: `cd $R && git worktree add -b feat/admin-mail $W develop`
- [ ] **Step 117** [R] ~30m: all of `cmd/alert-mailer`; `observability/alerting/policy.yaml`; `wiki/Alerting.md`; `monitoring/docker-compose.yml:205-290`; `pkg/auth/service_handler.go`; `pkg/tls`.
- [ ] **Step 118** [TEST] ~30m (skip to Step 121 if H11 is false): with a fake relay that accepts the connection and then says nothing, `/metrics` and `GET /v1/status` answer within a second while a send waits; two sends never interleave; the caps still count each mail once.
- [ ] **Step 119** [W] ~60m: the send leaves the lock: the decision and the counters under `Mailer.mu`, the SMTP conversation outside it, one send at a time through a queue of one.
- [ ] **Step 120** [B][V][C]: `$GT ./cmd/alert-mailer/` green; commit `fix(alert-mailer): a slow relay no longer holds the lock /metrics needs`.
- [ ] **Step 121** [TEST] ~45m: `cmd/alert-mailer/internal/mailmsg`: `TestHeaders_NoInjection` (T8): a recipient, a subject, a card id and a person's display name each carrying `\r\nBcc: x@y`, a bare `\n`, a NUL, and 2,000 bytes: no header line is added, and a name never reaches a header; an address must parse as one `net/mail` address with no name part, at most 254 bytes; `FuzzAddress` and `FuzzSubject` seeded with those; the alert digest built through the new builder is byte-identical to today's for five recorded messages.
- [ ] **Step 122** [W] ~60m: `internal/mailmsg`: one builder, a message with a recipient list; `smtp.go` uses it; `X-Unheaded-Urgency` takes one of a closed set.
- [ ] **Step 123** [B][V][C]: green; `$RUN go test ./cmd/alert-mailer/internal/mailmsg/ -run '^$' -fuzz FuzzAddress -fuzztime 60s` and the same for `FuzzSubject`, no crash; commit.
- [ ] **Step 124** [W] ~45m: `NNN+4_mail_role.sql` (routed to `postgres`, as 068), `NNN+5_config_mail.sql` (`superuser`), their `MANIFEST` lines, the password lines in `db/init.sh` and `scripts/well/set-role-passwords.sh` (`MAIL_WELL_PASSWORD`, no value), `scripts/well/test-mail-settings.sh`: `mail_svc` inserts a version and reads the newest; cannot update or delete one; reads nothing in `identity`; the column list has no password.
- [ ] **Step 125** [B][V]: the two Well gates; the proof script under `$RUN`.
- [ ] **Step 126** [TEST] ~60m: `settings_test.go`:
  1. with no Well configured the settings are the environment and the file, as today, and nothing differs for an adopter who sets nothing;
  2. the Well's newest version wins over the environment, field by field, and never exceeds the file's ceilings (`max_per_day_ceiling`, `account.ceiling_per_day`); a stored value over a ceiling is cut to it and logged;
  3. the last good settings are kept in the state directory; a Well that is down at start or later means the last good copy and one warning, and an alert mail still goes out (a test stops the fake Well and sends);
  4. a recipient or sender that fails the address check, a mode outside `dry-run|send`, a `digest_at` that is not a time, a relay host with a control byte: each refused with the field's name;
  5. `immediate:` (which alerts mail at once) is not in the Well and not settable: it stays in the reviewed file.
- [ ] **Step 127** [W] ~120m: the settings store, `MAIL_WELL_*` (`verify-full` as the session store has it), a pool of one opened when needed and closed when idle.
- [ ] **Step 128** [B][V][C]: green; commit.
- [ ] **Step 129** [TEST] ~45m: `secret_test.go`: `alert-mailer secret set` reads the password from standard input, writes the file 0400 through a temporary name and `fsync`, and writes `smtp-password.bound` with the relay host and account it was given; a send to a relay or account other than the bound one is not attempted and says `the password is bound to another relay` (`TestSecret_NotSentToUnboundRelay`, T11); a password file with no `.bound` beside it is bound to the environment's relay at first start, once, and that is logged; `GET` of the settings shows `password_set` and `password_changed_at` and no other fact about it; a planted password appears in no log line, no error, no settings row and no API answer (`TestMail_NoSecretInLogs`, T14).
- [ ] **Step 130** [W] ~60m: the subcommand and the binding.
- [ ] **Step 131** [B][V]: green; `scripts/gen-man.sh`, `scripts/check-version-flag.sh`.
- [ ] **Step 132** [TEST] ~60m: the third listener and its API, with a fake issuer: unset `ACCOUNT_MAIL_LISTEN` opens nothing and the two old listeners are unchanged; set, it serves TLS only (`pkg/tls`, Strict) and takes service tokens through `auth.NewServiceHandler`; `GET /admin/v1/mail/settings`, `PUT /admin/v1/mail/settings`, `POST /admin/v1/mail/test`, `GET /admin/v1/mail/log` go through the frame with `MAIL_ADMIN_FRONTS`; the person's roles come from the front's `act` and the touch is verified by the issuer (`AUTH_MFA_VERIFIERS` names the mailer); a `PUT` whose body names a password field is 400; with no Well every write is 503; each write leaves a `mail.settings_log` row with before and after; the test mail goes to the caller's own address as the issuer resolves it and counts in the account budget.
- [ ] **Step 133** [W] ~120m: the listener (`pkg/ports`: `AlertMailerAccount = 19132`, or H20's number), the API.
- [ ] **Step 134** [B][V][C]: `$GT ./cmd/alert-mailer/... ./pkg/ports/` green; commit.
- [ ] **Step 135** [W] ~90m: the dashboard's second target (`mail`); the page's mail section: relay host and account, sender, recipients, mode, caps with their ceilings shown, "password: set, changed <date>; set it on the host with `alert-mailer secret set`", a test-mail button; `jstest/admin.cjs` cases 11 to 14 (no password input exists in the DOM; a ceiling cannot be exceeded from the form; the bound-relay warning shows; mode `send` asks "mail will really be sent" before the touch).
- [ ] **Step 136** [B][V]: jstest and `check-js-lint.sh` green.
- [ ] **Step 137** [W] ~30m (D19): `monitoring/docker-compose.yml`: the mailer also on the main stack's `data` network (declared external there), the new keys as bare variables, `GOMEMLIMIT` under its memory limit; `docker compose -f monitoring/docker-compose.yml config >/dev/null`; `scripts/check-compose-secrets.sh`; `scripts/check-unit-ceilings.sh`.
- [ ] **Step 138** [B][V] ~30m: mutants to `$S/mail-mutants.txt`: the ceiling; the fallback to last good; the bound-relay check; the password field accepted; the listener opened with the key unset; the header builder letting a name through; the lock taken back around the send. At least nine.
- [ ] **Step 139** [W][C]: `wiki/Alerting.md`: "Mail settings: the file, the Well, the page", "The relay password", every new key; gofmt, vet, SPDX, nosec, `gen-admin-inventory.sh --check`; commit.
- [ ] **Step 140** [B] ~40m: a fresh reviewer, Appendix B with `LANE=mail`, writes `$S/review-mail.md`.
- [ ] **Step 141** [D]: as Step 43.
- [ ] **Step 142** [V]: **PHASE 5 EXIT GATE**: Steps 120, 123, 125, 128, 131, 134 and 136 hold; `VERDICT: ready`; with nothing new set, the mailer's behaviour is today's (a test starts it with today's environment and compares listeners, settings and one digest).

## PHASE 6: ACCOUNT MAIL, CAPPED, AND THE RESET BY MAIL (Steps 143-165)

**Goal**: the issuer and the board can ask the mailer for one of a few fixed mails to a named person, inside a budget of its own; a change request rides the day's mail; a person can ask for a reset by mail where an adopter turns it on. **Prerequisite**: Phases 4 and 5 merged. **Time**: one night. **Agent**: `LANE=acctmail`.

- [ ] **Step 143** [B]: `cd $R && git worktree add -b feat/admin-acctmail $W develop`
- [ ] **Step 144** [R] ~20m: `cmd/alert-mailer/mailer.go` (`deliverCapped`, `Tick`, `state.json`); Phase 5's listener; Phase 4's `reset.go`; `monitoring/prometheus/rules/detection.yml` around `AuthMFAReset` (a rule, its test, its link); the rule `AlertMailVolumeHigh` and what it counts.
- [ ] **Step 145** [TEST] ~90m: `account_test.go`, `POST /internal/v1/account-mail {kind, person, params}`:
  1. the body has no address field and one is refused; the address comes from the issuer's resolver for `person`; an unknown or disabled person, or one with no address, gets no mail and the caller gets the same 202 (`TestAccountMail_NoAddressFromCaller`, `TestAccountMail_UnknownPersonDropped`, T12);
  2. kinds per caller: `unheaded-auth` may send `password-reset` and `password-changed`; `kanban-app` may send `changes-requested`; anything else is 403;
  3. each kind is a fixed text with named slots; a slot takes a card id, a link under a configured base, a person's name as text in the body; nothing a caller sends reaches a header;
  4. the account budget (`account.max_per_day`, `account.max_per_hour`, `account.per_recipient_per_day`) is counted apart from the alert budget: with the account budget spent, an intrusion alert still mails at once; with the alert budget spent, a reset mail still goes;
  5. past the budget the mail is dropped, counted as `capped`, and the next digest has one line with the number;
  6. `account.mode: dry-run` (as shipped) sends nothing and shows the mail in `GET /v1/outbox` without a reset code in it;
  7. a reset code is held in memory until sent or for two minutes, is never written to `state.json`, and is in no log line;
  8. every account mail is logged as a send, as DP-710 asks of every mail, and the alert and account ceilings together stay under what `AlertMailVolumeHigh` calls high; if they cannot, the rule's threshold becomes a key that follows the ceilings, with its rule test.
- [ ] **Step 146** [B][V]: red.
- [ ] **Step 147** [W] ~120m: the route, the kinds, the budget, the resolver's client.
- [ ] **Step 148** [B][V][C]: green; commit.
- [ ] **Step 149** [TEST] ~60m: the day's mail (D9): a `changes-requested` for a person whose address is among the alert recipients becomes a section "Cards sent back to you" of that day's digest, and no second mail; for another person, one mail of their own at `digest_at`; none on a day with nothing; five requests in a day are one mail; pending requests survive a restart (ids and names in `state.json`, no card text); `account.work_mail: at-once` sends each at once up to 3 a day per person; `off` sends none.
- [ ] **Step 150** [W] ~90m: the digest's sections per recipient.
- [ ] **Step 151** [B][V][C]: green, and the digest for a day with no requests is byte-identical to today's; commit.
- [ ] **Step 152** [DECIDE] D6, D10: the reset by mail is built and `AUTH_RESET_BY_MAIL` is `false` as shipped; `AUTH_RESET_MAIL_ROLES` leaves out every role in `AUTH_MFA_ROLES`. Flip: his answers to Q4 and Q8; "no mail reset in the tree" skips to Step 160.
- [ ] **Step 153** [TEST] ~90m: `cmd/unheaded-auth/reset_request_test.go`, `POST /reset/request {name}` from a listed front:
  1. one answer, 202 with one body, for: a known person with an address; unknown; disabled; no address; a role the flag refuses; over the day's budget. The six bodies are equal byte for byte and the work happens after the answer is written (`TestResetRequest_OneAnswer`, T5); each case's time to answer is within 20 ms of the others over 200 runs;
  2. a person holding a role in `AUTH_MFA_ROLES` gets no mail (`TestResetRequest_KeyedRoleRefused`, T15);
  3. at most `AUTH_RESET_PER_ACCOUNT_PER_DAY` (3) mails a day for one account, counted for unknown names too so the counter cannot be used as an oracle;
  4. the code lives `AUTH_RESET_TOKEN_TTL` (15 m) and is the same single-use row as Phase 4's;
  5. with the flag on and `AUTH_RESET_LINK_BASE` or `ACCOUNT_MAIL_URL` unset the issuer refuses to start; with the flag off the route answers 404;
  6. a finished reset or password change asks for one `password-changed` mail;
  7. file users are served the same answer and no mail (their reset is the host's).
- [ ] **Step 154** [B][V]: red.
- [ ] **Step 155** [W] ~90m: the route and the mailer's client in the issuer (service token, Strict TLS).
- [ ] **Step 156** [B][V]: `$GT ./cmd/unheaded-auth/` green.
- [ ] **Step 157** [TEST] ~40m: `pkg/bff`: `POST /auth/reset/request` relayed with a budget of 5 an hour per client address, the same answer past it; `/auth/config` says whether the reset by mail is on, and `reset.js` shows "Forgot your password?" only then (`testdata/reset.cjs` cases 4 and 5).
- [ ] **Step 158** [W] ~45m: the relay and the form.
- [ ] **Step 159** [B][V][C]: green; `check-js-lint.sh`; commit.
- [ ] **Step 160** [W] ~45m: two rules, both to the digest, each with its test and its link as Step 64 found them: `AccountMailCapped` (mails dropped in the last day), `AuthResetRequestsHigh` (more than 20 requests in an hour). Neither is in `immediate:`. Both rule tests pass with the repository's own tool.
- [ ] **Step 161** [B][V] ~30m: mutants to `$S/acctmail-mutants.txt`: an address accepted from the caller; the kinds table; the two budgets merged into one; the code written to the state file; the six answers made to differ; the keyed-role refusal; the fold sending a second mail. At least nine.
- [ ] **Step 162** [W][C]: `wiki/Alerting.md` ("Account mail and its budget", the table of "Mail under the one-digest rule"), `wiki/Service-Auth.md` ("A reset by mail: off as shipped, and what turning it on means"); the light gates; commit.
- [ ] **Step 163** [B] ~40m: a fresh reviewer, Appendix B with `LANE=acctmail`, writes `$S/review-acctmail.md`.
- [ ] **Step 164** [D]: as Step 43.
- [ ] **Step 165** [V]: **PHASE 6 EXIT GATE**: Steps 148, 151, 156 and 159 hold; `VERDICT: ready`.

## PHASE 7: KANBAN: OWNERS, REVIEWS, AND THE RULE IN THE WELL (Steps 166-190)

**Goal**: a card has an owner who is a person; a review is a row; Done is reached only by Approve, and the Well refuses every other writer; the rule has a switch that starts `off` on a board with cards. **Prerequisite**: Phase 1 merged (the log relay); Phase 2's directory is faked in tests. **Time**: one night. **Agent**: `LANE=rule`.

- [ ] **Step 166** [B]: `cd $R && git worktree add -b feat/admin-rule $W develop`
- [ ] **Step 167** [R] ~40m: `cmd/kanban-app/{main,wotan,pgstore,store,zhenoptin,well_wait}.go`; `pkg/database/kanban_store.go`; migrations 003 (lines 30-53, 116-124), 032, 034, 049; `pkg/zhenagent/sqlstore.go`; `cmd/zhen-agentd/{scheduler,kanbanstore}.go`; `scripts/well/test-zhen-agent-runs.sh`.
- [ ] **Step 168** [W] ~90m: `NNN+6_kanban_roles.sql` (`postgres`) and `NNN+7_app_kanban_review.sql` (`superuser`), their `MANIFEST` lines and password lines (`KANBAN_SCHED_WELL_PASSWORD`, no value):
  - `kanban_tasks`: `owner_kind text NOT NULL DEFAULT 'none'` with its CHECK, `owner_subject text`, `review_id bigint`; a CHECK on `status` for the four values, added `NOT VALID` and validated in the same file only if H14 held;
  - `kanban_reviews(id, card_id, action, by_subject, by_kind, at, note)`, action one of `approve`, `request_changes`, `before_rule`, `run_record`; append-only by the Well's `well_append_only()`; note at most 2,000 characters;
  - `kanban_review_rule(mode)`, one row, a CHECK on the three modes; `kanban_review_would_refuse(card_id, at, role, from_status)`;
  - the trigger of "The Kanban rule", reading the mode; in `warn` it writes the would-refuse row and lets the change through;
  - `kanban_close_run_record(card_id)`, `SECURITY DEFINER`, for `app_zhen_sched` only;
  - one `before_rule` row for every card that is `done` at that moment, and `review_id` set to it;
  - the mode: `enforce` when the table is empty of cards other than 034's seed, else `off`;
  - grants as the table under "Roles and grants"; `app_zhen` keeps its column grant of 032 and gets `SELECT` on `kanban_reviews` and no more.
- [ ] **Step 169** [W] ~60m: `scripts/well/test-kanban-review.sh`, its own throwaway container, a table of cases run as each role over a real login: in `enforce`, `app_zhen`, `app_zhen_sched`, `app_timeguru` and the superuser each fail to set a card `done` by `UPDATE` and by `INSERT`; `app_kanban` fails without a review row, fails with a review row of another card, fails with a `request_changes` row, succeeds with an `approve` row made in the same transaction; `app_zhen` cannot insert a review; the run-record function closes a `sched-` card of type `scheduled-run` owned by `zhen-scheduler` and refuses any other; in `warn` each refused case goes through and leaves a would-refuse row; in `off` nothing is checked; a `done` card from before the migration has a `before_rule` row and can be edited without a new review; `app_kanban` cannot change the mode. The same table of cases is exported as JSON for Step 171 (T13).
- [ ] **Step 170** [B][V]: `scripts/check-well-migrations.sh && scripts/check-well-lint.sh && scripts/check-kanban-genesis.sh`; the proof script, read first, under `$RUN`.
- [ ] **Step 171** [TEST] ~45m: `pkg/kanbanrule/decide_test.go`: `Decide(card, from, to, actor, mode)`:
  1. to `done` from anything but `review`: no; from `review` by an admin with a session: yes; by the owner: yes; by an operator who is not the owner: no; by a service or an API key: no (`TestDecide_ServiceNeverReviews`, T13);
  2. owner kind `none`: an admin only; kind `team`: decided by a `Members` function passed in (Phase 9 gives it; here it answers nobody);
  3. `request_changes` from `review` by the same people; a note is required;
  4. `done` to another status by an admin or the owner;
  5. `off`: everything the old code allowed; `warn`: the answer of `enforce` is returned as "would refuse" and the move is allowed;
  6. every case of Step 169's JSON that names a road to Done gets the same answer here as in the Well.
- [ ] **Step 172** [B][V]: `$GT ./pkg/kanbanrule/` red.
- [ ] **Step 173** [W] ~60m: `pkg/kanbanrule`.
- [ ] **Step 174** [B][V][C]: green; commit.
- [ ] **Step 175** [TEST] ~40m: `cmd/kanban-app`: a card's status is changed in the Well behind the board's back (as Zhen's worker does); a `PUT` that edits only the title then leaves the status as the Well has it, not as the board remembered it (F18); two writers at once: one wins and the other gets 409 with the current card.
- [ ] **Step 176** [W] ~90m: a write reads the card from the Well inside its transaction (`SELECT ... FOR UPDATE`), applies the change to that row, saves, then refreshes the map; `SaveTask`'s whole-card upsert is no longer used for an update. The change records who made it (`updated_by`, from the session or the service token).
- [ ] **Step 177** [B][V][C]: `$GT ./cmd/kanban-app/ ./pkg/database/` green; commit `fix(kanban): a write starts from the card in the Well, not from memory`.
- [ ] **Step 178** [TEST] ~90m: the routes, with a fake directory:
  1. `POST /api/v1/tasks/{id}/review {action: approve}` by an admin or the owner moves `review` to `done` with a review row in one transaction; by anyone else 403 with `Decide`'s reason;
  2. `{action: request_changes, note}` moves to `in-progress`; with `hand_back: true` on a card owned by `zhen` it moves to `todo` and renews `kanban_zhen_optin` with the reviewer as `opted_in_by`; `hand_back` on any other card is 400;
  3. a `PUT` or `POST` naming `done`, a create as `done`, and an inbound `tasks.updated` naming `done` are refused with 409 `review_required` (the inbound one dropped and counted); the path with no TaskManager refuses the same;
  4. `warn`: the same requests go through and are counted; `off`: as before this plan;
  5. the route sends `X-Requested-With` and falls under `pkg/bff`'s origin option (Step 77);
  6. `owner_kind` and `owner_subject` on a create or edit: the subject must be in the directory, else 400; the directory down: the edit keeps the old owner and says so;
  7. the review's note is stored on the review row, never appended to the description;
  8. the board's event `tasks.updated` carries the new status and no note.
- [ ] **Step 179** [B][V]: red.
- [ ] **Step 180** [W] ~150m: the route and the refusals in `cmd/kanban-app`; the directory client (`KANBAN_DIRECTORY_URL`, service token, Strict TLS; unset: owners stay text and only an admin approves); the review actions registered in the inventory (`cards:review`).
- [ ] **Step 181** [B][V][C]: `$GT ./cmd/kanban-app/` green; commit.
- [ ] **Step 182** [W] ~60m: `scripts/kanban/review-rule.sh show|set <off|warn|enforce>` and `scripts/kanban/map-owners.sh --print|--apply <file>` (a file of `owner text<TAB>person`; `--apply` first writes `kanban_tasks.before-owner-map-<UTC>.sql`), both in the shape of `scripts/well/batch-apply.sh`: values passed as psql variables, never pasted into SQL; each writes a log row. Their tests run them against a stub `psql` on `PATH` and against nothing else. **Trap (2026-12-22):** a script that calls `docker exec unheaded-postgres` reaches the live Well; the tests set `WELL_CONTAINER` to a name that does not exist and fail if the stub was not what ran.
- [ ] **Step 183** [B][V]: `bash scripts/kanban/test-review-rule.sh` green; `shellcheck` if the repository's gate runs it.
- [ ] **Step 184** [W] ~45m: metrics `unheaded_kanban_reviews_total{action}`, `unheaded_kanban_review_would_refuse_total`, `unheaded_kanban_review_refused_total{reason}`; the relay of `kanban_reviews` to `audit_events` (`pkg/adminlog`).
- [ ] **Step 185** [B][V]: green.
- [ ] **Step 186** [B][V] ~30m: mutants to `$S/rule-mutants.txt`: the trigger's card match; the trigger accepting `request_changes`; `Decide` letting a service through; the owner check; the `PUT` refusal; the inbound refusal; the read from the Well before a write; the mode read once at start instead of per decision. At least ten.
- [ ] **Step 187** [W][C]: `wiki/Service-Kanban-App.md` ("Review before Done": the picture, the table, the switch, the two scripts); the light gates; commit.
- [ ] **Step 188** [B] ~40m: a fresh reviewer, Appendix B with `LANE=rule`, writes `$S/review-rule.md`.
- [ ] **Step 189** [D]: as Step 43.
- [ ] **Step 190** [V]: **PHASE 7 EXIT GATE**: Steps 170, 174, 177, 181, 183 and 185 hold; `VERDICT: ready`.

## PHASE 8: KANBAN: THE BOARD, ZHEN'S ROADS, AND TELLING THE OWNER (Steps 191-210)

**Goal**: the board's buttons use the review route and say why a move is refused; Zhen's three writers follow the rule; a change request reaches the owner through one seam that ADR-140 can take over. **Prerequisite**: Phase 7 merged. **Time**: one night. **Agent**: `LANE=board`.

- [ ] **Step 191** [B]: `cd $R && git worktree add -b feat/admin-board $W develop`
- [ ] **Step 192** [R] ~30m: `cmd/kanban-app/static/js/{app,board,cards,api}.js`, `static/index.html`; `cmd/dashboard-backend/jstest/{harness.cjs,jstest_test.go}`; `cmd/zhen-agentd/{worker,scheduler,kanbanstore}.go`; `cmd/zhen-claude/review_cmd.go`; `pkg/zhenagent/{spec,sqlstore}.go`; `wiki/Zhen-Agents.md`.
- [ ] **Step 193** [W] ~30m: `cmd/kanban-app/jstest/`: the dashboard's harness and its Go runner, copied with their header; skipped where node is absent, as there. Nothing is installed.
- [ ] **Step 194** [TEST] ~60m: `jstest/review.cjs`: Approve posts `{action: approve}` to the review route and nothing to the card's `PUT`; Request changes asks for a note and posts it; "hand back to Zhen" is offered only on a card owned by `zhen`; a drop on Done from any column makes no request in `enforce` and shows "Done is reached by Approve, from Review"; a 403 shows the service's reason; a card with a `before_rule` review carries "Done before the review rule"; the owner field is a picker filled from the directory through `textContent`; a card whose owner is still text shows it with "not matched to a person"; the New Task form no longer offers Done.
- [ ] **Step 195** [B][V]: `$GT ./cmd/kanban-app/jstest/` red.
- [ ] **Step 196** [W] ~150m: `cards.js`, `app.js`, `board.js`, `api.js`, `index.html`, styles.
- [ ] **Step 197** [B][V][C]: jstest green; `scripts/check-js-lint.sh`; the two Go tests of the static files still pass; commit.
- [ ] **Step 198** [TEST] ~60m: Zhen's roads:
  1. the scheduler closes its `sched-*` card through `kanban_close_run_record` and holds no other way to `done` (`cmd/zhen-agentd`, store faked at the SQL level);
  2. the Champion's `kanban_update` refuses a status outside the four and refuses `done` with a sentence the model can read;
  3. `zhen-claude review accept` marks the run accepted, leaves the card in `review`, and prints "approve it on the board"; `reject` is unchanged;
  4. the worker, on a card that came back with a note, has the newest `request_changes` note in its prompt under its own heading, through the same redaction as the card's text;
  5. a card handed back carries the reviewer in `kanban_zhen_optin.opted_in_by` and the current `card_sha256`.
- [ ] **Step 199** [W] ~120m: `cmd/zhen-agentd`: `-kanban-store=pg` reads `WELL_KANBAN_DSN` as before and its statements fit `app_zhen_sched`'s grants; the enum check; `cmd/zhen-claude/review_cmd.go`; `pkg/zhenagent` reads the newest note as `app_zhen` (Step 168 grants it `SELECT` on `kanban_reviews`, nothing more). `deploy/systemd/zhen-agentd.env.example` names the new role.
- [ ] **Step 200** [B][V][C]: `$GT ./cmd/zhen-agentd/ ./cmd/zhen-claude/ ./pkg/zhenagent/ ./pkg/champion/` green; commit.
- [ ] **Step 201** [W] ~30m: the seam: `pkg/notify`: `type Notifier interface { Notify(ctx, Notice) error }`, a `Notice` holding a kind, the people by name, an id and a link, and no text. One implementation, the account-mail client. ADR-140 later adds a second that publishes `notify.*` on Wotan; the board does not change.
- [ ] **Step 202** [TEST] ~45m: the board, on `request_changes`: one `Notify` with the owner's name, the card's id and a link under `KANBAN_PUBLIC_URL`; no description, no note, and no title unless `KANBAN_MAIL_CARD_TEXT=title`; owner kind `none` or `service`: nobody is told; the notifier failing or unset: the review stands, the failure is counted, the answer says the owner was not told; nobody but the owner is named (D14).
- [ ] **Step 203** [W] ~45m: the call; `KANBAN_ACCOUNT_MAIL_URL`, `KANBAN_PUBLIC_URL`, `KANBAN_MAIL_CARD_TEXT`.
- [ ] **Step 204** [B][V]: `$GT ./cmd/kanban-app/ ./pkg/notify/` green.
- [ ] **Step 205** [V] ~30m: in one test process: the board, a fake issuer and the mailer's account route with a recording relay: a change request on an owned card produces one section in that person's next digest and no mail at once; the recorded mail holds the card's id and link and none of its text (T12).
- [ ] **Step 206** [B][V] ~30m: mutants to `$S/board-mutants.txt`: Approve sent as a `PUT`; the scheduler's own `done`; `accept` closing the card; the note left out of the prompt; the description added to the notice; a second recipient. At least eight.
- [ ] **Step 207** [W][C]: `wiki/Service-Kanban-App.md` (the board's words, who is told), `wiki/Zhen-Agents.md` ("Review and the board": accept, then Approve; a card handed back); the light gates; commit.
- [ ] **Step 208** [B] ~40m: a fresh reviewer, Appendix B with `LANE=board`, writes `$S/review-board.md`.
- [ ] **Step 209** [D]: as Step 43.
- [ ] **Step 210** [V]: **PHASE 8 EXIT GATE**: Steps 197, 200, 204 and 205 hold; `VERDICT: ready`.

## PHASE 9: TEAMS (Steps 211-226)

**Goal**: a group of people can own a card; any member, or an admin, approves it; a change request reaches each member. **Prerequisite**: Phases 2, 3 and 8 merged. **Time**: one night. **Agent**: `LANE=teams`.

- [ ] **Step 211** [DECIDE] D15: run this phase unless Q12 was answered "out". Out: skip to Step 227, and `owner_kind = 'team'` stays a value nothing sets.
- [ ] **Step 212** [B][R] ~20m: `cd $R && git worktree add -b feat/admin-teams $W develop`; read Phase 2's `adminapi.go`, Phase 7's `Decide`, Phase 8's notifier call.
- [ ] **Step 213** [W] ~45m: `NNN+8_config_identity_teams.sql` (`identity.teams(id, name, created_at, disabled_at)`, `identity.team_members(team_id, user_name, added_by, added_at)`, `identity_svc` may insert and delete members and never delete a team), its `MANIFEST` line, `scripts/well/test-identity-teams.sh`.
- [ ] **Step 214** [B][V]: the two Well gates; the proof script under `$RUN`.
- [ ] **Step 215** [TEST] ~60m: the issuer: create, rename and disable a team; add and remove a member (a person the issuer knows; at most `AUTH_TEAM_MAX_MEMBERS`, 50); each a write with a touch and a log row; the directory lists teams, and a team's members to a listed caller; `unheaded-auth team list|add|del|member add|member del` on the host do the same; a disabled team owns its cards still and approves nothing.
- [ ] **Step 216** [B][V]: red.
- [ ] **Step 217** [W] ~120m: routes, commands, directory.
- [ ] **Step 218** [B][V][C]: `$GT ./cmd/unheaded-auth/ ./pkg/identity/` green; commit.
- [ ] **Step 219** [TEST] ~45m: the board: a card owned by a team is approved by a member and refused for an operator who is not one; membership is asked of the issuer at the moment of the review, so a person removed a minute ago is refused; the issuer down: only an admin approves, and the answer says why; a change request names every member, and each gets one day's mail (D9); a card has one owner, a person or a team, never two.
- [ ] **Step 220** [W] ~60m: `Decide`'s `Members` function wired to the directory; the picker lists teams.
- [ ] **Step 221** [B][V][C]: `$GT ./cmd/kanban-app/... ./pkg/kanbanrule/` green; commit.
- [ ] **Step 222** [W] ~60m: the page's Teams section and `jstest/admin.cjs` cases 15 to 17 (members listed as text; add and remove through the touch; a team with cards warns before it is disabled).
- [ ] **Step 223** [B][V] ~20m: jstest and lint green; mutants to `$S/teams-mutants.txt`: membership cached; a disabled team approving; the cap; the fan-out mailing a non-member. At least six.
- [ ] **Step 224** [W][C]: `wiki/Service-Auth.md` ("Teams"), `wiki/Service-Kanban-App.md`; the light gates; commit.
- [ ] **Step 225** [B][D] ~60m: a fresh reviewer, Appendix B with `LANE=teams`, writes `$S/review-teams.md`; fixes as Step 43.
- [ ] **Step 226** [V]: **PHASE 9 EXIT GATE**: Steps 214, 218, 221 and 223 hold; `VERDICT: ready`.

## PHASE 10: REVIEWED, RUN WHOLE, MERGED: ONCE FOR EACH GROUP (Steps 227-238)

**Goal**: a night's lanes reach develop only after their reviews, one whole run with `-race` and every gate. **Time**: 2 hours a group, 90 minutes of it the two runs. **Agent**: coordinator. Run these twelve steps for each group of Appendix D (G1 to G5), with `G` set.

- [ ] **Step 227** [V]: every lane of the group passed its exit gate, and its review file's last line is `VERDICT: ready`. Not so → that lane goes back to its phase; the rest of the group may go on without it if nothing in the group needs it.
- [ ] **Step 228** [B] ~10m: `cd $R && git switch -c int/admin-$G develop` and, for each lane of the group in the order of its phase number, `git merge --no-ff -q feat/admin-<lane>`. Expect conflicts only in `db/migrations/MANIFEST`, `wiki/Service-Auth.md`, `wiki/Admin-Permissions.md` (regenerate, never hand-merge) and `monitoring/prometheus/prometheus.yml` (rerun `scripts/gen-prom-keep-list.py`).
- [ ] **Step 229** [B] ~5m: `cd $R && go build ./... && go vet ./... 2>&1 | tail -3 && scripts/gen-admin-inventory.sh --check && scripts/check-well-migrations.sh`
- [ ] **Step 230** [B] ~45m: `cd $C && git checkout -q --detach int/admin-$G && TAG=$G-pre` and the heavy run of Appendix C. No reviewer and no build agent's test runs beside it.
- [ ] **Step 231** [V]: against `$S/baseline.txt`: nothing new red. The whole run finds what package runs cannot: the repository-wide policy tests (`pkg/cmdline`, `pkg/wotan-client`, `pkg/uids`, `pkg/ports`), gosec at 27, `docs/LIVE-PATHS.md`, the keep list, the crypto inventory for the mailer's new link.
- [ ] **Step 232** [D] ~60m: a new red: fix it on the lane's branch with its test, merge again into `int/admin-$G`, rerun only the failed part, then Step 230 once more. Red a second time on the same thing → `[STUCK]`: the group does not merge, the next group's lanes that need it wait, the others go on.
- [ ] **Step 233** [C]: **MERGE**, alone in its command: `cd $R && git switch develop && test -z "$(git status --short --untracked-files=no)" && git merge --no-ff -S -q int/admin-$G -m "Merge int/admin-$G: S-ADMIN-PAGE, <what the group holds> (ADR-139)"` (`--no-gpg-sign` in place of `-S` when Step 3 said locked).
- [ ] **Step 234** [B] ~45m: `cd $C && git checkout -q --detach develop && TAG=$G-after` and the heavy run again.
- [ ] **Step 235** [V]: nothing new red, and `git diff int/admin-$G develop --stat` is empty. Red twice → `git revert -m 1 <merge>` alone in its command, `[STUCK]`.
- [ ] **Step 236** [B]: the group's lane worktrees and branches removed (`git worktree remove`, `git branch -d`); `int/admin-$G` deleted.
- [ ] **Step 237** [DOC-UPDATE]: one line in `~/tmp/next.md` (the group, the merge's hash, signed or not, what is dark); the plan's boxes for the group's phases ticked in one commit.
- [ ] **Step 238** [V]: **PHASE 10 EXIT GATE** (per group): develop holds the group, the after-merge run reads the baseline, the next night's agents have their phase text, `$S/amend.md` and the rules.

## PHASE 11: THE WHOLE THING, ATTACKED ONCE (Steps 239-250)

**Goal**: every row of "Threat cases" is tried end to end with the real binaries' code in one process, and one reader who built none of it tries to break it. **Prerequisite**: G1 to G5 merged. **Time**: one night. **Agent**: one build agent (`LANE=whole`), then a fresh reviewer, then the coordinator.

- [ ] **Step 239** [W] ~180m: `tests/e2e/adminpage/` (build tag `wellint`; its script `scripts/well/test-admin-page.sh` starts its own throwaway Postgres as `test-identity.sh` does, applies the migrations, and runs the tests): the issuer, the mailer with a recording relay, the board and the dashboard's admin proxy wired together in-process over TLS with test keys; one test per row T1 to T20, each driving the dashboard's public routes as a browser would, with a software authenticator from `pkg/webauthn`'s tests for the touch.
- [ ] **Step 240** [B][V] ~20m: the script, read first, under `$RUN`; twenty tests green. A row that cannot be driven end to end (T7's open stream) says in its skip message which lower test covers it.
- [ ] **Step 241** [B] ~10m: fuzzing, 60 s each, no crash: `FuzzAddress`, `FuzzSubject`, the frame's body decoder (`FuzzActionBody`), the reset code parser (`FuzzResetCode`).
- [ ] **Step 242** [B][V] ~15m: dark by default: `TestDark_Issuer` (no `/admin/` route, the route list equals F1's), `TestDark_Mailer` (two listeners, today's digest bytes), `TestDark_Board` (a board with cards: mode `off`, every old request behaves as before), `TestDark_Fronts` (no menu entry). Each starts the binary's handler with today's environment and nothing new.
- [ ] **Step 243** [B] ~60m: a fresh reviewer, Appendix B with `LANE=whole` and the range `<the commit before G1's merge>..develop`, writes `$S/review-whole.md`. It is told the threat table and asked for the row that is missing from it.
- [ ] **Step 244** [D] ~120m: every finding of medium or above fixed on `fix/admin-whole` with a test; a missing row becomes T21 and up, with its test; lows under 15 minutes fixed, the rest listed in the hand-off.
- [ ] **Step 245** [B]: a second fresh reviewer if anything was high; the last record ends `VERDICT: ready`.
- [ ] **Step 246** [B] ~45m: `cd $C && git checkout -q --detach fix/admin-whole && TAG=final` and the heavy run.
- [ ] **Step 247** [V]: nothing new red.
- [ ] **Step 248** [C]: the merge, as Step 233, of `fix/admin-whole` (it holds Step 239's tests too).
- [ ] **Step 249** [B][V] ~45m: the after-merge run (`TAG=final-after`); red twice → revert, `[STUCK]`.
- [ ] **Step 250** [V]: **PHASE 11 EXIT GATE**: Steps 240, 241, 242, 247 and 249 hold; `$S/mutants.txt` sums the lanes' files (at least 80); the hand-off lists the open lows.

## PHASE 12: WEST (Steps 251-285)

**Goal**: the code runs on west, dark first, then switched on one key at a time; the three things that can lock him out or surprise him (the page with the key, the rule's `enforce`, real account mail) are his steps, each rehearsed, each with one command back. **Prerequisite**: Phase 11; his word for the roll; west's hold on. **Time**: 2 hours of root steps, three days of `warn`, two sittings of 90 minutes. **Agent**: coordinator, sudo; never delegated. Nothing here touches east.

### The coordinator's root steps, numbered for one run

- [ ] **Step 251** [B] ~3m: `~/tmp/west-hold/west-hold --status; sudo docker ps --format '{{.Names}} {{.Status}}' | sort > $S/west.before; systemctl --failed --no-legend; curl -s http://127.0.0.1:9090/api/v1/targets | jq -r '.data.activeTargets | "\(map(select(.health=="up"))|length)/\(length)"'`. A failed unit or a target down that this plan did not cause: fix or name it first.
- [ ] **Step 252** [S][B][LIVE] ~1m: `cd $R && scripts/monitoring/maintenance.sh 60m "S-ADMIN-PAGE rollout"`. Undo: it ends by itself.
- [ ] **Step 253** [S][B] ~3m: `sudo install -d -m 0700 $B`, then copies with the date in their names, read by nobody but root: the users file H18 named; `/etc/unheaded/compose.env`; `$R/monitoring/.env`; `/etc/unheaded/alert-mailer/` (the directory, modes kept); `~/.config/unheaded/zhen-agentd.env`. `sudo ls -l $B` to `$S/west.copies.txt`: names and sizes, no content.
- [ ] **Step 254** [V]: five copies, each the size of its source. The users-file copy is the way back from Step 59's trap.
- [ ] **Step 255** [S][B] ~3m: the migrations, dry: `cd $R && sudo --preserve-env=WELL_MIGRATE_PASSWORD scripts/well/batch-apply.sh --dry-run --from <NNN+0> --through <NNN+8>` with the password read from `compose.env` into the command's environment and never printed (the helper round 3 used). If west still holds 063 back, from round 3's scratch copy of `db/migrations` (`~/.local/state/unheaded/roll-call/live/prep-mig.sh`).
- [ ] **Step 256** [V]: the list is this plan's files (eight without teams, nine with) and nothing else. Anything else pending → STOP: the ledger and the repository disagree, which is never applied through.
- [ ] **Step 257** [S][B][LIVE] ~5m: the same command without `--dry-run`. It takes its own backup set first and prints the directory: write it to `$S/west.pre-batch.txt`. **Rollback:** `sudo scripts/well/batch-rollback.sh <that directory>`, then Step 261's images back if they were rolled.
- [ ] **Step 258** [V] ~3m: the ledger has the new rows; `sudo scripts/kanban/review-rule.sh show` reads `off`; the count of `before_rule` reviews equals the count of `done` cards in `$S/west.card-status.txt`; the board still loads.
- [ ] **Step 259** [S][B][LIVE] ~3m: passwords for `mail_svc` and `app_zhen_sched`: for each of `MAIL_WELL_PASSWORD`, `KANBAN_SCHED_WELL_PASSWORD`, append to `/etc/unheaded/compose.env` only if absent, with a value drawn on the host and never shown (the loop of round 5's sessions rollout); `sudo scripts/well/set-role-passwords.sh; sudo scripts/well/set-role-limits.sh`. Undo: remove the two lines; the roles then cannot log in.
- [ ] **Step 260** [V]: `$S/connections.txt`'s sum, now read from the Well (`rolname`, `rolconnlimit`), is at most 47.
- [ ] **Step 261** [S][B][LIVE] ~15m: the three images of the main stack, one at a time, each with its tag first, as S-FLOW-NAMES Step 85: for `svc` in `auth dashboard-backend kanban-app`: `img=$(sudo docker inspect -f '{{.Config.Image}}' <its container>); sudo docker tag "$img" "${img%%:*}:pre-admin-page"; cd $R && sudo docker compose build $svc && sudo docker compose up -d --no-deps $svc`. **Rollback:** tag back, `up -d --no-deps --no-build $svc`.
- [ ] **Step 262** [V] ~5m: each healthy, restart count 0; the `/ready` sweep of S-ROLL-CALL Step 22a; a login by the probe account of S-LOOSE-ENDS Appendix D works; the issuer's `/admin/v1/users` answers 404 (dark); the issuer's log has no `auth.users_file_refused`.
- [ ] **Step 263** [D] ~15m: the issuer does not start or refuses the users file: tag back at once (people cannot log in while it is down), read `sudo docker logs --tail 40 unheaded-auth`, `[STUCK]`.
- [ ] **Step 264** [S][B][LIVE] ~8m: the mailer, same pattern, in `$R/monitoring`, tag `:pre-admin-page`. Nothing new is set, so it runs as before.
- [ ] **Step 265** [V] ~5m: `/metrics` answers in under a second; `unheaded_alert_mailer_max_per_day` is what `$S/west.mailer.txt` had; `AlertPipelineHeartbeat` keeps arriving; the next 09:00 digest arrives (checked the next morning by `unheaded_alert_mailer_messages_total{outcome="sent"}`).
- [ ] **Step 266** [S][B][LIVE] ~8m: the admin API on. Names appended to `compose.env` unseen, each only if absent: `AUTH_USERS_WELL=on`, `AUTH_ADMIN_FRONTS=dashboard-backend`, `AUTH_DIRECTORY_CALLERS=kanban-app,dashboard-backend`, `ADMIN_AUTH_URL` (the issuer's name inside the stack), `ADMIN_PAGE_URL` for Kanban, the wiki and the Zhen front, `KANBAN_DIRECTORY_URL`; `IDENTITY_WELL_PASSWORD` is there already if a providers file is (else set it as Step 259 did); recreate `auth`, `dashboard-backend`, `kanban-app`. Undo: remove the lines, recreate.
- [ ] **Step 267** [S][B][LIVE] ~5m (H16): zhen-agentd gives up the board's login: in `~/.config/unheaded/zhen-agentd.env`, `WELL_KANBAN_DSN` rewritten to log in as `app_zhen_sched` (the file edited in place by a script that prints nothing); `systemctl --user restart` of its units that run now. Then `app_kanban`'s password is changed (`compose.env`, `set-role-passwords.sh`) and `kanban-app` recreated, so the old login in any forgotten copy is dead. Undo: Step 253's copy of the file; the old password cannot come back, and need not.
- [ ] **Step 268** [V] ~5m: as the probe account (an operator): the menu has no Admin entry and `/api/v1/admin/auth/users` answers 403; `scripts/gen-admin-inventory.sh --check` against the running binaries' `--admin-inventory`; the board loads its cards; `journalctl --user -u 'zhen-agentd*' --since -10m` has no refused login.
- [ ] **Step 269** [S][B][LIVE] ~1m: `sudo scripts/kanban/review-rule.sh set warn`. Undo: `set off`. Nothing is refused in `warn`. `sudo scripts/kanban/review-rule.sh show` reads `warn`, and a card dragged to Done on the board still moves.
- [ ] **Step 270** [S][B][LIVE] ~10m: the mailer's new side, mail still not sent by it: the `data` network join and `ACCOUNT_MAIL_LISTEN`, `MAIL_ADMIN_FRONTS=dashboard-backend`, `MAIL_WELL_*`, `AUTH_ISSUER_URL` in `monitoring/.env`; `alert-mailer` added to the issuer's `AUTH_MFA_VERIFIERS` and `AUTH_CONTACT_RESOLVERS`; `ADMIN_MAIL_URL` for the dashboard; today's settings imported as the first version by a one-shot container, never by an exec into the running one: `sudo docker compose -f $R/monitoring/docker-compose.yml run --rm --no-deps alert-mailer settings import` (it reads the environment and the file and writes version 1). `account.mode` stays `dry-run` (the file's shipped value). Undo: remove the lines, recreate; the Well's rows stay and are ignored.
- [ ] **Step 271** [V] ~5m: `GET /admin/v1/mail/settings` through the dashboard, as the probe account: 403; the mailer's log says which settings it runs on and that they equal the environment's; the two old listeners answer as before; a test alert through Alertmanager's webhook reaches `GET /v1/outbox` exactly as it did.
- [ ] **Step 272** [V] three days later: `kanban_review_would_refuse` read and explained row by row in `$S/west.warn.md` (who would have been refused, on what). The scheduler's nightly card is not among them; if it is, Step 199 missed a statement: fix before Step 283.
- [ ] **Step 273** [DOC-UPDATE]: `~/tmp/next.md`: what is live, what is dark, the two sittings and what each needs from him.

### Sitting 1: the page (Stevie, about 90 minutes)

Needs S-KEY-GATE's drill done: his two keys enrolled and `AUTH_MFA_ROLES=admin` on west. Not done → the sitting waits, or he says to run it with `AUTH_ADMIN_STEP_UP=password`, which the plan does not recommend on a host others can reach.

- [ ] **Step 274** [STEVIE][S] ~15m: **the rehearsal of the way back, before anything is switched.** Appendix A1 is run once on a file user made for it: `sudo unheaded-auth user add rehearsal --roles observer`, a wrong password thirty times from this machine until 429, `sudo unheaded-auth user passwd rehearsal`, a login from the other address works, `sudo docker restart unheaded-auth` clears the lock here too, `sudo unheaded-auth user del rehearsal`. He has seen each command work before he needs one.
- [ ] **Step 275** [STEVIE] ~10m: he logs in to the dashboard with his key and opens Admin. His own row is a file user, read-only, with "managed on the host". The inventory lists what each role may do.
- [ ] **Step 276** [STEVIE] ~15m: he makes a person `probe2`, operator, with an address of his; touches the key; starts a reset; opens the link in a private window, sets a password, logs in as `probe2`: no Admin entry.
- [ ] **Step 277** [STEVIE] ~10m: he changes `probe2` to observer, then disables it: the private window's next click shows the login panel. He tries to disable himself and to take his own admin role: both refused with words.
- [ ] **Step 278** [V] ~10m: the History view shows each of those with who, before and after; `audit_events` has the same rows; no row holds a code, a hash or the whole address. `probe2` is left disabled or removed on the host, his choice.
- [ ] **Step 279** [STEVIE] ~20m: mail: he reads the settings (they are today's); lowers a cap by one and puts it back; sends the test mail in `dry-run` and sees it in the outbox. **Account mail for real** is `account.mode: send` in the file, his edit and his commit, and the mailer's restart: after it, one test mail must arrive. Undo: the line back to `dry-run`, restart. The reset by mail stays off unless he says otherwise here (Q4).
- [ ] **Step 280** [V]: the next morning's digest arrives as always, once.

### Sitting 2: the rule (Stevie, about 60 minutes)

- [ ] **Step 281** [STEVIE][S] ~20m: owners. `scripts/kanban/map-owners.sh --print` lists every owner text and its count; he says which text is which person; the file is applied (`--apply`, which writes its before-copy), and `sudo docker restart unheaded-kanban` so the board reads them.
- [ ] **Step 282** [STEVIE] ~15m: **the rehearsal, in `warn`:** he approves one card from Review, requests changes on one with a note, and drags one straight to Done: it moves, and `review-rule.sh show` lists the would-refuse row. He reads `$S/west.warn.md`.
- [ ] **Step 283** [STEVIE][S][LIVE] ~1m: on his word, `sudo scripts/kanban/review-rule.sh set enforce`. **The way back is one command, no restart:** `set off`.
- [ ] **Step 284** [V] ~10m: a drag to Done is refused with its sentence; Approve closes a card; the next morning Zhen's night ended in Review or Backlog and its run card closed as a record; the day's digest carries "Cards sent back to you" for the card of Step 282 if account mail is on.
- [ ] **Step 285** [V]: **PHASE 12 EXIT GATE**, 24 hours after Step 283: alerts at the known set; no failed unit; `unheaded_kanban_review_refused_total` explains itself; the rollback tags and `$B` are kept for 14 days, then removed by the coordinator.

## PHASE 13: RECORDS AND CLOSE (Steps 286-296)

**Goal**: every document that names a service, a key, a role or a page says what is now true. **Time**: 2 hours. **Agent**: coordinator, with the Librarian's list.

| Document | What changes |
|---|---|
| `docs/adr/ADR-139-shared-admin-page.md` | a "Built" section: what, where, the D decisions as taken, what is out. Its status word is his: it stays Proposed until he accepts |
| `docs/adr/ADR-INDEX.md`, `wiki/ADR-Index.md` (the hand-kept mirror) | 139's row; the counts table |
| ADR-140, ADR-114, ADR-157, ADR-103 | one dated note each: the seam `pkg/notify`; the origin check on two prefixes (N6 in part) and local people in the Well; a second kind of route that asks for `hwk`; the admin API beside the issuer's routes |
| `wiki/Admin-Page.md` (new), `wiki/_Sidebar.md`, `wiki/Home.md` | the page, the request path, every key, the host command for each action, "locked out" |
| `wiki/Service-Auth.md`, `wiki/Security-Keys.md`, `wiki/Alerting.md`, `wiki/Service-Kanban-App.md`, `wiki/Service-Dashboard-Backend.md`, `wiki/Zhen-Agents.md` | written in their phases; read once more together for one vocabulary |
| `wiki/The-Well.md` | the new roles, schema `mail`, the new tables; the three roles its table omits today (`log_writer`, `tyrin_svc`, `identity_svc`) |
| `wiki/Admin-Permissions.md` | generated; never edited |
| `CLAUDE.md` | "Authentication Framework": the admin API and its frame in four lines; the port table: 19132 |
| Generated | `docs/LIVE-PATHS.md` (`scripts/live-path-inventory.sh`), man pages (`scripts/gen-man.sh`), the Prometheus keep list, `compliance/crypto/cbom.cdx.json` for the mailer's new TLS links |
| `docs/security/application-threat-model.md` | the table T1 to T20 (and any T21 up), each with its test |
| `references/timeline.md` and its JSON and YAML | one entry |

- [ ] **Step 286** [DOC-UPDATE] ~20m: ADR-139's "Built"; the two index files.
- [ ] **Step 287** [DOC-UPDATE] ~15m: the four dated notes.
- [ ] **Step 288** [W] ~30m: `wiki/Admin-Page.md`, the sidebar, Home.
- [ ] **Step 289** [R][W] ~20m: the six service pages read together; `wiki/The-Well.md`.
- [ ] **Step 290** [W] ~10m: `CLAUDE.md`.
- [ ] **Step 291** [B] ~10m: the generated files, each by its script, each `--check` after.
- [ ] **Step 292** [W] ~15m: the threat model's table. No runbook is added or changed: `runbooks/MANIFEST.sha256` is under his seal. Two are proposed in the hand-off for a sitting: "the only admin is locked out", "the mail relay changes".
- [ ] **Step 293** [W] ~10m: the timeline entry and its mirrors; this plan's Kanban cards closed on the board, by Approve.
- [ ] **Step 294** [B][V] ~10m: `scripts/check-spdx.sh; cd $R && go test ./cmd/wiki-server/ -run 'Nav|Links'` (the wiki's link gates); `git status --short` shows only what this phase wrote.
- [ ] **Step 295** [C][DOC-UPDATE]: commit; `~/tmp/next.md`: done, live, his open words (ADR-139's status, the reset by mail, east, the two runbooks); the memory index line.
- [ ] **Step 296** [V]: **PLAN EXIT**: develop clean but for `?? demos/doom/`; `$C` removed; every box ticked or marked `[STUCK]` with its reason; nothing pushed.

---

## APPENDIX A: EMERGENCY PROCEDURES

**A1. The only admin cannot get in** (a lost key, a lock, a forgotten password, a broken page). Nothing on the page is the only way to anything. On the host, as root:
1. A lock: it is per name and address and ages out in 10 minutes; `sudo docker restart unheaded-auth` clears it at once.
2. The password: `sudo unheaded-auth user passwd <name>` (keeps roles and keys).
3. The keys: `sudo unheaded-auth user mfa reset <name>`, then `user key enrol-code <name>` and enrol in the browser. It mails at once (`AuthMFAReset`), which is right.
4. The gate itself in the way: `AUTH_MFA_ROLES=none` in the issuer's environment, recreate, repair, put it back. Logged.
5. No admin left at all (it should be impossible: T2): `sudo unheaded-auth user add <name> --roles admin`.

**A2. The issuer does not start after the roll.** Step 261's tag back, at once. If it refuses the users file (`auth.users_file_refused`): the file gained a field an older binary does not know; put Step 253's copy back.

**A3. A migration fails.** `batch-apply.sh` stops at the first failure and records nothing for it. Do not run it again: `batch-rollback.sh` with the directory it printed, fix the file on a branch, prove it in its proof script, start Phase 12 again from Step 255.

**A4. Alert mail stops.** The alert path must not depend on anything this plan adds. In this order: `GET /v1/status` (mode, caps); the log for `bound to another relay` (run `alert-mailer secret set` for the relay now configured, or put the relay back on the page); the Well down is not a cause (the last good copy is used: if it is not, that is a bug of Step 126 case 3, roll the mailer back to `:pre-admin-page`). The heartbeat from east says so within its window either way.

**A5. The board refuses what it should allow.** `sudo scripts/kanban/review-rule.sh set off`: one command, no restart, logged. Then read `unheaded_kanban_review_refused_total` by reason.

**A6. Zhen's night fails with a refused login or a refused statement.** Step 253's copy of `zhen-agentd.env` does not help (the old password is gone): give `app_zhen_sched` the grant the log names, by a migration on a branch, or set `-kanban-store=memory` for the night. The worker's own road (`app_zhen`) is not touched by this plan.

**A7. West runs short of memory.** One heavy run at a time under Appendix C's limits; never a reviewer beside it; at most two build agents.

**A8. A touch cannot be given** (the browser does not offer the key at the page's origin). The page's origin must be in `AUTH_WEBAUTHN_ORIGINS` and on or under the RP ID: a setting of S-KEY-GATE's drill, not of this plan. Until then every action has its host command (`wiki/Admin-Page.md`).

## APPENDIX B: THE REVIEWER'S BRIEF

A fresh agent with no part in the code. Give it the range and the phase's text, not a conclusion.

> You are reviewing code you did not write. Repository `$W`, branch `feat/admin-$LANE`. Read `docs/adr/ADR-139-shared-admin-page.md`, the phase's section of `docs/battle-plans/S-ADMIN-PAGE-battle-plan.md` with its threat rows, then `git diff develop...HEAD`. Change nothing in the tree. Try:
> - to change a person, a role, a mail setting or a card's Done state without being an admin, without a touch, from another site, through a caller that is not on the list, or with no database;
> - to make the service believe the front about who the person is, or to reuse or re-aim a touch;
> - to leave no admin, to lock the last one out, or to make the first one from the page;
> - to learn from any answer, status or timing whether a name exists;
> - to get a password, a hash, a code, a token or the relay password into a log line, a log row, an API answer or the page;
> - to get text you control into a mail header, or a mail to an address that is not a person's own;
> - to reach Done by SQL as any role but the board's, or as the board without a review of that card;
> - to find a check that now exists twice (ADR-165), or a value an adopter cannot change without editing code.
>
> Weaken each check in a copy (`go test -overlay` from a scratch directory) and see whether a test goes red; name every check no test defends. Run only the packages the diff touches, wrapped in `systemd-run --user --scope -q -p MemoryHigh=1800M -p MemoryMax=2200M -p MemorySwapMax=512M`, with `-p 2`; no sudo; no `docker exec` into a running container; read a script before running it. Write `$S/review-$LANE.md` first as a skeleton, then fill it: method in five lines; a table `id | severity | file:line | what an attacker does | fix`; the mutants you tried and which lived. Time box: 40 minutes. The last line is exactly `VERDICT: ready` or `VERDICT: not ready`.

## APPENDIX C: QUICK REFERENCE

**The heavy run** (the suite with `-race`, then `ci-local.sh`, then the meta-gate; about 45 minutes; one at a time):
```bash
systemd-run --user --scope --quiet -p MemoryHigh=6G -p MemoryMax=7G -p MemorySwapMax=1G -p CPUWeight=20 -p IOWeight=20 env V_DIR=$S ~/.local/state/unheaded/run-verify.sh $C $TAG; tail -30 $S/$TAG.out
```

**New keys, none hard-coded.** Each has its line in the wiki page of the service that reads it.

| Key | Read by | As shipped |
|---|---|---|
| `AUTH_USERS_WELL` | issuer | unset: the file only |
| `AUTH_ADMIN_FRONTS` | issuer | empty: no admin route |
| `AUTH_ADMIN_STEP_UP`, `AUTH_ADMIN_TOUCH_TTL` | issuer | `key` where admins need one, else `password`; 0 |
| `AUTH_ADMIN_MIN_ADMINS` | issuer | 1 |
| `AUTH_DIRECTORY_CALLERS`, `AUTH_CONTACT_RESOLVERS` | issuer | empty |
| `AUTH_RESET_ADMIN_TTL`, `AUTH_RESET_TOKEN_TTL` | issuer | 1h, 15m |
| `AUTH_RESET_BY_MAIL`, `AUTH_RESET_MAIL_ROLES`, `AUTH_RESET_PER_ACCOUNT_PER_DAY`, `AUTH_RESET_LINK_BASE` | issuer | false; every person's role not in `AUTH_MFA_ROLES`; 3; none |
| `AUTH_TEAM_MAX_MEMBERS` | issuer | 50 |
| `ACCOUNT_MAIL_URL` | issuer, board | unset: no account mail |
| `AUTH_BFF_CROSS_ORIGIN` | every `pkg/bff` front | `admin` (the admin and review prefixes) |
| `ADMIN_PAGE_URL` | every front's menu | unset: no entry |
| `ADMIN_AUTH_URL`, `ADMIN_MAIL_URL`, `ADMIN_TLS_SERVER_NAME`, `ADMIN_TIMEOUT` | dashboard | unset: "not configured"; 5s |
| `ACCOUNT_MAIL_LISTEN`, `MAIL_ADMIN_FRONTS`, `MAIL_WELL_*` | mailer | unset: two listeners, no Well, as today |
| `account.mode`, `account.max_per_day`, `account.max_per_hour`, `account.per_recipient_per_day`, `account.work_mail`, `account.ceiling_per_day`, `max_per_day_ceiling` | mailer, policy file | `dry-run`; 6; 3; 3; `daily`; 12; today's 6 |
| `KANBAN_DIRECTORY_URL`, `KANBAN_ACCOUNT_MAIL_URL`, `KANBAN_PUBLIC_URL`, `KANBAN_MAIL_CARD_TEXT` | board | unset; unset; unset; `none` |
| the review rule's mode | the Well, `kanban_review_rule` | `enforce` on an empty board, `off` on one with cards |

**New routes.** Issuer, behind `AUTH_ADMIN_FRONTS`: `GET /admin/v1/users`, `POST /admin/v1/users`, `POST /admin/v1/users/{name}/disable|enable|unlock|reset`, `PUT /admin/v1/users/{name}/roles|contact`, `GET /admin/v1/inventory`, `GET /admin/v1/log`, teams under `/admin/v1/teams`; behind their own lists: `GET /admin/v1/directory`, `POST /admin/v1/contacts/resolve`; from a front: `POST /password/change`, `POST /reset/request`; open, under budgets: `POST /reset/complete`. Mailer, on its third listener: `GET|PUT /admin/v1/mail/settings`, `POST /admin/v1/mail/test`, `GET /admin/v1/mail/log`, `POST /internal/v1/account-mail`. Board: `POST /api/v1/tasks/{id}/review`. Dashboard: `/admin`, `/api/v1/admin/{auth|mail}/...`. Every `pkg/bff` front: `/auth/reset`, `/auth/reset/request|complete`, `/auth/password`.

**The host command for each page action.** `unheaded-auth user add|passwd|roles|contact|disable|enable|del|move-to-well`, `user key list|del|enrol-code`, `user mfa reset`, `team ...`; `unheaded session revoke-all --subject <name>`; `alert-mailer secret set`, `alert-mailer settings import|show`; `scripts/kanban/review-rule.sh`, `scripts/kanban/map-owners.sh`.

**Never:** push; change `~/tmp/west-hold.conf`; print a value from `/etc/unheaded`; `git add -A`; a credential or a MAC address in any file; a new outside module, package, library, image or tool; `docker exec` into a running `unheaded-*` container from a test; a runbook added or edited; anything on east.

## APPENDIX D: LANES, NIGHTS, AND THE ESTIMATE

| Night | Lane A | Lane B | Group merged the next morning | Needs first |
|---|---|---|---|---|
| 0 (2 h) | Phase 0, coordinator | | | his word |
| 1 | Phase 1 `frame` | | G1 | Phase 0 |
| 2 | Phase 2 `users` | Phase 5 `mail` (runs into night 3) | G2: users | G1 |
| 3 | Phase 3 `page` | Phase 7 `rule` | G3: mail, page, rule | G2 |
| 4 | Phase 4 `reset` | Phase 8 `board` | G4: reset, board | G3 |
| 5 | Phase 6 `acctmail` | Phase 9 `teams` (or nothing) | G5: acctmail, teams | G4 |
| 6 | Phase 11 `whole`, review, last merge | | | G5 |
| 7 | Phase 12, the root steps | | | his word for the roll |
| 7 + 3 days | `warn` is read | | | |
| then | sitting 1, sitting 2, Phase 13 | | | the key gate's drill |

**The critical path:** Phase 0, 1, 2, 3, 4, 6, 11, 12: seven nights. Phases 5, 7, 8 and 9 ride beside it.

**The estimate:** 10 agent-nights of building (Phase 5 takes a night and a half), in 5 nights of wall time with two lanes; 1 night for Phase 11; 1 night of root steps; 3 days in which nothing is done; 2 sittings, about 2.5 hours of his time; 2 hours of records. Without teams: 9 agent-nights, the same wall time. Thirteen whole runs of 45 minutes are in those nights: the baseline, two for each of the five groups, two in Phase 11.

**What can stretch it:** H8 or H10 false (a night each); the mailer's network join refused (D19's flip, half a night); a high finding in Phase 11 (a night); the key gate's drill not done (the sittings wait, nothing else does).

---

*S-ADMIN-PAGE, forged 2026-12-24. 14 phases, 296 steps. Not to be executed until Stevie lifts the freeze for it.*
