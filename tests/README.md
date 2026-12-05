# Tests

Hive's tests live next to the code they cover. This directory is the
repository-level entry point so the suite is discoverable from the root.

| Suite | Location | Run |
|-------|----------|-----|
| Go unit tests | `src/**/*_test.go` | `cd src && go test ./...` |
| Go integration tests | `src/test/` (needs `-tags integration` and a live hive) | `cd src && go test -tags integration ./test/...` |
| Shell contract tests | `bin/test_*.sh` | `bash bin/test_<name>.sh` |

`tests/run.sh` runs the Go unit tests and every shell contract test that does
not need a container runtime or network:

```bash
bash tests/run.sh          # Go unit tests + offline shell contract tests
bash tests/run.sh go       # Go unit tests only
bash tests/run.sh bin      # shell contract tests only
```

CI runs the same suites from `.github/workflows/v2-tests.yml` and
`v2-ci.yml`; coverage floors are enforced there. See
[`docs/development.md`](../docs/development.md) for details.
