#!/usr/bin/env python3
"""Exercise Step 1 CLI and HTTP authentication on a fresh, private daemon.

Exit zero only when all candidate assertions pass. Print the private report path.
"""

import argparse
import datetime
import hashlib
import http.client
import json
import os
from pathlib import Path
import pty
import secrets
import select
import socket
import sqlite3
import subprocess
import tempfile
import termios
import time


AGENTS = "/api/console/v1/agents"
REQUIRED_CASES = {
    "same_uid_cli_status", "same_uid_owner_session", "same_uid_uds_protected_read",
    "loopback_web_requires_auth", "loopback_forged_headers_rejected",
    "uds_explicit_bad_bearer_rejected", "web_cannot_access_cli_session",
    "no_cli_token_issued", "isolated_daemon_cleanup", "no_credentials_file_or_lock_created",
}


def initialize(argv, env, cwd):
    """Feed a generated password only after each real CLI PTY prompt."""
    master, slave = pty.openpty()
    attributes = termios.tcgetattr(slave)
    attributes[3] &= ~termios.ECHO
    termios.tcsetattr(slave, termios.TCSANOW, attributes)
    process = None
    try:
        process = subprocess.Popen(argv, stdin=slave, stdout=slave, stderr=slave,
                                   env=env, cwd=cwd, start_new_session=True)
        os.close(slave)
        slave = None
        password = secrets.token_urlsafe(32).encode() + b"\n"
        prompts = [b"Owner password: ", b"Confirm owner password: "]
        pending, answered = b"", 0
        deadline = time.monotonic() + 30
        while process.poll() is None and time.monotonic() < deadline:
            if not select.select([master], [], [], .1)[0]:
                continue
            try:
                pending = (pending + os.read(master, 4096))[-8192:]
            except OSError:
                break
            if answered < len(prompts) and prompts[answered] in pending:
                os.write(master, password)
                answered += 1
                pending = b""
        code = process.wait(timeout=max(.1, deadline - time.monotonic()))
        return {"exit_code": code, "password_prompts_answered": answered}
    finally:
        if process is not None and process.poll() is None:
            process.kill()
            process.wait()
        os.close(master)
        if slave is not None:
            os.close(slave)


def request(endpoint, path, headers=None):
    connection = http.client.HTTPConnection("127.0.0.1", timeout=3)
    try:
        if isinstance(endpoint, Path):
            connection.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            connection.sock.settimeout(3)
            connection.sock.connect(str(endpoint))
        else:
            connection.port = endpoint
        connection.request("GET", path, headers=headers or {})
        response = connection.getresponse()
        body = response.read(65537)
        return response.status, body
    finally:
        connection.close()


def run(binary):
    os.umask(0o077)
    root = Path(tempfile.mkdtemp(prefix="oax-step1-local-auth-"))
    profile, runtime, web = (root / name for name in ("profile", "runtime", "web"))
    for directory in (profile, runtime, web):
        directory.mkdir(mode=0o700)
    database, uds = root / "db.sqlite", root / "daemon.sock"
    marker = secrets.token_hex(16).encode()
    (web / "instance.txt").write_bytes(marker)
    env = {k: os.environ[k] for k in ("PATH", "LANG", "TERM") if k in os.environ}
    env.update(OPENAGENTX_HOME=str(profile), XDG_CONFIG_HOME=str(root / "config"),
               XDG_STATE_HOME=str(root / "state"), XDG_RUNTIME_DIR=str(runtime),
               DBUS_SESSION_BUS_ADDRESS="unix:path=" + str(runtime / "absent-bus"))
    with socket.socket() as reservation:
        reservation.bind(("127.0.0.1", 0))
        port = reservation.getsockname()[1]
    commands = {
        "init": [str(binary), "init", "--db", str(database)],
        "serve": [str(binary), "serve", "--db", str(database), "--socket", str(uds),
                  "--http-addr", f"127.0.0.1:{port}", "--web-dir", str(web)],
        "status": [str(binary), "status", "--socket", str(uds)],
    }
    report = {
        "contract": "same_uid_local_owner_without_credentials",
        "started_at": datetime.datetime.now(datetime.timezone.utc).isoformat(),
        "binary": str(binary), "binary_sha256": hashlib.sha256(binary.read_bytes()).hexdigest(),
        "harness_sha256": hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
        "uid": os.geteuid(), "private_directory": str(root), "commands": commands,
        "scope": "isolated real init/serve/status, UDS and loopback GET; no Worker or model",
        "cases": [],
    }
    cases = report["cases"]
    daemon = None
    completed = False

    def check(name, ok, **fields):
        cases.append({"name": name, "status": "PASS" if ok else "FAIL", **fields})

    try:
        report["init"] = initialize(commands["init"], env, root)
        if report["init"] != {"exit_code": 0, "password_prompts_answered": 2}:
            raise RuntimeError("isolated_init_failed")
        daemon = subprocess.Popen(commands["serve"], stdin=subprocess.DEVNULL,
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                  cwd=root, env=env, start_new_session=True)
        report["daemon_pid"] = daemon.pid
        deadline = time.monotonic() + 15
        while True:
            if daemon.poll() is not None:
                raise RuntimeError("isolated_daemon_exited_before_ready")
            try:
                probe_status, probe_body = request(uds, "/api/auth/v1/cli/installation")
                web_status, web_marker = request(port, "/instance.txt")
                probe = json.loads(probe_body)
                installation = probe.get("installation_id") if isinstance(probe, dict) else None
                if (probe_status == 200 and isinstance(installation, str) and installation
                        and web_status == 200 and web_marker == marker):
                    break
            except (OSError, ValueError, http.client.HTTPException):
                pass
            if time.monotonic() >= deadline:
                raise TimeoutError("isolated_listener_startup_timeout")
            time.sleep(.2)
        result = subprocess.run(commands["status"], stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                cwd=root, env=env, timeout=20)
        saw_count = "登记 Agent 0 个".encode() in result.stdout
        check("same_uid_cli_status", result.returncode == 0 and saw_count,
              exit_code=result.returncode, expected_exit_code=0, reports_empty_fleet=saw_count)
        code, body = request(uds, "/api/auth/v1/cli/session")
        try:
            session = json.loads(body)
        except ValueError:
            session = {}
        session = session if isinstance(session, dict) else {}
        principal = session.get("principal")
        principal = principal if isinstance(principal, dict) else {}
        owner = (session.get("auth_kind") == "local_peer" and session.get("installation_id") == installation
                 and "owner" in principal.get("roles", []) and bool(principal.get("principal_id"))
                 and not session.get("token") and not principal.get("token_id")
                 and not session.get("absolute_expires_at"))
        check("same_uid_owner_session", code == 200 and owner, http_status=code,
              expected_http_status=200, verified_peer_owner=owner)
        code, body = request(uds, AGENTS)
        try:
            page = json.loads(body)
            empty_page = isinstance(page, dict) and page.get("agents") in (None, []) and "agents" in page
        except ValueError:
            empty_page = False
        check("same_uid_uds_protected_read", code == 200 and empty_page,
              http_status=code, expected_http_status=200, valid_empty_agent_page=empty_page)
        web_status, _ = request(port, AGENTS)
        check("loopback_web_requires_auth", web_status == 401, http_status=web_status,
              expected_http_status=401)
        forged = {"X-OpenAgentX-UID": str(os.geteuid()), "X-Local-UID": str(os.geteuid()),
                  "X-Forwarded-For": "127.0.0.1", "X-Real-IP": "127.0.0.1",
                  "X-OpenAgentX-Auth-Kind": "local_peer", "X-Remote-User": "owner"}
        code, _ = request(port, AGENTS, forged)
        check("loopback_forged_headers_rejected", code == 401, http_status=code,
              expected_http_status=401, header_names=sorted(forged))
        code, _ = request(uds, AGENTS, {"Authorization": "Bearer invalid-step1-fixture"})
        check("uds_explicit_bad_bearer_rejected", code == 401, http_status=code,
              expected_http_status=401)
        code, _ = request(port, "/api/auth/v1/cli/session", forged)
        check("web_cannot_access_cli_session", code == 404, http_status=code,
              expected_http_status=404)
        with sqlite3.connect(database.as_uri() + "?mode=ro", uri=True) as db:
            issued = db.execute("SELECT count(*) FROM cli_tokens").fetchone()[0]
        check("no_cli_token_issued", issued == 0, issued=issued)
        completed = True
    except (OSError, ValueError, RuntimeError, sqlite3.Error, subprocess.TimeoutExpired, http.client.HTTPException) as error:
        # Do not serialize exception text: a candidate may include private output.
        report["setup_or_execution_error"] = type(error).__name__
        check("harness_execution", False)
    finally:
        if daemon is not None:
            was_running = daemon.poll() is None
            forced = False
            if was_running:
                daemon.terminate()
                try:
                    daemon.wait(timeout=8)
                except subprocess.TimeoutExpired:
                    forced = True
                    daemon.kill()
                    daemon.wait(timeout=3)
            report["daemon_exit_code"] = daemon.returncode
            check("isolated_daemon_cleanup", was_running and not forced and daemon.returncode == 0,
                  forced_kill=forced, alive_before_cleanup=was_running)
        stored = list(profile.rglob("credentials.json")) + list(profile.rglob("credentials.json.lock"))
        check("no_credentials_file_or_lock_created", not stored, matching_files=len(stored))
        report["finished_at"] = datetime.datetime.now(datetime.timezone.utc).isoformat()
        report["passed"] = (completed and {c["name"] for c in cases} == REQUIRED_CASES
                            and all(c["status"] == "PASS" for c in cases))
        destination = root / "report.json"
        destination.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
        print(json.dumps({"report": str(destination), "passed": report["passed"],
                          "cases": cases}, ensure_ascii=False))
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True, type=Path, help="explicit candidate OpenAgentX binary")
    options = parser.parse_args()
    raise SystemExit(run(options.binary.resolve(strict=True)))
