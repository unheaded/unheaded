# Unheaded Scripts

Automation scripts for Unheaded development and deployment.

## Available Scripts

### `setup-host.sh` ✅ Ready

**Purpose:** Fully automated host/hypervisor setup.

**Usage:**
```bash
sudo ./scripts/setup-host.sh
```

**What it does:**
- Detects OS (Ubuntu, Debian, Fedora, Arch, etc)
- Installs dependencies (LXD, Nix, eBPF tools)
- Configures networking
- Sets up eBPF environment
- Creates systemd service
- Works on: bare metal, major cloud providers, VMware, QEMU

**Time:** ~5-10 minutes

---

### `deploy-alpha.sh` ⏳ To Implement

**Purpose:** Deploy complete Unheaded alpha.

**Planned features:**
- Build all services
- Load eBPF programs
- Launch LXD containers
- Configure gateway
- Start dashboard

**Status:** Skeleton exists, implementation needed

---

### `load-ebpf.sh` ⏳ To Implement

**Purpose:** Load eBPF programs onto host.

**Planned features:**
- Compile eBPF programs
- Verify with bpftool
- Load into kernel
- Verify loaded

**Status:** Skeleton exists, implementation needed

---

### `demo-kanban.sh` ⏳ To Implement

**Purpose:** Run Kanban app demo.

**Planned features:**
- Start all required services
- Open browser to Kanban app
- Show packet traces in dashboard
- Interactive demo

**Status:** Skeleton exists, implementation needed

---

## Script Status

| Script | Status | Description |
|--------|--------|-------------|
| `setup-host.sh` | ✅ Ready | Host setup automation |
| `deploy-alpha.sh` | ⏳ TODO | Full alpha deployment |
| `load-ebpf.sh` | ⏳ TODO | eBPF program loading |
| `demo-kanban.sh` | ⏳ TODO | Kanban demo |

---

## Development Workflow

### First Time Setup

```bash
make help    # every target with its description
make build   # build all Go services
```

### Host Setup (Optional for local development)

```bash
# Setup host environment
sudo ./scripts/setup-host.sh

# This prepares:
# - LXD for containers
# - eBPF environment
# - Networking
# - Systemd services
```

### Building Services

```bash
# Use Makefile
make build          # Build all Go services
make ebpf           # Build eBPF programs
make containers     # Build NixOS containers
make all            # Build everything
```

---

## Script Conventions

All scripts follow these conventions:

### Exit Codes
- `0` - Success
- `1` - Error (with descriptive message)

### Output
- 🔵 `[INFO]` - Informational messages
- 🟢 `[SUCCESS]` - Successful operations
- 🟡 `[WARN]` - Warnings (non-fatal)
- 🔴 `[ERROR]` - Errors (fatal)

### Safety
- All scripts check prerequisites
- Fail fast on errors (`set -euo pipefail`)
- Idempotent where possible
- Never delete without confirmation

---

## Adding New Scripts

When creating new scripts:

1. **Place in `scripts/` directory**
2. **Make executable**: `chmod +x scripts/your-script.sh`
3. **Add shebang**: `#!/usr/bin/env bash`
4. **Use error handling**: `set -euo pipefail`
5. **Add logging**: Use `log_info`, `log_success`, `log_error`
6. **Document in this README**
7. **Add to Makefile** if appropriate

---

## Questions?

See main project documentation:
- [README.md](../README.md) - Project overview
- [CLAUDE.md](../CLAUDE.md) - Development standards
- [docs/ARCHITECTURE.md](../docs/ARCHITECTURE.md) - System design

---

**Created:** January 26, 2026
**Maintained by:** Unheaded team
