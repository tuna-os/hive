package dashboard

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestDataJanitorRemoveTreeUsesPinnedParent(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "cache")
	protected := filepath.Join(root, "protected")
	for _, dir := range []string{filepath.Join(parent, "entry"), filepath.Join(protected, "entry")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(protected, "entry", "important")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := os.Rename(parent, parent+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(protected, parent); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(dir, "entry"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("protected data changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parent+"-moved", "entry")); !os.IsNotExist(err) {
		t.Fatalf("selected entry remains: %v", err)
	}
}

func TestMakeAnchoredTreeWritable(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "su-exec"), []byte("#!/bin/sh\nshift\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	parent := filepath.Join(root, "parent")
	tree := filepath.Join(parent, "tree")
	outside := filepath.Join(root, "outside")
	for _, path := range []string{tree, outside} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
	}
	if err := os.Symlink(outside, filepath.Join(parent, "link")); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	makeAnchoredTreeWritable(dir, "tree", "test-owner")
	makeAnchoredTreeWritable(dir, "link", "test-owner")
	for path, want := range map[string]os.FileMode{tree: 0o755, outside: 0o555} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: mode = %v, err = %v; want %o", path, info, err, want)
		}
	}
}

// The janitor's fallback helpers run as the tree owner's UID, so that user
// can read their environment. They must not inherit the hive's own.
func TestDataJanitorOwnerHelpersDoNotInheritHiveEnv(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// The helpers get a minimal environment, so the shim carries the log
	// path in its own text, not in an env var.
	envLog := filepath.Join(root, "helper-env")
	shim := "#!/bin/sh\nshift\nenv >> '" + envLog + "'\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "su-exec"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HIVE_DASHBOARD_TOKEN", "sentinel-dashboard-token")
	t.Setenv("HIVE_HUB_SECRET", "sentinel-hub-secret")

	parent := filepath.Join(root, "parent")
	locked := filepath.Join(parent, "entry", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	dir, err := os.Open(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()

	assertHelperEnv := func(what string, wantRuns int) {
		t.Helper()
		seen, err := os.ReadFile(envLog)
		if err != nil {
			t.Fatalf("%s: the su-exec shim did not run: %v", what, err)
		}
		if strings.Contains(string(seen), "sentinel-") {
			t.Fatalf("%s inherited the hive environment:\n%s", what, seen)
		}
		if got := strings.Count("\n"+string(seen), "\nPATH="); got != wantRuns {
			t.Fatalf("%s: su-exec shim ran %d times, want %d", what, got, wantRuns)
		}
	}

	// The chmod helper, called directly: one su-exec run.
	makeAnchoredTreeWritable(dir, "entry", "test-owner")
	assertHelperEnv("su-exec chmod", 1)

	// The rm helper is reached only when the hive itself may not remove the
	// tree and the tree's owner has a name.
	if _, err := user.LookupId(strconv.Itoa(os.Getuid())); os.Getuid() == 0 || err != nil {
		t.Skip("the owner fallback of RemoveTree needs a named non-root user")
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(dir, "entry"); err != nil {
		t.Fatal(err)
	}
	// RemoveTree runs the chmod helper again, then rm.
	assertHelperEnv("su-exec rm", 3)
}
