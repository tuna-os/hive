package config

import (
	"reflect"
	"testing"
)

func TestProjectConfig_ActiveAndInactiveRepos(t *testing.T) {
	p := ProjectConfig{
		Org:           "tuna-os",
		Repos:         []string{"installer", "wootc", "fisherman", "hive"},
		InactiveRepos: []string{"tuna-os/wootc", "FISHERMAN"},
	}

	if !p.IsRepoInactive("wootc") || !p.IsRepoInactive("tuna-os/fisherman") {
		t.Fatal("expected wootc and fisherman to be reported inactive")
	}
	if p.IsRepoInactive("installer") {
		t.Fatal("expected installer to be active")
	}

	got := p.ActiveRepos()
	want := []string{"installer", "hive"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ActiveRepos = %v, want %v", got, want)
	}
	if p.RepoCount() != 2 {
		t.Fatalf("RepoCount = %d, want 2", p.RepoCount())
	}

	// MarkRepoInactive deduplicates and normalizes.
	if p.MarkRepoInactive("wootc") {
		t.Fatal("MarkRepoInactive should return false when already inactive")
	}
	if !p.MarkRepoInactive("tuna-os/hive") {
		t.Fatal("MarkRepoInactive should return true when newly marked")
	}
	if len(p.InactiveRepos) != 3 || p.InactiveRepos[2] != "hive" {
		t.Fatalf("InactiveRepos = %v, want normalized hive appended", p.InactiveRepos)
	}
	if p.RepoCount() != 1 {
		t.Fatalf("RepoCount = %d, want 1", p.RepoCount())
	}

	// MarkRepoActive removes matching entries.
	if !p.MarkRepoActive("tuna-os/WOOTC") {
		t.Fatal("MarkRepoActive should return true when removing inactive repo")
	}
	if p.IsRepoInactive("wootc") {
		t.Fatal("wootc should be active after MarkRepoActive")
	}
	if p.MarkRepoActive("unknown") {
		t.Fatal("MarkRepoActive should return false when repo is not inactive")
	}

	// PruneInactiveRepos drops entries no longer in Repos.
	p.Repos = []string{"installer", "wootc"}
	if !p.PruneInactiveRepos() {
		t.Fatal("PruneInactiveRepos should prune removed repos")
	}
	if len(p.InactiveRepos) != 0 {
		t.Fatalf("InactiveRepos = %v, want empty after pruning", p.InactiveRepos)
	}
}

func TestProjectConfig_RenameRepo(t *testing.T) {
	p := ProjectConfig{
		Org:           "tuna-os",
		Repos:         []string{"bootc-installer", "hive"},
		InactiveRepos: []string{"bootc-installer"},
		PrimaryRepo:   "bootc-installer",
	}

	if !p.RenameRepo("tuna-os/bootc-installer", "tuna-os/installer") {
		t.Fatal("RenameRepo should return true")
	}
	if !reflect.DeepEqual(p.Repos, []string{"installer", "hive"}) {
		t.Fatalf("Repos = %v, want [installer hive]", p.Repos)
	}
	if !reflect.DeepEqual(p.InactiveRepos, []string{"installer"}) {
		t.Fatalf("InactiveRepos = %v, want [installer]", p.InactiveRepos)
	}
	if p.PrimaryRepo != "installer" {
		t.Fatalf("PrimaryRepo = %q, want installer", p.PrimaryRepo)
	}

	// Renaming onto an already-listed repo deduplicates instead of duplicating.
	p2 := ProjectConfig{
		Org:   "tuna-os",
		Repos: []string{"bootc-installer", "installer"},
	}
	if !p2.RenameRepo("bootc-installer", "installer") {
		t.Fatal("RenameRepo should return true when collapsing duplicate")
	}
	if !reflect.DeepEqual(p2.Repos, []string{"installer"}) {
		t.Fatalf("Repos = %v, want [installer]", p2.Repos)
	}
}
