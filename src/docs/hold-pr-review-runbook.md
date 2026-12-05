# Hold-PR review runbook

For maintainers who clear the review queue that hold-gated agents leave behind.
It answers: when to review, how to triage each PR, what "ready to clear" means,
and what to do with PRs that stall.

## What a hold PR is

At ACMM L5 every agent in `holdgated` mode (scanner, ci-maintainer, quality,
guide, sec-check — see [ACMM policy matrix](acmm-policy-matrix.md)) opens PRs
with the `hold` label. The agent never merges and never removes `hold`; only a
person does. Agents also leave `hold`, `on-hold`, `hold/review` and
`do-not-merge` work alone (see [agent configuration](agent-configuration.md)).

The fleet-health chip "awaiting human review — N held for approval" (amber) is
the signal that the queue is non-empty and the agents have correctly stood
down. See [fleet health](fleet-health.md#what-output-means-at-each-acmm-level).

Two labels mean different things:

| Label | Set by | Meaning |
|-------|--------|---------|
| `hold` | the agent, on creation | Waiting for a human review. Nothing is wrong. |
| `needs-human` | the escalation circuit breaker ([ADR-0010](adr/0010-escalation-circuit-breaker.md)) | The CI fix loop failed on 3 distinct head SHAs. Automated fix dispatch skips this PR until a human removes the label. |

> The issue that requested this runbook mentions `needs-direction`,
> `needs-signal` and "ADR-0019". None of these exist in this repository today
> (the ADRs end at 0017, and those labels appear in no code or doc). This
> runbook therefore covers `hold` and `needs-human` only. If a
> `needs-direction` convention is adopted later, add it to the triage table.

## Cadence

There is no enforced SLA in code; the amber chip is the only automatic trigger.
Recommended practice:

- **Trigger:** review when the chip shows amber, or at least once per working
  week, whichever comes first.
- **Batch, then drain oldest first.** Hold PRs are independent, so a batch is
  fine; sorting by age keeps old PRs from rotting behind new ones.
- **Target turnaround:** first response (merge, request changes, or close)
  within 7 days of opening. A hold PR with no response after 14 days counts as
  stale (below).

Find the queue:

```bash
gh pr list --repo tuna-os/hive --label hold --state open \
  --json number,title,createdAt,labels,statusCheckRollup,mergeable \
  --jq 'sort_by(.createdAt)[] | "\(.number)\t\(.createdAt[:10])\t\(.mergeable)\t\(.title)"'
```

## Per-PR triage

Check CI and mergeability first, then decide.

| State | Action |
|-------|--------|
| Green CI, mergeable | Review the diff against the criteria below. If acceptable, remove `hold` and merge. |
| Green CI, merge conflict | Ask the agent to rebase (comment), or rebase yourself if small. Do not clear `hold` until it is mergeable. |
| Red CI, no `needs-human` | Wait: the fix loop is still working (up to 3 distinct failing SHAs). Do not review yet. |
| Red CI, `needs-human` | Read the "Fix loop escalated" comment (failing checks and excerpt). Decide: fix by hand, push a fix, or close. Remove `needs-human` only after the cause is addressed; removing it gives the PR a fresh fix budget. |
| Red CI on every open PR | Likely a shared failure on `v4`, not the PRs. Fix the base first; the breaker already discounts a confirmed shared check. |
| Pending checks | Re-check later; do not clear `hold` on an unfinished run. |
| Depends on another PR or issue | Comment the dependency and leave `hold`. Revisit when it lands. |
| Duplicate or superseded | Close with a link to the replacement. |

## Review criteria by PR type

Cleared means: CI green, DCO sign-off present, `verify PR contents` passed, and
the PR does what its linked issue asks and no more.

| Type | Additional check before clearing |
|------|----------------------------------|
| Docs | Every claim verifies against the tree (paths, flags, labels, commands). Links resolve. |
| Test / quality | Tests assert behavior, none skipped or quarantined to get green, coverage floors in `v2-tests.yml` still hold. |
| Fix (ci-maintainer, scanner) | Fixes the root cause, not the symptom; the failing check now passes for the right reason. |
| Refactor | No behavior change; diff is reviewable in one sitting. Ask for a split if not. |
| Feature | Scope matches the accepted issue; a changelog fragment exists in `changelog.d/` ([README](../../changelog.d/README.md)). |
| Policy / prompt (`src/policies/`) | Treat as code: read what behavior it enables and whether it widens agent permissions. |
| Security (sec-check) | Confirm the finding is real and the fix is minimal. Anything touching credentials, auth or public exposure gets a second reviewer. |
| Workflow files | The agent token often cannot push them; check the replacement text is exact and review it as CI code. |

Never merge a hold PR you opened yourself; use a second maintainer.

## Stale holds

- **Under 7 days:** leave alone unless green.
- **7–14 days, red CI:** check for `needs-human`. If absent and the head SHA has not moved, the fix loop has stopped (re-engagement is capped at 3 per SHA); triage by hand.
- **Over 14 days, no response needed from the agent:** ask in a comment whether it is still wanted. If the linked issue is closed or the change was done elsewhere, close it.
- **Over 14 days, conflicts with `v4`:** close and let the agent reopen from the current base, unless the diff is valuable and small to rebase.

Closing a stale PR is reversible (the branch remains), so prefer closing with a
reason to leaving it open indefinitely: a large queue hides the PRs that need
attention.

## Examples

**Green CI docs PR.** Open the diff, spot-check two claims against the tree,
remove `hold`, merge. Takes minutes.

**Red CI refactor PR with `needs-human`.** Read the escalation comment. If the
failure is a real regression, push a fix to the branch or close the PR and
note why on the issue. If it is flaky infrastructure, rerun, and remove
`needs-human` once it passes.

**Green CI PR with a merge conflict.** Comment asking the agent to rebase; on
the next cycle, re-review the new head SHA from scratch, since green CI on the
old SHA does not apply.

**Hold PR on a closed issue.** Close it, linking the PR or commit that
resolved the issue.

## See also

- [Fleet health](fleet-health.md) — the amber chip that signals the queue.
- [ADR-0010](adr/0010-escalation-circuit-breaker.md) — `needs-human` semantics.
- [ACMM policy matrix](acmm-policy-matrix.md) — which agents are hold-gated at each level.
- [Troubleshooting](troubleshooting.md#the-hold-pr-backlog-is-growing)
