# OMP broker token runbook

Operator runbook for [issue #192](https://github.com/tuna-os/hive/issues/192).
It is a template: every `TO RECORD` cell is unknown to this repository and
needs someone with access to the live broker and to `/srv/hives`.

## Background

Commit `b4c7ceb` on `tuna/v6` fixed
[GHSA-m37r-9px3-r587](https://github.com/tuna-os/hive/security/advisories/GHSA-m37r-9px3-r587)
with an allowlist for agent environments, so hive credentials stay out of
them. Two kinds of credential reach agents on purpose, because their backend
CLIs need them: `OMP_AUTH_BROKER_URL` / `OMP_AUTH_BROKER_TOKEN`, and the model
API keys a CLI reads from its environment. The repo-side audit shipped in PR #250
(`src/docs/security-model.md` on `tuna/v6`). Nobody has recorded what the
broker token authorizes. [FORK.md](../FORK.md#what-the-fleet-runs) says the
fleet has run stock upstream v6.80.0 since 2026-12-04, so confirm whether each
hive uses the `agentExecEnv` allowlist.

## Step 0: confirm what each hive runs

For hub, reef and school, record the binary on each host (see
[FORK.md](../FORK.md#what-the-fleet-runs)) and whether it contains the
`agentExecEnv` allowlist from `b4c7ceb`. TO RECORD.

## Broker grant record

One row per hive. Fill in from the live broker; leave `TO RECORD` until
checked.

| Hive | Providers/accounts the token can mint for | Lifetime/usage bounds of minted credentials | Per-agent scoping (y/n) | Independent revocation (y/n) | Rotation needs hive restart | Per-caller logging (y/n) | Date checked | Checked by |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| hub | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD |
| reef | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD |
| school | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD | TO RECORD |

## Decision rule

- **Option A.** If the broker supports per-agent scoped tokens with
  independent revocation, issue agents the narrowest grant per agent.
- **Option B.** Otherwise, open a `tuna/v6` PR that removes
  `OMP_AUTH_BROKER_TOKEN` from `agentExecEnvNames`. In that PR, the hive gives
  per-agent tokens to agents. The raw broker token then stays on the hive
  process. Keep the `OMP_AUTH_BROKER_URL` host in `NO_PROXY` while agents still
  call the broker directly. Remove it only if the hive proxies the broker calls
  itself.

Record the choice and date here: TO RECORD.

## Rotation checklist

Rotate the secrets after you record the grant. Under Option B, also deploy the
PR first. All four secrets live in the `/srv/hives` Docker Compose environment
on the Spindle VPS (see [FORK.md](../FORK.md#where-the-fleet-runs)). The exact
env file and variable names for each secret are TO RECORD unless noted.

After each step, check every host (hub, school, reef). [Tuna OS
deployment](../README.md#tuna-os-deployment) in the README lists the hosts.

For the spokes (school,
reef), confirm that `/api/health` returns `{"status":"ok"}` (for example
`curl -sf http://127.0.0.1:3001/api/health`). The hub does not serve
`/api/health`. For the hub, confirm that `/api/hub/version` answers (for
example `curl -sf http://127.0.0.1:3001/api/hub/version`). The port for each
compose service is TO RECORD. Do the next step only when all three are healthy.

| Order | Secret | Where it lives | Notes | Done (date, by) |
| --- | --- | --- | --- | --- |
| 1 | `OMP_AUTH_BROKER_TOKEN` | TO RECORD | Mint the new token in the broker, update the compose env, restart if the grant record says so, then revoke the old one. | |
| 2 | `HIVE_DASHBOARD_TOKEN` | TO RECORD | Follow [Generating and rotating `HIVE_DASHBOARD_TOKEN`](../src/docs/env-vars.md#generating-and-rotating-hive_dashboard_token). | |
| 3 | Hub secret (spokes authenticate to the hub with it) | TO RECORD | Hub and both spokes must change together; TO RECORD the procedure. | |
| 4 | Mirror heartbeat key | TO RECORD | TO RECORD the procedure. | |

The model API keys (`OPENAI_API_KEY`, `ANTHROPIC_API_KEY` and the like) also
reach agents. Key rotation is outside this issue, but record their scope here:
TO RECORD.
