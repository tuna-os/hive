package main

import (
	"log/slog"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence/mutation"
	"github.com/hivecommons/hive/pkg/github"
)

const (
	prMutationLedgerPath  = "/data/mutation-claims.json"
	prMutationJournalPath = "/data/mutation-journal.json"
)

// newPRMutationConfig builds the shared fenced-mutation configuration wired
// into every GitHub App client used by hive-open-pr. Inert when the resolved
// convergence mode is "off"; preopens durable stores only once journaling is
// enabled so corrupt state surfaces immediately without touching disk in "off".
func newPRMutationConfig(cfg *config.Config, ledgerPath, journalPath string, logger *slog.Logger) *github.PRMutationConfig {
	holder := "hive"
	if cfg != nil && cfg.HiveID != "" {
		holder = "hive:" + cfg.HiveID
	}
	modeFn := func() string { return cfg.ConvergenceMode() }
	m := &github.PRMutationConfig{
		LedgerPath:  ledgerPath,
		JournalPath: journalPath,
		Mode:        modeFn,
		Holder:      holder,
	}
	if mode := modeFn(); mutation.JournalingEnabled(mode) {
		if err := m.Preopen(); err != nil && logger != nil {
			logger.Error("pr mutation stores unavailable at boot",
				"mode", mode, "error", err)
		}
	}
	return m
}
