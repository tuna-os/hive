package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// RepoCheckStatus classifies the live GitHub state of a configured repository.
type RepoCheckStatus string

const (
	RepoStatusActive   RepoCheckStatus = "active"
	RepoStatusRenamed  RepoCheckStatus = "renamed"
	RepoStatusArchived RepoCheckStatus = "archived"
	RepoStatusNotFound RepoCheckStatus = "not_found"
	RepoStatusError    RepoCheckStatus = "error"
)

// RepoCheckResult is the result of probing a single configured repository via
// GET /repos/{owner}/{repo}.
type RepoCheckResult struct {
	Configured string
	FullName   string
	Status     RepoCheckStatus
	RenamedTo  string
	Archived   bool
	Err        error
}

// IsHTTPNotFound reports whether err represents a GitHub 404 Not Found response.
func IsHTTPNotFound(err error) bool {
	if err == nil {
		return false
	}
	var ghErr *gh.ErrorResponse
	return errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusNotFound
}

func isRepoNotFound(err error, resp *gh.Response) bool {
	if resp != nil && resp.Response != nil && resp.StatusCode == http.StatusNotFound {
		return true
	}
	return IsHTTPNotFound(err)
}

// CheckRepo queries GET /repos/{owner}/{repo} to detect whether the repo is
// active, archived, renamed (via 301 redirect), or returning 404 Not Found.
// Transient errors (network, 5xx, rate limit) yield RepoStatusError so callers
// never deactivate or alert on a momentary outage.
func (c *Client) CheckRepo(ctx context.Context, repo string) RepoCheckResult {
	res := RepoCheckResult{Configured: repo}
	if c == nil || c.client == nil {
		res.Status = RepoStatusError
		res.Err = ErrNoGitHubClient
		return res
	}
	owner, repoName := c.splitRepo(repo)
	if err := validateRepoRef(owner, repoName); err != nil {
		res.Status = RepoStatusError
		res.Err = err
		return res
	}
	configuredFull := owner + "/" + repoName
	res.FullName = configuredFull

	ghRepo, resp, err := c.client.Repositories.Get(ctx, owner, repoName)
	if err != nil {
		if resp != nil && resp.Response != nil && resp.StatusCode == http.StatusMovedPermanently {
			if target := parseRepoFromRedirectLocation(resp.Header.Get("Location")); target != "" && !strings.EqualFold(target, configuredFull) {
				res.Status = RepoStatusRenamed
				res.RenamedTo = target
				if ghRepo != nil {
					res.Archived = ghRepo.GetArchived()
				}
				return res
			}
		}
		if isRepoNotFound(err, resp) {
			res.Status = RepoStatusNotFound
			res.Err = err
			return res
		}
		res.Status = RepoStatusError
		res.Err = fmt.Errorf("checking repository %s: %w", configuredFull, err)
		return res
	}

	actualFull := resolvedRepoFullName(ghRepo, owner)
	if actualFull != "" && !strings.EqualFold(actualFull, configuredFull) {
		res.Status = RepoStatusRenamed
		res.RenamedTo = actualFull
		res.Archived = ghRepo.GetArchived()
		return res
	}
	if ghRepo != nil && ghRepo.GetArchived() {
		res.Status = RepoStatusArchived
		res.Archived = true
		return res
	}
	res.Status = RepoStatusActive
	return res
}

func resolvedRepoFullName(r *gh.Repository, fallbackOwner string) string {
	if r == nil {
		return ""
	}
	if full := strings.TrimSpace(r.GetFullName()); full != "" {
		return full
	}
	name := strings.TrimSpace(r.GetName())
	if name == "" {
		return ""
	}
	owner := strings.TrimSpace(r.GetOwner().GetLogin())
	if owner == "" {
		owner = strings.TrimSpace(fallbackOwner)
	}
	if owner == "" {
		return ""
	}
	return owner + "/" + name
}

func parseRepoFromRedirectLocation(location string) string {
	location = strings.TrimSpace(location)
	if location == "" {
		return ""
	}
	u, err := url.Parse(location)
	if err != nil {
		return ""
	}
	path := strings.Trim(u.Path, "/")
	const prefix = "repos/"
	idx := strings.Index(path, prefix)
	if idx < 0 {
		return ""
	}
	rest := strings.Split(path[idx+len(prefix):], "/")
	if len(rest) < 2 || rest[0] == "" || rest[1] == "" {
		return ""
	}
	return rest[0] + "/" + rest[1]
}
