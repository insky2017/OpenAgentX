#!/usr/bin/env python3
"""Isolated CLI, daemon, SQLite, Workers, real Codex app-server and loopback Responses.

Requires Linux, Python 3.11+, codex, curl, pexpect and PyYAML. The Codex launcher changes
between generations. The installed executable and all host profiles stay intact.
"""
import argparse
import contextlib
import hashlib
from datetime import datetime, timezone
import http.client
import http.server
import json
import os
from pathlib import Path
import shlex
import shutil
import socket
import socketserver
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time

import yaml

sys.dont_write_bytecode = True
from inherit_network_restart_e2e import Run, owned_stop, write
from resident_model_fixture import ModelFixture


def check(condition, reason):
    if not condition:
        raise AssertionError(reason)


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


class WorkerHTTP(http.server.BaseHTTPRequestHandler):
    """Count real Worker responses. Never store headers, query strings or bodies."""
    def log_message(self, *_):
        pass

    def do_POST(self):
        with contextlib.closing(http.client.HTTPConnection("localhost", timeout=45)) as client:
            client.sock = socket.socket(socket.AF_UNIX)
            client.sock.settimeout(45)
            client.sock.connect(str(self.server.destination))
            client.request("POST", self.path, self.rfile.read(int(self.headers["Content-Length"])),
                           dict(self.headers))
            reply = client.getresponse()
            self.server.responses.append(dict(at=time.monotonic(), code=reply.status,
                                              operation=self.path.partition("?")[0].split("/")[-1]))
            data = reply.read()
        try:
            self.send_response(reply.status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass  # Long poll canceled at shutdown or SIGKILL.


class Recheck(Run):
    def start(self, label, args):
        proc = super().start(label, args)
        self.report["processes"].append(dict(label=label, argv=args, pid=proc.pid,
                                             at=datetime.now(timezone.utc).isoformat()))
        return proc

    def rows(self, sql, *params):
        db = self.root/"profile/data/openagentx.db"
        with contextlib.closing(sqlite3.connect(db.as_uri()+"?mode=ro", uri=True)) as conn:
            conn.row_factory = sqlite3.Row
            return [dict(r) for r in conn.execute(sql, params)]

    def configure(self, model):
        self.aid = "network-recheck"
        self.runtime = str(self.root/"runtime")
        self.socket = self.root/"control"
        self.tools = self.root/"bin"
        home, codex = self.root/"home", self.root/"codex-home"
        workspace = self.root/"workspace"
        for directory in (self.tools, home, codex, Path(self.runtime), workspace):
            directory.mkdir()
        self.env = dict(PATH=f"{self.tools}:/usr/bin:/bin", HOME=str(home), TERM="xterm-256color",
                        LANG="C.UTF-8", OPENAGENTX_HOME=str(self.root/"profile"),
                        OPENAGENTX_SOCKET_PATH=str(self.socket), XDG_RUNTIME_DIR=self.runtime,
                        CODEX_HOME=str(codex), OPENAGENTX_CODEX_SHARED_DAEMON="0",
                        OPENAI_BASE_URL=model.base_url)
        for name in ("tmux", "systemctl"):
            (self.tools/name).write_text("#!/bin/sh\nexit 97\n")
            (self.tools/name).chmod(0o700)
        (codex/"config.toml").write_text(f"""
model = "gpt-6-astra"
model_reasoning_effort = "high"
model_provider = "fixture"
[model_providers.fixture]
name = "isolated loopback"
base_url = "{model.base_url}"
wire_api = "responses"
requires_openai_auth = false
supports_websockets = false
""")
        self.launcher = self.tools/"codex"
        self.replace_launcher("old")
        for argv in (["--version"], ["--help"], ["app-server", "--help"]):
            p = subprocess.run([str(self.launcher), *argv], env=self.env, timeout=15,
                               stdin=subprocess.DEVNULL, capture_output=True, text=True, check=True)
            write(self.out/("codex-"+"-".join(arg.strip("-") for arg in argv)+".json"),
                  dict(argv=p.args, stdout=p.stdout, stderr=p.stderr, exit=p.returncode, timeout=15))
        self.cli("init", ["init"])
        self.daemon = self.start("daemon", [str(self.a.binary), "serve", "--http-addr",
                                             "127.0.0.1:"+str(self.port), "--web-dir", str(self.a.web)])
        self.wait(lambda: self.socket.exists(), 15)
        self.csrf = self.api("/api/auth/v1/login", {"username": "owner", "password": self.password},
                             auth=True)["csrf_token"]
        self.cli("create", ["agent", "create", "--id", self.aid, "--name", self.aid,
                            "--workspace", str(workspace), "--role", "Isolated network check",
                            "--model", "gpt-6-astra", "--runtime-binary", str(self.launcher), "--json"])
        path = self.root/"profile/workers"/(self.aid+".yaml")
        config = yaml.safe_load(path.read_text())
        check(config["unix_socket"] == str(self.socket), "unexpected control socket")
        config.update(unix_socket=str(self.root/"tap"), heartbeat_interval="2s")
        self.config = path.with_name("observed.yaml")
        self.config.write_text(yaml.safe_dump(config))

    def replace_launcher(self, label):
        self.launcher.write_text(f'#!/bin/sh\n# {label}\nexec {shlex.quote(str(self.a.codex))} "$@"\n')
        self.launcher.chmod(0o700)

    def attach(self):
        return self.api("/api/console/v1/attach?agent_id="+self.aid)

    def online(self, generation):
        check(self.worker.poll() is None, "Worker exited early")
        current = self.attach()
        return current["worker_status"] in ("online", "degraded") and current["generation"] == generation

    def launch(self, generation):
        self.generation = generation
        self.worker = self.start("worker-"+str(generation),
                                 [str(self.a.binary), "worker", "run", "--config", str(self.config)])
        self.wait(lambda: self.online(generation), 30)
        if generation == 1:
            self.cli("activate", ["agent", "resume", self.aid, "--wait", "45s", "--no-open"])

    def ready(self, generation):
        self.wait(lambda: self.online(generation) and self.attach()["readiness"]["can_start_now"], 60)
        self.status("ready-"+str(generation), True)
        current = self.attach()
        binding, = self.rows("""SELECT mode,version,desired_status,applied_generation,applied_worker_id,
            applied_binding_revision,json_extract(runtime_identity_json,'$.executable_sha256') sha
            FROM network_profile_bindings""")
        self.report["bindings"].append(binding)
        check(any(p["status"] == 401 and p["generation"] == generation for p in self.report["probes"]),
              "no successful transport probe in current generation")
        check(binding["mode"] == "inherit" and binding["desired_status"] == "applied"
              and binding["applied_worker_id"] == current["worker_instance_id"]
              and binding["applied_generation"] == generation
              and binding["applied_binding_revision"] == binding["version"]
              and binding["sha"] == digest(self.launcher), "current binding identity mismatch")

    def dispatch(self):
        proc = subprocess.run([str(self.a.binary), "dispatch", self.aid, "Reply QUEUE_FINISHED.",
                               "--intent", "query"], env=self.env, timeout=20,
                              capture_output=True, text=True, stdin=subprocess.DEVNULL)
        write(self.out/f"dispatch-{self.worker.pid}.json", dict(argv=proc.args, exit=proc.returncode,
              stdout=proc.stdout, stderr=proc.stderr, timeout=20))
        check(proc.returncode == 0, "CLI dispatch rejected")
        return json.loads(proc.stdout)["task_id"]

    def mail(self, tid):
        row, = self.rows("""SELECT state,attempts,(SELECT COUNT(*) FROM event_journal
            WHERE aggregate_id=m.mailbox_item_id AND event_type='mailbox.claimed') claimed
            FROM mailbox_items m WHERE task_id=? AND kind='task'""", tid)
        return row

    def finish(self, tid, generation):
        def done():
            detail = self.api("/api/observe/v1/tasks/"+tid)
            return detail if detail["task"]["status"] in ("succeeded","failed","canceled","uncertain") else None
        detail = self.wait(done, 110)
        task = detail["task"]
        events = [row["event_type"] for row in detail["events"]]
        evidence = dict(task_id=tid, status=task["status"], events=events, mail=self.mail(tid))
        self.report["tasks"].append(evidence)
        binding, = self.rows("""SELECT provider_session_id,version FROM session_bindings
            WHERE state='active' AND context_id=? AND agent_id=? AND backend_id='codex'""", tid, self.aid)
        check(binding["provider_session_id"], "missing active session")
        evidence["session_sha256"] = hashlib.sha256(binding["provider_session_id"].encode()).hexdigest()
        evidence["session_version"] = binding["version"]
        check(task["status"] == "succeeded" and task["result"] == "QUEUE_FINISHED",
              "wrong final response")
        run, = detail["run_attempts"]
        evidence.update(run_id=run["run_id"], generation=run["worker_generation"],
                        worker=run["worker_instance_id"], result=task["result"])
        check(run["status"] == "succeeded" and run["worker_generation"] == generation
              and run["worker_instance_id"] == self.attach()["worker_instance_id"]
              and events.count("run_attempt.running") == 1 and "task.settled" in events
              and evidence["mail"] == dict(state="accepted", attempts=1, claimed=1),
              "expected exactly one claim and one successful run")

    def snapshot(self):
        self.report["schema"] = self.rows("SELECT version FROM schema_meta")[0]["version"]
        self.report["workers"] = self.rows("""SELECT w.worker_instance_id,w.generation,w.status,
            w.transport,w.started_at,w.last_heartbeat_at,w.fencing_token>0 fenced,
            json_extract(b.descriptor_json,'$.runtime_identity.executable_sha256') sha,
            json_extract(e.payload_json,'$.verified_local') verified_local
            FROM worker_instances w JOIN runtime_backend_registrations b USING(worker_instance_id)
            JOIN event_journal e ON e.aggregate_id=w.worker_instance_id AND e.event_type='worker.registered'
            ORDER BY w.generation""")
        self.report["audit"] = self.rows("""SELECT sequence,event_type,
            json_extract(payload_json,'$.worker_generation') generation,
            json_extract(payload_json,'$.source_generation') source,
            json_extract(payload_json,'$.runtime_identity_changed') changed,
            json_extract(payload_json,'$.source_runtime_identity.executable_sha256') old_sha,
            json_extract(payload_json,'$.runtime_identity.executable_sha256') new_sha,
            json_extract(payload_json,'$.diagnostic') diagnostic,
            json_extract(payload_json,'$.reason') reason
            FROM event_journal WHERE event_type LIKE 'network_binding.%'
            OR event_type IN ('worker.offline','worker.released','mailbox.claimed','task.settled')
            ORDER BY sequence""")
        self.report["http422"] = sum(r["code"] == 422 for r in self.responses)

    def verify(self, model):
        self.snapshot()
        first, second, third = self.report["bindings"]
        check(first["sha"] != second["sha"] == third["sha"], "launcher replacement not observed")
        check(first["version"] == second["version"] == third["version"], "owner binding was republished")
        workers = self.report["workers"]
        check([w["sha"] for w in workers] == [b["sha"] for b in self.report["bindings"]]
              and all(w["verified_local"] and w["fenced"] for w in workers)
              and [w["status"] for w in workers] == ["offline","offline","online"],
              "unexpected registration, lease or Worker identity")
        events = self.report["audit"]
        check(any(e["event_type"] == "worker.offline" and e["reason"] == "lease_expired" for e in events),
              "missing evidence of lease expiry")
        applied = [e for e in events if e["event_type"] == "network_binding.inherit_revalidated.applied"]
        failed = [e for e in events if e["event_type"] == "network_binding.inherit_revalidated.failed"]
        check([e["generation"] for e in applied] == [2,3] and applied[0]["changed"] == 1
              and applied[0]["old_sha"] == first["sha"] and applied[0]["new_sha"] == second["sha"],
              "missing audit for changed Runtime identity")
        check(failed and all(e["generation"] == 3 and e["diagnostic"] == "network endpoint probe failed"
                             for e in failed), "missing failure audit")
        claims = [e["sequence"] for e in events if e["event_type"] == "mailbox.claimed"]
        check(len(claims) == 3 and claims[0] < applied[0]["sequence"] < claims[1]
              < failed[0]["sequence"] <= failed[-1]["sequence"] < applied[1]["sequence"] < claims[2],
              "work claimed before network revalidation")
        probes = [p for p in self.report["probes"] if p["generation"] == 3]
        check(len(probes) >= 3 and probes[-1]["status"] == 401 and probes[-1]["at"] > self.report["restored_at"]
              and all(p["status"] == 503 for p in probes[:-1])
              and all(b["at"]-a["at"] >= 14 for a,b in zip(probes, probes[1:])),
              "missing backoff or automatic recovery probe")
        check(self.report["http422"] == 0
              and any(r["operation"] == "heartbeat" and r["code"] == 204
                      and self.report["queued_at"] <= r["at"] <= self.report["restored_at"]
                      for r in self.responses), "Worker HTTP trace missing or contains 422")
        check(self.rows("SELECT COUNT(*) n FROM session_bindings WHERE state='active'") == [{"n": 3}],
              "expected one active session binding per independent Task")
        check(sum(r.get("answer") == "QUEUE_FINISHED" for r in model.records) == 3
              and not any("error" in r for r in model.records), "unexpected model activity")

    def execute(self):
        self.launch(1)
        self.ready(1)
        self.finish(self.dispatch(), 1)
        self.crash_private_unit()
        self.wait(lambda: self.attach()["worker_status"] == "offline", 60)
        self.replace_launcher("new")
        self.launch(2)
        self.ready(2)
        self.finish(self.dispatch(), 2)
        self.worker.terminate()
        check(self.worker.wait(timeout=40) == 0, "graceful shutdown failed")
        self.wait(lambda: self.attach()["worker_status"] == "offline", 15)
        self.down = True
        self.launch(3)
        self.wait(lambda: any(p["status"] == 503 for p in self.report["probes"]), 25)
        tid = self.dispatch()
        start = self.report["queued_at"] = time.monotonic()
        while True:
            detail = self.api("/api/observe/v1/tasks/"+tid)
            attach = self.attach()
            stats = dict(elapsed=time.monotonic()-start, mail=self.mail(tid),
                         runs=len(detail["run_attempts"] or []), status=detail["task"]["status"],
                         readiness=attach["readiness"], http422=sum(r["code"] == 422 for r in self.responses))
            self.report["outage"].append(stats)
            check(self.online(3) and not stats["readiness"]["ready"] and not stats["http422"]
                  and stats["status"] == "queued" and not stats["runs"]
                  and stats["mail"] == dict(state="pending", attempts=0, claimed=0),
                  "outage did not preserve queued work")
            if stats["elapsed"] >= 30:
                break
            time.sleep(15)
        self.status("blocked", False)
        check(stats["readiness"]["reason_code"] == "NETWORK_REVALIDATING", "incorrect blocked reason")
        self.report["restored_at"] = time.monotonic()
        self.down = False
        self.finish(tid, 3)
        self.ready(3)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--codex", type=Path, default=shutil.which("codex"))
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    if not args.codex:
        parser.error("codex must be on PATH or provided via --codex")
    args.binary = args.binary.resolve(strict=True)
    args.codex = args.codex.resolve(strict=True)
    args.web = Path(__file__).resolve().parents[2]/"web"
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="oax-net-", dir="/tmp") as root:
        args.profile = Path(root)/"r"
        run = Recheck(args)
        run.report = dict(binary_sha256=digest(args.binary), codex_sha256=digest(args.codex),
                          bindings=[], probes=[], tasks=[], outage=[], processes=[], status="FAIL",
                          started_utc=datetime.now(timezone.utc).isoformat(),
                          scope="Isolated CLI, SQLite, Worker UDS relay, real private Codex app-server, "
                                "changed launcher, deterministic loopback HEAD and Responses")
        run.down = False
        run.responses = []
        model = ModelFixture(run.out/"model.json")

        class Endpoint(model.server.RequestHandlerClass):
            def do_HEAD(self):
                status = 503 if run.down else 401
                run.report["probes"].append(dict(at=time.monotonic(), status=status, generation=run.generation))
                self.send_response(status)
                self.end_headers()

        model.server.RequestHandlerClass = Endpoint
        try:
            with contextlib.chdir(run.root):
                run.configure(model)
                with socketserver.ThreadingUnixStreamServer(str(run.root/"tap"), WorkerHTTP) as tap:
                    tap.destination = run.socket
                    tap.responses = run.responses
                    threading.Thread(target=tap.serve_forever, daemon=True).start()
                    try:
                        run.execute()
                        run.verify(model)
                    except Exception:
                        run.snapshot()
                        raise
                    finally:
                        cleanup = owned_stop(run.root)
                        write(run.out/"cleanup.json", cleanup)
                        tap.shutdown()
                        check(not any(c.get("alive_after") for c in cleanup), "cleanup incomplete")
            run.report["status"] = "PASS"
        except Exception as exc:
            run.report["error"] = type(exc).__name__
            if isinstance(exc, (AssertionError, TimeoutError)):
                run.report["reason"] = str(exc)
            raise
        finally:
            if not (run.out/"cleanup.json").exists():
                write(run.out/"cleanup.json", owned_stop(run.root))
            model.close()
            write(run.out/"worker-http.json", run.responses)
            run.report["finished_utc"] = datetime.now(timezone.utc).isoformat()
            write(run.out/"result.json", run.report)
            print(json.dumps(dict(status=run.report["status"], evidence=str(run.out))))


if __name__ == "__main__":
    main()
