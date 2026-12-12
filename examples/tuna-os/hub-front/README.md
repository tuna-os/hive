# TunaOS Hive Hub Frontend Branding

This directory contains the customized frontend for the TunaOS Hive Hub (`https://hub.tunaos.org`).

- `index.html`: The complete custom TunaOS Hive Constellation single-page dashboard reskin.
- `activity.json`: Initial state snapshot for the live activity feed.
- `contributor-release.json`: Checksum metadata used by the compute contribution onboarding modal.

## Deployment Architecture

In production, the Hive Hub runs behind Caddy or an ingress proxy:
- `/api/*` and `/login/*` are reverse-proxied to the Hive Hub backend container on port 3001.
- All other routes (`/*`) are served from this static directory via nginx or Caddy's file server.

## Activity snapshot generator

`index.html` renders its spoke strip and activity feed from `activity.json`,
which is a generated snapshot — it does not update by itself. Regenerate it
with `generate_activity.py`, which merges the central registry
(`https://hive.hivecommons.dev/api/registry`) with this hub's own registry
(`https://hub.tunaos.org/api/registry`), keeps only tuna-os hives, derives
the `spokes[]` strip entries, and carries the filtered registry for the feed:

```bash
python3 generate_activity.py            # writes ./activity.json atomically
python3 -m unittest test_generate_activity
```

Run it from cron every 5 minutes on the host serving this directory
(`*/5 * * * * cd <this-dir> && python3 generate_activity.py`). It exits
non-zero when both registries are unreachable, while still writing a
snapshot whose `registry` is null so the page shows its gap note instead of
silently stale numbers. `beads` stays empty: there is no public beads
source, and the page renders bead events only when present.

Note the snapshot can only show spokes a registry can see: reef/school
appear once they beat to this hub or are listed publicly on the central
registry (hivecommons/hive#23411).
