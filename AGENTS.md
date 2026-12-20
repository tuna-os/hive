# Working in tuna-os/hive

Instructions for coding agents (Claude Code, Copilot, Cursor, Hive's own
agents) and for humans who want the same short version. Everything here is
verified against the tree; when the tree and this file disagree, fix this file.

## What this repository is

The `tuna-os` fork of [hivecommons/hive](https://github.com/hivecommons/hive),
deployed at [hive.tunaos.org](https://hive.tunaos.org) to run agents across
the `tuna-os` organization. Default branch is `v4`, tracking upstream `v4`.

Fork policy: keep the delta small and send generic changes upstream. The
"one deliberate delta" is CI `runs-on:` values (`ubuntu-24.04` /
`ubuntu-24.04-arm` instead of upstream's `[self-hosted, hive]`), re-applied on
every sync. `v4` also carries other fork-only commits, including a few feature
exceptions; the delta table in `FORK.md` lists each one with its disposition.
New Hive features are piloted on `tuna/v6`, not added to `v4`. Syncs are
merges of `upstream/v4` with a merge commit — never a squash, which
re-creates duplicated history.

## Layout

- `src/` — the Go module (`github.com/hivecommons/hive`, Go 1.25.6). Everything
  buildable lives here: `cmd/hive`, `pkg/`, `internal/`, `test/`.
- `src/pkg/dashboard/` — dashboard API and the single-file UI
  `static/index.html`. ACMM evaluation: `acmm_criteria.go`, `api_acmm_eval.go`.
- `src/policies/` — per-agent, per-mode prompt templates (`<agent>-<mode>.md`).
- `src/AGENT-DEFINITION.md` — the agent configuration reference.
- `src/docs/` — operator and design docs; `docs/` — repo-level guides
  (`development.md`, `troubleshooting.md`).
- `bin/` — operational shell scripts and their contract tests (`bin/test_*.sh`).
- `tools/hive-health/` — fork-only, read-only health probe for the live Tuna OS
  Hives (its own Go module). `hive-health.yml` runs it hourly and files
  `hive-health` issues; see its README before acting on one.
- `.github/workflows/` — 30+ workflows; `v2-tests.yml` is the test gate.

## Build, test, lint

Run from `src/`:

```bash
cd src
go build ./...
go vet ./...
go test ./...            # unit tests; src/test/ needs -tags integration and a live hive
golangci-lint run ./...  # config: src/.golangci.yml
```

Coverage is gated per package in `.github/workflows/v2-tests.yml`: default
floor 90%, with per-package floors (`dashboard` 84, `hub` 87, `agent` 89).
New code needs tests or the gate fails.

The dashboard UI is inline JavaScript. Lint it the way CI does:

```bash
(cd .github/scripts && npm ci --ignore-scripts --no-audit --no-fund)
node .github/scripts/check-inline-js.js src/pkg/dashboard/static/index.html
```

Shell scripts under `bin/` have contract tests: run `bash bin/test_<name>.sh`
for the script you changed.

## Contributing rules that CI enforces

- Every commit carries a DCO sign-off: `git commit -s`.
- PRs target `v4`. Title uses the emoji convention (`🐛 fix: …`,
  `✨ feature: …`, `📖 docs: …`).
- User-visible changes get a changelog fragment
  `changelog.d/<category>-<pr-or-slug>.md` (see `changelog.d/README.md`); do
  not edit `CHANGELOG.md`'s `Unreleased` heading directly. Test-only and
  refactor changes need none.
- `verify PR contents` (pr-verifier) is the required check; it runs the
  workflow from the base branch.
- Never skip, disable or quarantine a test to get green. Never force-push
  someone else's branch.

## Agents operating on this repository

Hive agents (scanner, quality, ci-maintainer, sec-check, architect,
strategist, guide, outreach) open issues and PRs here as
`hanthor-hive-agent[bot]` and label them by agent. Their PRs carry `hold` or
`needs-human` below full autonomy; a human clears the label. ACMM gap issues
carry `acmm` + `ai-fix-requested` and name the criterion in
`**Criterion ID:**` — the same marker the dashboard uses to avoid filing a
duplicate.

To see how this repository scores against the ACMM criteria without a running
hive, use the `acmm-evaluate` skill in `.claude/skills/`.

## Working alongside Hive

This repository is worked by Hive, an automated agent fleet that claims
issues labelled `stage/010-actionable` + `approved-direction`. If you are
an agent that is not Hive, feed and unblock that pipeline rather than
running a parallel one. Canonical guidance:
<https://github.com/tuna-os/.github/blob/main/AGENTS.md#working-alongside-hive>

- Don't implement or open a PR covering a `stage/010-actionable` +
  `approved-direction` issue unless James explicitly directs you to;
  skip anything with a live `hive:claim`, `stage/020-claimed`, or
  `stage/030-pr-in-progress`.
- Shape Hive-ready issues (problem, evidence, scope, acceptance
  checklist) instead of writing parallel PRs, and never add
  `approved-direction` to your own filings — that is a human signal.
- An open PR covering an issue locks Hive out of it
  (`stage/040-covered-by-pr`), even if red or abandoned: land promptly
  or close it and release the issue. Resolve review threads promptly.
- Be CI-light: never re-run a full suite to check greenness (cancelled
  ≠ failed), don't push no-op branch updates, batch related changes.
- Label honestly (`epic` is never-claim; `stage/045-needs-decision`
  parks for a maintainer ruling) and don't strip Hive's `stage/*`,
  `agent/*`, or `hive/*` labels.
- Security-sensitive work (auth, crypto, canonicalisation,
  account-recovery, sec-check findings) stays human-gated: shape the
  issue, flag the risk, and stop.
