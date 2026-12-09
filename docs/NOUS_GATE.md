# Nous Gate and the Nous helper scripts

Hive can run the external [Nous framework](https://github.com/AI-native-Systems-Research/agentic-strategy-evolution)
to propose and test changes to its own tuning (governor cadences, models,
thresholds) or to a repository. Four scripts in [`bin/`](../bin) connect Nous to
Hive. This page describes what each one does and how the **Nous Gate** decides
whether an experiment may go ahead.

For the rest of the repository, start with the [README](../README.md),
[AGENTS.md](../AGENTS.md) and the [contributor guide](../CONTRIBUTING.md).

## The scripts

| Script | Role | What it does |
|---|---|---|
| [`bin/nous-install.sh`](../bin/nous-install.sh) | Install | Clones Nous into `$NOUS_DIR` (default `/opt/nous`), creates `$NOUS_DIR/venv`, runs `pip install -e .`, creates `$NOUS_RUN_DIR/{governor,repo,snapshots}` (default `/var/run/nous`), and checks that `run_campaign` imports. Re-running pulls the latest (`git pull --ff-only`). It `chown`s the trees to the `dev` user. |
| [`bin/nous-runner.sh`](../bin/nous-runner.sh) | Strategist helper | One Nous kick. Reads `campaign.mode` and `campaign.scope` from the campaign file, picks the effective scope, writes a hive context snapshot, runs `run_campaign.py` for one iteration, and appends a `nous_kick` line to `$NOUS_DATA_DIR/ledger.jsonl`. |
| [`bin/nous-hive-gate.py`](../bin/nous-hive-gate.py) | Gate | Implements the approval protocol (below). Exit code `0` means approved; `1` means anything else. |
| [`bin/nous-sync.py`](../bin/nous-sync.py) | Analyst helper | Reads Nous output for both scopes, merges principles, applies decay, detects conflicts, and writes `principles.json` and `recommendations.json` under `$NOUS_RUN_DIR`. |

Example campaign files are in
[`examples/kubestellar/`](../examples/kubestellar) (`nous-campaign.yaml`,
`nous-governor-campaign.yaml`, `nous-repo-campaign.yaml`).

### Prerequisites

- `bash`, `git`, `python3` with `venv`, and network access to GitHub for the
  install.
- PyYAML for the system `python3` that `nous-runner.sh` calls (it parses the
  campaign file with `yaml.safe_load`).
- A Hive dashboard that is up, for `suggest` mode (`HIVE_DASHBOARD_URL`).

## Modes

Set in the campaign file as `campaign.mode`. The runner passes the effective
value to the gate as `NOUS_HIVE_MODE`.

| Mode | Gate behaviour |
|---|---|
| `observe` (default) | Auto-approves. Nothing is applied to the governor. |
| `suggest` | Posts the question to the dashboard and waits for an operator decision. |
| `evolve` | Auto-approves. For governor scope, the runner also translates the plan into an experiment overlay (below). |

### Scope forces `suggest` for repos

`campaign.scope` is `governor` (default), `repo`, or `both`.

- `repo` **always** runs in `suggest` mode, whatever `campaign.mode` says. The
  gate enforces this itself (`NOUS_HIVE_SCOPE=repo`), and so does the runner.
- `both` alternates between runs. The runner remembers the last scope in
  `$NOUS_RUN_DIR/last-scope` and uses the other one next time.

## Gate protocol

`nous-hive-gate.py <question> [artifact_path] [summary_path]`

1. In `observe` or `evolve`, print `auto-approving` and approve.
2. In `suggest`, `PUT` a JSON payload to `$HIVE_DASHBOARD_URL/api/nous/gate-decision`.
   It holds the question, scope and a UTC timestamp. It also holds the artifact
   and summary contents when those files exist and parse (otherwise their
   paths). If the post fails, the gate rejects.
3. Poll `GET $HIVE_DASHBOARD_URL/api/nous/gate-response` every 5 seconds. A
   `decision` of `approve`, `reject` or `abort` ends the wait. A 404 means no
   decision yet.
4. After 1800 seconds without a decision the gate **auto-rejects**.

Only `approve` exits `0`.

## Governor overlay (evolve, governor scope)

After a governor-scope run in `evolve` mode, if Nous `state.json` is in phase
`EXTRACTION` or `ANALYSIS`, the runner maps the plan's arm conditions onto the
campaign's declared `controllables`. It writes
`$HIVE_CONFIG_DIR/governor-experiment.env` (default `/etc/hive/`). The runner
ignores variables that the campaign does not declare as controllables. The overlay carries an
experiment id, start time, TTL (`experiment_duration_hours`, default 4) and
fast-fail limits. An existing overlay is never overwritten.

## What `nous-sync.py` does

- **Confidence decay:** 5% per week since `last_validated`. The sync archives
  principles below 0.2 (it drops them from `principles.json`).
- **Merge:** the sync tags principles from each scope with their scope and the
  current regime (`$GOV_STATE_DIR/regime`). On an id match the higher
  confidence wins.
- **Conflicts:** the sync reports a pair of principles when a governor
  principle and a repo principle use the same `controllable`. It reports the
  pair if their effects on a shared metric have opposite signs.
- **Recommendations:** when at least 5 principles have confidence ≥ 0.8,
  the sync writes `recommendations.json`. Otherwise it removes a stale file.
- A `nous_sync` entry goes to `$NOUS_RUN_DIR/ledger.jsonl`.

## Environment variables

| Variable | Default | Used by |
|---|---|---|
| `NOUS_DIR` | `/opt/nous` | install, runner |
| `NOUS_RUN_DIR` | `/var/run/nous` | install, runner, sync |
| `NOUS_DATA_DIR` | `/data/nous` | runner |
| `NOUS_CAMPAIGN_PATH` | `/etc/hive/nous-campaign.yaml` | runner |
| `NOUS_AGENT` | `inline` | runner |
| `HIVE_CONFIG_DIR` | `/etc/hive` | runner |
| `HIVE_METRICS_DIR` | `/var/run/hive-metrics` | runner, sync |
| `GOV_STATE_DIR` | `/var/run/kick-governor` | runner, sync |
| `HIVE_DASHBOARD_URL` | `http://localhost:3001` | gate |
| `NOUS_HIVE_MODE` / `NOUS_HIVE_SCOPE` | `observe` / `governor` | gate (set by the runner) |
