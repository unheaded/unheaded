# Log levels

Every service has the same four levels, takes them from one setting and spells them alike ([ADR-168](../docs/adr/ADR-168-a-page-behind-a-proxy.md) D6).

| Level | Means |
|---|---|
| `error` | something failed that the service had to do |
| `warn` | it goes on, and somebody should look: a refusal, a retry, a setting that opens more than its default |
| `info` | normal work: a start, a stop, a page served |
| `debug` | the rest: probes, static files, inner steps |

## The setting

`LOG_LEVEL`: `debug`, `info`, `warn` or `error`; unset is `info`. Any other value stops the start and names the key. It is read once, at the start (`logger.MustStart`, `pkg/logger/level.go`), for zerolog, `pkg/logger`, `log/slog` and the standard library's log. A line of the last has no level of its own and is written at `info`, unless it begins with `[DEBUG]`, `[INFO]`, `[WARN]` or `[ERROR]`; a panic or an accept error that `net/http` reports is an `error`.

Tyrin's `TYRIN_LOG_LEVEL` and the `--log-level` flags still work and take the same four values; `LOG_LEVEL` goes before them. A program that uses one says so at its start.

At `warn` the lines of served requests are gone, and with them the answer to "who read this page". Refusals and failures stay. At `error` the refusals go too: refused sign-ins, refused certificates and the warning that certificates are not required. Their counters stay.

Programs that print a result for a person take no level: `docs/policy/log-level-exempt.txt`. `scripts/check-log-levels.sh` fails on a new program that does neither.

## The access line

One line for each answered request, by one rule in every service (`pkg/httputil/accesslog.go`):

| Answer | Level |
|---|---|
| a probe (`/health`, `/ready`, `/live`, `/metrics`) or a static file, below 400 | `debug` |
| any other below 400 | `info` |
| 400 to 499 | `warn` |
| 500 and above | `error` |

| Field | What |
|---|---|
| `status`, `status_class` | the exact code, and `2xx`, `3xx`, `4xx` or `5xx` |
| `remote_addr` | the other end of the connection |
| `client` | whom it spoke for; the same address unless a declared proxy named another ([[Behind a proxy|Behind-A-Proxy]]) |
| `via` | `direct`, `trusted`, `unknown` or `relayed` |
| `method`, `path`, `duration`, `request_id` | the path has no query string: tokens and codes travel there |
| `event` | a stream or a WebSocket has two lines: `open`, and `end` when it closes |

A refusal of the sign-in or the source gate has `status` and `status_class` too. Where the lines go: [[Log Aggregation|Log-Aggregation]].
