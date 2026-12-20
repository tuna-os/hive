# Agent harness footprint

Research record for [issue #379](https://github.com/tuna-os/hive/issues/379)
(parent tracker #366): which agent harness has the lowest per-session memory
and CPU overhead when many run concurrently on one host?

## Observed production profile

hive-lite spawned 67 concurrent pi sessions on one 32-core host (2026-12-18).
Each used about 80-110 MB RSS and about 70% of a core. Load average was
66-115 on 32 cores. Per-session overhead caps how many agents fit per machine.

## Measured floor (maintainer, 2026-12-18)

Method: `<harness> --version`, peak RSS via `wait4`, plus startup wall time.
**This is a floor, not an active session.**

| Harness | Version | Peak RSS | Startup | CPU |
|---|---|---|---|---|
| pi | 1.10.0 (npm, Node 24) | 107 MiB | 373 ms | 0.47 s |
| codex | 0.164.0-alpha.9 | 24 MiB | 105 ms | 0.08 s |
| crush | 1.1.0 (Go, 110 MB binary) | 57 MiB | 57 ms | 0.07 s |

pi's install is 166 MB of `node_modules`.

## Candidates

Every number from a vendor or third-party benchmark is a *vendor claim,
unverified*. Only the three floors above were measured by us.

| Harness | Lang | License | Headless | Claude / Gemini / Kiro | MCP | Resume | Footprint |
|---|---|---|---|---|---|---|---|
| pi (earendil-works/pi) | TS/Node | MIT | print/JSON/RPC/SDK | yes / yes / no | refused by design (extensions) | JSONL tree | measured above; Loop bench median peak 166 MiB/task (vendor claim, unverified) |
| codex (openai/codex) | Rust | Apache-2.0 | `codex exec` JSON | not native (OpenAI-first, custom providers) / not native / no | yes | yes | measured 24 MiB floor; 140 MB active, 335 MB at 10 sessions (vendor claim, unverified) |
| goose (aaif-goose/goose) | Rust | Apache-2.0 | `goose run -t/-i`, recipes, ACP serve | yes / yes / no | native extensions | named sessions, fork | 250 MiB median peak (vendor claim, unverified) |
| opencode (anomalyco) | Rust (2.6) | MIT | `opencode run`, server API | yes / yes / no | yes | yes | 40 MB idle desktop; 937 MiB peak; 372 MB, 3.2 GB at 10 (all vendor claim, unverified) |
| crush (charmbracelet) | Go | FSL-1.1-MIT (not OSS until conversion to MIT after 2 years) | `crush run`, server HTTP | yes / yes / no | stdio/http/sse + OAuth, LSP | sessions | measured 57 MiB floor |
| aider | Python | Apache-2.0 | `--message` | yes / yes / no | limited | chat history files | no claim; Python floor |
| continue | TS | Apache-2.0 | `cn` CLI headless | yes / yes / no | yes | yes | no claim; Node floor like pi |
| jcode (1jehuang/jcode) | Rust | MIT | server + thin clients, swarm | yes / yes / unknown | unknown | server sessions | 27.8 MB embeddings off, 167 MB default for 1 session, about 10 MB per extra session, 261 MB at 10 vs pi 833 MB at 10 (pi 0.62, old) (vendor claim, unverified) |
| Loop (soketlabs/loop) | Rust | Apache-2.0 | runtime, policy-checked | to check | to check | to check | median peak 103 MiB, 2.4 s CPU/task over 2,340 runs (vendor claim, unverified); young project |
| pi-fabric shared daemon | TS + C proxy | to check | headless CLI | pi's providers | pi extensions | pi sessions | isolated pi worker 200-300 MiB/agent becomes a shared sharded daemon, client about 0.1 MiB PSS (vendor claim, unverified) |

No candidate supports Kiro natively.

### Reading

- The per-session process model matters more than language: goose and
  opencode are Rust but heavier than pi when active; codex and crush floors
  are 2-4x under pi.
- Architecture wins at 67 sessions: a shared server (jcode, pi-fabric) has a
  small marginal cost per session, a process per session does not.

## Sources

- https://soket.ai/blogs/loop (Loop benchmark including pi, goose, opencode)
- https://blog.j6n.ca/projects/homelab/pi_workflow (jcode vs pi, with caveats)
- https://botmonster.com/coding/jcode-ram-usage-coding-agent-benchmark/
- https://cdn.jsdelivr.net/npm/pi-fabric@0.149.6/docs/shared-daemon.md
- Repositories checked with `gh` on 2026-12-18.

## Recommendation

1. **Keep pi and tune it first** (lowest migration cost):
   - Cap the V8 heap with `NODE_OPTIONS=--max-old-space-size=<MiB>`.
   - Set a per-host session limit so load stays under core count.
   - Evaluate a pi-fabric-style shared daemon, which keeps pi semantics and
     collapses the per-session runtime.
2. **Then pilot `codex exec`** as the low-footprint alternative on a non-Kiro
   lane, measuring it on tuna-os workloads in hive-lite.
3. crush is FSL-1.1, not OSS until it converts. Using it is fine, but adopting
   it as hive core needs a license review.
4. No candidate supports Kiro natively; the Kiro lane stays on pi (or needs an
   OpenAI-compatible shim, to check in the pilot).

## Measuring active sessions

The floor above says little about a working session. Use
[hack/harness-footprint/measure.py](../../hack/harness-footprint/measure.py)
(usage in its [README](../../hack/harness-footprint/README.md)). It starts `-n`
copies of a command, samples each process tree under `/proc` every 0.5 s
(VmRSS, PSS from `smaps_rollup` when readable, utime+stime) until exit or
`--timeout`, and prints JSON: per-process peak RSS/PSS, CPU seconds, wall time,
and N-level totals. It needs no credentials for `--version` runs; pass a real
prompt when you have them. Run it at N=1, 10 and 50 for each candidate and file
the raw JSON on #379.
