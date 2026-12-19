package agent

import (
	"log/slog"
	"os"
	"reflect"
	"testing"
)

func TestManager_UpdateProjectRepos(t *testing.T) {
	m := NewManager(nil, slog.New(slog.NewTextHandler(os.Stderr, nil)), ProjectContext{
		Org:             "tuna-os",
		Repos:           []string{"bootc-installer", "wootc"},
		PrimaryRepoName: "bootc-installer",
	})
	m.UpdateProjectRepos([]string{"installer"}, "installer")
	m.mu.RLock()
	gotRepos := append([]string(nil), m.project.Repos...)
	gotPrimary := m.project.PrimaryRepoName
	m.mu.RUnlock()
	if !reflect.DeepEqual(gotRepos, []string{"installer"}) {
		t.Fatalf("Repos = %v, want [installer]", gotRepos)
	}
	if gotPrimary != "installer" {
		t.Fatalf("PrimaryRepoName = %q, want installer", gotPrimary)
	}

	// Nil receiver is a safe no-op.
	var nilMgr *Manager
	nilMgr.UpdateProjectRepos([]string{"x"}, "x")
}
