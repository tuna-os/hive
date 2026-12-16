package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

func writeAgentStateFile(path string, data []byte) error {
	// Open without blocking and without O_TRUNC; the file is emptied only
	// after the descriptor passes checkAgentStateFile.
	f, err := os.OpenFile(path,
		os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK,
		agentStateFileMode)
	if err != nil {
		return err
	}
	if err := checkAgentStateFile(f); err != nil {
		_ = f.Close() // nothing was written; the check error is what's returned
		return err
	}
	if err := f.Truncate(0); err != nil {
		_ = f.Close() // best-effort cleanup; the truncate error is what's returned
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close() // best-effort cleanup; the write error is what's returned
		return err
	}
	// O_CREATE honours the mode only when the file did not already exist (and
	// umask-filters it even then), so an existing file from a previous release
	// — 0600 from the #3172 build, or umask-narrowed 0600 (#3882) — keeps its
	// old, agent-unreadable mode without this; the explicit chmod repairs it on
	// the next mode change or kick. Chmod through the still-open descriptor:
	// O_NOFOLLOW only proved the
	// path was not a symlink at OPEN time, so a path-based os.Chmod after Close
	// left a window in shared /tmp where the pathname could be swapped for a
	// symlink and the mode change applied to the link target (TOCTOU, #3175).
	// f.Chmod acts on the inode we opened, closing that window.
	if err := f.Chmod(agentStateFileMode); err != nil {
		_ = f.Close() // best-effort cleanup; the chmod error is what's returned
		return err
	}
	return f.Close()
}

// ErrAgentStateFileNotOurs reports a per-agent state path that holds something
// other than a regular file owned by the hive uid.
var ErrAgentStateFileNotOurs = errors.New("agent state file is not a regular file owned by the hive uid")

// agentStateFileOwner is the uid whose state files are trusted. A var as a
// TEST SEAM, so a test can make its own file look like another uid's.
var agentStateFileOwner = os.Getuid

// maxAgentStateFileBytes bounds ReadAgentStateFile. A mode or a capability
// set is a few bytes.
const maxAgentStateFileBytes = 4 << 10

// checkAgentStateFile reports whether the open descriptor is a regular file
// owned by the hive uid. The check is on the descriptor, so the pathname
// cannot be swapped between the check and the use.
func checkAgentStateFile(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok || int(st.Uid) != agentStateFileOwner() {
		return fmt.Errorf("%s: %w", f.Name(), ErrAgentStateFileNotOurs)
	}
	return nil
}

// ReadAgentStateFile reads the per-agent mode or capability file at path for
// the enforcement path. It returns ErrAgentStateFileNotOurs, and no content,
// for anything but a regular file owned by the hive uid.
func ReadAgentStateFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only fd; nothing to lose on close error
	if err := checkAgentStateFile(f); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, maxAgentStateFileBytes))
}
