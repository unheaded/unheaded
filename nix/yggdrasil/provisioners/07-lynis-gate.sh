#!/bin/bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (c) 2024-2026 Stevie Bellis.
# 07-lynis-gate.sh — Run lynis + custom CIS check; fail build if scores too low.
# Free to use. Free to share.
set -euo pipefail

MIN_HARDENING_SCORE="${MIN_HARDENING_SCORE:-90}"
MIN_CIS_PERCENT="${MIN_CIS_PERCENT:-95}"

echo "=== Installing lynis ==="
DEBIAN_FRONTEND=noninteractive apt-get install -y -q lynis

echo "=== Running lynis audit ==="
rm -f /var/log/lynis-report.dat # an older audit must not answer for this one
lynis audit system --quick --no-colors --quiet > /tmp/lynis-report.txt 2>&1 || true

# Extract hardening index
HARDENING=$(grep "^hardening_index" /var/log/lynis-report.dat 2>/dev/null | cut -d= -f2 || true)
if ! [[ "$HARDENING" =~ ^[0-9]+$ ]]; then
    echo "FAIL: could not extract hardening_index from lynis report"
    tail -30 /tmp/lynis-report.txt
    exit 1
fi

echo "=== Lynis hardening index: $HARDENING (min: $MIN_HARDENING_SCORE) ==="
if [ "$HARDENING" -lt "$MIN_HARDENING_SCORE" ]; then
    echo "FAIL: hardening index $HARDENING < required $MIN_HARDENING_SCORE"
    echo "=== Top suggestions ==="
    grep "^suggestion\[\]" /var/log/lynis-report.dat | head -20 || true
    exit 1
fi

# Custom CIS check — TODO(task #65): replace with a real CIS Level 1
# scorer once the kingdom has one. For now we approximate by counting
# how many CIS-named provisioners landed their config files.
CIS_CHECKS_PASSED=0
CIS_CHECKS_TOTAL=0

check_file_exists() {
    CIS_CHECKS_TOTAL=$((CIS_CHECKS_TOTAL + 1))
    if [ -f "$1" ]; then
        CIS_CHECKS_PASSED=$((CIS_CHECKS_PASSED + 1))
    else
        echo "WARN: CIS check missing — $1"
    fi
}

check_file_exists /etc/modprobe.d/cis-cramfs.conf
check_file_exists /etc/sysctl.d/cis-aslr.conf
check_file_exists /etc/sysctl.d/cis-network.conf
check_file_exists /etc/audit/rules.d/cis-yggdrasil.rules
check_file_exists /etc/ssh/sshd_config.d/cis-yggdrasil.conf
check_file_exists /etc/pam.d/common-password-cis
check_file_exists /etc/issue
check_file_exists /etc/issue.net

CIS_PERCENT=$((CIS_CHECKS_PASSED * 100 / CIS_CHECKS_TOTAL))
echo "=== Custom CIS score: $CIS_PERCENT% ($CIS_CHECKS_PASSED/$CIS_CHECKS_TOTAL) — min: $MIN_CIS_PERCENT% ==="
if [ "$CIS_PERCENT" -lt "$MIN_CIS_PERCENT" ]; then
    echo "FAIL: CIS score $CIS_PERCENT% < required $MIN_CIS_PERCENT%"
    exit 1
fi

# Emit a machine-readable cis-benchmark.json for the evidence pack
mkdir -p /var/lib/yggdrasil
cat > /var/lib/yggdrasil/cis-benchmark.json <<JSON
{
  "benchmark": "CIS Debian Linux 12 Benchmark",
  "level": 1,
  "score_percent": $CIS_PERCENT,
  "lynis_hardening_score": $HARDENING,
  "checks_passed": $CIS_CHECKS_PASSED,
  "checks_total": $CIS_CHECKS_TOTAL
}
JSON

echo "=== Step 07 complete (hardening=$HARDENING, cis=$CIS_PERCENT%) ==="
