# Hold-PR review runbook

For maintainers who review PRs that hive agents open. Agents in holdgated mode
open PRs with the `hold` label. They never merge. A human decides.

This page covers only behavior in the [ACMM policy matrix](acmm-policy-matrix.md),
[getting started](getting-started.md) and
[ADR-0010](adr/0010-escalation-circuit-breaker.md). Review cadence and the
order of steps are advice, not enforced behavior.

## Labels

| Label | Meaning | Who clears it |
|-------|---------|---------------|
| `hold` | A holdgated agent opened the PR. It must not merge until a human reviews it. | A human, after review. |
| `needs-human` | The fix loop failed on three distinct red SHAs. Hive stopped automatic fixes. | A human. Removing it gives the PR a fresh fix budget. |

Hive also treats `on-hold` and `hold/review` as hold labels. It matches by
substring. An operator can add more hold labels in the config.

## Find the queue

1. Open the repo PR list and filter by the `hold` label.
2. Add the `needs-human` label filter as a second pass.
3. On the fleet page, the "Hold stale" row links to the same list. See
   [fleet health](fleet-health.md).

## Review a held PR

1. Read the PR body. Check that it links the issue it closes.
2. Check that CI is green. If CI is red, read the failing check first.
3. Read the diff. Check that it is small and does what the issue asks.
4. Decide.

| Decision | Action |
|----------|--------|
| Accept | Remove `hold`. Merge by your normal merge process. |
| Change | Comment, or push commits on top. The agent reads your changes on its next run. |
| Decline | Close the PR with a short reason. |

## Escalated PRs

When a PR has `needs-human`, read the "Fix loop escalated" comment. It lists
the failing checks and the raw evidence. Fix the root cause, push, then remove
the label.

If the same check fails on every open PR, the cause is shared CI, not the PR.
Fix CI first. See ADR-0010.

## Rules

- Do not remove `hold` before you review the PR.
- Do not merge a PR that still has `hold`.
- Never skip or disable a test to get green.
- Do not force-push another author's branch.
