"""Test the local command contract against a disposable schema-v6 daemon and queue."""
import hashlib
import json
import os
from pathlib import Path
import secrets
import signal
import sqlite3
import subprocess
import sys
import tempfile
import time

repo = Path(__file__).resolve().parents[5]
sys.path.insert(0, str(repo / "scripts/e2e"))
from agy_live import pty_command

binary, report = map(Path, sys.argv[1:])
os.umask(0o077)
root = Path(tempfile.mkdtemp(prefix="oax-step3-cli-"))
env = {k: v for k, v in os.environ.items() if not k.startswith("OPENAGENTX_")}
env["OPENAGENTX_HOME"] = str(root)
password = secrets.token_urlsafe(32)
identity = root / "identity.yaml"
(root / "ROLE.md").write_text("隔离队列验收")
identity.write_text(f"""
version: 1
agent_id: examiner
principal_id: agent-examiner
organization_id: default
display_name: Examiner
profile:
  instructions_path: {root}/ROLE.md
  workspace_root: {root}
  capabilities: [review]
""")
target = root / "expert.yaml"
target.write_text(identity.read_text().replace("examiner", "expert").replace("Examiner", "Expert"))
for args in (["init"], ["agent", "apply", "--file", str(identity)], ["agent", "apply", "--file", str(target)]):
    result = pty_command([str(binary), *args], password, env)
    assert result["exit_code"] == 0, result["output"]
trace = []
def cli(*args, ok=True):
    p = subprocess.run([binary, *args], env=env, capture_output=True, text=True, timeout=12)
    trace.append(dict(argv=args, exit=p.returncode, stdout=p.stdout.strip(), stderr=p.stderr.strip()))
    assert (p.returncode == 0) == ok, trace[-1]
    return json.loads(p.stdout) if p.stdout else None

(root / "web").mkdir()
(root / "web/index.html").write_text("isolated CLI check")
with (root/"daemon.log").open("wb") as log:
    daemon = subprocess.Popen([binary, "serve", "--http-addr", "127.0.0.1:0", "--web-dir", str(root / "web")], env=env, stdout=log, stderr=log)
    try:
        deadline=time.monotonic()+15
        while not (root/"run/openagentx.sock").exists():
            assert daemon.poll() is None and time.monotonic()<deadline
            time.sleep(0.1)
        args = ["dispatch", "examiner", "隔离队列核查", "--key", "unique-step3-contract"]
        receipt = cli(*args)
        task = receipt["task_id"]
        assert cli(*args)["task_id"] == task
        cli("dispatch", "examiner", "不同输入", "--key", "unique-step3-contract", ok=False)
        snap = cli("task", "show", "examiner", task)
        assert snap["task"]["status"] == "queued" and snap["task"]["intent"] == "query"
        cli("task", "wait", "examiner", task, "--timeout", "300ms", ok=False)
        cli("task", "cancel", "examiner", task, "--expected-version", "7", ok=False)
        assert cli("task", "show", "examiner", task)["task"]["version"] == 1
        canceled = cli("task", "cancel", "examiner", task, "--expected-version", "1")
        assert canceled["task"]["status"] == "canceled"
        assert cli("task", "wait", "examiner", task, ok=False)["task"]["status"] == "canceled"
        mut = cli("dispatch", "expert", "隔离后续行动", "--intent", "mutation", "--parent", task, "--key", "unique-step3-child")
        child = cli("task", "show", "expert", mut["task_id"])
        assert child["task"]["intent"] == "mutation" and child["task"]["parent_task_id"] == task
        db = sqlite3.connect(f"file:{root}/data/openagentx.db?mode=ro", uri=True)
        assert db.execute("select count(*) from tasks").fetchone()[0]==2
        assert db.execute("select count(*) from run_attempts").fetchone()[0]==0
        report.write_text(json.dumps(dict(binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest(),root=str(root),commands=trace,run_count=0),ensure_ascii=False,indent=2)+"\n")
        print("isolated v6 CLI verified", root)
    finally:
        daemon.send_signal(signal.SIGTERM)
        daemon.wait(timeout=12)
