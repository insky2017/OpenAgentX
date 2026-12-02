"""Read the completed public CLI Task and correlate it to the independent ask and Run journals."""
from pathlib import Path
from datetime import datetime, timezone
import hashlib
import json
import re
import sqlite3
import subprocess
import sys

evidence = Path(sys.argv[1])
p = Path.home() / ".openagentx/data/openagentx.db"
task_id = json.loads((evidence / "browser-dispatch.json").read_text())["task_id"]
snap = json.loads(subprocess.check_output(["openagentx", "task", "show", "orchestrator", task_id]))
task = snap["task"]
assert task["agent_id"] == "orchestrator" and task["intent"] == "query"
assert task["status"] == "succeeded" and task["completion_basis"] == "query_result_delivered"
answer = task["result"]
assert "event_id" in answer.lower()
db = sqlite3.connect(f"file:{p}?mode=ro",uri=True)
db.row_factory=sqlite3.Row
ask_dir=p.with_suffix(".db.ask-audit")
asks=[]
for request_id in dict.fromkeys(re.findall(r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}",answer)):
    journal = ask_dir / (request_id + ".jsonl")
    if not journal.is_file():
        continue
    events=[json.loads(line) for line in journal.read_text().splitlines()]
    item=events[-1]
    assert item["source"]=="orchestrator" and item["auth_kind"]=="local_peer"
    assert item["started_at"]>=task["created_at"]
    asks.append({k:item[k] for k in ("request_id","source","target","state","auth_kind","backend","model","started_at","finished_at","role_sha256","worker_sha256")})
success_targets={a["target"] for a in asks if a["state"]=="succeeded"}
assert "rhythm" in success_targets and success_targets.intersection({"pay-service","identity-service"})
runs=[dict(row) for row in db.execute("select run_id,task_id,status,worker_instance_id,backend_id,adapter_id,model,reasoning_mode,reasoning_value,started_at,finished_at from run_attempts where task_id=?",(task_id,))]
assert len(runs)==1 and runs[0]["status"]=="succeeded"
journal=[dict(row) for row in db.execute("select sequence,aggregate_type,event_type,created_at from event_journal where aggregate_id in (?,?) order by sequence",(task_id,runs[0]["run_id"]))]
before = json.loads((evidence/"query-repos-before.json").read_text())
repos={}
for name in before:
    cwd=Path.home()/"work/touzi/OneAxe"/name
    repos[name]=dict(head=subprocess.check_output(["git","rev-parse","HEAD"],cwd=cwd,text=True).strip(),tracked_diff_sha256=hashlib.sha256(subprocess.check_output(["git","diff","--binary","HEAD"],cwd=cwd)).hexdigest(),worktree_status_sha256=hashlib.sha256(subprocess.check_output(["git","status","--porcelain","-z","--untracked-files=all"],cwd=cwd)).hexdigest())
old_task="task-17beccd5-0c86-4a26-b699-85294132a0e7"
assert db.execute("select count(*) from run_attempts where task_id=?",(old_task,)).fetchone()[0]==0
print(json.dumps(dict(at=datetime.now(timezone.utc).isoformat(),task={k:task[k] for k in ("task_id","agent_id","intent","version","status","completion_basis","result")},asks=asks,runs=runs,events=journal,repositories=repos,repository_state_same=(before==repos),old_task_runs=0),ensure_ascii=False,indent=2))
