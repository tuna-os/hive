# acp-probe

Pilot tooling for [tuna-os/hive#385](https://github.com/tuna-os/hive/issues/385):
is Antigravity's `agy acp` (Agent Client Protocol v1 over stdio) a good
structured Gemini lane? This directory holds only the probe; the measurements
come from a person running it on the karnataka host.

- `acp_probe.py` — stdlib-only ACP client. Runs `initialize` → `session/new`
  → `session/set_mode plan` → one read-only `session/prompt` → optional
  `session/list`, and writes a redacted JSON transcript (keys matching
  token/secret/key/auth/cookie/password are dropped; the environment is never
  logged). Permission requests are rejected (`reject_once`) unless
  `--allow-permissions`. It never passes `--dangerously-skip-permissions`.
- `mock_acp_agent.py` — mock server for tests (`--auth-required` simulates -32000).
- `test_acp_probe.py` — `python3 -I -m unittest discover tools/acp-probe`

Exit codes: 0 ok; 1 other failure; 2 `agy` not on PATH; 3 authentication required.

**No OAuth tokens are ever read or reused.** `agy` keeps its own credentials;
this client only speaks JSON-RPC to it. **No production lane switch happens
without James.** Keep `agy -p` / TUI as the fallback.

## Run on karnataka (isolated HOME, disposable repo)

```sh
agy --version          # >= 1.5.0, record exact
agy acp --help         # confirm --process-per-session and --sandbox
# if needed: agy acp --login
python3 tools/acp-probe/acp_probe.py --cwd <disposable-repo> --list-sessions --out result-acp-1.json
```

Quota A/B: note ccleft before and after, run the same prompt once via the probe
(default agent) and once via `agy -p "<same prompt>"`, note ccleft again. Test
`--agent <custom>` separately only if hive-lite needs it (one report of 4x burn).

## Results template

| Field | Value |
|---|---|
| agy version | |
| Model list (`session_options.model`) | |
| Gemini-only or third-party models too? | |
| stopReason | |
| RSS KiB after session/new, after prompt (1 and 10 sessions) | |
| Latency per phase vs `agy -p` vs TUI | |
| Quota delta (ccleft before/after): ACP | |
| Quota delta: `agy -p`, same prompt | |
| Permission behaviour in `--sandbox` (requests seen, answered) | |
| Verdict (adopt as hive-lite lane / pi model via pi-acp-provider / reject) | |
