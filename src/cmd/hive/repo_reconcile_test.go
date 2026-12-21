package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
)

func TestRepoReconciler_TimeoutAppliesCompletedResults(t *testing.T) {
	secondCheckStarted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tuna-os/first":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name": "tuna-os/first",
				"name":      "first",
				"archived":  true,
			})
		case "/repos/tuna-os/late":
			close(secondCheckStarted)
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:   "tuna-os",
			Repos: []string{"first", "late"},
		},
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ghClient := github.NewClientForTest(srv.URL, "tuna-os", cfg.Project.Repos, logger)
	rec := newRepoReconciler(cfg, ghClient, logger)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		rec.ReconcileRepos(ctx, cfg.Project.Repos)
		close(done)
	}()

	select {
	case <-secondCheckStarted:
		cancel()
	case <-time.After(5 * time.Second):
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		t.Fatal("second repository check did not start")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reconciliation did not finish after cancellation")
	}

	if !reflect.DeepEqual(cfg.Project.InactiveRepos, []string{"first"}) {
		t.Fatalf("InactiveRepos = %v, want [first]", cfg.Project.InactiveRepos)
	}
	if strings.Contains(logs.String(), "repository health check failed transiently; keeping current state") {
		t.Fatalf("late check result was applied after cancellation:\n%s", logs.String())
	}
}

func TestRepoReconciler_RenameArchiveAnd404(t *testing.T) {
	var paperWMPolls atomic.Int32
	var wootcPolls atomic.Int32
	var paperWMRecovered atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tuna-os/bootc-installer":
			http.Redirect(w, r, "/repos/tuna-os/installer", http.StatusMovedPermanently)
		case "/repos/tuna-os/installer":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name": "tuna-os/installer",
				"name":      "installer",
				"archived":  false,
			})
		case "/repos/tuna-os/wootc":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name": "tuna-os/wootc",
				"name":      "wootc",
				"archived":  true,
			})
		case "/repos/tuna-os/PaperWM":
			if paperWMRecovered.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"full_name": "tuna-os/PaperWM",
					"name":      "PaperWM",
					"archived":  false,
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		case "/repos/tuna-os/installer/issues", "/repos/tuna-os/installer/pulls":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/repos/tuna-os/PaperWM/issues", "/repos/tuna-os/PaperWM/pulls":
			paperWMPolls.Add(1)
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		case "/repos/tuna-os/wootc/issues", "/repos/tuna-os/wootc/pulls":
			wootcPolls.Add(1)
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfgPath := filepath.Join(t.TempDir(), "hive.yaml")
	if err := os.WriteFile(cfgPath, []byte("project:\n  org: tuna-os\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		SourcePath: cfgPath,
		Project: config.ProjectConfig{
			Org:         "tuna-os",
			Repos:       []string{"bootc-installer", "wootc", "PaperWM"},
			PrimaryRepo: "bootc-installer",
		},
	}
	cfg.AgentRuntimeConfig.Agents = map[string]config.AgentConfig{
		"scanner": {Backend: "claude"},
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ghClient := github.NewClientForTest(srv.URL, "tuna-os", cfg.Project.Repos, logger)
	dashSrv := dashboard.NewServer(0, logger)
	gov := governor.New(config.GovernorConfig{}, cfg.Agents, logger)

	rec := newRepoReconciler(cfg, ghClient, logger)
	rec.SetConsumers(gov, nil)
	rec.SetDashboard(dashSrv)

	ctx := context.Background()
	rec.ReconcileAll(ctx)

	// 1. Rename persisted in config, and PrimaryRepo.
	wantRepos := []string{"installer", "wootc", "PaperWM"}
	if !reflect.DeepEqual(cfg.Project.Repos, wantRepos) {
		t.Fatalf("Repos = %v, want %v", cfg.Project.Repos, wantRepos)
	}
	if cfg.Project.PrimaryRepo != "installer" {
		t.Fatalf("PrimaryRepo = %q, want installer", cfg.Project.PrimaryRepo)
	}

	// 2. Archived repo marked inactive and saved to disk.
	if !reflect.DeepEqual(cfg.Project.InactiveRepos, []string{"wootc"}) {
		t.Fatalf("InactiveRepos = %v, want [wootc]", cfg.Project.InactiveRepos)
	}
	persistedBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	persisted := string(persistedBytes)
	if !strings.Contains(persisted, "installer") || !strings.Contains(persisted, "inactive_repos") {
		t.Fatalf("persisted config missing reconciled fields:\n%s", persisted)
	}

	// 3. EnumerateActionable only polls active, non-404 repo (installer) — zero polls on wootc or PaperWM.
	if _, err := ghClient.EnumerateActionable(ctx); err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if wootcPolls.Load() != 0 {
		t.Errorf("wootcPolls = %d, want 0 (archived repo must not be polled)", wootcPolls.Load())
	}
	if paperWMPolls.Load() != 0 {
		t.Errorf("paperWMPolls = %d, want 0 (404 repo must not be polled)", paperWMPolls.Load())
	}

	// 4. Dashboard alert raised for PaperWM 404.
	if !hasSystemAlert(rec, "repo-not-found-tuna-os/paperwm") {
		t.Fatalf("expected repo-not-found alert for PaperWM, got %+v", rec.alerts)
	}

	// 5. When PaperWM recovers on a later check, the 404 alert clears and polling resumes.
	paperWMRecovered.Store(true)
	rec.ReconcileAll(ctx)
	if hasSystemAlert(rec, "repo-not-found-tuna-os/paperwm") {
		t.Fatal("expected repo-not-found alert to clear after recovery")
	}
	if _, err := ghClient.EnumerateActionable(ctx); err != nil {
		t.Fatalf("EnumerateActionable after recovery: %v", err)
	}
	if paperWMPolls.Load() == 0 {
		t.Error("expected PaperWM polling to resume after recovery")
	}
}

func TestRepoReconciler_MidDay404InEnumeratePausesAndAlerts(t *testing.T) {
	var gonePolls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tuna-os/hive/issues", "/repos/tuna-os/hive/pulls":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/repos/tuna-os/gone/issues", "/repos/tuna-os/gone/pulls":
			gonePolls.Add(1)
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		case "/repos/tuna-os/gone":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:         "tuna-os",
			Repos:       []string{"hive", "gone"},
			PrimaryRepo: "hive",
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ghClient := github.NewClientForTest(srv.URL, "tuna-os", cfg.Project.Repos, logger)
	rec := newRepoReconciler(cfg, ghClient, logger)

	ctx := context.Background()
	res, err := ghClient.EnumerateActionable(ctx)
	if err != nil {
		t.Fatalf("EnumerateActionable: %v", err)
	}
	if len(res.NotFoundRepos) != 1 || res.NotFoundRepos[0] != "gone" {
		t.Fatalf("NotFoundRepos = %v, want [gone]", res.NotFoundRepos)
	}

	rec.ReconcileRepos(ctx, res.NotFoundRepos)
	if !hasSystemAlert(rec, "repo-not-found-tuna-os/gone") {
		t.Fatal("expected 404 alert after mid-day 404")
	}

	before := gonePolls.Load()
	if _, err := ghClient.EnumerateActionable(ctx); err != nil {
		t.Fatalf("second EnumerateActionable: %v", err)
	}
	if gonePolls.Load() != before {
		t.Errorf("gone was polled again after 404 pause: before=%d after=%d", before, gonePolls.Load())
	}
}

func TestRepoReconciler_TransientErrorLeavesStateIntact(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Service Unavailable"})
	}))
	defer srv.Close()

	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:   "tuna-os",
			Repos: []string{"hive"},
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ghClient := github.NewClientForTest(srv.URL, "tuna-os", cfg.Project.Repos, logger)
	rec := newRepoReconciler(cfg, ghClient, logger)

	rec.ReconcileAll(context.Background())

	if len(cfg.Project.InactiveRepos) != 0 {
		t.Fatalf("InactiveRepos = %v, want empty on transient 503", cfg.Project.InactiveRepos)
	}
	if len(rec.alerts) != 0 {
		t.Fatalf("alerts = %+v, want empty on transient 503", rec.alerts)
	}
	if got := rec.EffectiveActiveRepos(); !reflect.DeepEqual(got, []string{"hive"}) {
		t.Fatalf("EffectiveActiveRepos = %v, want [hive]", got)
	}
}

func hasSystemAlert(r *repoReconciler, id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.alerts[id]
	return ok
}
