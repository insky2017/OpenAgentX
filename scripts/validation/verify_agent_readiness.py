#!/usr/bin/env python3
"""Rolling release gate: compare CLI status and the local console for every online Worker."""
import argparse
import http.client
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
from urllib.parse import urlencode


def cli_agents(binary, env):
    run = subprocess.run([binary, "agent", "status", "--json"], env=env,
                         capture_output=True, text=True, timeout=60)
    if run.returncode:
        raise ValueError(f"agent status 退出码 {run.returncode}")
    # The CLI emits one JSON document per Agent. Its task bodies stay in memory.
    decoder = json.JSONDecoder()
    rest = run.stdout.lstrip()
    agents = {}
    while rest:
        item, end = decoder.raw_decode(rest)
        agent = item["agent_id"]
        if agent in agents:
            raise ValueError(f"agent status 重复返回 {agent}")
        agents[agent] = item["readiness"]
        rest = rest[end:].lstrip()
    return agents


def attach(path, agent):
    conn = http.client.HTTPConnection("localhost", timeout=10)
    try:
        conn.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        conn.sock.settimeout(10)
        conn.sock.connect(path)
        conn.request("GET", "/api/console/v1/attach?" + urlencode({"agent_id": agent}))
        response = conn.getresponse()
        if response.status != 200:
            raise ValueError(f"{agent} attach HTTP {response.status}")
        obj = json.load(response)
        if obj["agent_id"] != agent:
            raise ValueError(f"{agent} attach 身份不匹配")
        return obj
    finally:
        conn.close()


def can_start(readiness):
    return (readiness.get("ready") is True and readiness.get("can_start_now") is True
            and readiness.get("reason") == "可开始工作")


def main():
    parser = argparse.ArgumentParser(description="核验每个在线 Agent 均可开始工作，并检查预期在线名单")
    parser.add_argument("expected", nargs="+", metavar="AGENT", help="本次切换前约定在线的 Agent ID")
    parser.add_argument("--binary", default="openagentx")
    profile = Path(os.environ.get("OPENAGENTX_HOME", Path.home() / ".openagentx"))
    parser.add_argument("--socket", default=os.environ.get("OPENAGENTX_SOCKET_PATH",
                                                           str(profile / "run/openagentx.sock")))
    args = parser.parse_args()
    statuses = cli_agents(args.binary, dict(os.environ, OPENAGENTX_SOCKET_PATH=args.socket))
    expected = set(args.expected)
    passed = True
    for agent in sorted(statuses.keys() | expected):
        if agent not in statuses:
            print(f"{agent}\t未登记", file=sys.stderr)
            passed = False
            continue
        view = attach(args.socket, agent)
        state = view["worker_status"]
        if state == "offline" and agent not in expected and not statuses[agent].get("ready"):
            print(f"{agent}\toffline")
            continue
        ok = (state == "online" and view.get("worker_instance_id") and view["generation"] > 0
              and can_start(statuses[agent]) and can_start(view["readiness"])
              and "healthy" in view.get("backend_health", {}).values())
        print(f"{agent}\t{state}\tG{view['generation']}\t" + ("可开始工作" if ok else "未通过"))
        if not ok:
            passed = False
    return 0 if passed else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (KeyError, TypeError, ValueError, OSError, subprocess.TimeoutExpired,
            http.client.HTTPException) as exc:
        sys.exit(f"就绪门禁失败：{exc}")
