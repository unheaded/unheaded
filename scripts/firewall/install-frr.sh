#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# install-frr.sh — Build and install FRR from ~/tmp/frr-master/
# For: bare metal or NixOS non-declarative install
#
#   install-frr.sh                  build, install, configure
#   install-frr.sh --configs-only   put the repo's configs in place, nothing else

set -euo pipefail

FRR_SRC="${FRR_SRC:-${HOME}/tmp/frr-master}"
INSTALL_PREFIX="${INSTALL_PREFIX:-/usr}"
JOBS="${JOBS:-$(nproc)}"

ETC="${FRR_ETC:-/etc/frr}"
CONFIGS="$(cd "$(dirname "$0")/../../routing/frr" && pwd)"

# The directory belongs to the account frr, so a name in it may be a link
# frr made, and root would write through it. Root takes the directory first:
# from then on nobody else can make or swap a name there. Each file is put
# in place of whatever has its name, and the directory goes back last.
deploy_configs() {
    local f
    mkdir -p "$ETC"
    chown -h root:root "$ETC"
    chmod 0750 "$ETC"
    for f in frr.conf daemons vtysh.conf; do
        cp --remove-destination "$CONFIGS/$f" "$ETC/$f"
        chmod 640 "$ETC/$f"
    done
    chown -hR frr:frrvty "$ETC"
}
if [[ "${1:-}" == --configs-only ]]; then
    deploy_configs
    exit 0
fi

echo "Building FRR from: $FRR_SRC"
echo "Jobs: $JOBS"

# Install build deps (Debian/Ubuntu)
if command -v apt-get &>/dev/null; then
    apt-get install -y \
        git autoconf automake libtool make libreadline-dev texinfo \
        pkg-config libpam0g-dev libjson-c-dev bison flex \
        libc-ares-dev python3-dev libelf-dev libcap-dev \
        cmake libprotobuf-c-dev protobuf-c-compiler \
        libsystemd-dev libsqlite3-dev libunwind-dev
fi

# Create FRR user/group
groupadd -r -g 92 frr 2>/dev/null || true
groupadd -r -g 85 frrvty 2>/dev/null || true
useradd -r -u 92 -g frr -G frrvty -d /var/run/frr frr 2>/dev/null || true

cd "$FRR_SRC"
./bootstrap.sh

./configure \
    --prefix="$INSTALL_PREFIX" \
    --sysconfdir=/etc/frr \
    --localstatedir=/var/run/frr \
    --sbindir=/usr/lib/frr \
    --enable-user=frr \
    --enable-group=frr \
    --enable-vty-group=frrvty \
    --enable-multipath=64 \
    --enable-vtysh \
    --enable-isisd \
    --enable-bfdd \
    --enable-bgpd \
    --enable-zebra \
    --enable-mgmtd \
    --enable-staticd \
    --disable-ospfd \
    --disable-pimd \
    --disable-ldpd \
    --with-pkg-extra-version=-unheaded

make -j"$JOBS"
make install

# Install systemd service
cp /usr/lib/frr/frr.service /etc/systemd/system/ 2>/dev/null || true
systemctl daemon-reload
systemctl enable frr

deploy_configs

echo "✓ FRR installed. Start with: systemctl start frr"
