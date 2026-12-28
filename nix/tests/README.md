# Container definition tests

`container_test.go` reads the files under `nix/containers/` and `nix/modules/hardening.nix` as text, comments removed, and checks:

- each container's address, service port, memory ceiling, hardening name and start order
- the firewall opens the service's port
- addresses are unique and on `10.10.10.0/24`
- the addresses and ports the gateway, Cuirass, Kanban and the dashboard use belong to a container that opens them
- every service container imports and enables the hardening module, asks for `CAP_NET_BIND_SERVICE` only, and does not weaken it; the module sets the directives
- every file in `nix/containers/` imports and enables that module, listed in the table or not; the two exceptions (`base.nix`, `timeguru.nix`) are named in the test
- `sophia-eye.nix`: no capability, both of its units hardened, and the module's DROP rule kept off the host's network it shares

It does not evaluate Nix, start a container or open a connection. What a running container does (isolation, limits, health) is not tested here.

```bash
go test ./nix/tests
```

A new container gets a row in the `containers` table.

`container-tests.nix` is a NixOS VM harness for LXD. It does not run: LXD left nixpkgs, no container image is imported in it, and it copies the Go file without the definitions the tests read.
