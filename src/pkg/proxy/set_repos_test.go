package proxy

import (
	"log/slog"
	"net/http"
	"os"
	"testing"
)

func TestGitHubProxy_SetRepos(t *testing.T) {
	p := &GitHubProxy{
		logger:       slog.New(slog.NewTextHandler(os.Stderr, nil)),
		allowedRepos: buildAllowedReposMap("tuna-os", []string{"bootc-installer"}),
	}
	if !p.isRepoAllowed(http.MethodPost, "/repos/tuna-os/bootc-installer/issues") {
		t.Fatal("expected bootc-installer allowed initially")
	}
	p.SetRepos("tuna-os", []string{"installer", "other/repo"})
	if p.isRepoAllowed(http.MethodPost, "/repos/tuna-os/bootc-installer/issues") {
		t.Fatal("expected bootc-installer blocked after SetRepos")
	}
	if !p.isRepoAllowed(http.MethodPost, "/repos/tuna-os/installer/issues") {
		t.Fatal("expected installer allowed after SetRepos")
	}
	if !p.isRepoAllowed(http.MethodPost, "/repos/other/repo/issues") {
		t.Fatal("expected cross-org repo allowed after SetRepos")
	}

	// Empty allowed map allows all requests (matching RepoFilterAllowed contract).
	p.SetRepos("tuna-os", nil)
	if !p.isRepoAllowed(http.MethodPost, "/repos/any/repo/issues") {
		t.Fatal("expected empty allowedRepos to allow requests")
	}

	// Nil receiver is a safe no-op.
	var nilProxy *GitHubProxy
	nilProxy.SetRepos("tuna-os", []string{"installer"})
}
