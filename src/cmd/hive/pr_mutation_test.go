package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestNewPRMutationConfig(t *testing.T) {
	t.Setenv(config.ConvergenceModeEnvVar, "")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()

	// Off mode must stay inert and never fail or touch paths.
	offCfg := &config.Config{}
	mOff := newPRMutationConfig(offCfg, filepath.Join(dir, "missing", "claims.json"), filepath.Join(dir, "missing", "journal.json"), logger)
	if mOff.Holder != "hive" || mOff.Mode() != config.ConvergenceModeOff {
		t.Fatalf("unexpected off config: %+v", mOff)
	}

	// Enforce mode with HiveID preopens clean stores and sets holder.
	enforceCfg := &config.Config{
		HiveID:      "school-1",
		Convergence: config.ConvergenceConfig{Mode: config.ConvergenceModeEnforce},
	}
	mEnforce := newPRMutationConfig(enforceCfg, filepath.Join(dir, "claims.json"), filepath.Join(dir, "journal.json"), logger)
	if mEnforce.Holder != "hive:school-1" || mEnforce.Mode() != config.ConvergenceModeEnforce {
		t.Fatalf("unexpected enforce config: %+v", mEnforce)
	}
	if mEnforce.Ledger == nil || mEnforce.Journal == nil {
		t.Fatalf("expected Preopen to initialize Ledger and Journal in enforce mode")
	}

	// Corrupt store in shadow/enforce mode logs without panicking.
	corruptPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	mCorrupt := newPRMutationConfig(enforceCfg, corruptPath, filepath.Join(dir, "j2.json"), logger)
	if mCorrupt.Ledger != nil {
		t.Fatalf("expected corrupt ledger to stay nil")
	}
}

func TestMainWiresPRMutationIntoAllClients(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("reading main.go: %v", err)
	}
	src := string(raw)
	if !strings.Contains(src, "newPRMutationConfig(") {
		t.Fatal("main.go must construct prMutationCfg via newPRMutationConfig")
	}
	want := strings.Count(src, "github.NewClientFromAppWithBotLogin(")
	if got := strings.Count(src, ".SetPRMutation(prMutationCfg)"); got != want {
		t.Fatalf("expected SetPRMutation(prMutationCfg) on startup + all %d client rebuilds (total %d), got %d",
			want-1, want, got)
	}
}
