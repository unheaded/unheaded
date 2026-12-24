#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2026 Stevie Bellis.
#
# tool-pins.sh — every release-pinned tool's version and sha256, in one place.
# Sourced by the scripts that fetch them (through lib/fetch-tool.sh, which
# checks the sha256 on every use). scripts/check-tool-freshness.sh reads the
# *_VERSION lines and fails once a newer release has been out 7 days.
#
# A bump changes VERSION and SHA256 together. Take the sha256 from the
# project's own release (GitHub's asset digest, or the published .sha256sum
# cross-checked against the release notes), never from a mirror.
#
# Not here: the two archives scripts/install-prerequisites.sh puts on a host
# (the Go release of go.mod's toolchain line, node_exporter). Their versions
# and sha256s are at the top of that script, so an operator can replace them
# from the environment; the same rule applies to a bump.
# shellcheck disable=SC2034  # read by the scripts that source this

OXLINT_VERSION="1.98.0"
OXLINT_SHA256="72eb71df0560331f1277b1158beabe2dc3b807001acd4d33d7f4c1c5bdea4c05" # oxlint-x86_64-unknown-linux-musl.tar.gz

GITLEAKS_VERSION="8.30.1"
GITLEAKS_SHA256="551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb" # gitleaks_<v>_linux_x64.tar.gz

SYFT_VERSION="1.58.0"
SYFT_SHA256="8bf6b1b9f1cd0b9eaca595f8f4b45f5d2815850a5b0f78d31fac0023772d24e8" # syft_<v>_linux_amd64.tar.gz

GRYPE_VERSION="0.124.0"
GRYPE_SHA256="eac3d7bfde660dcf286c32da3e470e1dd957fe5fe31bf4b32967587b35fb28fe" # grype_<v>_linux_amd64.tar.gz

COSIGN_VERSION="3.1.7"
COSIGN_SHA256="51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe" # cosign-linux-amd64 (bare binary; cosign_checksums.txt)


BUF_VERSION="1.76.0"
BUF_SHA256="a5207dc47826c273d84ce310b803e802c44d5de7d00e999ab3f240905696a0b8" # buf-Linux-x86_64 (bare binary; sha256.txt)

# hadolint runs from its image, pinned by digest (scripts/check-hadolint.sh).
HADOLINT_VERSION="2.16.1"
HADOLINT_IMAGE_DIGEST="sha256:852e4609764fec1b365d00938c39b88e985ed0cee41232a0a7650806f785965c" # hadolint/hadolint:v<v>-alpine

# trivy's misconfig ratchet (scripts/check-trivy-misconfig.sh) compares against a
# baseline, so CI and a local seed must run the same trivy AND the same checks
# bundle: trivy downloads the newest bundle of its major version on every run
# unless told otherwise. security.yml reads all three from here. Bump them
# together and re-seed docs/policy/trivy-misconfig-baseline.tsv (--update only
# drops rows; a new check that fires is a reviewed decision).
TRIVY_VERSION="0.77.0"
TRIVY_IMAGE_DIGEST="sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36" # aquasec/trivy:<v>
TRIVY_CHECKS_BUNDLE="mirror.gcr.io/aquasec/trivy-checks@sha256:b591e9190cff4aa4e385b1a25bccfd9ecf178d3c77fd194e1410b7ce7e1df058" # trivy-checks:2, 2026-10-28


# Vector on east as a host package (config/vector/vector-east.yaml). Same
# version as west's compose image timberio/vector:<v>-debian, so both hosts
# run the same VRL; bump the two together. apt.vector.dev (the project's
# current repository) and the legacy packages.timber.io serve different bytes
# for 0.43.1-1 (the apt copy is 862 bytes larger); this pins apt.vector.dev's.
# Not in check-tool-freshness.sh's TOOLS: the compose image is not either.
VECTOR_DEB_VERSION="0.43.1-1"
VECTOR_DEB_URL="https://apt.vector.dev/pool/v/ve/vector_0.43.1-1_amd64.deb"
VECTOR_DEB_SHA256="a8c01eeda385da9b8b5a09446fd01b615539713fd0e04bf9efd100b1a1c0b083"
