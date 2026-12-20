package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
)

const (
	repoReconcileInterval    = 24 * time.Hour
	repoReconcileBootTimeout = 15 * time.Second
)

func repoNotFoundAlertID(canonKey string) string {
	return "repo-not-found-" + canonKey
}

func repoArchivedPrimaryAlertID(canonKey string) string {
	return "repo-archived-primary-" + canonKey
}

type repoAlert struct {
	id       string
	severity string
	message  string
}

// repoReconciler checks configured repositories against GitHub on startup,
// daily, and when enumeration hits 404s. It follows 301 renames into runtime
// config, marks archived repos inactive automatically, and pauses polling
// persistent 404 repos behind a dashboard alert instead of polling 404 forever.
type repoReconciler struct {
	reconcileMu sync.Mutex // serializes GitHub check+apply passes
	mu          sync.Mutex // guards in-memory state and consumer pointers

	cfg            *config.Config
	ghClient       *github.Client
	dashSrv        *dashboard.Server
	gov            *governor.Governor
	advisoryIssues map[string]int
	skipNextReload func()
	logger         *slog.Logger

	paused404 map[string]string
	alerts    map[string]repoAlert
}

func newRepoReconciler(cfg *config.Config, ghClient *github.Client, logger *slog.Logger) *repoReconciler {
	return &repoReconciler{
		cfg:       cfg,
		ghClient:  ghClient,
		logger:    logger,
		paused404: make(map[string]string),
		alerts:    make(map[string]repoAlert),
	}
}

func (r *repoReconciler) SetDashboard(dashSrv *dashboard.Server) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.dashSrv = dashSrv
	pending := make([]repoAlert, 0, len(r.alerts))
	for _, a := range r.alerts {
		pending = append(pending, a)
	}
	r.mu.Unlock()
	if dashSrv == nil {
		return
	}
	for _, a := range pending {
		dashSrv.AddSystemAlert(a.id, a.severity, a.message)
	}
}

func (r *repoReconciler) SetConsumers(
	gov *governor.Governor,
	advisoryIssues map[string]int,
	skipNextReload func(),
) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.gov = gov
	r.advisoryIssues = advisoryIssues
	r.skipNextReload = skipNextReload
	r.mu.Unlock()
	r.SyncConsumers()
}

func (r *repoReconciler) SetGHClient(c *github.Client) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.ghClient = c
	r.mu.Unlock()
	r.SyncConsumers()
}

// EffectiveActiveRepos returns the configured active repositories minus any
// currently paused due to persistent 404 responses.
func (r *repoReconciler) EffectiveActiveRepos() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.effectiveActiveReposLocked()
}

func (r *repoReconciler) effectiveActiveReposLocked() []string {
	if r.cfg == nil {
		return nil
	}
	active := r.cfg.Project.ActiveRepos()
	if len(r.paused404) == 0 || len(active) == 0 {
		return active
	}
	org := r.cfg.Project.Org
	out := make([]string, 0, len(active))
	for _, repo := range active {
		if _, paused := r.paused404[config.CanonicalRepoKey(org, repo)]; paused {
			continue
		}
		out = append(out, repo)
	}
	return out
}

// SyncConsumers pushes the current effective active repo list to all
// downstream components that cache it.
func (r *repoReconciler) SyncConsumers() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.cfg == nil {
		r.mu.Unlock()
		return
	}
	active := r.effectiveActiveReposLocked()
	repoCount := r.cfg.Project.RepoCount()
	ghClient := r.ghClient
	gov := r.gov
	r.mu.Unlock()

	if ghClient != nil {
		ghClient.SetRepos(active)
	}
	if gov != nil {
		gov.SetRepoCount(repoCount)
	}
}

// SyncAfterReposChanged prunes paused404/alerts for repositories no longer
// configured and pushes the updated active repo list to consumers.
func (r *repoReconciler) SyncAfterReposChanged() {
	if r == nil {
		return
	}
	var toClear []string
	var dashSrv *dashboard.Server

	r.mu.Lock()
	if r.cfg != nil {
		dashSrv = r.dashSrv
		toClear = r.pruneStaleStateLocked()
	}
	r.mu.Unlock()

	for _, id := range toClear {
		if dashSrv != nil {
			dashSrv.ClearSystemAlert(id)
		}
	}
	r.SyncConsumers()
}

// ReconcileAll probes every configured repository (including inactive ones so
// unarchived repos can recover).
func (r *repoReconciler) ReconcileAll(ctx context.Context) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.cfg == nil {
		r.mu.Unlock()
		return
	}
	repos := append([]string(nil), r.cfg.Project.Repos...)
	r.mu.Unlock()
	r.ReconcileRepos(ctx, repos)
}

// ReconcileRepos probes the specified configured repositories via GitHub and
// applies any detected renames, archive transitions, or 404 pauses/alerts.
func (r *repoReconciler) ReconcileRepos(ctx context.Context, repos []string) {
	if r == nil || len(repos) == 0 {
		return
	}
	r.reconcileMu.Lock()
	defer r.reconcileMu.Unlock()

	r.mu.Lock()
	ghClient := r.ghClient
	r.mu.Unlock()
	if ghClient == nil {
		return
	}

	type checkPair struct {
		repo string
		res  github.RepoCheckResult
	}
	results := make([]checkPair, 0, len(repos))
	for _, repo := range repos {
		if ctx.Err() != nil {
			return
		}
		results = append(results, checkPair{
			repo: repo,
			res:  ghClient.CheckRepo(ctx, repo),
		})
	}

	var toAdd []repoAlert
	var toClear []string
	var auditEvents [][2]string

	r.mu.Lock()
	if r.cfg == nil {
		r.mu.Unlock()
		return
	}
	org := r.cfg.Project.Org
	configChanged := false

	for _, item := range results {
		repo := item.repo
		res := item.res
		key := config.CanonicalRepoKey(org, repo)
		if key == "" {
			continue
		}
		displayFull := res.FullName
		if displayFull == "" {
			displayFull = key
		}

		switch res.Status {
		case github.RepoStatusRenamed:
			newOwner, newName := splitRepoFull(res.RenamedTo)
			if newOwner != "" && strings.EqualFold(newOwner, org) {
				newRef := newName
				newKey := config.CanonicalRepoKey(org, newRef)
				if r.cfg.Project.RenameRepo(repo, newRef) {
					configChanged = true
				}
				r.migrateAdvisoryIssueLocked(org, repo, newRef)
				delete(r.paused404, key)
				delete(r.paused404, newKey)
				toClear = append(toClear, r.dropAlertLocked(repoNotFoundAlertID(key))...)
				toClear = append(toClear, r.dropAlertLocked(repoNotFoundAlertID(newKey))...)
				toClear = append(toClear, r.dropAlertLocked(repoArchivedPrimaryAlertID(key))...)

				if res.Archived {
					if r.cfg.Project.MarkRepoInactive(newRef) {
						configChanged = true
					}
					if r.isPrimaryRepoLocked(newRef) {
						toAdd = append(toAdd, r.putAlertLocked(repoArchivedPrimaryAlertID(newKey), "warning",
							archivedPrimaryAlertMessage(res.RenamedTo)))
					}
				} else {
					if r.cfg.Project.MarkRepoActive(newRef) {
						configChanged = true
					}
					toClear = append(toClear, r.dropAlertLocked(repoArchivedPrimaryAlertID(newKey))...)
				}
				if r.logger != nil {
					r.logger.Info("repository renamed on GitHub; updated config",
						"old", repo, "new", newRef, "archived", res.Archived)
				}
				auditEvents = append(auditEvents, [2]string{"repo_renamed", fmt.Sprintf("%s -> %s", repo, newRef)})
			} else {
				// Cross-org transfer: keep Project.Repos valid and alert the operator.
				r.paused404[key] = displayFull
				toAdd = append(toAdd, r.putAlertLocked(repoNotFoundAlertID(key), "warning",
					fmt.Sprintf("Repository %s moved to %s (outside configured org %s) — polling paused. Update Settings → Repos.", displayFull, res.RenamedTo, org)))
				if r.logger != nil {
					r.logger.Warn("repository moved to different org; polling paused",
						"repo", displayFull, "moved_to", res.RenamedTo, "configured_org", org)
				}
			}

		case github.RepoStatusArchived:
			delete(r.paused404, key)
			toClear = append(toClear, r.dropAlertLocked(repoNotFoundAlertID(key))...)
			if r.cfg.Project.MarkRepoInactive(repo) {
				configChanged = true
				if r.logger != nil {
					r.logger.Info("repository archived on GitHub; marked inactive", "repo", displayFull)
				}
				auditEvents = append(auditEvents, [2]string{"repo_archived", displayFull})
			}
			if r.isPrimaryRepoLocked(repo) {
				toAdd = append(toAdd, r.putAlertLocked(repoArchivedPrimaryAlertID(key), "warning",
					archivedPrimaryAlertMessage(displayFull)))
			} else {
				toClear = append(toClear, r.dropAlertLocked(repoArchivedPrimaryAlertID(key))...)
			}

		case github.RepoStatusActive:
			delete(r.paused404, key)
			toClear = append(toClear, r.dropAlertLocked(repoNotFoundAlertID(key))...)
			toClear = append(toClear, r.dropAlertLocked(repoArchivedPrimaryAlertID(key))...)
			if r.cfg.Project.MarkRepoActive(repo) {
				configChanged = true
				if r.logger != nil {
					r.logger.Info("repository unarchived on GitHub; marked active", "repo", displayFull)
				}
				auditEvents = append(auditEvents, [2]string{"repo_unarchived", displayFull})
			}

		case github.RepoStatusNotFound:
			r.paused404[key] = displayFull
			toClear = append(toClear, r.dropAlertLocked(repoArchivedPrimaryAlertID(key))...)
			toAdd = append(toAdd, r.putAlertLocked(repoNotFoundAlertID(key), "warning",
				fmt.Sprintf("Repository %s returned 404 Not Found — polling paused. Remove or update it in Settings → Repos or restore GitHub App access.", displayFull)))
			if r.logger != nil {
				r.logger.Warn("repository returned 404; polling paused and dashboard alert raised", "repo", displayFull)
			}

		case github.RepoStatusError:
			if r.logger != nil {
				r.logger.Debug("repository health check failed transiently; keeping current state",
					"repo", displayFull, "error", res.Err)
			}
		}
	}

	toClear = append(toClear, r.pruneStaleStateLocked()...)
	dashSrv := r.dashSrv
	skipReload := r.skipNextReload
	sourcePath := r.cfg.SourcePath
	cfg := r.cfg
	r.mu.Unlock()

	if configChanged && sourcePath != "" {
		if skipReload != nil {
			skipReload()
		}
		if err := cfg.Save(); err != nil && r.logger != nil {
			r.logger.Warn("failed to persist reconciled repo config", "error", err)
		}
	}

	if dashSrv != nil {
		for _, id := range toClear {
			dashSrv.ClearSystemAlert(id)
		}
		for _, a := range toAdd {
			dashSrv.AddSystemAlert(a.id, a.severity, a.message)
		}
		for _, ev := range auditEvents {
			dashSrv.AuditLog("system", ev[0], ev[1], "")
		}
	}

	r.SyncConsumers()
}

// StartDaily runs ReconcileAll once per 24h until ctx is cancelled.
func (r *repoReconciler) StartDaily(ctx context.Context) {
	if r == nil {
		return
	}
	ticker := time.NewTicker(repoReconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.ReconcileAll(ctx)
		}
	}
}

func (r *repoReconciler) isPrimaryRepoLocked(repo string) bool {
	if r.cfg == nil || strings.TrimSpace(r.cfg.Project.PrimaryRepo) == "" {
		return false
	}
	org := r.cfg.Project.Org
	return config.CanonicalRepoKey(org, r.cfg.Project.PrimaryRepo) == config.CanonicalRepoKey(org, repo)
}

func (r *repoReconciler) migrateAdvisoryIssueLocked(org, oldRef, newRef string) {
	if len(r.advisoryIssues) == 0 {
		return
	}
	oldKey := config.CanonicalRepoKey(org, oldRef)
	for k, num := range r.advisoryIssues {
		if config.CanonicalRepoKey(org, k) == oldKey {
			delete(r.advisoryIssues, k)
			r.advisoryIssues[newRef] = num
		}
	}
}

func (r *repoReconciler) putAlertLocked(id, severity, message string) repoAlert {
	a := repoAlert{id: id, severity: severity, message: message}
	r.alerts[id] = a
	return a
}

func (r *repoReconciler) dropAlertLocked(id string) []string {
	if _, ok := r.alerts[id]; !ok {
		return nil
	}
	delete(r.alerts, id)
	return []string{id}
}

func (r *repoReconciler) pruneStaleStateLocked() []string {
	if r.cfg == nil {
		return nil
	}
	org := r.cfg.Project.Org
	configured := make(map[string]struct{}, len(r.cfg.Project.Repos))
	for _, repo := range r.cfg.Project.Repos {
		if k := config.CanonicalRepoKey(org, repo); k != "" {
			configured[k] = struct{}{}
		}
	}
	for k := range r.paused404 {
		if _, ok := configured[k]; !ok {
			delete(r.paused404, k)
		}
	}
	var cleared []string
	for id := range r.alerts {
		key := strings.TrimPrefix(id, "repo-not-found-")
		if key == id {
			key = strings.TrimPrefix(id, "repo-archived-primary-")
		}
		if _, ok := configured[key]; !ok {
			delete(r.alerts, id)
			cleared = append(cleared, id)
		}
	}
	return cleared
}

func splitRepoFull(full string) (owner, name string) {
	parts := strings.SplitN(strings.TrimSpace(full), "/", 2)
	if len(parts) != 2 {
		return "", strings.TrimSpace(full)
	}
	return parts[0], parts[1]
}

func archivedPrimaryAlertMessage(displayFull string) string {
	return fmt.Sprintf("Primary repository %s is archived — marked inactive. Set another default repo in Settings → Repos so advisory issues can be maintained.", displayFull)
}

// activeRepoReconciler is the process-wide reconciler, set by
// bootRepoReconciler. Its methods are nil-safe, so callers that run before
// boot (or in tests) can use Load() without a guard.
var activeRepoReconciler atomic.Pointer[repoReconciler]

// bootRepoReconciler builds the reconciler once the GitHub client exists and
// runs the startup pass, so a renamed or archived repo is corrected before the
// first enumeration.
func (b *boot) bootRepoReconciler() {
	rec := newRepoReconciler(b.cfg, b.ghClient, b.logger)
	activeRepoReconciler.Store(rec)
	if b.ghClient == nil {
		return
	}
	parent := b.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, repoReconcileBootTimeout)
	defer cancel()
	rec.ReconcileAll(ctx)
}

// startRepoReconcileLoop wires the late consumers (governor, advisory issue
// map, config watcher, dashboard) and starts the 24h pass.
func (b *boot) startRepoReconcileLoop() {
	rec := activeRepoReconciler.Load()
	if rec == nil {
		return
	}
	var skip func()
	if b.configWatcher != nil {
		skip = b.configWatcher.SkipNext
	}
	rec.SetConsumers(b.gov, b.advisoryIssues, skip)
	rec.SetDashboard(b.dashSrv)
	go rec.StartDaily(b.ctx)
}

// syncRepoList pushes the effective active repo list to the GitHub client
// after the configured list changed (reload, saved override, hub claim).
func (b *boot) syncRepoList() {
	if rec := activeRepoReconciler.Load(); rec != nil {
		rec.SyncAfterReposChanged()
		return
	}
	if b.ghClient != nil {
		b.ghClient.SetRepos(b.cfg.Project.ActiveRepos())
	}
}
