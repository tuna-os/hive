package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/convergence/mutation"
)

const prMutationClaimTTL = 2 * time.Minute

// PRMutationConfig configures the fenced mutation ledger and self-reconciling
// operation journal around CreatePR's GitHub POST /pulls boundary.
//
// Either pre-opened stores (Ledger/Journal) or durable paths
// (LedgerPath/JournalPath) may be supplied. When paths are provided without
// pre-opened stores, they are opened lazily only once Mode resolves to a
// journaling mode ("shadow" or "enforce"), keeping mode "off" completely inert.
type PRMutationConfig struct {
	mu          sync.Mutex
	Ledger      *mutation.Ledger
	Journal     *mutation.Journal
	LedgerPath  string
	JournalPath string
	Mode        func() string
	Holder      string
	Now         func() time.Time
}

// Preopen opens any path-configured Ledger and Journal immediately so corrupt
// durable state surfaces at startup.
func (m *PRMutationConfig) Preopen() error {
	_, _, err := m.stores()
	return err
}

func (m *PRMutationConfig) mode() string {
	if m == nil || m.Mode == nil {
		return ""
	}
	return m.Mode()
}

func (m *PRMutationConfig) now() time.Time {
	if m != nil && m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *PRMutationConfig) holder() string {
	if m != nil && strings.TrimSpace(m.Holder) != "" {
		return m.Holder
	}
	return "hive"
}

func (m *PRMutationConfig) stores() (*mutation.Ledger, *mutation.Journal, error) {
	if m == nil {
		return nil, nil, fmt.Errorf("pr mutation config is nil")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Ledger == nil && m.LedgerPath != "" {
		l, err := mutation.OpenLedger(m.LedgerPath, mutation.DefaultMaxWritersPerRepo)
		if err != nil {
			return nil, nil, err
		}
		m.Ledger = l
	}
	if m.Journal == nil && m.JournalPath != "" {
		j, err := mutation.OpenJournal(m.JournalPath)
		if err != nil {
			return nil, nil, err
		}
		m.Journal = j
	}
	if m.Ledger == nil || m.Journal == nil {
		return nil, nil, fmt.Errorf("pr mutation requires both ledger and journal")
	}
	return m.Ledger, m.Journal, nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func createPREffect(canonicalRepo, head, base, title, body string) mutation.Effect {
	return mutation.Effect{
		OutcomeKey:        canonicalRepo + "@pr:" + head + "->" + base,
		DesiredGeneration: 1,
		Transition:        "hive-open-pr",
		Subject:           canonicalRepo + "#" + head,
		ClaimKey:          mutation.RepoClaim(canonicalRepo).Key(),
		Kind:              mutation.EffectCreatePR,
		Inputs: map[string]string{
			"repo":         canonicalRepo,
			"head":         head,
			"base":         base,
			"title_digest": sha256Hex(title),
			"body_digest":  sha256Hex(body),
		},
	}
}

// observePRCreate queries GitHub for an open PR matching the head branch so an
// Unknown journal entry self-reconciles instead of latching retries forever.
// Errors leave Known=false via the returned error so the latch holds until
// GitHub can answer authoritatively.
func (c *Client) observePRCreate(ctx context.Context, owner, repo, head string) (mutation.ExternalState, *gh.PullRequest, error) {
	existing, err := c.findOpenPRForHead(ctx, owner, repo, head)
	if err != nil {
		return mutation.ExternalState{}, nil, err
	}
	if existing != nil {
		return mutation.ExternalState{
			Known:   true,
			Applied: true,
			Result:  existing.GetHTMLURL(),
		}, existing, nil
	}
	return mutation.ExternalState{
		Known:   true,
		Applied: false,
	}, nil, nil
}

// reconcileExistingPR settles a prior Unknown or Planned journal entry when
// CreatePR's pre-create head lookup already found an open PR.
func (c *Client) reconcileExistingPR(owner, repo, head, base, title, body string, existing *gh.PullRequest) {
	m := c.getPRMutation()
	if m == nil || existing == nil || !mutation.JournalingEnabled(m.mode()) {
		return
	}
	_, journal, err := m.stores()
	if err != nil {
		return
	}
	effect := createPREffect(owner+"/"+repo, head, base, title, body)
	op, ok := journal.Get(effect.LogicalID())
	if !ok || (op.Status != mutation.StatusUnknown && op.Status != mutation.StatusPlanned) {
		return
	}
	if _, recErr := journal.Reconcile(effect.LogicalID(), mutation.ExternalState{
		Known:   true,
		Applied: true,
		Result:  existing.GetHTMLURL(),
	}, m.now()); recErr != nil {
		c.logger.Warn("CreatePR: failed to reconcile existing PR in mutation journal",
			slog.String("logical_id", effect.LogicalID()), slog.String("error", recErr.Error()))
	}
}

func (c *Client) postPullRequest(ctx context.Context, owner, repo, head, base, title, body string) (*gh.PullRequest, bool, error) {
	pr, _, err := c.client.PullRequests.Create(ctx, owner, repo, &gh.NewPullRequest{
		Title: gh.Ptr(title),
		Head:  gh.Ptr(head),
		Base:  gh.Ptr(base),
		Body:  gh.Ptr(body),
	})
	if err != nil {
		// A concurrent creator may have raced us; treat an existing-PR 422 as a
		// reuse rather than a hard failure.
		if strings.Contains(err.Error(), "A pull request already exists") {
			if existing, lookErr := c.findOpenPRForHead(ctx, owner, repo, head); lookErr == nil && existing != nil {
				return existing, true, nil
			}
		}
		return nil, false, err
	}
	return pr, false, nil
}

func (c *Client) createPRViaAPI(ctx context.Context, owner, repo, head, base, title, body string) (CreatePRResult, error) {
	pr, reused, err := c.postPullRequest(ctx, owner, repo, head, base, title, body)
	if err != nil {
		return CreatePRResult{}, fmt.Errorf("creating PR %s/%s %s->%s: %w", owner, repo, head, base, err)
	}
	if reused {
		return CreatePRResult{Number: pr.GetNumber(), URL: pr.GetHTMLURL(), Author: pr.GetUser().GetLogin(), AlreadyExisted: true}, nil
	}
	c.logger.Info("CreatePR: opened PR as the App bot",
		slog.String("repo", repo), slog.String("head", head), slog.Int("number", pr.GetNumber()))
	return CreatePRResult{Number: pr.GetNumber(), URL: pr.GetHTMLURL(), Author: pr.GetUser().GetLogin()}, nil
}

func (c *Client) createPRThroughMutation(ctx context.Context, owner, repo, head, base, title, body string) (CreatePRResult, error) {
	m := c.getPRMutation()
	mode := m.mode()
	if !mutation.JournalingEnabled(mode) {
		return c.createPRViaAPI(ctx, owner, repo, head, base, title, body)
	}

	ledger, journal, err := m.stores()
	if err != nil {
		if mutation.FencingEnabled(mode) {
			return CreatePRResult{}, fmt.Errorf("creating PR %s/%s %s->%s: %w", owner, repo, head, base, err)
		}
		c.logger.Warn("CreatePR: mutation stores unavailable in shadow mode, proceeding without journaling",
			slog.String("repo", owner+"/"+repo), slog.String("head", head), slog.String("error", err.Error()))
		return c.createPRViaAPI(ctx, owner, repo, head, base, title, body)
	}

	canonicalRepo := owner + "/" + repo
	claim := mutation.RepoClaim(canonicalRepo)
	effect := createPREffect(canonicalRepo, head, base, title, body)
	holder := m.holder()

	entry, acqErr := ledger.Acquire(claim, holder, prMutationClaimTTL, m.now())
	if acqErr != nil {
		if mutation.FencingEnabled(mode) {
			return CreatePRResult{}, fmt.Errorf("creating PR %s/%s %s->%s: %w", owner, repo, head, base, acqErr)
		}
		c.logger.Warn("CreatePR: mutation claim acquire failed in shadow mode, proceeding without fencing",
			slog.String("repo", canonicalRepo), slog.String("head", head), slog.String("error", acqErr.Error()))
		return c.createPRViaAPI(ctx, owner, repo, head, base, title, body)
	}
	defer func() {
		_, _ = ledger.Release(claim.Key(), entry.Epoch, m.now())
	}()

	var createdPR *gh.PullRequest
	var reusedPR *gh.PullRequest
	var observedPR *gh.PullRequest

	exec := mutation.Executor{
		Ledger:  ledger,
		Journal: journal,
		Mode:    mode,
		Now:     m.now,
		Observe: func(mutation.Effect) (mutation.ExternalState, error) {
			state, pr, obsErr := c.observePRCreate(ctx, owner, repo, head)
			if obsErr == nil && pr != nil {
				observedPR = pr
			}
			return state, obsErr
		},
	}

	op, err := exec.Execute(effect, entry.Epoch, holder, func() (string, error) {
		pr, reused, apiErr := c.postPullRequest(ctx, owner, repo, head, base, title, body)
		if apiErr != nil {
			return "", apiErr
		}
		if reused {
			reusedPR = pr
		} else {
			createdPR = pr
		}
		return pr.GetHTMLURL(), nil
	})
	if err != nil {
		if errors.Is(err, mutation.ErrAlreadyApplied) {
			if recorded, ok := journal.Get(effect.LogicalID()); ok {
				if res, ok := resultFromRecordedPR(recorded.Result, c.appBotLogin); ok {
					return res, nil
				}
			}
		}
		return CreatePRResult{}, fmt.Errorf("creating PR %s/%s %s->%s: %w", owner, repo, head, base, err)
	}

	if createdPR != nil {
		c.logger.Info("CreatePR: opened PR as the App bot",
			slog.String("repo", repo), slog.String("head", head), slog.Int("number", createdPR.GetNumber()))
		return CreatePRResult{
			Number: createdPR.GetNumber(),
			URL:    createdPR.GetHTMLURL(),
			Author: createdPR.GetUser().GetLogin(),
		}, nil
	}
	if reusedPR != nil {
		return CreatePRResult{
			Number:         reusedPR.GetNumber(),
			URL:            reusedPR.GetHTMLURL(),
			Author:         reusedPR.GetUser().GetLogin(),
			AlreadyExisted: true,
		}, nil
	}
	if observedPR != nil {
		c.logger.Info("CreatePR: reconciled Unknown op against existing open PR, reusing",
			slog.String("repo", repo), slog.String("head", head), slog.Int("number", observedPR.GetNumber()))
		return CreatePRResult{
			Number:         observedPR.GetNumber(),
			URL:            observedPR.GetHTMLURL(),
			Author:         observedPR.GetUser().GetLogin(),
			AlreadyExisted: true,
		}, nil
	}
	if res, ok := resultFromRecordedPR(op.Result, c.appBotLogin); ok {
		return res, nil
	}
	return CreatePRResult{}, fmt.Errorf("creating PR %s/%s %s->%s: mutation reconciled as applied without PR provenance (%q)", owner, repo, head, base, op.Result)
}

func resultFromRecordedPR(rawURL, defaultAuthor string) (CreatePRResult, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return CreatePRResult{}, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[len(parts)-2] != "pull" {
		return CreatePRResult{}, false
	}
	num, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil || num <= 0 {
		return CreatePRResult{}, false
	}
	return CreatePRResult{
		Number:         num,
		URL:            rawURL,
		Author:         defaultAuthor,
		AlreadyExisted: true,
	}, true
}
