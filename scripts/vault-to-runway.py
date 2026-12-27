#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis. All rights reserved.
# ═══════════════════════════════════════════════════════════════════════════
# vault-to-runway.py — MAD SCIENTIST MODEL TIERING
#
# Smart tiering between 2TB HDD (Vault) and 1TB NVMe (Runway).
# Auto-purges oldest models when NVMe gets full.
#
# Architecture:
#   Vault  (HDD /mnt/hdd/models)  = Permanent archive, every model ever
#   Runway (NVMe /opt/unheaded/active-model) = Hot cache, active inference
#
# Flow:
#   1. Check NVMe capacity → purge LRU models if > threshold
#   2. rsync model from Vault → Runway (differential, resumable)
#   3. Touch atime on active model (LRU tracking)
#
# Usage:
#   ./vault-to-runway.py <model-name> [--purge-only] [--list]
#   ./vault-to-runway.py deepseek-r1-7b
#   ./vault-to-runway.py --list
#   ./vault-to-runway.py --purge-only
#
# Environment:
#   VAULT_PATH     (default: /mnt/hdd/models)
#   RUNWAY_PATH    (default: /opt/unheaded/active-model)
#   THRESHOLD_PCT  (default: 85)
# ═══════════════════════════════════════════════════════════════════════════

import argparse
import json
import os
import shutil
import subprocess
import sys
from datetime import UTC, datetime

# ─────────────────────────────────────────────────────────────────────────
# CONFIGURATION
# ─────────────────────────────────────────────────────────────────────────
VAULT_PATH = os.environ.get("VAULT_PATH", "/mnt/hdd/models")
RUNWAY_PATH = os.environ.get("RUNWAY_PATH", "/opt/unheaded/active-model")
THRESHOLD_PCT = float(os.environ.get("THRESHOLD_PCT", "85"))
STATE_FILE = os.path.join(RUNWAY_PATH, ".runway-state.json")


# ─────────────────────────────────────────────────────────────────────────
# COLORS (because we're mad scientists, not animals)
# ─────────────────────────────────────────────────────────────────────────
class C:
    RED = "\033[0;31m"
    GREEN = "\033[0;32m"
    YELLOW = "\033[1;33m"
    BLUE = "\033[0;34m"
    CYAN = "\033[0;36m"
    MAGENTA = "\033[0;35m"
    BOLD = "\033[1m"
    NC = "\033[0m"


def info(msg):
    print(f"{C.BLUE}[INFO]{C.NC} {msg}")


def ok(msg):
    print(f"{C.GREEN}[OK]{C.NC} {msg}")


def warn(msg):
    print(f"{C.YELLOW}[WARN]{C.NC} {msg}")


def err(msg):
    print(f"{C.RED}[ERROR]{C.NC} {msg}")


def phase(msg):
    print(f"\n{C.MAGENTA}{C.BOLD}=== {msg} ==={C.NC}\n")


# ─────────────────────────────────────────────────────────────────────────
# STATE TRACKING (persist model access times across reboots)
# ─────────────────────────────────────────────────────────────────────────
def load_state() -> dict:
    """Load runway state (model access times, sizes)."""
    if os.path.exists(STATE_FILE):
        try:
            with open(STATE_FILE, "r") as f:
                return json.load(f)
        except (OSError, json.JSONDecodeError):
            return {"models": {}}
    return {"models": {}}


def save_state(state: dict):
    """Persist runway state."""
    os.makedirs(os.path.dirname(STATE_FILE), exist_ok=True)
    with open(STATE_FILE, "w") as f:
        json.dump(state, f, indent=2, default=str)


def touch_model(state: dict, model_name: str, size_bytes: int = 0):
    """Update access time for a model (LRU tracking)."""
    state["models"][model_name] = {
        "last_access": datetime.now(UTC).isoformat(),
        "size_bytes": size_bytes,
        "access_count": state["models"].get(model_name, {}).get("access_count", 0) + 1,
    }
    save_state(state)


# ─────────────────────────────────────────────────────────────────────────
# DISK OPERATIONS
# ─────────────────────────────────────────────────────────────────────────
def get_disk_usage(path: str) -> tuple:
    """Returns (total_gb, used_gb, free_gb, percent_used)."""
    try:
        total, used, free = shutil.disk_usage(path)
        gb = 1024**3
        return (total / gb, used / gb, free / gb, (used / total) * 100)
    except OSError:
        return (0, 0, 0, 0)


def get_dir_size(path: str) -> int:
    """Get total size of a directory in bytes."""
    total = 0
    for dirpath, _dirnames, filenames in os.walk(path):
        for f in filenames:
            fp = os.path.join(dirpath, f)
            try:
                total += os.path.getsize(fp)
            except OSError:
                pass
    return total


def list_runway_models() -> list:
    """List all models currently on the NVMe runway."""
    if not os.path.exists(RUNWAY_PATH):
        return []
    models = []
    for d in os.listdir(RUNWAY_PATH):
        full = os.path.join(RUNWAY_PATH, d)
        if os.path.isdir(full) and not d.startswith("."):
            size = get_dir_size(full)
            try:
                atime = os.path.getatime(full)
            except OSError:
                atime = 0
            models.append({
                "name": d,
                "path": full,
                "size_bytes": size,
                "size_gb": size / (1024**3),
                "last_access": datetime.fromtimestamp(atime, tz=UTC),
            })
    return sorted(models, key=lambda x: x["last_access"])


def list_vault_models() -> list:
    """List all models in the HDD vault."""
    if not os.path.exists(VAULT_PATH):
        return []
    models = []
    for d in os.listdir(VAULT_PATH):
        full = os.path.join(VAULT_PATH, d)
        if os.path.isdir(full):
            size = get_dir_size(full)
            models.append({
                "name": d,
                "path": full,
                "size_bytes": size,
                "size_gb": size / (1024**3),
            })
    return sorted(models, key=lambda x: x["name"])


# ─────────────────────────────────────────────────────────────────────────
# PURGE (LRU eviction)
# ─────────────────────────────────────────────────────────────────────────
def in_vault(model: dict) -> bool:
    """True when the vault holds this model whole: purging it then loses nothing."""
    archived = os.path.join(VAULT_PATH, model["name"])
    return os.path.isdir(archived) and get_dir_size(archived) >= model["size_bytes"]


def purge_oldest(dry_run: bool = False) -> bool:
    """Evict the least-recently-accessed model the vault holds from NVMe runway."""
    models = [m for m in list_runway_models() if in_vault(m)]
    if not models:
        warn("No model on the runway that the vault holds too: nothing to purge")
        return False

    oldest = models[0]  # sorted by atime ascending
    age = datetime.now(UTC) - oldest["last_access"]

    info(f"Purging LRU model: {oldest['name']} ({oldest['size_gb']:.1f}GB, last used {age.days}d ago)")

    if dry_run:
        info(f"[DRY-RUN] Would delete: {oldest['path']}")
        return True

    try:
        shutil.rmtree(oldest["path"])
        ok(f"Purged {oldest['name']} — freed {oldest['size_gb']:.1f}GB")

        # Remove from state
        state = load_state()
        state["models"].pop(oldest["name"], None)
        save_state(state)
        return True
    except OSError as e:
        err(f"Failed to purge {oldest['name']}: {e}")
        return False


def ensure_runway_capacity(needed_gb: float = 0, dry_run: bool = False) -> bool:
    """Purge models until runway has enough space or is below threshold."""
    total, used, free, pct = get_disk_usage(RUNWAY_PATH)
    info(f"NVMe status: {used:.1f}/{total:.1f}GB used ({pct:.1f}%), {free:.1f}GB free")

    rounds = 0
    max_rounds = 20  # safety valve

    while rounds < max_rounds:
        total, used, free, pct = get_disk_usage(RUNWAY_PATH)

        # Check both threshold AND needed space
        if pct <= THRESHOLD_PCT and free >= needed_gb:
            ok(f"Runway clear: {pct:.1f}% used, {free:.1f}GB free")
            return True
        rounds += 1
        warn(f"Runway at {pct:.1f}% (threshold: {THRESHOLD_PCT}%), need {needed_gb:.1f}GB free")
        if not purge_oldest(dry_run=dry_run) or dry_run:
            break

    if rounds >= max_rounds:
        warn(f"Hit max purge rounds ({max_rounds}) — check manually")
    return dry_run


# ─────────────────────────────────────────────────────────────────────────
# TRANSFER (Vault → Runway via rsync)
# ─────────────────────────────────────────────────────────────────────────
def transfer_model(model_name: str, dry_run: bool = False) -> bool:
    """rsync model from HDD vault to NVMe runway (differential, resumable)."""
    if model_name in (".", "..") or os.path.basename(model_name) != model_name:
        err(f"'{model_name}' is a path, not the name of a model")
        return False
    vault_dir = os.path.join(VAULT_PATH, model_name)
    runway_dir = os.path.join(RUNWAY_PATH, model_name)

    if not os.path.exists(vault_dir):
        err(f"Model '{model_name}' not found in vault: {vault_dir}")
        info("Available in vault:")
        for m in list_vault_models():
            print(f"  {m['name']:40s} {m['size_gb']:.1f}GB")
        return False

    # Check if already on runway and up-to-date
    if os.path.exists(runway_dir):
        vault_size = get_dir_size(vault_dir)
        runway_size = get_dir_size(runway_dir)
        if vault_size == runway_size:
            ok(f"Model '{model_name}' already on runway ({runway_size / (1024**3):.1f}GB)")
            # Touch to update LRU
            os.utime(runway_dir, None)
            state = load_state()
            touch_model(state, model_name, runway_size)
            return True

    # Calculate needed space
    vault_size = get_dir_size(vault_dir)
    needed_gb = vault_size / (1024**3) * 1.1  # 10% headroom

    phase(f"TRANSFERRING: {model_name} ({needed_gb:.1f}GB)")

    # Ensure capacity
    if not ensure_runway_capacity(needed_gb=needed_gb, dry_run=dry_run) and get_disk_usage(RUNWAY_PATH)[2] < needed_gb:
        err(f"No room for {model_name} on {RUNWAY_PATH}")
        return False

    if dry_run:
        info(f"[DRY-RUN] Would rsync {vault_dir} → {RUNWAY_PATH}")
        return True

    # rsync: differential, resumable, progress
    info(f"rsync {vault_dir} → {RUNWAY_PATH}")
    try:
        subprocess.run(
            [
                "rsync", "-ah", "--progress", "--partial",
                "--info=progress2",
                f"{vault_dir}/",  # trailing slash = contents, not dir itself
                f"{runway_dir}/",
            ],
            check=True,
        )
        ok(f"Transfer complete: {model_name} ({vault_size / (1024**3):.1f}GB)")

        # Touch for LRU tracking
        os.utime(runway_dir, None)
        state = load_state()
        touch_model(state, model_name, vault_size)

        return True
    except subprocess.CalledProcessError as e:
        err(f"rsync failed (exit {e.returncode}) — transfer may be partial, re-run to resume")
        return False
    except FileNotFoundError:
        err("rsync not found — install: apt install rsync")
        return False


# ─────────────────────────────────────────────────────────────────────────
# DISPLAY
# ─────────────────────────────────────────────────────────────────────────
def display_status():
    """Show full status of vault + runway."""
    phase("VAULT (HDD — Deep Storage)")
    vault_models = list_vault_models()
    total_vault_gb = 0
    if vault_models:
        for m in vault_models:
            total_vault_gb += m["size_gb"]
            print(f"  {m['name']:45s} {m['size_gb']:7.1f}GB")
        total, used, free, pct = get_disk_usage(VAULT_PATH)
        print(f"\n  Total models: {len(vault_models)} ({total_vault_gb:.1f}GB)")
        print(f"  Disk: {used:.0f}/{total:.0f}GB ({pct:.1f}%), {free:.0f}GB free")
    else:
        warn(f"No models in vault ({VAULT_PATH})")

    phase("RUNWAY (NVMe — Active Inference)")
    runway_models = list_runway_models()
    total_runway_gb = 0
    if runway_models:
        for m in runway_models:
            total_runway_gb += m["size_gb"]
            age = datetime.now(UTC) - m["last_access"]
            age_str = f"{age.days}d" if age.days > 0 else f"{age.seconds//3600}h"
            print(f"  {m['name']:45s} {m['size_gb']:7.1f}GB  (last used: {age_str} ago)")
        total, used, free, pct = get_disk_usage(RUNWAY_PATH)
        print(f"\n  Active models: {len(runway_models)} ({total_runway_gb:.1f}GB)")
        print(f"  NVMe: {used:.0f}/{total:.0f}GB ({pct:.1f}%), {free:.0f}GB free")
        print(f"  Purge threshold: {THRESHOLD_PCT}%")
    else:
        info(f"Runway clear ({RUNWAY_PATH})")


# ─────────────────────────────────────────────────────────────────────────
# MAIN
# ─────────────────────────────────────────────────────────────────────────
def main():
    # Must precede the first READ of THRESHOLD_PCT below (the --threshold
    # default). Python requires `global` before any use of the name in the
    # function, so declaring it further down next to the assignment was a
    # SyntaxError and this script could never be imported or run at all.
    global THRESHOLD_PCT

    parser = argparse.ArgumentParser(
        description="Mad Scientist Model Tiering — Vault (HDD) ↔ Runway (NVMe)",
        formatter_class=argparse.RawDescriptionHelpFormatter,
        epilog="""
Examples:
  %(prog)s deepseek-r1-7b                  # Transfer model to NVMe
  %(prog)s --list                           # Show vault + runway status
  %(prog)s --purge-only                     # Free NVMe space (LRU eviction)
  %(prog)s mistral-7b --dry-run             # Preview what would happen

Environment:
  VAULT_PATH     HDD model archive    (default: /mnt/hdd/models)
  RUNWAY_PATH    NVMe active slot     (default: /opt/unheaded/active-model)
  THRESHOLD_PCT  Auto-purge threshold (default: 85)
        """,
    )
    parser.add_argument("model", nargs="?", help="Model name to transfer to runway")
    parser.add_argument("--list", action="store_true", help="Show vault + runway status")
    parser.add_argument("--purge-only", action="store_true", help="Only purge LRU models from runway")
    parser.add_argument("--dry-run", action="store_true", help="Preview actions without executing")
    parser.add_argument("--threshold", type=float, default=THRESHOLD_PCT, help="Purge threshold %%")

    args = parser.parse_args()

    # Override threshold if specified (declared global at the top of main)
    THRESHOLD_PCT = args.threshold

    print(f"{C.MAGENTA}{C.BOLD}")
    print("╔═══════════════════════════════════════════════╗")
    print("║   VAULT-TO-RUNWAY — Mad Scientist Tiering    ║")
    print("╚═══════════════════════════════════════════════╝")
    print(f"{C.NC}")

    # Ensure directories exist
    os.makedirs(VAULT_PATH, exist_ok=True)
    os.makedirs(RUNWAY_PATH, exist_ok=True)

    if args.list:
        display_status()
        return

    if args.purge_only:
        sys.exit(0 if ensure_runway_capacity(dry_run=args.dry_run) else 1)

    if not args.model:
        parser.print_help()
        print(f"\n{C.YELLOW}Hint: Use --list to see available models{C.NC}")
        return

    # Transfer
    if not transfer_model(args.model, dry_run=args.dry_run):
        sys.exit(1)
    info(f"Model ready: {os.path.join(RUNWAY_PATH, args.model)}")


if __name__ == "__main__":
    main()
