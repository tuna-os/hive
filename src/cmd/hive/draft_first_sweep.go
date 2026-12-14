package main

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// The draft-first ready sweep (hivecommons/hive#22937).
//
// On a draft_first repo hive-open-pr opens the agent's PR as a draft. An
// in-pod agent has no "I am done with this PR" signal of its own: it pushes,
// asks for the PR, and may push follow-ups. The hive's completion check is
// therefore the head going quiet: once a marked App draft's head has stayed
// the same for project.draft_first_settle, the agent has stopped pushing and
// the sweep marks the PR ready for review, which starts the repository's
// full PR suite once on the finished head. (Relay contributors do report
// completion; the hub marks their PR ready on a verified task_complete.)
//
// The sweep acts on the marker, not on the current config, so a repo taken
// off draft_first still has its open drafts marked ready instead of
// stranded. MarkDraftFirstReady re-checks the PR right before the mutation:
// it must still be an open draft on the same head that nobody has moved
// between draft and ready.

// draftFirstMaxPerPass bounds the ready mutations one eval tick makes.
const draftFirstMaxPerPass = 10

// draftFirstStrandedWarn is how many settle windows a draft left for a
// person may sit on an unchanged head before the sweep warns about it.
const draftFirstStrandedWarn = 3

// draftFirstHead is when the sweep first saw a draft on its current head.
type draftFirstHead struct {
	sha   string
	since time.Time
}

// draftFirstLeft is a draft the sweep stopped asking about on its current
// head: it was marked ready, or it is deliberately left as it is.
type draftFirstLeft struct {
	pr     github.PullRequest
	reason string
	since  time.Time
	warned bool
}

// draftFirstTracker remembers each draft's head across eval ticks. Memory
// only: after a restart every draft waits one more settle window, which
// only ever delays a ready, never hastens one.
type draftFirstTracker struct {
	mu    sync.Mutex
	heads map[string]draftFirstHead
	// left holds each draft the sweep decided to leave alone (a person moved
	// it between draft and ready, or it is not a draft any more), so it is
	// not asked about again until its head moves.
	left map[string]draftFirstLeft
}

func newDraftFirstTracker() *draftFirstTracker {
	return &draftFirstTracker{heads: map[string]draftFirstHead{}, left: map[string]draftFirstLeft{}}
}

var draftFirstHeads = newDraftFirstTracker()

func draftFirstKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

// due records the drafts in prs and returns those whose head has been the
// same for at least settle. Drafts no longer listed are forgotten.
func (t *draftFirstTracker) due(prs []github.PullRequest, settle time.Duration, now time.Time) []github.PullRequest {
	t.mu.Lock()
	defer t.mu.Unlock()
	seen := make(map[string]bool, len(prs))
	var out []github.PullRequest
	for _, pr := range prs {
		if !pr.Draft || strings.TrimSpace(pr.HeadSHA) == "" {
			continue
		}
		key := draftFirstKey(pr.Repo, pr.Number)
		if seen[key] {
			continue
		}
		seen[key] = true
		if l, ok := t.left[key]; ok {
			if github.SameCommit(l.pr.HeadSHA, pr.HeadSHA) {
				continue
			}
			delete(t.left, key)
		}
		h, ok := t.heads[key]
		if !ok || !github.SameCommit(h.sha, pr.HeadSHA) {
			t.heads[key] = draftFirstHead{sha: pr.HeadSHA, since: now}
			continue
		}
		if now.Sub(h.since) >= settle {
			out = append(out, pr)
		}
	}
	for key := range t.heads {
		if !seen[key] {
			delete(t.heads, key)
		}
	}
	for key := range t.left {
		if !seen[key] {
			delete(t.left, key)
		}
	}
	return out
}

// leave records that the sweep is done with pr on its current head: it was
// marked ready, or it is to be left as it is. It is not asked about again
// until its head moves.
func (t *draftFirstTracker) leave(pr github.PullRequest, reason string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := draftFirstKey(pr.Repo, pr.Number)
	delete(t.heads, key)
	t.left[key] = draftFirstLeft{pr: pr, reason: reason, since: now}
}

// stranded returns each draft left for a person on an unchanged head for
// longer than warnAfter, once per head, so a stranded draft is visible in the
// log instead of waiting forever. A readied PR leaves the snapshot on the
// next enumeration; any non-person-toggle outcome is transient.
func (t *draftFirstTracker) stranded(warnAfter time.Duration, now time.Time) []draftFirstLeft {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []draftFirstLeft
	for key, l := range t.left {
		if l.warned || l.reason != github.DraftFirstPersonToggle || now.Sub(l.since) < warnAfter {
			continue
		}
		l.warned = true
		t.left[key] = l
		out = append(out, l)
	}
	return out
}

// draftFirstReadier is the client surface the sweep needs.
type draftFirstReadier interface {
	MarkDraftFirstReady(ctx context.Context, repo string, number int, expectHead string) (string, error)
}

// sweepDraftFirstReady is the eval-tick entry point.
func sweepDraftFirstReady(ctx context.Context, cfg *config.Config, client draftFirstReadier, actionable *github.ActionableResult, logger *slog.Logger, now time.Time) {
	if cfg == nil || client == nil || actionable == nil || len(actionable.PRs.DraftFirst) == 0 {
		return
	}
	runDraftFirstReady(ctx, cfg, client, draftFirstHeads, actionable.PRs.DraftFirst, logger, now)
}

func runDraftFirstReady(ctx context.Context, cfg *config.Config, client draftFirstReadier, tracker *draftFirstTracker, prs []github.PullRequest, logger *slog.Logger, now time.Time) int {
	readied := 0
	due := tracker.due(prs, cfg.DraftFirstSettleDuration(), now)
	for _, left := range tracker.stranded(draftFirstStrandedWarn*cfg.DraftFirstSettleDuration(), now) {
		if logger != nil {
			logger.Warn("draft-first: PR is still a draft after being left for a person; mark it ready or push a new head",
				"repo", left.pr.Repo, "pr", left.pr.Number, "head", left.pr.HeadSHA,
				"reason", left.reason, "since", left.since.UTC().Format(time.RFC3339))
		}
	}
	for _, pr := range due {
		if readied >= draftFirstMaxPerPass {
			break
		}
		if cfg.IsRepoPaused(pr.Repo) {
			continue
		}
		outcome, err := client.MarkDraftFirstReady(ctx, pr.Repo, pr.Number, pr.HeadSHA)
		if err != nil {
			if logger != nil {
				logger.Warn("draft-first: could not mark the PR ready for review; retrying next tick",
					"repo", pr.Repo, "pr", pr.Number, "error", err)
			}
			continue
		}
		switch outcome {
		case github.DraftFirstReadied:
			readied++
			tracker.leave(pr, outcome, now)
			if logger != nil {
				logger.Info("draft-first: head settled; marked the PR ready for review",
					"repo", pr.Repo, "pr", pr.Number, "head", pr.HeadSHA, "settle", cfg.DraftFirstSettleDuration().String())
			}
		case github.DraftFirstHeadMoved:
			// The next snapshot carries the new head and restarts the window.
		default:
			tracker.leave(pr, outcome, now)
			if logger != nil {
				logger.Debug("draft-first: left the PR as it is", "repo", pr.Repo, "pr", pr.Number, "reason", outcome)
			}
		}
	}
	return readied
}
