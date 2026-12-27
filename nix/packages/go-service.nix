# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# What every Go service package here shares: the repository's one Go module.
# The services have no go.mod of their own and import unheaded/pkg/..., so
# their source is the repository root, and the command is a subPackage of it,
# the same one the root Dockerfile builds.
#
#   import ./go-service.nix { inherit lib buildGo127Module; } {
#     pname = "timeguru"; command = "services/timeguru/cmd/timeguru"; ...
#   }
#
# The code needs Go 1.27 (pkg/tls and pkg/crypto/mlsig use its ML-DSA; with 1.26
# they do not compile), so nixpkgs has to be one that has buildGo127Module: the
# revision nix/flake.lock names (2026-03) is older, and stops here saying so.
#
# vendorHash is the hash of `go mod vendor`. It changes with go.mod and
# go.sum, and a build with a stale one fails and prints the right one. By hand:
#   go mod vendor -o /some/dir && nix hash path --sri /some/dir

{ lib, buildGo127Module }:

{ pname, version, command, description, binary ? pname }:

buildGo127Module {
  inherit pname version;

  src = lib.cleanSource ../..;

  vendorHash = "sha256-ZR4JzuzjYhNern8fV2nmWjKg9vhi1frcj/rVEGmF87s=";

  subPackages = [ command ];

  env.CGO_ENABLED = 0;

  ldflags = [ "-s" "-w" "-X unheaded/pkg/cmdline.Version=${version}" ];

  # The gates run the tests (scripts/ci-local.sh); some want a host's /etc.
  doCheck = false;

  # The binary is named after its directory; the container units run ${binary}.
  postInstall = lib.optionalString (baseNameOf command != binary) ''
    mv $out/bin/${baseNameOf command} $out/bin/${binary}
  '';

  meta = {
    inherit description;
    license = lib.licenses.gpl3Plus;
    mainProgram = binary;
  };
}
