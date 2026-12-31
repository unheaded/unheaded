<!--
SPDX-License-Identifier: GPL-3.0-or-later
Copyright (c) 2024-2026 Stevie Bellis.
-->
# ADR-169: Zhenai in VS Code

**Status:** Proposed (pitch, parked under ADR-112). Stevie, 2026-12-31: parked until there is a laptop or PC that runs a stronger model; until then Zhenai is used in the web browser. Nothing is planned, scheduled or built.
**Date:** 2026-12-31
**Grounded on:** `develop` at `b9636f821`; west's running model, `zhen-agentd` unit and sshd, read and probed 2026-12-31. No VS Code was run: what is said about VS Code's own model settings comes from Stevie's pasted notes and is unchecked.
**Related:** ADR-019 (the Champion), ADR-037 (one Champion), ADR-059 (`zhen-cli`), ADR-103 (API keys, service tokens), ADR-106 (one gate for both brains), ADR-138 (the web page's TLS front), ADR-149 (Zhen is a module, its listeners), ADR-168 (who may reach a service).

## The ask (Stevie, 2026-12-31)

> how about zhenai - could we create an extension that works over LAN between laptop and west?

> just write adr for getting zhenai working with vscode

## Context: what is true today

| Part | On west |
|---|---|
| Model | llama-server, `127.0.0.1:8081`, Qwen2.5-Coder 7B Q4, 16,384 tokens of context shared by the whole request, about 59 tokens/s. Started by hand, not at boot. OpenAI-style `/v1/chat/completions` |
| Zhenai | `zhen-agentd`, `127.0.0.1:20111`: retrieval, the Champion gate, audit, memory. Login required (`AUTH_ENABLED=true`); the unit admits one service caller, `unheaded-cli` |
| Her files | one project root, `/var/zhen/projects/default`. **Not** the repository checkout; a root outside the daemon's allow-list is refused (403) |
| Approvals | the daemon runs with `-confirm-queue`: a change is queued and approved at a terminal with `zhen-claude confirm` |
| Reach | both listen on loopback. sshd is on port 7375, keys only, and offers `mlkem768x25519-sha256` first |
| GPU | 12 GB, about 6 GB used by the 7B |

**Tool calls do not work through the OpenAI interface.** Given two tools and asked to use them, the 7B wrote the call as JSON in a code block, in the message text, in two of two prompts that needed one. VS Code's agent would show it, not run it. Zhenai's own loop does not depend on that interface: `pkg/agent` reads her JSON from the text.

**The API is enough for a client.** `POST /api/v1/agent/ask/stream` sends one `turn` event per step, then `done` or `error`. It streams steps, not tokens. The body is capped at 64 KiB. `conversations`, `memory/recall`, `memory/remember`, `whoami`, `/health` and `/api/v1/openapi.json` exist.

## Options

| | What it is | Gives | Does not give |
|---|---|---|---|
| **A. The model alone** | VS Code's custom endpoint, over an ssh tunnel to 8081 | chat about selected code; no code to write | retrieval, audit, the gate, tool calls |
| **B. An extension** | a small client of `zhen-agentd` | Zhenai herself: retrieval, audit, the gate | agent edits by VS Code's own tools |
| **C. MCP** | the read-only `zhen` MCP server (`scripts/zhen-mcp.sh`) in VS Code | her search and code lookup, for another model that can call tools | anything with the 7B as the model |

## Proposed decision

**Parked: none of the three for now (Stevie, 2026-12-31).** The models that run on west or the laptop today are not worth the work; the web page (port 20103) is enough. What follows is the proposal for when stronger hardware is there: A as a setting on the laptop, then B; C for whoever has a model that calls tools.

### A: the setting

```bash
ssh -p 7375 -N -o ExitOnForwardFailure=yes -L 127.0.0.1:18081:127.0.0.1:8081 <user>@<west>
```

Endpoint `http://127.0.0.1:18081/v1/chat/completions`, `toolCalling: false`, 12,000 tokens in and 4,000 out. Nothing changes on west. What is asked this way is not in Zhenai's audit trail.

### B: the extension, first version

1. **Does:** a chat panel that shows each step as it arrives; "ask about this selection"; a health light; stop.
2. **Does not:** approve a change, run a command, or edit a file. A queued change is shown with its id and the terminal command that approves it. No approval code ever enters VS Code.
3. **Marks what it sends:** a selection or file goes in `goal` with `tainted: true` and the person's own words in `question`, so text in a file cannot pass for the person's request.
4. **Transport:** no new listener on the LAN. With Remote-SSH the extension runs on west (`extensionKind: ["workspace"]`) and reaches loopback itself; otherwise the ssh tunnel, to 20111. The address is a setting. Plain `http` is refused unless it is loopback, as in `zhen-cli`.
5. **Sign-in:** its own API key (ADR-103), named for the device, revocable alone, kept in VS Code's secret storage and never in `settings.json`. It is not `unheaded-cli`'s identity. The daemon on west has no key store set today; that is a host change.
6. **Build:** plain JavaScript, no runtime dependency, no build step, no telemetry. The panel has a strict content security policy and shows model output as text, never as HTML.
7. **Home:** this repository, GPL-3.0-or-later, free to use and share, installed from a `.vsix` file. The packaging tool is an outside tool and needs Stevie's yes (ADR-004, ADR-096) before it is used.

Every value an adopter may change (address, timeout, retrieval depth) is a setting with a default.

### Not chosen

- **Opening 8081 or 20111 on the LAN.** 8081 has no login at all. The tunnel gives encryption and a key check with nothing to build.
- **VS Code's agent mode on the 7B.** The probe above.
- **A translation layer that turns the 7B's text into tool calls.** It would let VS Code act on files with no gate and no audit, which is what the Champion exists to prevent.

## Consequences

- Zhenai is usable from the editor, and what she does there is audited like the rest.
- One more client of the API to keep working. The daemon's OpenAPI document is the contract; a test holds the extension to it.
- With the model stopped, the panel must say so and name the unit, not wait.
- Her answers come from a 7B model and are checked by the reader. In the same probe its code was right and its comment about the output was wrong.

## Open questions (Stevie)

The first is answered; the rest wait for the hardware.

1. Lift the freeze for B, or keep it parked? **Parked (2026-12-31).**
2. Which files should she act on: her own project root as today, or a checkout of this repository? The second widens what a queued change can touch and needs a review of the gate first.
3. Remote-SSH only, or the tunnel from a laptop checkout as well? With the tunnel, the files on the screen and the files she can read are different copies.
4. Should llama-server start at boot, or on demand? It holds about 6 GB of the GPU.
5. Is a larger model wanted? The 14B on disk is 9 GB, so it would fit 12 GB only alone and with less context. Its tool calls are untested; if they work, C and VS Code's agent mode are worth another look, but not around the gate.

## When it is picked up

- Probe the new model's tool calls first: that result decides between B and VS Code's own agent mode.
- Try A on the laptop and note what VS Code really does with it.
- Ask one question through `ask/stream` with a device key, and find it in the audit trail under that key's name.
