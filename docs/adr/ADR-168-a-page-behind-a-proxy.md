<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2026 Stevie Bellis.
-->
# ADR-168: A page behind a proxy: a proxy nobody declared is outside, a program shows a cert, the host names what it did not expect

**Status:** Proposed. The questions that shape it were answered by Stevie on 2026-12-29 (below). Built, reviewed and merged into `develop` 2026-12-30 (`de41ebb81`). Live on west since that day, first with `UNHEADED_TLS_MTLS_ENABLED=ask`; certificates are required there since 2027-01-01, after a day in which no service listener was called without one. The links that ask for none are the exceptions in `config/tls/links.yaml`. Not on east. "Today" in the text means `develop` at `61f2a957f`, before it.
**Date:** 2026-12-29
**Related:**
- [The incident of 2026-12-25](../incidents/2026-12-25-board-readable-through-a-tunnel.md), the cause
- ADR-147 decision 16 ("Close them": the metric ports, the task list and the dashboard's `/metrics` answer named networks only)
- ADR-165 (one home for each security decision; this takes its client-address piece and answers its H5)
- ADR-166 (events judged as they arrive; this takes one narrow slice, D7)
- ADR-114 and ADR-138 (login budgets; the Zhen front's client address), ADR-103 (service auth), ADR-100 (alert mail), ADR-112 (the freeze, lifted for this plan only), ADR-167 (the standing tunnel to orion)
- Plan: [S-POSTERN-GATE](../battle-plans/S-POSTERN-GATE-battle-plan.md)

## Context

On 2026-12-25 a tunnel client on west published three pages. For about three and a half days the kanban board could be read from the internet without a sign-in. No bug was needed:

- The source gate (`pkg/auth`, `AUTH_ANONYMOUS_FROM`) asks which address the TCP connection comes from. A tunnel client on the same host connects from loopback or from the Docker gateway, and both are inside the networks it opens for.
- `/ws` on kanban was under no gate.
- No service reads or logs a forwarded address, so the logs name the proxy and never the client.
- Nothing on the host said that a new package, unit, listener or tunnel program was there.

The code's own documents knew the first point as a limit: `wiki/Service-Kanban-App.md` says a proxy inside those networks opens the board to everyone it serves, and `wiki/Service-Auth.md` that the login budget behind a proxy is one for everybody.

Two more facts matter for the decision. Client certs are required by default in `pkg/tls`, but nine services in `docker-compose.yml` and eleven units under `deploy/systemd/` switch that off. And the gateway already has a sound resolver of the client address (`services/gateway/middleware/ratelimit.go`, `ClientIP`), which nothing else uses.

## Answered (Stevie, 2026-12-29)

| # | Question | Answer |
|---|---|---|
| Q1 | ADR-112's freeze | lifted for this plan only |
| Q2 | Reads of the kanban board | first a sign-in for every read; changed the same day: a local program needs no sign-in, it needs a cert. A person in a browser signs in |
| Q3 | A forwarding header from a peer nobody declared | outside every network, and sign-in is refused with a plain message |
| Q4 | What mails at once | `UnknownProxySeen` and `HostTunnelSeen`; an unexpected unit or listener and a stale inventory go in the digest |
| Q5 | A declared exposure | no. Every tunnel is a security event and mails at once, the operator's own too |
| Q8 | IPv6 | one /64 is one client; the length is a setting |
| Q9 | Access lines and levels | one rule and the same four levels in every service; the answer's code is in the line |
| Q10 | Which reads need a cert | everything the source gate opens |
| Q11 | A cert alone, or a cert and a network | both |
| Q12 | Which certs | a setting, from a pattern to one name; required by default between any two services, and a setting switches it off |

Q6 (removing the tunnel client) and Q7 (the startup script) are work in the plan and decide nothing here.

## Proposed decision

### Who the client is

**D1. Proxies are declared.** `HTTP_TRUSTED_PROXIES` is a list of networks, empty by default. A value that does not parse stops the start, with the key's name in the message. So does a list that holds `0.0.0.0/0` or `::/0`: it would make every client's header true.

**D2. The client is the nearest hop that is not a trusted proxy.** `X-Forwarded-For` is read from the right, and only when the TCP peer is a trusted proxy; from anyone else it names nobody. `HTTP_CLIENT_ADDR_HEADER` may name one header with a single value (such as `CF-Connecting-IP`) to read instead, under the same condition. One function in `pkg/httputil` does this, and a gate refuses a second reader. It answers with the peer, the client, and how the request came: `direct`, `trusted`, `relayed` or `unknown`. A chain that does not parse, or is too long, is `unknown`. `relayed` is D4's second case.

**D3. A limit counts a client's unit.** An IPv4 address, or an IPv6 network of a length that is a setting, 64 by default. This is ADR-165's H5. Every limit and login budget of a front uses it.

**D4. A forwarding header from an undeclared peer makes the request "outside".** It is never anonymous, whatever network the peer is in. It cannot sign in: 403, with a line that tells the operator to declare the proxy. It is counted (`unheaded_http_unknown_proxy_requests_total`) and logged, by every service whose auth is on or that has the shared HTTP metrics; a listener with `/metrics` alone and a service of neither kind do not count. The headers that mark a request this way include `X-Forwarded-For`, `Forwarded`, `X-Real-IP`, `CF-Connecting-IP` and `True-Client-IP`.

The same holds for an undeclared proxy that stands behind a declared one. A tunnel client on the host that speaks to the declared proxy is, to that proxy, a client on loopback or on the Docker gateway. So when a declared proxy names the client and the request shows that this client itself passed on somebody's request, it came `relayed`: it is outside, cannot sign in, needs a credential on every gated path even where `AUTH_ANONYMOUS_FROM` is empty, and is counted. The client stays the one the declared proxy named, so limits still tell clients apart. What shows it:

- a further hop in `X-Forwarded-For`, `X-Original-Forwarded-For` or `Forwarded` that is neither the client nor a declared proxy, or cannot be read;
- a header for one address (`X-Real-IP`, `CF-Connecting-IP`, `True-Client-IP` and their like, or the header `HTTP_CLIENT_ADDR_HEADER` names) that names someone else;
- more entries in `Via` or `X-Forwarded-Host`, `-Port`, `-Proto`, `-Server` than there are declared proxies on the way;
- a tunnel's own mark (`CF-*`, `CDN-Loop`, `Tailscale-*`) without its address header, when the client is loopback or private.

What a declared proxy writes itself, such as Traefik's `X-Real-IP` and `X-Forwarded-Host`, says nothing beyond that proxy and stays `trusted`.

### What opens

**D5. The source gate judges the client and covers every path a program reads.** On kanban `/api`, the stream and `/ws`; `/metrics` on kanban, dashboard, wiki, tyrin and the issuer. It opens for either of:

- a verified client cert whose name is allowed (D9), shown by a client inside `AUTH_ANONYMOUS_FROM`;
- an operator session.

`AUTH_ANONYMOUS_FROM` stays as the network condition and opens nothing by itself. This holds while client certs are required. With the key of D8 at `ask` or `false`, the gate follows the network alone, with D4 applied. The page shell stays open; it holds no data. `/metrics` of a service that is no page, and of the issuer, takes a cert from any network where `AUTH_ANONYMOUS_FROM` is unset; the compose files set it for every service with this gate. The issuer takes no session and no token there: a cert only.

**D8. A cert is required by default on every link between two of our services or programs.** `UNHEADED_TLS_MTLS_ENABLED` takes three values:

| Value | Meaning |
|---|---|
| `true` (default) | a caller without a cert the deployment CA signed is refused |
| `ask` | a cert is checked when one is shown; nobody is refused for want of one. For moving a host without going blind |
| `false` | no cert is asked for |

Any other value stops the start. Today anything but `false` means `true`. A mode other than `true` is logged at start, counted, and shown in the digest. A front, which people reach in a browser, asks at the handshake and requires in the handler (D5). A service is a front by its code, never by a setting.

**D9. Which names are allowed is a setting per service.** `UNHEADED_TLS_CLIENT_NAMES` is a list of patterns matched on the cert's DNS names. `web-01.example.com` allows that name; `*.example.com` allows one more label, so neither `a.b.example.com` nor `example.com`. `*` stands for one whole first label and nothing else. Unset, every cert the CA signed is allowed. A bad pattern stops the start.

**D10. No header ever stands for a cert.** `X-Client-Cert`, `X-Forwarded-Client-Cert`, `X-SSL-Client-Verify` and their like change nothing, from any peer. Through any proxy, declared or not, a program has no cert at the service and needs a session. It follows that a cert counts only on a request that came `direct`: a cert that a declared proxy shows is the proxy's own, not its clients'.

**D11. Links to software that is not ours are listed.** Postgres, ClickHouse, VictoriaMetrics, Vector, Alertmanager, Grafana and Traefik on the called side are exceptions, each a row with a reason in one inventory of links. A gate holds the count: the list can only shrink. Requiring certs in each is a rollout of its own.

### What is written down and who is told

**D6. Every service writes an access line, by one rule.** It names the peer, the client and how the request came, the exact `status` and its `status_class` (`2xx` to `5xx`). A refusal gets a line too.

| Answer | Level |
|---|---|
| a probe or a static file, below 400 | `debug` |
| a served page or API call | `info` |
| 4xx | `warn` |
| 5xx | `error` |

Every service takes `LOG_LEVEL` with `debug`, `info`, `warn` or `error` (default `info`) and spells the level alike in every line. The fields `ip`, `source` and `remote_addr` keep meaning the socket peer; `client` and `via` are added. The line holds the path without its query string.

**D7. A host names what nobody stated.** Units and listeners, loopback included, are compared with a list kept in the repository, each entry with its reason. Package changes are shipped to the log store and noted in the daily audit. Tunnel programs are matched by program name (`HOST_TUNNEL_NAMES`), and `ssh` by its forwarding flags. No argument becomes a label, since a token may sit in one.

A tunnel is a security event and mails at once. There is no declared exposure. The one standing reverse tunnel (ADR-167) is stated by its unit's name in the host's list and raises nothing; a second one beside it mails.

The slice this takes from ADR-166 is one line of its "Where to look first": a port that begins to listen. It is judged against a stated list, not against a learned normal. The engine, the shift rows and everything else in ADR-166 stay parked.

### What stays as it is

The issuer (`cmd/unheaded-auth`) takes no forwarded address for its limits. It counts the address of its TCP peer. It refuses the steps of a sign-in on the roads D4 names, as every front does. The Zhen front keeps stripping every forwarding header and setting its own (ADR-138); it refuses such a sign-in before it strips them, also where the app behind it does the login.

## What this does not solve

**A proxy that adds no forwarding header cannot be told from a local caller by headers.** A plain TCP forward, `ssh -R`, or a proxy told to add nothing arrives from loopback as `direct`. What follows depends on D8:

- **Certs required:** the caller behind it still has no cert, so what the source gate covers stays closed. The page shell is open and the sign-in page works, and all its users share one login budget.
- **`ask` or `false`:** the board's data and `/metrics` are **open** to everyone behind it, as on 2026-12-25. A host in either mode is protected from an undeclared proxy only as far as the proxy announces itself.

D7 is the second net for that case, and it has holes: a tunnel program under another name, or one that runs elsewhere and reaches the host over the LAN, is not matched by name.

Also not solved:

1. **A proxy that holds an allowed cert, sits inside the networks and adds no header** opens the data to everyone it serves. Nothing at the service can see it. A cert is not to be given to a proxy.
2. **A declared proxy is believed.** If it passes on a client's own `X-Forwarded-For` as its last hop, or is taken over, the client address is what it says.
3. **A tunnel that sends only `X-Forwarded-For`, in front of a declared proxy that overwrites it,** leaves nothing to see: the request is that of a client on loopback or the Docker gateway. Traefik overwrites by default, and so does our gateway. The host's inventory (D7) is what catches the tunnel.
4. **A session works through an undeclared proxy.** Sign-in is refused there, but a session cookie obtained by another road is still a session.
5. **Root on the host** can change the lists, the scripts and the certs. ADR-167 is the answer to that, not this.
6. **The past.** Who read the board in those days stays unknown.

## Considered and refused

| Idea | Why not |
|---|---|
| A sign-in for every read | chosen first on 2026-12-29 and replaced the same day by certs: a program on the host would have needed a stored login or a token; a cert it can hold as its own identity |
| A declared exposure with an end time, which quiets the alert | every tunnel is an event. A declaration is one more thing that can be forgotten, or be made by whoever opened the tunnel |
| Parsing RFC 7239 `Forwarded` | one more grammar to get wrong, and the proxies we name send `X-Forwarded-For`. The header is recognised, so it marks a request as D4 says, and is never read for an address |
| A network alone as proof | this is what failed: everything on the host shares loopback, and a container's gateway stands for whatever is behind it |
| A cert alone, from any network | a key that leaks would work from anywhere that reaches the port |

## Settings

| Key | Default | A bad value |
|---|---|---|
| `HTTP_TRUSTED_PROXIES` | empty: no proxy is trusted | stops the start; so do `0.0.0.0/0` and `::/0` |
| `HTTP_CLIENT_ADDR_HEADER` | unset: `X-Forwarded-For` | stops the start |
| `HTTP_CLIENT_IPV6_PREFIX` | 64 | stops the start |
| `AUTH_ANONYMOUS_FROM` | as today | stops the start, as today |
| `WIKI_OPEN_READS` | unset: with `AUTH_ENABLED=true` and no `AUTH_ISSUER_URL` the wiki does not start. `true` shows its pages to everybody instead. With an issuer it changes nothing | any value but `true` counts as unset |
| `UNHEADED_TLS_MTLS_ENABLED` | `true` | stops the start |
| `UNHEADED_TLS_CLIENT_NAMES` | unset: every cert the CA signed | stops the start |
| `LOG_LEVEL` | `info` | stops the start |
| `HOST_TUNNEL_NAMES` | the common tunnel programs | the plan's Phase 7 sets it |

## Not established

1. Whether every caller on west and east can be given a cert without a gap. `ask` for a day, with the count of callers that show none, is how it is measured before certs are required.
2. Whether each live cert carries a DNS name. D9 matches nothing else.
3. The gateway falls back to `X-Real-IP` when a trusted proxy sends no `X-Forwarded-For`, and a test holds it to that. D2 has no such fallback: a host that needs it names the header. Which of the two gives way is settled when the gateway moves to the shared function.
4. Whether a maintenance window may quiet the two at-once alerts. The plan recommends no.

## Consequences

- A script that reads the board or `/metrics` over loopback today gets 401 once certs are required, until it has one. The plan lists every such reader first.
- An adopter who puts a proxy in front must declare it, or nobody can sign in. The message says so.
- A visitor whose own forward proxy adds `X-Forwarded-For` cannot sign in where the declared proxy appends to that header: the request looks like a tunnel's. The edge should overwrite the header.
- Any visitor behind a declared proxy can raise the unknown-proxy counter, and so its alert, by sending such a header. The counter says that somebody claimed to be a proxy, not that a tunnel is there.
- Declaring a shared address, such as loopback or a Docker gateway, ends anonymous local reads from it: a scrape or a script at that address cannot be told from the proxy, and gets 401. A proxy is better given an address of its own.
- A wiki that ran with auth on and no issuer does not come up after the update until `AUTH_ISSUER_URL` names one, or `WIKI_OPEN_READS=true` says that its pages are for everybody.
- The operator's own tunnel mails the operator.
- A lost or mistyped setting closes a service instead of opening it.
- Certs become something every host must issue, renew and watch for each caller, probes and Prometheus included.
