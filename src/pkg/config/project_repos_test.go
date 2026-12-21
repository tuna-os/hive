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

func TestProjectConfig_InactiveRepoEmptyAndNilCases(t *testing.T) {
	var nilProject *ProjectConfig
	if nilProject.MarkRepoInactive("repo") ||
		nilProject.MarkRepoActive("repo") ||
		nilProject.PruneInactiveRepos() ||
		nilProject.RenameRepo("old", "new") {
		t.Fatal("inactive-repository helpers should not modify a nil project")
	}

	var empty ProjectConfig
	if empty.IsRepoInactive("repo") || empty.IsRepoInactive("") {
		t.Fatal("an empty project should not have inactive repositories")
	}
	if empty.ActiveRepos() != nil {
		t.Fatalf("ActiveRepos = %v, want nil for an empty project", empty.ActiveRepos())
	}
	if empty.MarkRepoInactive("") || empty.MarkRepoActive("repo") ||
		empty.PruneInactiveRepos() || empty.RenameRepo("", "new") ||
		empty.RenameRepo("repo", "REPO") {
		t.Fatal("empty or equivalent repo references should not modify the project")
	}

	p := ProjectConfig{Org: "tuna-os", Repos: []string{"hive"}}
	active := p.ActiveRepos()
	if !reflect.DeepEqual(active, p.Repos) {
		t.Fatalf("ActiveRepos = %v, want %v", active, p.Repos)
	}
	active[0] = "changed"
	if p.Repos[0] != "hive" {
		t.Fatalf("ActiveRepos aliases configured repos: %v", p.Repos)
	}

	p.InactiveRepos = []string{"removed"}
	if p.IsRepoInactive("") || p.IsRepoInactive("hive") {
		t.Fatal("blank and unlisted repos should not be reported inactive")
	}
	if !p.PruneInactiveRepos() || len(p.InactiveRepos) != 0 {
		t.Fatalf("PruneInactiveRepos should remove inactive repos absent from Repos: %v", p.InactiveRepos)
	}
}
