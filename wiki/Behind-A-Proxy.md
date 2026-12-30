# Behind a proxy

What a page of ours does when a proxy or a tunnel stands in front of it, and how to declare one. The decision is [ADR-168](../docs/adr/ADR-168-a-page-behind-a-proxy.md); its cause is [the incident of 2026-12-25](../docs/incidents/2026-12-25-board-readable-through-a-tunnel.md).

## A proxy nobody declared

A request with a forwarding header (`X-Forwarded-For`, `Forwarded`, `X-Real-IP`, `CF-Connecting-IP` and their like) from an address the service does not know as a proxy is **outside**, whatever network it comes from:

- what `AUTH_ANONYMOUS_FROM` opens stays closed: 401;
- nobody signs in: 403, "this page is reached through a proxy the host does not know: ask the operator to declare it";
- the line has `via=unknown`, `unheaded_http_unknown_proxy_requests_total{service}` counts it, and `UnknownProxySeen` mails at once ([[Alerting]]).

The same holds for a tunnel in front of a declared proxy, where the request shows it: `via=relayed`.

A session obtained by another road still works there.

## Declare it

| Setting | What | Default |
|---|---|---|
| `HTTP_TRUSTED_PROXIES` | addresses and networks of the proxies, separated by commas. A network shorter than /8 (IPv6: /7) stops the start | none; the compose stack gives the dashboard Traefik's address |
| `HTTP_CLIENT_ADDR_HEADER` | one header with the client's address alone, read in place of `X-Forwarded-For`. Name it only when the proxy sets it on every request | unset |
| `HTTP_CLIENT_IPV6_PREFIX` | the IPv6 network that counts as one client | `64` |

The value is the address **the service sees** as its peer: `remote_addr` in the refused request's line. Then the log's `client`, the request limits and the login budgets are those of the real client.

- **Give the proxy an address of its own.** Everything on the host reaches a container from the gateway of its Docker network, and everything on loopback is `127.0.0.1`. With such an address declared, a scrape or a script there cannot be told from the proxy and gets 401 without a credential.
- **The proxy overwrites the client's header, or appends to it.** One that passes on what the client wrote lets the client choose its address.
- **A declared proxy opens nothing for its clients.** People sign in. A program calls the service directly, with a certificate ([[Service Auth|Service-Auth]], "Client certificates"). Never give a proxy a certificate of the deployment CA.

### nginx

```nginx
location / {
    proxy_pass https://192.0.2.20:20001;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $remote_addr;   # overwrites what the client sent
    proxy_set_header X-Real-IP "";                   # and drops the other names for it
    proxy_set_header CF-Connecting-IP "";
}
```

`HTTP_TRUSTED_PROXIES=192.0.2.10`, nginx's own address.

### Caddy

```
board.example.com {
    reverse_proxy https://192.0.2.20:20001
}
```

Caddy overwrites `X-Forwarded-For` unless its `trusted_proxies` is set. `HTTP_TRUSTED_PROXIES=192.0.2.10`, Caddy's address.

### A tunnel client

A tunnel ends on the host that runs its client, so its peer address is loopback or a Docker gateway. Run the client in a container of its own with a fixed address in the service's network, and declare that address. For Cloudflare's client also set `HTTP_CLIENT_ADDR_HEADER=CF-Connecting-IP`.

**A tunnel on a host always mails at once** (`HostTunnelSeen`), the operator's own too, and there is no setting that declares one as planned. The one way to state it is the row of the unit it runs in ([[Alerting]], "What the host did not expect").

Before a page is public: sign in through the tunnel once, ask for `/api/v1/tasks` and `/metrics` without a login (both 401), and read the `client` of those lines: it is the visitor's address.

## What this cannot see

A plain TCP forward (`ssh -R`), or a proxy that adds no header, looks like a program on the host. While certificates are required ([[Service Auth|Service-Auth]]) its users get the empty page and the sign-in, and share one login budget. With `UNHEADED_TLS_MTLS_ENABLED` at `ask` or `false` they read what the networks open: on such a host, only the host's own check for tunnels stands against it. The rest is in the ADR, "What this does not solve".
