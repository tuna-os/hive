# harness-footprint

`measure.py` runs N concurrent copies of a command and reports per-process peak
RSS/PSS, CPU seconds and wall time, plus N-level totals, as JSON. Stdlib-only
Python 3, Linux only, no provider credentials needed. Background and the
recommendation: [src/docs/agent-harness-footprint.md](../../src/docs/agent-harness-footprint.md)
(issue #379).

```sh
# floor (no credentials): startup cost only
python3 hack/harness-footprint/measure.py -n 1 -- pi --version

# N=1 / 10 / 50 against a real prompt (needs the harness's credentials)
python3 hack/harness-footprint/measure.py -n 1  --timeout 300 -- pi -p "say hi"
python3 hack/harness-footprint/measure.py -n 10 --timeout 300 -- pi -p "say hi"
python3 hack/harness-footprint/measure.py -n 50 --timeout 600 -- pi -p "say hi"

python3 hack/harness-footprint/measure.py -n 1  --timeout 300 -- codex exec "say hi"
python3 hack/harness-footprint/measure.py -n 10 --timeout 300 -- codex exec "say hi"
python3 hack/harness-footprint/measure.py -n 50 --timeout 600 -- codex exec "say hi"

python3 hack/harness-footprint/measure.py -n 1  --timeout 300 -- crush run "say hi"
python3 hack/harness-footprint/measure.py -n 10 --timeout 300 -- crush run "say hi"
python3 hack/harness-footprint/measure.py -n 50 --timeout 600 -- crush run "say hi"
```

Options: `-n` copies, `--timeout` seconds before survivors are killed,
`--interval` sampling period (default 0.5 s). Samples cover each command and
its descendants. Check the harness's flags for your installed version.
File the JSON output on the issue so numbers stay reproducible.
