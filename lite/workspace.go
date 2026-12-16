package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// Git runs as the daemon, never as an agent. A cached bare mirror per repo
// plus a fresh worktree per run keeps starts fast. Credentials are passed per
// invocation with -c, so they are never written into a repo's config where a
// sandbox could read them.
type Git struct {
	cfg *Config
	gh  *GH
	mu  sync.Map // repo -> *sync.Mutex
}

var errNoChange = errors.New("the agent made no change")

func (g *Git) run(ctx context.Context, dir string, args ...string) (string, error) {
	pre := []string{"-c", "safe.directory=*", "-c", "user.name=" + g.cfg.Commit.Name, "-c", "user.email=" + g.cfg.Commit.Email}
	if args[0] == "fetch" || args[0] == "push" || args[0] == "clone" {
		tok, err := g.gh.Token(ctx)
		if err != nil {
			return "", err
		}
		pre = append(pre, "-c", "http.extraheader=AUTHORIZATION: basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok)))
	}
	cmd := exec.CommandContext(ctx, "git", append(pre, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	b, err := cmd.CombinedOutput()
	if err != nil {
		return string(b), fmt.Errorf("git %s: %v: %s", args[0], err, tail(strings.TrimSpace(string(b)), 400))
	}
	return string(b), nil
}

func (g *Git) remote(repo string) string { return g.cfg.Forge.GitURL + "/" + repo + ".git" }

func (g *Git) mirror(ctx context.Context, repo string) (string, error) {
	m, _ := g.mu.LoadOrStore(repo, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	defer m.(*sync.Mutex).Unlock()
	dir := filepath.Join(g.cfg.DataDir, "mirrors", repo+".git")
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return "", err
		}
		if _, err := g.run(ctx, filepath.Dir(dir), "clone", "--bare", g.remote(repo), dir); err != nil {
			return "", err
		}
	}
	_, err := g.run(ctx, dir, "fetch", "--prune", "--force", g.remote(repo), "+refs/heads/*:refs/heads/*")
	return dir, err
}

// Worktree is one run's checkout.
type Worktree struct {
	g          *Git
	Dir, Base  string // Base: the sha the run started from
	mirror, br string
}

// Checkout makes a fresh worktree of ref (a branch in the mirror).
func (g *Git) Checkout(ctx context.Context, repo, ref, name string) (*Worktree, error) {
	mirror, err := g.mirror(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("mirror: %w", err)
	}
	dir := filepath.Join(g.cfg.DataDir, "work", name)
	_ = os.RemoveAll(dir)
	_, _ = g.run(ctx, mirror, "worktree", "prune")
	br := "job/" + name
	if _, err := g.run(ctx, mirror, "worktree", "add", "--force", "-B", br, dir, ref); err != nil {
		return nil, err
	}
	w := &Worktree{g: g, Dir: dir, mirror: mirror, br: br}
	sha, err := g.run(ctx, dir, "rev-parse", "HEAD")
	w.Base = strings.TrimSpace(sha)
	return w, err
}

func (w *Worktree) Remove() {
	_, _ = w.g.run(context.Background(), w.mirror, "worktree", "remove", "--force", w.Dir)
	_ = os.RemoveAll(w.Dir)
	_, _ = w.g.run(context.Background(), w.mirror, "branch", "-D", w.br)
}

func (w *Worktree) Reset(ctx context.Context) {
	_, _ = w.g.run(ctx, w.Dir, "reset", "-q", "--hard", w.Base)
	_, _ = w.g.run(ctx, w.Dir, "clean", "-qfdx")
}

// Accept stages the agent's change and enforces the path policy.
func (w *Worktree) Accept(ctx context.Context, deny []string) (files []string, err error) {
	if _, err := w.g.run(ctx, w.Dir, "add", "-A"); err != nil {
		return nil, err
	}
	names, err := w.g.run(ctx, w.Dir, "diff", "--cached", "--name-only", w.Base)
	if err != nil {
		return nil, err
	}
	files = strings.Fields(names)
	if len(files) == 0 {
		return nil, errNoChange
	}
	for _, f := range files {
		for _, d := range deny {
			if strings.HasPrefix(f, d) {
				return files, fmt.Errorf("the agent changed a denied path: %s", f)
			}
		}
	}
	return files, nil
}

// Diff is the staged change against the run's base, for advisory comments.
func (w *Worktree) Diff(ctx context.Context) string {
	d, _ := w.g.run(ctx, w.Dir, "diff", "--cached", w.Base)
	return d
}

// RangeDiff is base...head for the reviewer.
func (w *Worktree) RangeDiff(ctx context.Context, base string) (diff, log string) {
	diff, _ = w.g.run(ctx, w.Dir, "diff", base+"...HEAD")
	log, _ = w.g.run(ctx, w.Dir, "log", "--format=%h %s", base+"..HEAD")
	return diff, log
}

// Commit squashes anything the agent committed plus the staged change into
// one commit on Base.
func (w *Worktree) Commit(ctx context.Context, msg string) error {
	if _, err := w.g.run(ctx, w.Dir, "reset", "-q", "--soft", w.Base); err != nil {
		return err
	}
	_, err := w.g.run(ctx, w.Dir, "commit", "-q", "--no-verify", "-m", msg)
	return err
}

func (w *Worktree) Push(ctx context.Context, repo, branch string, force bool) error {
	args := []string{"push", w.g.remote(repo), "HEAD:refs/heads/" + branch}
	if force {
		args = append(args[:1], append([]string{"--force"}, args[1:]...)...)
	}
	_, err := w.g.run(ctx, w.Dir, args...)
	return err
}

func (w *Worktree) Head(ctx context.Context) string {
	s, _ := w.g.run(ctx, w.Dir, "rev-parse", "HEAD")
	return strings.TrimSpace(s)
}
