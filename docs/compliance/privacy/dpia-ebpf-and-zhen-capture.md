<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->

# DPIA: eBPF Traffic Observation and Zhen Capture

**Date:** 2026-10-27 (draft; Stevie has not reviewed it)
**Why these two:** they are the only processing that could reach beyond the operator's own data: eBPF sees every packet crossing the hosts, and Zhen sends text to a third party and keeps text for training.

## 1. eBPF traffic observation

**What:** XDP and tc programs (`ebpf/`, trace-collector, Heimdall hooks) mark, track and time packets. They read L2-L4 headers, the Monad hop-by-hop option and flow metadata (addresses, ports, protocol, sizes, timings) into maps and ring buffers; trace-collector forwards flow records to Wotan and metrics.
**Necessity:** tracing and latency measurement are the platform's function; headers are the minimum that identifies a flow.
**Not processed:** packet payloads (design rule of the platform's NIST 800-207 Zero Trust Architecture posture: infrastructure reads metadata only; also item 8 of every S-WELL-SPRING phase's definition of done). Two exceptions by design. `anomaly-ebpf` reads the 16 bytes that follow the Monad hop-by-hop option to estimate entropy: for TCP that is transport header only, for UDP the 8-byte header and the first 8 bytes of payload, for any other next header up to 16 bytes of payload. Only the count of distinct byte values (0 to 16) leaves the program, as one input to its anomaly score; the bytes are not stored, copied to a map or sent anywhere. And the UPC programs (`monad-cpu-ebpf`, the MBC cartridges) read the payload of Monad trigger packets, which are the platform's own protocol messages, not user traffic.

| Risk | Likelihood | Impact | Mitigation | Residual |
|---|---|---|---|---|
| R1 a program copies payload bytes into a map or ring buffer | low | high (adopter content) | design rule; programs are small and reviewed; BPF verifier bounds every read | **low, not proven:** no test asserts "no payload bytes leave the kernel" for every program. Action: a static check over `ebpf/` for reads past the transport header (M-108 follow-on, needs an M-id) |
| R2 addresses identify people (home LAN devices, remote peers) | medium | low | flow records stay on the hosts (in-memory rings, metrics); none leave the LAN | low |
| R3 flow records reach the wrong reader through Wotan | low | medium | Wotan topics behind service auth (ADR-103); drift and config topics signed | low |
| R4 an adopter deploys the code where it observes third parties' traffic | medium | medium | out of scope here: the adopter is the controller; the privacy notice says what the code collects | adopter's |

## 2. Zhen to Claude, and training capture

**What:** `zhen-claude` routes a turn to the local model first and, if needed, to the Claude API. Before sending, the T0/T1/T2 privacy filter (`pkg/claudebridge/privacy`) redacts secrets and personal identifiers. With `-capture` / `ZHEN_CAPTURE_DIR` set, each turn is written redacted to a JSONL file; `zhen-flywheel ingest` (in `unheaded-forge` since 2026-11-04; capture stays off) re-scans it (gitleaks plus the privacy patterns) and quarantines anything that still matches before it reaches `zhen_captures`.
**Necessity:** the operator chose to use a hosted model for hard tasks; capture is optional.

| Risk | Likelihood | Impact | Mitigation | Residual |
|---|---|---|---|---|
| R5 a secret or identifier reaches Anthropic | low | medium | redaction before send; spend cap; `llm_requests` records counts only | low; the filter is pattern-based and can miss novel formats |
| R6 captured text holds personal data | low | low | redaction at capture, re-scan and quarantine at ingest, 180-day purge, only `app_zhen` and the owner can read | low |
| R7 Claude's answers train a local model without authorization | low | high (terms) | Claude-written text excluded from training exports unless `-include-claude-text`; no authorization exists, so that flag is not used | low |
| R8 capture turned on by accident | low | low | off unless a flag or env var names a directory outside any repository | low |

## 3. Sign-in with an adopter's provider, and public sign-in (added 2026-12-11, S-FEDERATE, ADR-158)

**What:** the issuer signs people in with an adopter's own identity provider and keeps, in the Well's schema `identity`, the provider and the person's `sub`, a display name, an e-mail (display only), roles, security keys, and append-only events with a SHA-256 of the person. With public sign-in on (a demo Kingdom only, opted in twice), anyone the provider vouches for gets an observer account; no e-mail is kept for them, only `openid` and `profile` are asked for, and the account is deleted when idle past `public.expire_after` (30 days by default).
**Necessity:** an adopter's people already have accounts; a demo needs strangers to look without signing up.

| Risk | Likelihood | Impact | Mitigation | Residual |
|---|---|---|---|---|
| R9 public sign-in shows the observer view to strangers | medium (by design, when on) | medium: addresses, host names or log lines of the demo Kingdom | off unless `public_signin: true` and the provider's `admit.public: true`; `observer` at most, refused at start otherwise and by the schema; no e-mail kept; idle accounts deleted; `unheaded_auth_public_signin` and an hourly warning while on; a total cap | **open action (Stevie): before the first public opening, review the observer view of the demo Kingdom for addresses, host names and log lines.** No code depends on it |
| R10 a federated person's data outlives their access | low | low | removal upstream reaches the Kingdom at the next login (roles re-read) or at once through SCIM (disable, sessions ended); events keep a hash, not the person | low |

## Conclusion

Both may proceed. The open item is R1's missing proof; until it exists the "no payload" statement is a design rule, not a tested property. Review again when a new eBPF program is added or capture defaults change.
