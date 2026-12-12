#!/usr/bin/env python3
"""Generate activity.json for the TunaOS hub front page (hub.tunaos.org).

The front page (index.html) renders its spoke strip and activity feed from
this snapshot, refreshing it in the browser every minute. Nothing used to
regenerate it: the committed snapshot froze on 2026-10-25 with empty
spokes/beads, so the page showed no stats however healthy the fleet was.

Sources are the live Hive registries (server-side, so CORS does not apply):

- central: https://hive.hivecommons.dev/api/registry (public listing;
  reef/school appear there once they are public — see
  hivecommons/hive#23411)
- local: the tuna hub's own registry via its public origin
  (https://hub.tunaos.org/api/registry), for spokes beating to the tuna hub

Local entries win over central ones with the same hive id. Only tuna-os
hives are kept. `beads` stays empty: there is no public beads source, and
the front end renders bead events only when present.

Run from cron every 5 minutes, e.g.:
  */5 * * * * cd /path/to/hub-front && python3 generate_activity.py
Exit status is non-zero when both sources are unreachable (the snapshot is
still written, with registry=null, so the page shows its gap note instead
of silently stale numbers).
"""

import argparse
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request
from datetime import datetime, timezone

CENTRAL_REGISTRY_URL = "https://hive.hivecommons.dev/api/registry"
LOCAL_REGISTRY_URL = "https://hub.tunaos.org/api/registry"


def _host_of(hive):
    try:
        return urllib.parse.urlparse(hive.get("dashboardUrl") or "").hostname or ""
    except ValueError:
        return ""


def is_tuna_hive(hive):
    if not isinstance(hive, dict):
        return False
    if str(hive.get("org") or "").lower() == "tuna-os":
        return True
    if str(hive.get("id") or "").startswith("byo-hanthor--"):
        return True
    return _host_of(hive).endswith(".tunaos.org")


def spoke_name(hive):
    host = _host_of(hive)
    if host.endswith(".tunaos.org"):
        return host.split(".")[0]
    return hive.get("projectName") or hive.get("name") or hive.get("id") or ""


def build_activity(central, local, generated_at):
    merged = {}
    order = []
    for source in (central, local):
        if not isinstance(source, dict):
            continue
        for hive in source.get("hives") or []:
            if not is_tuna_hive(hive):
                continue
            hive_id = hive.get("id") or ""
            if hive_id not in merged:
                order.append(hive_id)
            merged[hive_id] = hive
    hives = [merged[hive_id] for hive_id in order]

    spokes = [
        {
            "spoke": spoke_name(hive),
            "hiveId": hive.get("id"),
            "acmmLevel": hive.get("acmmLevel"),
            "governorMode": hive.get("governorMode"),
            "agents": [
                {"name": agent.get("name"), "paused": bool(agent.get("paused"))}
                for agent in (hive.get("agents") or [])
                if isinstance(agent, dict)
            ],
        }
        for hive in hives
    ]
    return {
        "generated_at": generated_at,
        "spokes": spokes,
        "beads": [],
        "registry": {"hives": hives} if (central is not None or local is not None) else None,
    }


def fetch_json(url, timeout=15):
    # A named UA: Cloudflare in front of hub.tunaos.org answers 403 to
    # urllib's default agent.
    req = urllib.request.Request(url, headers={"User-Agent": "tuna-hub-front-activity-generator/1.0"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return json.loads(resp.read().decode("utf-8"))
    except Exception as err:  # noqa: BLE001 - cron should report, not crash
        print(f"generate-activity: fetch failed for {url}: {err}", file=sys.stderr)
        return None


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--central", default=CENTRAL_REGISTRY_URL)
    parser.add_argument("--local", default=LOCAL_REGISTRY_URL)
    parser.add_argument(
        "--out",
        default=os.path.join(os.path.dirname(os.path.abspath(__file__)), "activity.json"),
    )
    args = parser.parse_args(argv)

    central = fetch_json(args.central)
    local = fetch_json(args.local)
    generated_at = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    activity = build_activity(central, local, generated_at)

    tmp = args.out + ".tmp"
    with open(tmp, "w", encoding="utf-8") as fh:
        json.dump(activity, fh, indent=2)
        fh.write("\n")
    os.replace(tmp, args.out)
    print(
        f"generate-activity: wrote {args.out} "
        f"({len(activity['spokes'])} spokes, registry={'yes' if activity['registry'] else 'unreachable'})"
    )
    return 0 if (central is not None or local is not None) else 1


if __name__ == "__main__":
    sys.exit(main())
