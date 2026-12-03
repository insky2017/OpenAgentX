#!/usr/bin/env python3
"""Real isolated Codex native opens with local peer identity and no CLI token.

Uses the existing Codex setup helpers. Copies only the explicitly selected
Codex auth file into a private CODEX_HOME; never opens production OAX endpoints.
One read-only initialization Run is expected. Keeps private evidence and stops
only the processes created by this run. Service-manager behavior is not covered.
"""
import argparse
import fcntl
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
import uuid
import yaml

import pexpect
sys.dont_write_bytecode = True
from codex_local_setup import Setup


def main(args):
    os.umask(0o077)
    if not args.reuse:
        setup = Setup(args)
    else:
        # Resume only a previously owned, stopped fixture; never re-dispatch.
        setup = Setup.__new__(Setup)
        setup.a, setup.root, setup.out = args, args.profile.resolve(), args.evidence.resolve()
        setup.out.mkdir(mode=0o700, parents=True, exist_ok=False)
        setup.password = (setup.root / "password").read_text()
        setup.aid = "codex-local-e2e"
        config = yaml.safe_load((setup.root / "profile/workers" / (setup.aid + ".yaml")).read_text())
        setup.socket = Path(config["unix_socket"])
        setup.env = {k:v for k,v in os.environ.items() if "proxy" not in k.lower() and not k.startswith(("AGY_", "OPENAGENTX_"))}
        setup.env.update(OPENAGENTX_HOME=str(setup.root / "profile"), OPENAGENTX_SOCKET_PATH=str(setup.socket), TERM="xterm-256color")
        setup.procs = []
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            setup.port = listener.getsockname()[1]

    report = {"passed": False, "binary_sha256": hashlib.sha256(args.binary.read_bytes()).hexdigest(),
              "harness_sha256": hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
              "boundary": "real Codex, native PTY, daemon and Worker; one isolated query Run; no installed service manager"}
    owned = []
    native = None
    try:
        codex_home = setup.root / "codex-home"
        codex_home.mkdir(mode=0o700, exist_ok=args.reuse)
        shutil.copyfile(args.codex_auth, codex_home / "auth.json")
        (codex_home / "auth.json").chmod(0o600)
        (codex_home / "config.toml").write_text('model = "gpt-6-astra"\nmodel_reasoning_effort = "high"\napproval_policy = "never"\n')
        setup.env["CODEX_HOME"] = str(codex_home)
        setup.env.pop("TMUX", None)
        setup.env.pop("TMUX_PANE", None)
        workspace = setup.root / "workspace"
        workspace.mkdir(exist_ok=args.reuse)
        role = workspace / "ROLE.md"
        role.write_text("You are an isolated local authentication verification Agent. Only inspect the assigned workspace. Do not read credentials or unrelated files. Do not modify any file. Your role marker is OAX_LOCAL_PEER_NATIVE.\n")
        config = setup.root / "profile/workers" / (setup.aid + ".yaml")
        identity = config.parent / "identities" / (setup.aid + ".yaml")
        if not args.reuse:
            setup.cli("01-join", ["agent", "join", "--id", setup.aid, "--name", "Local auth native acceptance", "--workspace", str(workspace), "--role", str(role), "--model", "gpt-6-astra", "--prepare"])
            setup.cli("02-init", ["init"])
            setup.cli("03-apply", ["agent", "apply", "--file", str(identity)])
        if args.reuse:
            # Keep the previous run's private logs before Setup.start truncates them.
            prior = setup.root / ("prior-process-logs-" + str(time.time_ns()))
            prior.mkdir(mode=0o700)
            for label in ("daemon", "worker"):
                for stream in ("stdout", "stderr"):
                    source = setup.root / (label + "." + stream)
                    if source.is_file():
                        shutil.copyfile(source, prior / source.name)
        owned.append(setup.start("daemon", [str(args.binary), "serve", "--http-addr", "127.0.0.1:" + str(setup.port), "--web-dir", str(args.web)]))
        setup.wait(lambda: setup.socket.exists())
        import shlex
        for line in config.with_suffix(".env").read_text().splitlines():
            if line.strip() and not line.startswith("#"):
                key, value = shlex.split(line)[0].split("=", 1)
                setup.env[key] = value
        owned.append(setup.start("worker", [str(args.binary), "worker", "run", "--config", str(config)]))

        def api(path, body=None):
            connection = http.client.HTTPConnection("unix", timeout=10)
            connection.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            connection.sock.settimeout(10)
            connection.sock.connect(str(setup.socket))
            try:
                headers = {}
                if body is not None:
                    body = dict(body)
                    key = body.setdefault("meta", {}).setdefault("idempotency_key", str(uuid.uuid4()))
                    headers = {"Content-Type": "application/json", "Idempotency-Key": key,
                               "X-OpenAgentX-Installation": owner["installation_id"]}
                connection.request("GET" if body is None else "POST", path,
                                   body=None if body is None else json.dumps(body), headers=headers)
                response = connection.getresponse()
                body = response.read()
                if response.status not in (200, 201, 202):
                    raise RuntimeError("HTTP " + str(response.status) + " " + path)
                return json.loads(body)
            finally:
                connection.close()

        setup.wait(lambda: api("/api/console/v1/attach?agent_id=" + setup.aid).get("worker_status") == "online", 90)
        setup.cli("04-resume-no-credentials", ["agent", "resume", setup.aid, "--no-open", "--wait", "3m"])
        owner = api("/api/auth/v1/cli/session")
        if owner.get("auth_kind") != "local_peer":
            raise RuntimeError("local owner session missing")
        state_file = setup.root / "profile/workers/codex" / setup.aid / "state.json"
        # Native open never creates tasks. Establish exactly one formal query first.
        if args.reuse:
            with sqlite3.connect("file:" + str(setup.root / "profile/data/openagentx.db") + "?mode=ro", uri=True) as database:
                previous = database.execute("SELECT task_id FROM tasks").fetchall()
            if len(previous) != 1:
                raise RuntimeError("reuse requires exactly one existing fixture Task")
            task = previous[0][0]
            report["initialization_reused"] = True
        else:
            task = api("/api/control/v1/tasks", {"target_agent_id": setup.aid,
                       "organization_id": "default", "dispatch_mode": "direct", "intent": "query",
                       "content": "Do not call tools. Reply exactly OAX_LOCAL_PEER_NATIVE."})["task_id"]
        def settled():
            detail = api("/api/console/v1/agents/" + setup.aid + "/tasks/" + task)
            return detail if detail["task"]["status"] in {"succeeded", "failed", "uncertain", "canceled"} else None
        initial = setup.wait(settled, 240)
        if initial["task"]["status"] != "succeeded" or "OAX_LOCAL_PEER_NATIVE" not in initial["task"].get("result", ""):
            raise RuntimeError("formal initialization did not return its proof marker")
        (setup.out / "initialization.json").write_text(json.dumps(initial, indent=2) + "\n")
        report["codex_version"] = subprocess.check_output(["codex", "--version"], text=True).strip()
        report["codex_sha256"] = hashlib.sha256(Path(shutil.which("codex")).read_bytes()).hexdigest()
        threads = []
        report["native_processes"] = []
        for number in range(2):
            native = pexpect.spawn(str(args.binary), ["agent", "open", setup.aid, "--native"],
                                   env=setup.env, cwd=str(workspace), encoding="utf-8", codec_errors="replace",
                                   timeout=20, dimensions=(40, 140))
            transcript = []
            ready = False
            deadline = time.monotonic() + 240
            while time.monotonic() < deadline:
                event = native.expect([r"OpenAI Codex[\s\S]*OAX_LOCAL_PEER_NATIVE", "\x1b\\[6n", pexpect.EOF, pexpect.TIMEOUT])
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
            session = api("/api/console/v1/agents/" + setup.aid + "/session?backend_id=codex")
            if session["thread_id"] != state["thread_id"]:
                raise RuntimeError("authoritative session differs from runtime thread")
            endpoint = state["endpoint"]
            # Independently prove the kernel peer and actual official child argv.
            with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as peer:
                peer.connect(endpoint.removeprefix("unix://"))
                import struct
                peer_pid, peer_uid, _ = struct.unpack("3i", peer.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
            if peer_pid != state["pid"] or peer_uid != os.getuid():
                raise RuntimeError("native endpoint does not belong to the recorded official server")
            pending, seen, official = [native.pid], set(), []
            while pending:
                pid = pending.pop()
                if pid in seen:
                    continue
                seen.add(pid)
                proc = Path("/proc") / str(pid)
                try:
                    argv = proc.joinpath("cmdline").read_bytes().split(b"\0")
                    client_argv = [arg.decode() for arg in argv if arg]
                    if "resume" in client_argv and "--remote" in client_argv:
                        if client_argv[client_argv.index("--remote") + 1] != endpoint or state["thread_id"] not in client_argv:
                            raise RuntimeError("official client used the wrong endpoint or thread")
                        official.append({"pid": pid, "argv": client_argv, "exe_sha256": hashlib.sha256(proc.joinpath("exe").read_bytes()).hexdigest()})
                    for children in proc.glob("task/*/children"):
                        pending.extend(map(int, children.read_text().split()))
                except (FileNotFoundError, ProcessLookupError):
                    pass
            if len(official) != 1:
                raise RuntimeError("expected one official native client")
            with (state_file.parent / "terminal.lock").open("r+b") as locked:
                try:
                    fcntl.flock(locked, fcntl.LOCK_EX | fcntl.LOCK_NB)
                except BlockingIOError:
                    pass
                else:
                    raise RuntimeError("native client did not retain the single-view lock")
            report["native_processes"].append({"peer_pid": peer_pid, "peer_uid": peer_uid,
                   "server_sha256": hashlib.sha256((Path("/proc") / str(peer_pid) / "exe").read_bytes()).hexdigest(),
                   "official": official, "session": session, "single_view_locked": True})
            root_pid = native.pid
            native.send("/quit")
            time.sleep(.5)
            native.send("\r")
            try:
                native.expect(pexpect.EOF, timeout=20)
            except pexpect.TIMEOUT:
                native.terminate(force=True)
                raise RuntimeError("native PTY did not exit after /quit")
            native.close()
            report[f"native_{number}_exit"] = native.exitstatus
            report[f"native_{number}_root_pid"] = root_pid
            report[f"native_{number}_shutdown"] = "/quit"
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
    parser.add_argument("--reuse", action="store_true", help="Reuse the stopped isolated profile without creating another Task")
    args = parser.parse_args()
    raise SystemExit(main(args))
