package config

import "strings"

// CanonicalRepoKey returns a lowercased "owner/repo" key for comparison,
// expanding bare repo names with org when available.
func CanonicalRepoKey(org, repo string) string {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return ""
	}
	if strings.Contains(repo, "/") {
		return strings.ToLower(repo)
	}
	org = strings.TrimSpace(org)
	if org == "" {
		return strings.ToLower(repo)
	}
	return strings.ToLower(org + "/" + repo)
}

func (p ProjectConfig) inactiveSet() map[string]struct{} {
	if len(p.InactiveRepos) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(p.InactiveRepos))
	for _, r := range p.InactiveRepos {
		if k := CanonicalRepoKey(p.Org, r); k != "" {
			set[k] = struct{}{}
		}
	}
	return set
}

// IsRepoInactive reports whether repo is currently marked inactive (e.g.
// archived on GitHub).
func (p ProjectConfig) IsRepoInactive(repo string) bool {
	if len(p.InactiveRepos) == 0 {
		return false
	}
	target := CanonicalRepoKey(p.Org, repo)
	if target == "" {
		return false
	}
	_, ok := p.inactiveSet()[target]
	return ok
}

// ActiveRepos returns the configured repositories that are not marked inactive,
// preserving the configured slice order.
func (p ProjectConfig) ActiveRepos() []string {
	if len(p.Repos) == 0 {
		return nil
	}
	inactive := p.inactiveSet()
	if len(inactive) == 0 {
		out := make([]string, len(p.Repos))
		copy(out, p.Repos)
		return out
	}
	out := make([]string, 0, len(p.Repos))
	for _, r := range p.Repos {
		if _, skip := inactive[CanonicalRepoKey(p.Org, r)]; skip {
			continue
		}
		out = append(out, r)
	}
	return out
}

// MarkRepoInactive records repo in InactiveRepos if it is not already there.
// Returns true if InactiveRepos was modified.
func (p *ProjectConfig) MarkRepoInactive(repo string) bool {
	if p == nil {
		return false
	}
	key := CanonicalRepoKey(p.Org, repo)
	if key == "" || p.IsRepoInactive(repo) {
		return false
	}
	normalized, _ := NormalizeRepoForOrg(p.Org, strings.TrimSpace(repo))
	p.InactiveRepos = append(p.InactiveRepos, normalized)
	return true
}

// MarkRepoActive removes repo from InactiveRepos if present.
// Returns true if InactiveRepos was modified.
func (p *ProjectConfig) MarkRepoActive(repo string) bool {
	if p == nil || len(p.InactiveRepos) == 0 {
		return false
	}
	target := CanonicalRepoKey(p.Org, repo)
	if target == "" {
		return false
	}
	filtered := p.InactiveRepos[:0]
	changed := false
	for _, r := range p.InactiveRepos {
		if CanonicalRepoKey(p.Org, r) == target {
			changed = true
			continue
		}
		filtered = append(filtered, r)
	}
	if !changed {
		return false
	}
	if len(filtered) == 0 {
		p.InactiveRepos = nil
	} else {
		p.InactiveRepos = filtered
	}
	return true
}

// PruneInactiveRepos removes entries from InactiveRepos that are no longer
// present in Repos. Returns true if InactiveRepos was modified.
func (p *ProjectConfig) PruneInactiveRepos() bool {
	if p == nil || len(p.InactiveRepos) == 0 {
		return false
	}
	configured := make(map[string]struct{}, len(p.Repos))
	for _, r := range p.Repos {
		if k := CanonicalRepoKey(p.Org, r); k != "" {
			configured[k] = struct{}{}
		}
	}
	filtered := p.InactiveRepos[:0]
	changed := false
	for _, r := range p.InactiveRepos {
		if _, ok := configured[CanonicalRepoKey(p.Org, r)]; !ok {
			changed = true
			continue
		}
		filtered = append(filtered, r)
	}
	if !changed {
		return false
	}
	if len(filtered) == 0 {
		p.InactiveRepos = nil
	} else {
		p.InactiveRepos = filtered
	}
	return true
}

// RenameRepo updates any occurrence of oldRef in Repos, InactiveRepos, and
// PrimaryRepo to newRef (normalized against Org and deduplicated). Returns true
// if any field was modified.
func (p *ProjectConfig) RenameRepo(oldRef, newRef string) bool {
	if p == nil {
		return false
	}
	oldKey := CanonicalRepoKey(p.Org, oldRef)
	newKey := CanonicalRepoKey(p.Org, newRef)
	if oldKey == "" || newKey == "" || oldKey == newKey {
		return false
	}
	normalizedNew, _ := NormalizeRepoForOrg(p.Org, strings.TrimSpace(newRef))

	changed := false
	if replaced, did := replaceAndDedupeRepo(p.Org, p.Repos, oldKey, newKey, normalizedNew); did {
		p.Repos = replaced
		changed = true
	}
	if replaced, did := replaceAndDedupeRepo(p.Org, p.InactiveRepos, oldKey, newKey, normalizedNew); did {
		p.InactiveRepos = replaced
		changed = true
	}
	if p.PrimaryRepo != "" && CanonicalRepoKey(p.Org, p.PrimaryRepo) == oldKey {
		p.PrimaryRepo = normalizedNew
		changed = true
	}
	return changed
}

func replaceAndDedupeRepo(org string, list []string, oldKey, newKey, newVal string) ([]string, bool) {
	if len(list) == 0 {
		return list, false
	}
	out := make([]string, 0, len(list))
	seen := make(map[string]struct{}, len(list))
	changed := false
	for _, item := range list {
		k := CanonicalRepoKey(org, item)
		val := item
		if k == oldKey {
			val = newVal
			k = newKey
			changed = true
		}
		if _, dup := seen[k]; dup {
			changed = true
			continue
		}
		seen[k] = struct{}{}
		out = append(out, val)
	}
	return out, changed
}
