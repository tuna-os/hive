# test/e2e

End-to-end tests that exercise the built `hive` binary.

- `smoke.sh` builds `src/cmd/hive` and checks `--version` / `version`.
  Run: `bash test/e2e/smoke.sh`

The live-hive inception suite lives in `src/test/` (`-tags integration`).
