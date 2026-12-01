#!/usr/bin/env python3
"""Real isolated Codex native opens with local peer identity and no CLI token.

Uses the existing Codex setup helpers. Copies only the explicitly selected
Codex auth file into a private CODEX_HOME; never opens production OAX endpoints.
One read-only initialization Run is expected. Keeps private evidence and stops
only the processes created by this run. Service-manager behavior is not covered.
"""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import sqlite3
import sys
import subprocess
import time

import pexpect
sys.dont_write_bytecode = True
from codex_local_setup import Setup


def main(args):
    os.umask(0o077)
    setup = Setup(args)
    report = {"passed": False, "binary_sha256": hashlib.sha256(args.binary.read_bytes()).hexdigest(),
              "harness_sha256": hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
              "boundary": "real Codex, native PTY, daemon and Worker; one isolated query Run; no installed service manager"}
    owned = []
    native = None
    try:
        codex_home = setup.root / "codex-home"
        codex_home.mkdir(mode=0o700)
        shutil.copyfile(args.codex_auth, codex_home / "auth.json")
        (codex_home / "auth.json").chmod(0o600)
        (codex_home / "config.toml").write_text('model = "gpt-6-astra"\nmodel_reasoning_effort = "high"\napproval_policy = "never"\n')
        setup.env["CODEX_HOME"] = str(codex_home)
        setup.env.pop("TMUX", None)
        setup.env.pop("TMUX_PANE", None)
        workspace = setup.root / "workspace"
        workspace.mkdir()
        role = workspace / "ROLE.md"
        role.write_text("You are an isolated local authentication verification Agent. Only inspect the assigned workspace. Do not read credentials or unrelated files. Do not modify any file. Your role marker is OAX_LOCAL_PEER_NATIVE.\n")
        setup.cli("01-join", ["agent", "join", "--id", setup.aid, "--name", "Local auth native acceptance", "--workspace", str(workspace), "--role", str(role), "--model", "gpt-6-astra", "--prepare"])
        setup.cli("02-init", ["init"])
        config = setup.root / "profile/workers" / (setup.aid + ".yaml")
        identity = config.parent / "identities" / (setup.aid + ".yaml")
        setup.cli("03-apply", ["agent", "apply", "--file", str(identity)])
        owned.append(setup.start("daemon", [str(args.binary), "serve", "--http-addr", "127.0.0.1:" + str(setup.port), "--web-dir", str(args.web)]))
        setup.wait(lambda: setup.socket.exists())
        import shlex
        for line in config.with_suffix(".env").read_text().splitlines():
            if line.strip() and not line.startswith("#"):
                key, value = shlex.split(line)[0].split("=", 1)
                setup.env[key] = value
        owned.append(setup.start("worker", [str(args.binary), "worker", "run", "--config", str(config)]))

        def api(path):
            connection = http.client.HTTPConnection("unix", timeout=10)
            connection.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            connection.sock.settimeout(10)
            connection.sock.connect(str(setup.socket))
            try:
                connection.request("GET", path)
                response = connection.getresponse()
                body = response.read()
                if response.status != 200:
                    raise RuntimeError("read HTTP " + str(response.status))
                return json.loads(body)
            finally:
                connection.close()

        setup.wait(lambda: api("/api/console/v1/attach?agent_id=" + setup.aid).get("worker_status") == "online", 90)
        setup.cli("04-resume-no-credentials", ["agent", "resume", setup.aid, "--no-open", "--wait", "3m"])
        owner = api("/api/auth/v1/cli/session")
        if owner.get("auth_kind") != "local_peer":
            raise RuntimeError("local owner session missing")
        state_file = setup.root / "profile/workers/codex" / setup.aid / "state.json"
        threads = []
        for number in range(2):
            native = pexpect.spawn(str(args.binary), ["agent", "open", setup.aid, "--native"],
                                   env=setup.env, cwd=str(workspace), encoding="utf-8", codec_errors="replace",
                                   timeout=20, dimensions=(40, 140))
            transcript = []
            ready = False
            deadline = time.monotonic() + 240
            while time.monotonic() < deadline:
                event = native.expect([r"(?i)(OpenAI Codex|gpt-6-astra|/model)", "\x1b\\[6n", pexpect.EOF, pexpect.TIMEOUT])
                transcript.append(native.before)
                if event == 0:
                    transcript.append(native.after)
                    ready = True
                    break
                if event == 1:
                    native.send("\x1b[1;1R")
                elif event == 2:
                    break
            (setup.out / f"native-{number}.pty.txt").write_text("".join(transcript).replace(setup.password, "[REDACTED]"))
            if not ready:
                raise RuntimeError("native PTY did not render Codex")
            state = json.loads(state_file.read_text())
            threads.append(state["thread_id"])
            native.sendcontrol("c")
            time.sleep(.3)
            native.sendcontrol("c")
            try:
                native.expect(pexpect.EOF, timeout=10)
            except pexpect.TIMEOUT:
                native.terminate(force=True)
                raise RuntimeError("native PTY did not exit after Ctrl-C")
            native.close()
            report[f"native_{number}_exit"] = native.exitstatus
            if native.exitstatus != 0:
                raise RuntimeError("native PTY returned nonzero")
            native = None
        with sqlite3.connect("file:" + str(setup.root / "profile/data/openagentx.db") + "?mode=ro", uri=True) as database:
            tasks = database.execute("SELECT task_id,status,sender_principal_id FROM tasks").fetchall()
            runs = database.execute("SELECT run_id,status FROM run_attempts").fetchall()
            tokens = database.execute("SELECT COUNT(*) FROM cli_tokens").fetchone()[0]
        artifacts = list((setup.root / "profile").rglob("credentials.json*"))
        report.update(threads=threads, tasks=tasks, runs=runs, cli_token_count=tokens,
                      credential_artifact_count=len(artifacts), owner_principal=owner["principal"]["principal_id"])
        if len(set(threads)) != 1 or not threads[0] or len(tasks) != 1 or len(runs) != 1:
            raise RuntimeError("native reopen changed thread or repeated model initialization")
        if tasks[0][1] != "succeeded" or runs[0][1] != "succeeded" or tasks[0][2] != report["owner_principal"] or tokens or artifacts:
            raise RuntimeError("native initialization identity/result/credential check failed")
        setup.cli("05-pause", ["agent", "pause", setup.aid])
        report["passed"] = True
    except Exception as error:
        report["error_type"] = type(error).__name__
        report["error"] = str(error).replace(setup.password, "[REDACTED]")[:300]
    finally:
        if native is not None and native.isalive():
            native.terminate(force=True)
        for process in reversed(owned):
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGTERM)
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    os.killpg(process.pid, signal.SIGKILL)
                    process.wait()
            report.setdefault("owned_exit_codes", []).append(process.returncode)
        (setup.root / "codex-home/auth.json").unlink(missing_ok=True)
        report["passed"] = report["passed"] and all(code == 0 for code in report.get("owned_exit_codes", []))
        destination = setup.out / "native-auth-report.json"
        destination.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
        print(json.dumps({"report": str(destination), "passed": report["passed"]}))
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("binary", "web", "profile", "evidence", "codex-auth"):
        parser.add_argument("--" + name, required=True, type=Path)
    args = parser.parse_args()
    raise SystemExit(main(args))
