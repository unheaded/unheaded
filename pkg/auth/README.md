# pkg/auth -- Authentication Skeleton

## Status: Stub (P1 Security Backlog)

This package defines the authentication interfaces and stub implementations
for the Unheaded Kingdom. It is referenced by TODO.md items #16 (no auth on
any endpoint) and #43 (auth middleware missing).

## Design

Two authentication mechanisms are planned:

### 1. JWT (External API Clients)

- Used by: Dashboard UI, CLI (`wotan-ctl`), third-party integrations
- Flow: Client presents `Authorization: Bearer <token>` header
- Validation: JWKS endpoint or pre-shared public key
- Claims: `sub` (subject), `roles` (authorization), `exp` (expiry, required: a token without it is refused)
- Library: `golang-jwt/jwt` (not yet added to go.mod)

### 2. Service tokens (Inter-Service Communication)

- Used by: All service-to-service calls within the Kingdom (ADR-103)
- Flow: each binary mints a 5-minute EdDSA token per target; TLS 1.3 carries it
- Trust: verifiers re-read `trust.d` every 30 seconds, so adding or removing a `.pub` needs no restart, provided the directory existed when the service started: one created later (first `unheaded-keygen` on a host) needs a restart; user-token keys stop being trusted after three JWKS TTLs with no good fetch
- Validation: the caller's `.pub` in `trust.d`, the caller in `AUTH_ALLOW_CALLERS`
- Identity: `sub` = key name (e.g. `timeguru`, `captain`)

### Audit trail

Every refusal, at authentication or at RBAC, over HTTP or gRPC, is recorded as
one JSON line with the service, path (for gRPC, the full method), method (`GRPC`
for gRPC), peer address and subject, never a credential. By default these go to
stderr, the service's journal. `AUTH_AUDIT_LOG=<path>` keeps every decision in
that file, each accepted credential included, with a further line from RBAC
where the service has it. Paths and methods are cut to 512 bytes. Packaged
units declare `LogsDirectory=unheaded/<name>`, so
`AUTH_AUDIT_LOG=/var/log/unheaded/<name>/auth-audit.log` in the unit's env file
works under `ProtectSystem=strict`; any other path needs `ReadWritePaths=`.

The file rotates by size: past 64 MiB it moves to `<path>.1`, older generations
shift up, and `<path>.7` is dropped, so the trail holds at most 512 MiB and
keeps the newest events. Nothing else may rotate it, and copy generations off
the host if the trail must outlive that bound. A rotation that fails loses no
event and drops no extra generation: writing carries on in the current file,
which outgrows 64 MiB until a rotation works, the failure goes to stderr, and
the next attempt waits for another 64 MiB. A `<path>.next` beside the trail is
the empty new file of a rotation that stopped; the next one replaces it.

`AUTH_AUDIT_LOG=/dev/stdout`, `/dev/stderr` or `/dev/fd/N` is the service's own
stream, for a container with a read-only filesystem: every decision is written
to that descriptor as it is (a duplicate of it, so it also works where the name
cannot be opened again, as with stderr under the journal), nothing rotates and
no directory is opened. A write waits when the stream's reader does. A
descriptor that can hold no trail is refused at start: one not open for
writing, a directory, and the null device.

Any other value is a file, and its last part must be the file itself:

- A symbolic link there is refused wherever it leads, in one line that names
  the path and the link's target. Name the file itself; the directory may be a
  link.
- Anything but a regular file (a FIFO, a device, a directory) is refused, and
  the open never waits on it. `/dev/null` is refused too, by name or as a
  stream, since a trail is not thrown away in silence: leave the setting unset
  to write refusals to the journal. The refusal says so.
- A name with no directory part is a file in the working directory.
- The service must be able to read, search and write the directory: it is held
  open (`os.Root`), and the live file, the spare and the generations are
  reached only through it. Whatever is under `<path>.next` when a rotation
  starts is removed, a planted link or FIFO as itself, and the new file is made
  with `O_EXCL`: nothing is written through a link.

One process has one audit trail per destination. `NewServiceAudit` returns the
same logger for the same file or stream however often and from wherever it is
called. A file is one under every name: its path as written, its directory by a
link (device and inode), a hard link to the live file. A stream is the open
file its descriptor leads to. `NewServiceChain`,
`NewServiceAuthenticator`, `SetupMiddleware` and a service's own call all get
it, so a service with an HTTP and a gRPC listener (wotan, protocol-api) has one
file, one lock and one size count without handing anything on. A second service
name on the same destination is refused as a fault in the program. Outside this
package nothing calls `NewFileAuditLogger` or opens `AUTH_AUDIT_LOG` itself
(`TestNobodyElseOpensTheAuditTrail`: no Go file outside it may so much as name
them). Beneath that, one process has one rotating file for a file, for a caller
of `NewFileAuditLogger`: it is shared, counts its users and closes with the
last; a write after that is refused. Two processes on one path are not supported:
each rotates under the other and events are lost. Nothing refuses it.

An event is one line and one `write`, whole and in order, made before `Log`
returns: no line waits in memory for another, and nothing flushes later. The
line is encoded by hand into a pooled buffer and is byte for byte what
`encoding/json` writes for the event (`audit_encode_test.go`: every byte,
invalid UTF-8, U+2028, a random corpus and fuzz seeds); the timestamp is
formatted once a second. Once warm a line allocates nothing. Its cost:
`go test -run '^$' -bench BenchmarkAuditLog -benchmem ./pkg/auth/`.

On `/metrics`: `unheaded_auth_audit_lines_total` (lines written whole),
`unheaded_auth_audit_write_failures_total` (lines that were not),
`unheaded_auth_audit_files_open` (rotating files held: 1 for a file, 0 for a
stream or unset) and `unheaded_auth_audit_directory_replaced_total` (below).

If the directory is moved aside or removed and another is put at its name while
the service runs, the next rotation counts it
(`unheaded_auth_audit_directory_replaced_total`; no alert rule reads it yet)
and goes on in the directory now at the name. stderr says that the trail
continues there once a rotation there has worked, and until then that the
directory was replaced and the rotation failed. What was written before stays
in the directory that left. With none at the name the rotation fails as above.

A log that cannot be opened stops a service built on `NewServiceHandler`,
`NewServiceChain`, `NewServiceMiddleware` or `NewServiceAuthenticator`. On
`SetupMiddleware`, whose callers cannot exit, the service keeps running, refuses
every request outside `/health`, `/ready` and `/metrics`, and records the
refusals on stderr.

### One of each for a process

A service builds its auth by more than one road (`NewServiceChain` for HTTP,
`NewServiceAuthenticator` for gRPC, a minter for each client it holds). The
constructors give every road the same thing for the same destination; the table
is inside the constructor (`once.go`), so no caller hands anything on.

| Thing | Constructor | One for | Stays the caller's own |
|---|---|---|---|
| The Well's API-key store | `OpenAPIKeyStore("well")` | login, host, port and database: one pool, 2 connections | the store's clock option |
| API-key file | `NewFileAPIKeyStore` | the path as written; a tool's `WithAnyAPIKeyFileOwner` and a service's checked owner do not mix | the clock option |
| OIDC issuer's keys | `NewJWKSVerifier` | the issuer URL and the HTTP client | audience, lifetime cap, refetch budget |
| Trust directory | `NewTrustDir` | the path as written | the verifier's allowlist and audience |
| Canary file | (`NewServiceChain`, `NewServiceAuthenticator`) | the path as written | the guard's service name and trail |
| Service token minter | `LoadServiceTokenMinter` | the key file's path as written | nothing: one key is one identity |
| Audit trail | `NewServiceAudit` | the file under every name, or the stream | nothing: one process is one service |

What is shared only reads. What decides whom to let in stays with the road that
was configured, so sharing never widens trust: two verifiers over one trust
directory keep their own allowlists; two verifiers of one issuer keep their own
audience. Keys fetched by one HTTP client are never given to a verifier told to
use another: another client is another source, and a source holds the client it
is told by.

A thing that is read is one for its path as written (made absolute and cleaned,
no link resolved). A road that names a directory or file through a link reads
through the link at every reload, so when the link is pointed elsewhere that
road follows; two spellings of one file are two readers. The audit trail is the
other way: it is written, two writers on one file lose events, so it is one for
a file under every name (`once.go`, `writtenPath`).

The same destination asked for with other settings is refused at start, in a
line that names both and no secret: another password, sslmode or CA for the
same login at the Well; another key lifetime or plain-http rule for the same
issuer and client; another name for the same key file.

Each constructor still looks at its file or directory when called (permissions,
content), so a later caller is told when it has gone bad. A minter's key file is
opened and its size, time and inode compared at every `LoadServiceTokenMinter`:
a key replaced on disk is read by the next call and never changes under a minter
already held, as before.

An issuer's keys and their fetch are shared; the refetch for an unknown `kid`
is each verifier's own, one every 30 s, so unknown `kid`s sent to one road do not
hold back a new key on another, and the key one road fetches is every road's.
For a process the forced refetches at one issuer are held to 8 in any 30 s
(`jwksForcedPerInterval`), however many verifiers it builds; no binary in the
tree builds more than two for one issuer and client.

The Well's pool is never closed: `APIKeyStore` has no `Close` and no service's
shutdown reaches its authenticators. It ends with the process.

Outside this package nothing may build one of these by another road
(`TestNobodyElseBuildsWhatAProcessHasOneOf`): `NewServiceTokenMinter`,
`NewWellAPIKeyStore`, `database.AppAuthConfig` (but the session admin tool's own
login), or an empty `TrustDir`, `JWKSVerifier` or `ServiceTokenMinter`.

The tables last as long as the process. A test of another package that starts
an issuer, or asks for one destination with two sets of settings on purpose,
calls `authtest.Isolate(t)` first; it is a test's only (the same rule fails a
non-test file that names it).

### Common Interface

Both backends implement `Authenticator`:

```go
type Authenticator interface {
    Authenticate(ctx context.Context, r *http.Request) (*Identity, error)
}
```

### Middleware Integration

```go
// Example: protect all API routes with JWT
mux.Handle("/api/v1/", auth.Middleware(jwtValidator)(apiHandler))
```

### Identity Propagation

Once authenticated, the `Identity` is stored in the request context:

```go
identity := auth.IdentityFromContext(r.Context())
if identity != nil && identity.HasRole("admin") {
    // authorized
}
```

## Implementation Roadmap

1. **Alpha (current):** Stub implementations, interfaces defined
2. **Beta:** JWT validation with JWKS
3. **GA:** Full RBAC, token rotation, CRL/OCSP, audit logging

## Files

- `auth.go` -- Interfaces, stubs, middleware, Identity type
