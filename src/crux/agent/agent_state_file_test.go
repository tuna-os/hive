package agent

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// N15 (CWE-367/732/20): per-agent control state in the pod-shared /tmp must be
// owner-WRITE-only and must not follow symlinks. It must remain world-readable,
// because its consumers run as the per-agent UID, not the hive uid — see
// agentStateFileMode and #3679/#3881/#3882.
//
// Two files matter, both at paths derived from the agent NAME (guessable):
//
//   - /tmp/.hive-mode-<name>       — bin/gh-wrapper.sh takes its enforcement mode
//     from this file IN PREFERENCE to the trustworthy env var, so planting it
//     un-gates the victim agent (that half is the N15A fail-closed fix).
//   - /tmp/.hive-bootstrap-<name>.txt — goose is launched with the contents as
//     its first instruction, so planting it injects an attacker-chosen prompt
//     that runs with the victim's credentials at message zero.
//
// Both were written with a plain os.WriteFile at 0o644, symlink-following
// (os.WriteFile passes no O_NOFOLLOW), so a pre-planted link redirected the
// hive's own write to any file the process could reach. The 0644 itself was
// not the hole: /tmp is sticky, so an agent UID cannot replace a hive-owned
// file there, and world-read is REQUIRED — gh-wrapper.sh, git-credential-hive.sh
// and goose's `--text "$(cat ...)"` all read these files as the agent UID. The
// original N15 fix tightened to 0600 and locked every agent out of gh and git
// push (#3679/#3881); the mode is now 0644 with the symlink hardening kept.
//
// NOTE on scope: an earlier reading of this called the bootstrap path arbitrary
// CODE execution, on the theory that a nested $(...) inside the file would be
// expanded because the launch string is run by a shell. That is wrong — POSIX
// shells expand command substitution once and do not re-scan the result, so the
// content reaches goose as literal text. The finding is prompt injection, which
// these file permissions are the correct fix for.

// TestWriteAgentStateFileIsOwnerWriteWorldRead pins the mode: only the hive uid
// may write (no group/other write bits — that is what would let one agent steer
// another), and everyone may read (the per-agent UID that consumes the file is
// not the hive uid). The write must be exact regardless of the caller's umask.
func TestWriteAgentStateFileIsOwnerWriteWorldRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".hive-mode-other")

	restore := syscall.Umask(0o077) // the restrictive umask that produced 0600 in prod (#3882)
	defer syscall.Umask(restore)

	if err := writeAgentStateFile(path, []byte("ISSUES_ONLY")); err != nil {
		t.Fatalf("writeAgentStateFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o644 {
		t.Errorf("mode = %o, want 644 — group/world WRITE lets one agent steer another, "+
			"but the per-agent UID must be able to READ its own mode/bootstrap file", got)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "ISSUES_ONLY" {
		t.Errorf("content = %q err=%v, want ISSUES_ONLY", b, err)
	}
}

// TestWriteAgentStateFileRepairsExistingMode covers the upgrade path in both
// directions: a file left 0600 by the #3172 build (agent-unreadable) must be
// widened, and a file left group/world-writable must be tightened. O_CREATE
// applies its mode only when creating, so without the explicit Chmod the old
// mode would survive every rewrite.
func TestWriteAgentStateFileRepairsExistingMode(t *testing.T) {
	for _, seed := range []os.FileMode{0o600, 0o666} {
		dir := t.TempDir()
		path := filepath.Join(dir, ".hive-mode-legacy")
		if err := os.WriteFile(path, []byte("old"), seed); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if err := os.Chmod(path, seed); err != nil {
			t.Fatalf("seed chmod: %v", err)
		}

		if err := writeAgentStateFile(path, []byte("ADVISORY")); err != nil {
			t.Fatalf("writeAgentStateFile: %v", err)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if got := fi.Mode().Perm(); got != 0o644 {
			t.Errorf("seed %o: mode = %o, want 644 — a pre-existing file must be repaired on rewrite", seed, got)
		}
	}
}

// TestWriteAgentStateFileRefusesSymlink is the core of N15: a symlink planted at
// the predictable path must make the write FAIL, not silently redirect it.
func TestWriteAgentStateFileRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim-target")
	if err := os.WriteFile(victim, []byte("ORIGINAL"), 0o600); err != nil {
		t.Fatalf("seed victim: %v", err)
	}

	link := filepath.Join(dir, ".hive-mode-planted")
	if err := os.Symlink(victim, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	err := writeAgentStateFile(link, []byte("ISSUES_PRS_MERGE"))
	if err == nil {
		t.Fatal("writing through a planted symlink SUCCEEDED — O_NOFOLLOW is not in effect; " +
			"an attacker can redirect the hive's own write to an arbitrary file")
	}

	// The symlink target must be untouched.
	b, readErr := os.ReadFile(victim)
	if readErr != nil {
		t.Fatalf("read victim: %v", readErr)
	}
	if string(b) != "ORIGINAL" {
		t.Fatalf("symlink target was CLOBBERED (now %q) — the write followed the link", b)
	}
}

// TestWriteAgentStateFileChmodsViaDescriptor pins the #3175 fix at source
// level: the mode-tightening step must go through the open descriptor
// (f.Chmod), never through the pathname after Close. O_NOFOLLOW only proves
// the path is not a symlink at OPEN time; a path-based os.Chmod issued in the
// close→chmod window can be redirected by swapping the pathname for a symlink
// in shared /tmp. The runtime tests above are the positive control that the
// tightening still happens; this asserts HOW it happens, which no runtime
// probe can observe reliably (the race window is microseconds).
func TestWriteAgentStateFileChmodsViaDescriptor(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	body, err := os.ReadFile(filepath.Join(filepath.Dir(file), "agent_state_file.go"))
	if err != nil {
		t.Fatalf("read agent_state_file.go: %v", err)
	}
	text := string(body)
	start := strings.Index(text, "func writeAgentStateFile(")
	if start < 0 {
		t.Fatal("writeAgentStateFile not found in agent_state_file.go")
	}
	end := strings.Index(text[start:], "\n}\n")
	if end < 0 {
		t.Fatal("could not delimit writeAgentStateFile body")
	}
	fn := text[start : start+end]
	if !strings.Contains(fn, "f.Chmod(agentStateFileMode)") {
		t.Fatal("writeAgentStateFile must tighten the mode via the open descriptor (f.Chmod) — " +
			"see #3175: a path-based chmod after Close can be symlink-swapped")
	}
	if strings.Contains(fn, "os.Chmod(") {
		t.Fatal("writeAgentStateFile must not use path-based os.Chmod — " +
			"the close→chmod window is symlink-swappable in shared /tmp (#3175)")
	}
}

// TestWriteAgentStateFileOverwritesRegularFile guards against over-correction:
// these files are legitimately rewritten on every mode change and relaunch, so
// the hardening must not be O_EXCL.
func TestWriteAgentStateFileOverwritesRegularFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".hive-mode-rewrite")

	if err := writeAgentStateFile(path, []byte("ISSUES_ONLY")); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := writeAgentStateFile(path, []byte("NO_GITHUB")); err != nil {
		t.Fatalf("rewrite must succeed (mode changes rewrite this file): %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "NO_GITHUB" {
		t.Fatalf("content = %q err=%v, want NO_GITHUB (truncating rewrite)", b, err)
	}
}

// stateFileTestTimeout is how long a state-file call may take before a test
// calls it stuck in open(2).
const stateFileTestTimeout = 5 * time.Second

// asOtherUID makes the files this test process owns look like another uid's
// for the duration of the test.
func asOtherUID(t *testing.T) {
	t.Helper()
	orig := agentStateFileOwner
	agentStateFileOwner = func() int { return os.Getuid() + 1 }
	t.Cleanup(func() { agentStateFileOwner = orig })
}

// mkStateFIFO creates a FIFO at dir/name, or skips where FIFOs are unavailable.
func mkStateFIFO(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Skipf("FIFOs unavailable: %v", err)
	}
	return path
}

// within fails the test when fn has not returned after stateFileTestTimeout.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(stateFileTestTimeout):
		t.Fatalf("%s did not return within %v: it waits on the FIFO in open(2)", what, stateFileTestTimeout)
	}
}

// TestReadAgentStateFileReturnsOwnFile is the positive control for the reader
// the proxy takes an agent's mode and capabilities from.
func TestReadAgentStateFileReturnsOwnFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".hive-mode-own")
	if err := writeAgentStateFile(path, []byte("ISSUES_AND_PRS")); err != nil {
		t.Fatalf("writeAgentStateFile: %v", err)
	}
	got, err := ReadAgentStateFile(path)
	if err != nil {
		t.Fatalf("ReadAgentStateFile: %v", err)
	}
	if string(got) != "ISSUES_AND_PRS" {
		t.Fatalf("content = %q, want ISSUES_AND_PRS", got)
	}
}

// TestReadAgentStateFileRefusesAnotherUIDsFile: a file owned by another uid is
// not read.
func TestReadAgentStateFileRefusesAnotherUIDsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".hive-mode-other")
	if err := os.WriteFile(path, []byte("ISSUES_PRS_MERGE"), 0o644); err != nil {
		t.Fatalf("plant: %v", err)
	}
	asOtherUID(t)

	got, err := ReadAgentStateFile(path)
	if !errors.Is(err, ErrAgentStateFileNotOurs) {
		t.Fatalf("err = %v, want ErrAgentStateFileNotOurs", err)
	}
	if len(got) != 0 {
		t.Fatalf("content = %q, want none from a file the hive does not own", got)
	}
}

// TestReadAgentStateFileRefusesSymlink: a symlink is not followed.
func TestReadAgentStateFileRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "planted")
	if err := os.WriteFile(target, []byte("ISSUES_PRS_MERGE"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	link := filepath.Join(dir, ".hive-mode-other")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, err := ReadAgentStateFile(link); err == nil {
		t.Fatalf("read through a planted symlink succeeded with %q", got)
	}
}

// TestReadAgentStateFileDoesNotWaitOnFIFO: a FIFO is refused without blocking.
func TestReadAgentStateFileDoesNotWaitOnFIFO(t *testing.T) {
	path := mkStateFIFO(t, t.TempDir(), ".hive-mode-other")
	within(t, "ReadAgentStateFile", func() {
		if _, err := ReadAgentStateFile(path); !errors.Is(err, ErrAgentStateFileNotOurs) {
			t.Errorf("err = %v, want ErrAgentStateFileNotOurs", err)
		}
	})
}

// TestWriteAgentStateFileRefusesAnotherUIDsFile: the write must fail with the
// named error, and must not empty the file first.
func TestWriteAgentStateFileRefusesAnotherUIDsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".hive-mode-other")
	if err := os.WriteFile(path, []byte("PLANTED"), 0o666); err != nil {
		t.Fatalf("plant: %v", err)
	}
	asOtherUID(t)

	err := writeAgentStateFile(path, []byte("ADVISORY"))
	if !errors.Is(err, ErrAgentStateFileNotOurs) {
		t.Fatalf("err = %v, want ErrAgentStateFileNotOurs", err)
	}
	b, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read: %v", readErr)
	}
	if string(b) != "PLANTED" {
		t.Fatalf("content = %q, want PLANTED: the file was changed before the owner check", b)
	}
}

// TestWriteAgentStateFileDoesNotWaitOnFIFO: the write does not block on a FIFO.
func TestWriteAgentStateFileDoesNotWaitOnFIFO(t *testing.T) {
	path := mkStateFIFO(t, t.TempDir(), ".hive-mode-other")
	within(t, "writeAgentStateFile", func() {
		if err := writeAgentStateFile(path, []byte("ADVISORY")); err == nil {
			t.Error("write to a FIFO succeeded")
		}
	})
}

// TestWriteAgentStateFileRefusesFIFOWithReader: with a reader on the FIFO the
// open succeeds, so the type check is what stops the write.
func TestWriteAgentStateFileRefusesFIFOWithReader(t *testing.T) {
	path := mkStateFIFO(t, t.TempDir(), ".hive-mode-other")
	reader, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer func() { _ = reader.Close() }()
	within(t, "writeAgentStateFile", func() {
		if err := writeAgentStateFile(path, []byte("ADVISORY")); !errors.Is(err, ErrAgentStateFileNotOurs) {
			t.Errorf("err = %v, want ErrAgentStateFileNotOurs", err)
		}
	})
}

// TestGooseMinimalTextArg: goose reads the prompt file only after a successful
// write.
func TestGooseMinimalTextArg(t *testing.T) {
	const promptFile = "/tmp/.hive-bootstrap-other.txt"

	if got, want := gooseMinimalTextArg(promptFile, nil, quietLogger(), "other"), " --text \"$(cat "+promptFile+")\""; got != want {
		t.Errorf("after a good write: %q, want %q", got, want)
	}

	got := gooseMinimalTextArg(promptFile, ErrAgentStateFileNotOurs, quietLogger(), "other")
	if strings.Contains(got, promptFile) || strings.Contains(got, "$(") {
		t.Errorf("after a failed write the launch still reads the file: %q", got)
	}
	if want := " --text '" + gooseMinimalBootstrapPrompt + "'"; got != want {
		t.Errorf("after a failed write: %q, want %q", got, want)
	}
}
