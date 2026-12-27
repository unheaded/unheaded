#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
#
# Unheaded Host Setup
# Fully automated setup for any Linux host (bare metal or VM)
#
# Supports: AWS EC2, Azure VM, GCP, Oracle Cloud, VMware, QEMU/KVM, bare metal
# Requirements: Linux kernel 5.8+, root/sudo access
#

set -euo pipefail

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Logging functions
log_info() {
    echo -e "${BLUE}[INFO]${NC} $*"
}

log_success() {
    echo -e "${GREEN}[SUCCESS]${NC} $*"
}

log_warn() {
    echo -e "${YELLOW}[WARN]${NC} $*"
}

log_error() {
    echo -e "${RED}[ERROR]${NC} $*"
}

# Check if running as root
check_root() {
    if [[ $EUID -ne 0 ]]; then
        log_error "This script must be run as root or with sudo"
        exit 1
    fi
}

# Detect OS
detect_os() {
    if [[ -f /etc/os-release ]]; then
        . /etc/os-release
        OS=$ID
        OS_VERSION=$VERSION_ID
        log_info "Detected OS: $OS $OS_VERSION"
    else
        log_error "Cannot detect OS. /etc/os-release not found."
        exit 1
    fi
}

# Check kernel version
check_kernel() {
    KERNEL_VERSION=$(uname -r | cut -d. -f1,2)
    REQUIRED_VERSION=5.8

    if awk "BEGIN {exit !($KERNEL_VERSION >= $REQUIRED_VERSION)}"; then
        log_success "Kernel version: $(uname -r) (>= $REQUIRED_VERSION)"
    else
        log_error "Kernel version $(uname -r) is too old. Required: >= $REQUIRED_VERSION"
        exit 1
    fi

    # Check kernel config for eBPF support
    if [[ -f /proc/config.gz ]]; then
        if zcat /proc/config.gz | grep -q "CONFIG_BPF=y"; then
            log_success "Kernel BPF support: enabled"
        else
            log_warn "Kernel BPF support: not detected (eBPF features may not work)"
        fi
    elif [[ -f "/boot/config-$(uname -r)" ]]; then
        if grep -q "CONFIG_BPF=y" "/boot/config-$(uname -r)"; then
            log_success "Kernel BPF support: enabled"
        else
            log_warn "Kernel BPF support: not detected (eBPF features may not work)"
        fi
    else
        log_warn "Cannot verify kernel BPF config (no /proc/config.gz or /boot/config-$(uname -r))"
    fi
}

# Check for required tools
check_prerequisites() {
    log_info "Checking prerequisites..."

    local missing=()

    # Docker / Docker Compose (required for make deploy)
    if command -v docker &> /dev/null; then
        log_success "Docker: $(docker --version | head -1)"
        if docker compose version &> /dev/null; then
            log_success "Docker Compose: $(docker compose version --short 2>/dev/null || echo 'available')"
        else
            log_warn "Docker Compose plugin not found (required for 'make deploy')"
        fi
    else
        log_warn "Docker not found (required for 'make deploy')"
    fi

    # bpftool (required for eBPF)
    if command -v bpftool &> /dev/null; then
        log_success "bpftool: $(bpftool version 2>/dev/null | head -1 || echo 'available')"
    else
        log_warn "bpftool not found (will be installed with dependencies)"
    fi

    # Go (required for building)
    if command -v go &> /dev/null; then
        log_success "Go: $(go version)"
    elif [[ -x "/usr/local/go/bin/go" ]]; then
        log_success "Go: $(/usr/local/go/bin/go version) [at /usr/local/go/bin/go]"
    else
        log_warn "Go not found (will be installed with dependencies)"
    fi

    # curl (required for health checks)
    if command -v curl &> /dev/null; then
        log_success "curl: available"
    else
        missing+=("curl")
    fi

    if [[ ${#missing[@]} -gt 0 ]]; then
        log_warn "Missing tools (will be installed): ${missing[*]}"
    fi
}

# Install dependencies based on distro
install_dependencies() {
    log_info "Installing dependencies..."

    case $OS in
        ubuntu|debian)
            export DEBIAN_FRONTEND=noninteractive
            apt-get update
            apt-get install -y \
                lxd lxd-client \
                snapd \
                build-essential \
                curl wget \
                jq \
                net-tools \
                bridge-utils \
                iptables \
                bpftool \
                "linux-headers-$(uname -r)" \
                clang llvm \
                golang-go \
                rustc cargo \
                nginx \
                git \
                make \
                pkg-config \
                libssl-dev \
                libbpf-dev
            ;;
        fedora|rhel|centos)
            dnf install -y \
                lxc lxd \
                snapd \
                gcc gcc-c++ make \
                curl wget \
                jq \
                net-tools \
                bridge-utils \
                iptables \
                bpftool \
                kernel-devel \
                clang llvm \
                golang \
                rust cargo \
                nginx \
                git \
                openssl-devel
            ;;
        arch)
            pacman -Sy --noconfirm \
                lxd \
                snapd \
                base-devel \
                curl wget \
                jq \
                net-tools \
                bridge-utils \
                iptables \
                bpf \
                linux-headers \
                clang llvm \
                go \
                rust \
                nginx \
                git \
                openssl
            ;;
        *)
            log_warn "Unsupported distro: $OS. Attempting generic setup..."
            ;;
    esac

    log_success "Dependencies installed"
}

# Setup LXD
setup_lxd() {
    log_info "Setting up LXD..."

    # Check if LXD is already initialized
    if lxd waitready --timeout=10 2>/dev/null; then
        local networks
        networks="$(lxc network list --format csv)" ||
            { log_error "cannot list LXD's networks: not initializing over what may be there"; exit 1; }
        if grep -q '^lxdbr0,' <<<"$networks"; then
            log_info "LXD already initialized, skipping..."
            return
        fi
    fi

    # Initialize LXD with preseed. No core.trust_password: the fallback value
    # this file used to ship was public, and LXD 5.21 trusts clients by token
    # instead; scripts/cuirass-lxd-trust.sh issues a restricted client
    # certificate the token way (S-CLEAN-SLATE M-040).
    cat <<EOF | lxd init --preseed
config:
  core.https_address: '[::]:8443'
networks:
- name: lxdbr0
  type: bridge
  config:
    ipv4.address: 10.10.10.1/24
    ipv4.nat: "true"
    ipv6.address: fd42:474b:622d:259d::1/64
    ipv6.nat: "true"
    dns.mode: managed
storage_pools:
- name: default
  driver: dir
  config:
    source: /var/lib/lxd/storage-pools/default
profiles:
- name: default
  devices:
    eth0:
      name: eth0
      network: lxdbr0
      type: nic
    root:
      path: /
      pool: default
      type: disk
EOF

    # Wait for LXD to be ready
    lxd waitready --timeout=30

    log_success "LXD initialized"
}

# Setup networking for Unheaded
setup_networking() {
    log_info "Setting up networking..."

    # Enable IP forwarding
    sysctl -w net.ipv4.ip_forward=1
    sysctl -w net.ipv6.conf.all.forwarding=1

    # Make permanent: a file of its own, so a second run changes nothing.
    cat > /etc/sysctl.d/60-unheaded.conf <<EOF
# Unheaded networking (scripts/setup-host.sh)
net.ipv4.ip_forward = 1
net.ipv6.conf.all.forwarding = 1
net.ipv4.conf.all.rp_filter = 1
net.ipv4.tcp_syncookies = 1
net.ipv4.conf.all.accept_redirects = 0
net.ipv6.conf.all.accept_redirects = 0
net.ipv4.conf.all.send_redirects = 0
net.ipv4.conf.all.accept_source_route = 0
net.ipv6.conf.all.accept_source_route = 0
EOF

    sysctl -p /etc/sysctl.d/60-unheaded.conf

    log_success "Networking configured"
}

# Install Nix (for NixOS containers)
install_nix() {
    log_info "Installing Nix..."

    if command -v nix &> /dev/null; then
        log_info "Nix already installed, skipping..."
        return
    fi

    # Install Nix (multi-user)
    # to a file first: a page that breaks off half way must not run as root.
    local installer
    installer="$(mktemp)"
    if ! curl -fsSL --proto '=https' https://nixos.org/nix/install -o "$installer" || ! sh "$installer" --daemon; then
        rm -f "$installer"
        log_error "Nix was not installed"
        exit 1
    fi
    rm -f "$installer"

    # Source nix
    if [[ -f /nix/var/nix/profiles/default/etc/profile.d/nix-daemon.sh ]]; then
        . /nix/var/nix/profiles/default/etc/profile.d/nix-daemon.sh
    fi

    # Enable flakes
    mkdir -p ~/.config/nix
    grep -qs '^experimental-features' ~/.config/nix/nix.conf ||
        echo 'experimental-features = nix-command flakes' >> ~/.config/nix/nix.conf

    log_success "Nix installed"
}

# Setup eBPF environment
setup_ebpf() {
    log_info "Setting up eBPF environment..."

    # Check if BPF filesystem is mounted
    # (findmnt, not mount | grep -q: grep leaves at the first match, mount dies
    # of the closed pipe, and a second bpffs would hide every pin.)
    if ! findmnt -n -t bpf -M /sys/fs/bpf >/dev/null; then
        mount -t bpf bpf /sys/fs/bpf
        grep -qE '^[^#[:space:]]+[[:space:]]+/sys/fs/bpf[[:space:]]' /etc/fstab ||
            echo "bpf /sys/fs/bpf bpf defaults 0 0" >> /etc/fstab
    fi

    # Increase rlimit for locked memory (required for eBPF)
    cat > /etc/security/limits.d/60-unheaded.conf <<EOF
# Unheaded eBPF (scripts/setup-host.sh)
* soft memlock unlimited
* hard memlock unlimited
EOF

    # Apply immediately
    ulimit -l unlimited

    log_success "eBPF environment ready"
}

# Create unheaded user
setup_user() {
    log_info "Creating one nologin system account per service..."

    local project_root
    project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
    install -d -m 0755 /etc/sysusers.d
    install -m 0644 "$project_root/deploy/sysusers.d/unheaded.conf" /etc/sysusers.d/unheaded.conf
    systemd-sysusers /etc/sysusers.d/unheaded.conf

    log_success "Service accounts created (deploy/sysusers.d/unheaded.conf)"
}

# Install the unheaded-daemon unit from deploy/systemd: its own account, no
# capabilities, systemd-managed state directory.
setup_systemd() {
    log_info "Setting up systemd service..."

    local project_root
    project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
    install -m 0644 "$project_root/deploy/systemd/unheaded-daemon.service" /etc/systemd/system/unheaded-daemon.service

    systemctl daemon-reload

    log_success "Systemd service installed (not started yet)"
}

# Setup kingdom startup and shutdown services
setup_kingdom_shutdown() {
    log_info "Setting up kingdom startup/shutdown services..."

    # Determine source directory (script location relative to project root)
    local script_dir
    script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
    local project_root
    project_root="$(cd "$script_dir/.." && pwd)"

    # Copy scripts
    install -m 0755 "$project_root/scripts/kingdom-shutdown.sh" "$project_root/scripts/kingdom-startup.sh" /opt/unheaded/bin/
    # What they call beside themselves, and where the compose files are.
    install -d -m 0755 /opt/unheaded/bin/monitoring
    install -m 0755 "$project_root/scripts/monitoring/maintenance.sh" "$project_root/scripts/monitoring/planned-stop.sh" /opt/unheaded/bin/monitoring/
    [[ -e /etc/unheaded/kingdom.env ]] ||
        printf 'KINGDOM_ROOT=%s\n' "$project_root" > /etc/unheaded/kingdom.env

    # Install systemd units
    cp "$project_root/systemd/kingdom-shutdown.service" /etc/systemd/system/kingdom-shutdown.service
    cp "$project_root/systemd/kingdom-startup.service" /etc/systemd/system/kingdom-startup.service

    systemctl daemon-reload
    systemctl enable kingdom-shutdown
    systemctl enable kingdom-startup

    log_success "Kingdom startup/shutdown services installed and enabled"
}

# Check virtualization environment
check_virt() {
    log_info "Checking virtualization environment..."

    if command -v systemd-detect-virt &> /dev/null; then
        VIRT=$(systemd-detect-virt)
        case $VIRT in
            none)
                log_info "Running on bare metal"
                ;;
            kvm|qemu)
                log_info "Running on KVM/QEMU"
                ;;
            vmware)
                log_info "Running on VMware"
                ;;
            amazon)
                log_info "Running on AWS EC2"
                ;;
            microsoft)
                log_info "Running on Azure"
                ;;
            oracle)
                log_info "Running on Oracle Cloud"
                ;;
            *)
                log_info "Running on: $VIRT"
                ;;
        esac
    else
        log_warn "Cannot detect virtualization environment"
    fi
}

# Create directory structure
setup_directories() {
    log_info "Creating directory structure..."

    # Root-owned: services only read these. Each service's writable state is
    # its own StateDirectory under /var/lib/unheaded, created by systemd.
    install -d -o root -g root -m 0755 /opt/unheaded /opt/unheaded/bin /opt/unheaded/config /var/lib/unheaded
    install -d -o root -g root -m 0755 /etc/unheaded

    log_success "Directories created"
}

# Print summary
print_summary() {
    echo ""
    log_success "========================================"
    log_success "  Unheaded Host Setup Complete!"
    log_success "========================================"
    echo ""
    echo "System Information:"
    echo "  OS:              $OS $OS_VERSION"
    echo "  Kernel:          $(uname -r)"
    echo "  LXD:             $(lxd --version)"
    echo "  Nix:             $(nix --version 2>/dev/null || echo 'not installed')"
    echo ""
    echo "Next Steps:"
    echo "  1. Build Unheaded: make build"
    echo "  2. Deploy alpha:   sudo ./scripts/deploy-alpha.sh"
    echo "  3. Access dashboard: http://$(hostname -I | awk '{print $1}')"
    echo ""
    log_info "Run 'make help' for more commands"
    echo ""
}

# Main execution
main() {
    echo ""
    log_info "========================================"
    log_info "  Unheaded Host Setup"
    log_info "========================================"
    echo ""

    check_root
    detect_os
    check_kernel
    check_prerequisites
    check_virt

    install_dependencies
    setup_lxd
    setup_networking
    install_nix
    setup_ebpf
    setup_user
    setup_directories
    setup_systemd
    setup_kingdom_shutdown

    print_summary
}

main "$@"
