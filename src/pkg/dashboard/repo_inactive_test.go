package dashboard

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
)

func TestBuildRepos_MarksInactiveAndContributeSkips(t *testing.T) {
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:           "tuna-os",
			Repos:         []string{"installer", "wootc"},
			InactiveRepos: []string{"wootc"},
			PrimaryRepo:   "installer",
		},
	}

	repos := buildRepos(cfg, &github.ActionableResult{}, governor.State{})
	if len(repos) != 2 {
		t.Fatalf("len(repos) = %d, want 2", len(repos))
	}
	if repos[0].Inactive {
		t.Error("expected installer to be active")
	}
	if !repos[1].Inactive {
		t.Error("expected wootc to be marked inactive")
	}

	s := newTestServer()
	s.statusMu.Lock()
	s.status = &StatusPayload{Repos: repos}
	s.statusMu.Unlock()

	avail := s.contributeAvailableRepos()
	if !reflect.DeepEqual(avail, []string{"tuna-os/installer"}) {
		t.Fatalf("contributeAvailableRepos = %v, want [tuna-os/installer]", avail)
	}
}

func TestHandleGovernorRepos_PrunesInactiveRepos(t *testing.T) {
	s := newTestServer()
	cfgPath := filepath.Join(t.TempDir(), "hive.yaml")
	if err := os.WriteFile(cfgPath, []byte("project:\n  org: tuna-os\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		SourcePath: cfgPath,
		Project: config.ProjectConfig{
			Org:           "tuna-os",
			Repos:         []string{"installer", "wootc"},
			InactiveRepos: []string{"wootc"},
			PrimaryRepo:   "installer",
		},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"scanner": {Backend: "claude"},
			},
		},
	}
	s.RegisterAPI(&Dependencies{
		Config:   cfg,
		Governor: governor.New(config.GovernorConfig{}, cfg.Agents, slog.New(slog.NewTextHandler(io.Discard, nil))),
	})

	body := bytes.NewBufferString(`{"repos":["installer"],"primaryRepo":"installer"}`)
	req := httptest.NewRequest(http.MethodPut, "/api/config/governor/repos", body)
	req.Header.Set("Content-Type", "application/json")
	markOwnerRequest(req)
	rec := httptest.NewRecorder()
	s.handleGovernorRepos(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(cfg.Project.InactiveRepos) != 0 {
		t.Fatalf("InactiveRepos = %v, want empty after removing wootc", cfg.Project.InactiveRepos)
	}
}
