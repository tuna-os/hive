#!/usr/bin/env python3
"""Probe an ACP (Agent Client Protocol v1) agent such as `agy acp`.

Pilot tool for tuna-os/hive#385. Stdlib only. Spawns the agent, runs
initialize -> session/new -> session/set_mode plan -> one read-only
session/prompt -> optional session/list, and writes a redacted JSON
transcript. It never reads or reuses OAuth tokens: the agent process owns
its own credentials, and this client's environment is never logged.

Exit codes: 0 ok, 1 other failure, 2 agent binary not found,
3 authentication required (JSON-RPC -32000).
"""
import argparse
import json
import os
import queue
import re
import shlex
import shutil
import subprocess
import sys
import threading
import time

DEFAULT_CMD = "agy acp --process-per-session --sandbox"
DEFAULT_PROMPT = "List the files in this directory; do not modify anything."
SECRET_KEY = re.compile(r"token|secret|key|auth|cookie|password", re.I)
AUTH_HINT = "Authentication required: run `agy acp --login` (or `agy` interactively) on this host, then retry."


class AuthRequired(Exception):
    pass


class ProbeError(Exception):
    pass


def redact(obj):
    """Drop any dict key that looks like a secret, recursively."""
    if isinstance(obj, dict):
        return {k: redact(v) for k, v in obj.items() if not SECRET_KEY.search(str(k))}
    if isinstance(obj, list):
        return [redact(v) for v in obj]
    return obj


def process_tree_rss_kib(root_pid):
    """Sum VmRSS (KiB) over root_pid and its descendants via /proc; best effort."""
    try:
        children = {}
        status = {}
        for name in os.listdir("/proc"):
            if not name.isdigit():
                continue
            try:
                with open(f"/proc/{name}/stat") as f:
                    stat = f.read()
                ppid = int(stat[stat.rindex(")") + 2:].split()[1])
                children.setdefault(ppid, []).append(int(name))
                with open(f"/proc/{name}/status") as f:
                    for line in f:
                        if line.startswith("VmRSS:"):
                            status[int(name)] = int(line.split()[1])
                            break
            except (OSError, ValueError, IndexError):
                continue
        total, stack, seen = 0, [root_pid], set()
        while stack:
            pid = stack.pop()
            if pid in seen:
                continue
            seen.add(pid)
            total += status.get(pid, 0)
            stack.extend(children.get(pid, []))
        return total
    except OSError:
        return None


class Client:
    def __init__(self, cmd, cwd, timeout, allow_permissions):
        self.timeout = timeout
        self.allow = allow_permissions
        self.next_id = 1
        self.log = []
        self.updates = []
        self.permissions = []
        self.q = queue.Queue()
        self.proc = subprocess.Popen(
            cmd, cwd=cwd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL, text=True, bufsize=1,
        )
        threading.Thread(target=self._read, daemon=True).start()

    def _read(self):
        for line in self.proc.stdout:
            line = line.strip()
            if line:
                try:
                    self.q.put(json.loads(line))
                except ValueError:
                    pass
        self.q.put(None)

    def _send(self, msg):
        self.log.append({"dir": "out", "msg": msg})
        try:
            self.proc.stdin.write(json.dumps(msg) + "\n")
            self.proc.stdin.flush()
        except (BrokenPipeError, OSError) as e:
            raise ProbeError(f"agent closed its stdin: {e}")

    def _handle_incoming(self, msg):
        method = msg.get("method")
        if method == "session/update":
            upd = (msg.get("params") or {}).get("update") or {}
            text = (upd.get("content") or {}).get("text") if isinstance(upd.get("content"), dict) else None
            self.updates.append({"kind": upd.get("sessionUpdate"), "text": text})
        elif method == "session/request_permission":
            want = "allow_once" if self.allow else "reject_once"
            opts = (msg.get("params") or {}).get("options") or []
            pick = next((o for o in opts if o.get("kind") == want), None)
            outcome = ({"outcome": "selected", "optionId": pick.get("optionId")}
                       if pick else {"outcome": "cancelled"})
            self.permissions.append({"requested": msg.get("params"), "answered": want if pick else "cancelled"})
            self._send({"jsonrpc": "2.0", "id": msg["id"], "result": {"outcome": outcome}})
        elif "id" in msg:
            self._send({"jsonrpc": "2.0", "id": msg["id"],
                        "error": {"code": -32601, "message": "method not supported by probe"}})

    def request(self, method, params):
        rid = self.next_id
        self.next_id += 1
        self._send({"jsonrpc": "2.0", "id": rid, "method": method, "params": params})
        deadline = time.monotonic() + self.timeout
        while True:
            left = deadline - time.monotonic()
            if left <= 0:
                raise ProbeError(f"timeout after {self.timeout}s waiting for {method}")
            try:
                msg = self.q.get(timeout=left)
            except queue.Empty:
                raise ProbeError(f"timeout after {self.timeout}s waiting for {method}")
            if msg is None:
                raise ProbeError(f"agent exited while waiting for {method}")
            self.log.append({"dir": "in", "msg": msg})
            if msg.get("id") == rid and "method" not in msg:
                err = msg.get("error")
                if err:
                    if err.get("code") == -32000 and "authentication required" in str(err.get("message", "")).lower():
                        raise AuthRequired(err.get("message"))
                    raise ProbeError(f"{method} failed: {err}")
                return msg.get("result") or {}
            self._handle_incoming(msg)

    def close(self):
        try:
            self.proc.stdin.close()
        except OSError:
            pass
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.kill()


def extract_options(result):
    """Pull model / thought_level / mode config options from a session/new result."""
    found = {}
    for opt in (result.get("configOptions") or []):
        if not isinstance(opt, dict):
            continue
        name = opt.get("category") or opt.get("id")
        if name in ("model", "thought_level", "mode"):
            found[name] = {"current": opt.get("currentValue"), "options": opt.get("options")}
    if "models" in result and "model" not in found:
        found["model"] = result["models"]
    if "modes" in result and "mode" not in found:
        found["mode"] = result["modes"]
    return found


def run(args):
    cmd = shlex.split(args.agy_cmd)
    if not cmd or shutil.which(cmd[0]) is None:
        print(f"error: {cmd[0] if cmd else 'agent command'} not found on PATH; install Antigravity CLI >= 1.5.0 or pass --agy-cmd", file=sys.stderr)
        return 2, None
    cwd = os.path.abspath(args.cwd)
    report = {"command": cmd, "cwd": cwd, "phases": {}, "ok": False}
    client = Client(cmd, cwd, args.timeout, args.allow_permissions)
    code = 1
    try:
        def phase(name, method, params):
            t0 = time.monotonic()
            res = client.request(method, params)
            report["phases"][name] = {"ok": True, "seconds": round(time.monotonic() - t0, 3)}
            return res

        report["initialize"] = phase("initialize", "initialize", {
            "protocolVersion": 1, "clientCapabilities": {},
            "clientInfo": {"name": "hive-acp-probe", "version": "0.1"}})
        new = phase("session/new", "session/new", {"cwd": cwd, "mcpServers": []})
        sid = new.get("sessionId")
        if not sid:
            raise ProbeError("session/new returned no sessionId")
        report["session_options"] = extract_options(new)
        report["rss_kib_after_session"] = process_tree_rss_kib(client.proc.pid)
        phase("session/set_mode", "session/set_mode", {"sessionId": sid, "modeId": "plan"})
        prompt = phase("session/prompt", "session/prompt", {
            "sessionId": sid, "prompt": [{"type": "text", "text": args.prompt}]})
        report["stopReason"] = prompt.get("stopReason")
        report["rss_kib_after_prompt"] = process_tree_rss_kib(client.proc.pid)
        if args.list_sessions:
            report["sessions"] = phase("session/list", "session/list", {}).get("sessions")
        report["ok"] = True
        code = 0
    except AuthRequired as e:
        report["error"] = str(e)
        print(AUTH_HINT, file=sys.stderr)
        code = 3
    except ProbeError as e:
        report["error"] = str(e)
        print(f"error: {e}", file=sys.stderr)
    finally:
        report["updates"] = client.updates
        report["permissions"] = client.permissions
        report["messages"] = client.log
        client.close()
    return code, report


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    p.add_argument("--cwd", default=".", help="project directory (use a disposable repo)")
    p.add_argument("--out", default="acp-probe-result.json")
    p.add_argument("--prompt", default=DEFAULT_PROMPT)
    p.add_argument("--timeout", type=float, default=120.0, help="per-request timeout, seconds")
    p.add_argument("--list-sessions", action="store_true")
    p.add_argument("--allow-permissions", action="store_true", help="answer permission requests allow_once (default reject_once)")
    p.add_argument("--agy-cmd", default=DEFAULT_CMD, help="agent command line (tests point this at the mock)")
    args = p.parse_args(argv)
    code, report = run(args)
    if report is not None:
        with open(args.out, "w") as f:
            json.dump(redact(report), f, indent=2)
        print(f"transcript: {args.out} (exit {code})")
    return code


if __name__ == "__main__":
    sys.exit(main())
