#!/usr/bin/env python3
"""Measure per-process memory and CPU of N concurrent copies of a command.

Stdlib only, Linux only (reads /proc). Needs no provider credentials: run it
against `--version`, or against a real prompt when you have credentials.

    measure.py -n 10 --timeout 120 -- pi --version
"""
import argparse
import json
import os
import subprocess
import sys
import time

CLK = os.sysconf("SC_CLK_TCK")


def children_map():
    kids = {}
    for e in os.listdir("/proc"):
        if not e.isdigit():
            continue
        try:
            with open(f"/proc/{e}/stat") as f:
                s = f.read()
            ppid = int(s[s.rindex(")") + 2:].split()[1])
        except (OSError, ValueError, IndexError):
            continue
        kids.setdefault(ppid, []).append(int(e))
    return kids


def tree(pid, kids):
    out, stack = [], [pid]
    while stack:
        p = stack.pop()
        out.append(p)
        stack.extend(kids.get(p, []))
    return out


def read_proc(pid):
    """Return (rss_kib, pss_kib or None, cpu_ticks) or None if gone."""
    try:
        rss = None
        with open(f"/proc/{pid}/status") as f:
            for line in f:
                if line.startswith("VmRSS:"):
                    rss = int(line.split()[1])
                    break
        if rss is None:
            return None
        with open(f"/proc/{pid}/stat") as f:
            s = f.read()
        fields = s[s.rindex(")") + 2:].split()
        ticks = int(fields[11]) + int(fields[12])  # utime + stime
        pss = None
        try:
            with open(f"/proc/{pid}/smaps_rollup") as f:
                for line in f:
                    if line.startswith("Pss:"):
                        pss = int(line.split()[1])
                        break
        except OSError:
            pass
        return rss, pss, ticks
    except (OSError, ValueError, IndexError):
        return None


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("-n", type=int, default=1, help="concurrent copies (default 1)")
    ap.add_argument("--timeout", type=float, default=60.0, help="seconds before remaining copies are killed")
    ap.add_argument("--interval", type=float, default=0.5, help="sampling interval in seconds")
    ap.add_argument("cmd", nargs=argparse.REMAINDER, help="-- command [args...]")
    a = ap.parse_args()
    cmd = a.cmd[1:] if a.cmd[:1] == ["--"] else a.cmd
    if not cmd or a.n < 1:
        ap.error("need a command after -- and n >= 1")

    t0 = time.monotonic()
    runs = []
    for _ in range(a.n):
        p = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                             stderr=subprocess.DEVNULL, start_new_session=True)
        runs.append({"p": p, "start": time.monotonic(), "wall": None, "rss": 0, "pss": 0,
                     "has_pss": False, "ticks": {}, "procs": 0, "ret": None})

    sum_rss_peak = sum_pss_peak = 0
    timed_out = False
    while True:
        kids = children_map()
        tot_rss = tot_pss = 0
        alive = 0
        for r in runs:
            if r["wall"] is None and r["p"].poll() is not None:
                r["wall"] = time.monotonic() - r["start"]
                r["ret"] = r["p"].returncode
            if r["wall"] is None:
                alive += 1
                rss = pss = 0
                pids = tree(r["p"].pid, kids)
                r["procs"] = max(r["procs"], len(pids))
                for pid in pids:
                    v = read_proc(pid)
                    if not v:
                        continue
                    rss += v[0]
                    if v[1] is not None:
                        pss += v[1]
                        r["has_pss"] = True
                    r["ticks"][pid] = max(r["ticks"].get(pid, 0), v[2])
                r["rss"] = max(r["rss"], rss)
                r["pss"] = max(r["pss"], pss)
                tot_rss += rss
                tot_pss += pss
        sum_rss_peak = max(sum_rss_peak, tot_rss)
        sum_pss_peak = max(sum_pss_peak, tot_pss)
        if alive == 0:
            break
        if time.monotonic() - t0 > a.timeout:
            timed_out = True
            for r in runs:
                if r["wall"] is None:
                    try:
                        os.killpg(r["p"].pid, 9)
                    except OSError:
                        pass
                    r["p"].wait()
                    r["wall"] = time.monotonic() - r["start"]
                    r["ret"] = r["p"].returncode
            break
        time.sleep(a.interval)

    per = []
    for i, r in enumerate(runs):
        per.append({
            "index": i,
            "exit_code": r["ret"],
            "wall_s": round(r["wall"], 3),
            "peak_rss_mib": round(r["rss"] / 1024, 1),
            "peak_pss_mib": round(r["pss"] / 1024, 1) if r["has_pss"] else None,
            "cpu_s": round(sum(r["ticks"].values()) / CLK, 3),
            "max_processes": r["procs"],
        })
    pss_vals = [p["peak_pss_mib"] for p in per if p["peak_pss_mib"] is not None]
    out = {
        "command": cmd,
        "n": a.n,
        "timed_out": timed_out,
        "total_wall_s": round(time.monotonic() - t0, 3),
        "per_process": per,
        "totals": {
            "sum_of_peak_rss_mib": round(sum(p["peak_rss_mib"] for p in per), 1),
            "max_concurrent_rss_mib": round(sum_rss_peak / 1024, 1),
            "sum_of_peak_pss_mib": round(sum(pss_vals), 1) if pss_vals else None,
            "max_concurrent_pss_mib": round(sum_pss_peak / 1024, 1) if pss_vals else None,
            "sum_cpu_s": round(sum(p["cpu_s"] for p in per), 3),
            "mean_peak_rss_mib": round(sum(p["peak_rss_mib"] for p in per) / a.n, 1),
        },
        "notes": "Each per-process figure covers the command and its descendants. RSS double-counts shared pages; "
                 "PSS (from smaps_rollup, when readable) splits them. Children that exit between samples are "
                 "missed, so CPU of short-lived children is a lower bound.",
    }
    json.dump(out, sys.stdout, indent=2)
    print()


if __name__ == "__main__":
    main()
