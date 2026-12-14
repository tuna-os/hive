package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

type fakeDraftFirstReadier struct {
	calls   []int
	outcome string
	err     error
}

func (f *fakeDraftFirstReadier) MarkDraftFirstReady(_ context.Context, _ string, number int, _ string) (string, error) {
	f.calls = append(f.calls, number)
	return f.outcome, f.err
}

func draftFirstRow(number int, head string) github.PullRequest {
	return github.PullRequest{Repo: "acme/widget", Number: number, Draft: true, HeadSHA: head, AppAuthored: true}
}

func TestDraftFirstSweepWaitsForTheHeadToSettle(t *testing.T) {
	cfg := &config.Config{}
	tr := newDraftFirstTracker()
	f := &fakeDraftFirstReadier{outcome: github.DraftFirstReadied}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	settle := cfg.DraftFirstSettleDuration()
	ctx := context.Background()

	if n := runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "aaa")}, nil, t0); n != 0 || len(f.calls) != 0 {
		t.Fatalf("first sight must only start the window: readied=%d calls=%v", n, f.calls)
	}
	// A push restarts the window.
	if n := runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "bbb")}, nil, t0.Add(settle)); n != 0 || len(f.calls) != 0 {
		t.Fatalf("a moved head must restart the window: readied=%d calls=%v", n, f.calls)
	}
	if n := runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "bbb")}, nil, t0.Add(settle+time.Minute)); n != 0 {
		t.Fatalf("not settled yet, readied %d", n)
	}
	if n := runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "bbb")}, nil, t0.Add(2*settle)); n != 1 || len(f.calls) != 1 {
		t.Fatalf("a settled head must be marked ready: readied=%d calls=%v", n, f.calls)
	}
	// Once marked it is not asked about again on the same head.
	runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(7, "bbb")}, nil, t0.Add(4*settle))
	if len(f.calls) != 1 {
		t.Fatalf("a readied PR was asked about again: %v", f.calls)
	}
}

func TestDraftFirstSweepLeavesAPersonToggledDraft(t *testing.T) {
	cfg := &config.Config{}
	tr := newDraftFirstTracker()
	f := &fakeDraftFirstReadier{outcome: github.DraftFirstPersonToggle}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	settle := cfg.DraftFirstSettleDuration()
	rows := []github.PullRequest{draftFirstRow(8, "aaa")}
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0)
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0.Add(settle))
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0.Add(3*settle))
	if len(f.calls) != 1 {
		t.Fatalf("a draft a person moved must be asked about once, got %v", f.calls)
	}
}

func TestDraftFirstSweepRetriesAfterAnError(t *testing.T) {
	cfg := &config.Config{}
	tr := newDraftFirstTracker()
	f := &fakeDraftFirstReadier{err: errors.New("boom")}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	settle := cfg.DraftFirstSettleDuration()
	rows := []github.PullRequest{draftFirstRow(9, "aaa")}
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0)
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0.Add(settle))
	runDraftFirstReady(context.Background(), cfg, f, tr, rows, nil, t0.Add(settle+time.Minute))
	if len(f.calls) != 2 {
		t.Fatalf("a failed mark must be retried on the next tick, calls %v", f.calls)
	}
}

func TestSweepDraftFirstReadyNoDraftsNoCalls(t *testing.T) {
	f := &fakeDraftFirstReadier{outcome: github.DraftFirstReadied}
	sweepDraftFirstReady(context.Background(), &config.Config{}, f, &github.ActionableResult{}, nil, time.Now())
	if len(f.calls) != 0 {
		t.Fatalf("no draft-first rows must mean no calls, got %v", f.calls)
	}
}

// TestDraftFirstSweepWarnsOnStrandedDraft: a draft left for a person must not
// strand silently. After a few settle windows the sweep warns once, even
// though it no longer asks MarkDraftFirstReady about the same head.
func TestDraftFirstSweepWarnsOnStrandedDraft(t *testing.T) {
	cfg := &config.Config{}
	tr := newDraftFirstTracker()
	f := &fakeDraftFirstReadier{outcome: github.DraftFirstPersonToggle}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	settle := cfg.DraftFirstSettleDuration()
	rows := []github.PullRequest{draftFirstRow(10, "aaa")}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx := context.Background()

	runDraftFirstReady(ctx, cfg, f, tr, rows, logger, t0)
	runDraftFirstReady(ctx, cfg, f, tr, rows, logger, t0.Add(settle))
	if strings.Contains(logs.String(), "still a draft") {
		t.Fatalf("warned before the draft was stranded: %s", logs.String())
	}

	// Long past the stranding threshold: one warning, no extra ready calls.
	// The draft is left at t0+settle, so it has been sitting for 3 settle
	// windows by t0+4*settle.
	logs.Reset()
	runDraftFirstReady(ctx, cfg, f, tr, rows, logger, t0.Add(4*settle))
	if n := strings.Count(logs.String(), "still a draft"); n != 1 {
		t.Fatalf("stranded warning count = %d, want 1: %s", n, logs.String())
	}
	if len(f.calls) != 1 {
		t.Fatalf("a stranded draft was asked about again: %v", f.calls)
	}

	// Once per head: the next tick is quiet, and a new head re-arms the watch.
	logs.Reset()
	runDraftFirstReady(ctx, cfg, f, tr, rows, logger, t0.Add(20*settle))
	if strings.Contains(logs.String(), "still a draft") {
		t.Fatalf("warned twice for the same head: %s", logs.String())
	}
	runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(10, "bbb")}, logger, t0.Add(20*settle))
	runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(10, "bbb")}, logger, t0.Add(21*settle))
	logs.Reset()
	runDraftFirstReady(ctx, cfg, f, tr, []github.PullRequest{draftFirstRow(10, "bbb")}, logger, t0.Add(24*settle))
	if !strings.Contains(logs.String(), "still a draft") {
		t.Fatalf("a new head did not re-arm the stranded warning: %s", logs.String())
	}
}
