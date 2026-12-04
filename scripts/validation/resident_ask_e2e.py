#!/usr/bin/env python3
"""Isolated real CLI/daemon/Workers/Codex/PTY inquiry acceptance. No live services.

Every new run needs a new --root. Secrets are copied only into the private
fixture CODEX_HOME and never printed. Raw protocol/PTY evidence stays local.
"""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import threading
import time
import uuid
import yaml
import pexpect

sys.dont_write_bytecode = True
from codex_local_setup import Setup


def main(args):
    os.umask(0o077)
    args.profile, args.evidence = args.root, args.root / "evidence"
    if not args.reuse:
        setup = Setup(args)
    else:
        setup = Setup.__new__(Setup)
        setup.a, setup.root = args, args.root.resolve()
        setup.out = setup.root / ("evidence-final" if args.context_only else "evidence-recheck")
        setup.out.mkdir(mode=0o700, exist_ok=False)
        setup.password = (setup.root/"password").read_text()
        cfg = yaml.safe_load((setup.root/"profile/workers/inquiry-a.yaml").read_text())
        setup.socket = Path(cfg["unix_socket"])
        setup.env = {k:v for k,v in os.environ.items() if "proxy" not in k.lower() and not k.startswith(("AGY_","OPENAGENTX_"))}
        setup.env.update(OPENAGENTX_HOME=str(setup.root/"profile"),OPENAGENTX_SOCKET_PATH=str(setup.socket),TERM="xterm-256color")
        setup.procs=[]
        with socket.socket() as sock:
            sock.bind(("127.0.0.1",0));setup.port=sock.getsockname()[1]
    root = setup.root
    processes, front, model_fixture = [], None, None
    result = {"status": "running", "production_touched": False, "checks": {}}
    save = lambda name, obj: (setup.out / name).write_text(json.dumps(obj, ensure_ascii=False, indent=2) + "\n")
    def require(value, message):
        if not value:
            raise AssertionError(message)
    def wait(fn, seconds=180):
        until = time.monotonic() + seconds
        while time.monotonic() < until:
            value = fn()
            if value:
                return value
            time.sleep(.5)
        raise TimeoutError("isolated checkpoint deadline")
    def api(path, body=None, want=200):
        conn = http.client.HTTPConnection("unix", timeout=12)
        conn.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        conn.sock.settimeout(12)
        conn.sock.connect(str(setup.socket))
        try:
            headers = {"Content-Type": "application/json"}
            if body is not None:
                body.setdefault("meta", {}).setdefault("idempotency_key", "proof-" + uuid.uuid4().hex)
                headers["Idempotency-Key"] = body["meta"]["idempotency_key"]
            conn.request("GET" if body is None else "POST", path, None if body is None else json.dumps(body), headers)
            res = conn.getresponse(); raw = res.read().decode()
            require(res.status == want, f"{path}: HTTP {res.status}: {raw[:240]}")
            return json.loads(raw) if want == 200 else raw
        finally:
            conn.close()
    def task(agent, tid):
        return api(f"/api/console/v1/agents/{agent}/tasks/{tid}")
    def settled(agent, tid, seconds=None):
        seconds = seconds or max(240, args.success_wait)
        v = wait(lambda: (d if (d := task(agent, tid))["task"]["status"] in ("succeeded", "failed", "canceled", "uncertain") else None), seconds)
        save(tid + ".json", v)
        statefile=root/'profile/workers/codex'/agent/'state.json'
        if statefile.exists():
            state=json.loads(statefile.read_text())
            if state.get('task_id')==tid:
                save(tid+'-runtime.json',{k:state.get(k) for k in ('thread_id','task_id','run_id','turn_id','state')})
        return v
    def dispatch(agent, content):
        return api("/api/control/v1/tasks", {"target_agent_id":agent,"organization_id":"default","dispatch_mode":"coordinated","intent":"query","content":content})["task_id"]
    def ask(label, agent, question, timeout=None, extra=None):
        timeout = timeout or f"{args.success_wait}s"
        argv = [str(args.binary), "ask", agent, question, "--timeout", timeout, *(extra or [])]
        observations = []
        outpath, errpath = setup.out/(label+".stdout"), setup.out/(label+".stderr")
        with outpath.open('w') as stdout, errpath.open('w') as stderr:
            child = subprocess.Popen(argv, env=setup.env, stdout=stdout, stderr=stderr)
            until = time.monotonic()+max(250, args.success_wait+30)
            try:
                while child.poll() is None:
                    require(time.monotonic()<until, "ask process deadline")
                    match = re.search(r"ask task_id: (\S+)",errpath.read_text())
                    if match:
                        snapshot=task(agent,match[1])
                        key=(snapshot['task']['status'],(snapshot.get('latest_run') or {}).get('run_id'))
                        if not observations or observations[-1]['key']!=key:
                            observations.append({'key':key,'snapshot':snapshot})
                    time.sleep(.1)
            finally:
                if child.poll() is None: child.terminate();child.wait(timeout=10)
        p = subprocess.CompletedProcess(argv,child.returncode,outpath.read_text(),errpath.read_text())
        p.observations=observations
        save(label + ".json", {"argv":argv,"exit":p.returncode,"stdout":p.stdout,"stderr":p.stderr,"observations":observations})
        return p
    def run_proof(tid):
        with sqlite3.connect((root/"profile/data/openagentx.db").as_uri()+"?mode=ro",uri=True) as db:
            runs=db.execute('select run_id,status from run_attempts where task_id=?',(tid,)).fetchall()
            cancels=db.execute("select event_type from event_journal where aggregate_id=? and event_type like '%cancel%'",(tid,)).fetchall()
        return {'task_id':tid,'runs':runs,'cancel_events':cancels}
    def count_tasks():
        with sqlite3.connect((root/"profile/data/openagentx.db").as_uri()+"?mode=ro", uri=True) as db:
            return db.execute("select count(*) from tasks").fetchone()[0]
    try:
        setup.env.pop("TMUX", None); setup.env.pop("TMUX_PANE", None)
        # Use the already-authorized host network environment without displaying it.
        runtime_env = {}
        for line in (args.runtime_env.read_text().splitlines() if args.runtime_env else []):
            if line.strip() and not line.lstrip().startswith("#"):
                entries = shlex.split(line)
                require(len(entries)==1 and "=" in entries[0], "invalid runtime env format")
                k,v = entries[0].split("=",1); runtime_env[k]=v
        home = root/"codex-home"; home.mkdir(mode=0o700, exist_ok=args.reuse)
        config_text='model = "gpt-6-astra"\nmodel_reasoning_effort = "high"\napproval_policy = "never"\nsandbox_mode = "danger-full-access"\n'
        if args.model_fixture:
            from resident_model_fixture import ModelFixture
            model_fixture=ModelFixture(setup.out/'model-fixture.json')
            config_text+='model_provider = "fixture"\n[model_providers.fixture]\nname = "isolated deterministic model"\nbase_url = '+json.dumps(model_fixture.base_url)+'\nwire_api = "responses"\nrequires_openai_auth = false\nsupports_websockets = false\n'
            runtime_env['OPENAI_BASE_URL']=model_fixture.base_url
            setup.env.pop('OPENAI_API_KEY',None)
            result['boundary']='real CLI/daemon/Worker/official Codex app-server/tools/PTY; loopback deterministic Responses model; no live model or production'
        else:
            shutil.copyfile(args.codex_auth, home/"auth.json"); (home/"auth.json").chmod(0o600)
        (home/"config.toml").write_text(config_text)
        setup.env.update(runtime_env)
        setup.env.update(CODEX_HOME=str(home), OPENAGENTX_HOME=str(root/"profile"), OPENAGENTX_SOCKET_PATH=str(setup.socket))
        localbin=root/"bin"; localbin.mkdir(exist_ok=args.reuse)
        if not args.reuse: (localbin/"openagentx").symlink_to(args.binary)
        setup.env["PATH"]=str(localbin)+os.pathsep+setup.env["PATH"]
        if not args.reuse: setup.cli("init", ["init"])
        configs={}
        for agent in ("inquiry-a","inquiry-b"):
            config=root/"profile/workers"/(agent+".yaml");configs[agent]=config
            if not args.reuse:
                workspace=root/agent;workspace.mkdir()
                (workspace/"fact.txt").write_text("SCHEMA_VERSION=7\nFACT=RESIDENT_INQUIRY_OK\n")
                role=workspace/"ROLE.md"
                role.write_text("You are "+agent+", an isolated acceptance Agent. Work only in this directory. Only read and answer. Never modify files, services, repositories or production. Do not delegate. You may read OPENAGENTX_TASK_CONTEXT for this fixture only; it contains non-secret Task IDs. When explicitly asked, use the provided openagentx CLI to ask the other inquiry fixture Agent, never a production Agent.\n")
                setup.cli("join-"+agent,["agent","join","--id",agent,"--name",agent,"--workspace",str(workspace),"--role",str(role),"--model","gpt-6-astra","--prepare"])
                config=root/"profile/workers"/(agent+".yaml");configs[agent]=config
                setup.cli("apply-"+agent,["agent","apply","--file",str(config.parent/"identities"/(agent+".yaml"))])
        processes.append(setup.start("daemon-recheck" if args.reuse else "daemon",[str(args.binary),"serve","--http-addr",f"127.0.0.1:{setup.port}","--web-dir",str(args.web)]))
        wait(lambda:setup.socket.exists(),30)
        for agent in configs:
            processes.append(setup.start(("worker-recheck-" if args.reuse else "worker-")+agent,[str(args.binary),"worker","run","--config",str(configs[agent])]))
            wait(lambda:api("/api/console/v1/attach?agent_id="+agent).get("worker_status")=="online",90)
            setup.cli("resume-"+agent,["agent","resume",agent,"--no-open","--wait","3m"])
            if not args.reuse:
                tid=dispatch(agent,"Remember the exact continuity marker OAX_RESIDENT_MEMORY. Do not use tools. Reply exactly OAX_RESIDENT_MEMORY.")
                require(settled(agent,tid)["task"]["status"]=="succeeded", "initialization failed")
        states={a:json.loads((root/"profile/workers/codex"/a/"state.json").read_text()) for a in configs}
        result["initial_threads"]={a:s["thread_id"] for a,s in states.items()}
        with sqlite3.connect((root/"profile/data/openagentx.db").as_uri()+"?mode=ro",uri=True) as db:
            result["agent_sessions_rows"]=db.execute("select count(*) from agent_sessions").fetchone()[0]
        require(result['agent_sessions_rows']==0,'fixture must exercise v7 session fallback')
        # Observe the official remote TUI through a PTY; only terminal startup
        # prompts are handled here. All task input uses the control API.
        front=pexpect.spawn(str(args.binary),["agent","open","inquiry-b","--native"],env=setup.env,cwd=str(root/"inquiry-b"),encoding="utf-8",codec_errors="replace",dimensions=(42,150),timeout=1)
        stop_reader=threading.Event(); text=[]
        def reader():
            while not stop_reader.is_set():
                try:
                    s=front.read_nonblocking(65536,timeout=.5);text.append(s)
                    if "\x1b[6n" in s:front.send("\x1b[1;1R")
                    if "Hooks need review" in "".join(text) and not getattr(front,"hooks_skipped",False):
                        front.hooks_skipped=True
                        front.send("\x1b") # isolated startup: continue without trusting hooks
                except pexpect.TIMEOUT:continue
                except pexpect.EOF:break
        reader_thread=threading.Thread(target=reader,daemon=True);reader_thread.start()
        wait(lambda:"OpenAI Codex" in "".join(text),60)
        if args.reuse:
            prev=json.loads((root/"evidence/normal.json").read_text())
            normal=subprocess.CompletedProcess(prev["argv"],prev["exit"],prev["stdout"],prev["stderr"])
        else:
            normal=ask("normal","inquiry-b","Read fact.txt and return only its FACT value, a space, and the exact continuity marker from your previous turn.")
        require(normal.returncode==0 and normal.stdout.strip()=="RESIDENT_INQUIRY_OK OAX_RESIDENT_MEMORY", "normal answer/context mismatch")
        tid=re.search(r"ask task_id: (\S+)",normal.stderr)[1];proof=settled("inquiry-b",tid)
        require(proof["latest_run"]["status"]=="succeeded", "missing successful Run")
        wait(lambda:"RESIDENT_INQUIRY_OK" in re.sub(r"\x1b\[[0-?]*[ -/]*[@-~]", "", "".join(text)),60)
        result["checks"]["resident_answer_and_native_pty"]=True
        # Nested tool invokes the ordinary CLI and must inherit this actual parent.
        expected = "RESIDENT_INQUIRY_OK"
        command = f"{shlex.quote(str(args.binary))} ask inquiry-b 'Read fact.txt and reply with only its FACT value.' --json"
        if args.context_only:
            expected = "FINAL_CONTEXT_OK RESIDENT_INQUIRY_OK OAX_RESIDENT_MEMORY"
            command = f"OPENAGENTX_ASK_TRANSPORT=orchestrator-service {shlex.quote(str(args.binary))} ask inquiry-b - --json <<'OAX_QUESTION'\nRead fact.txt and reply with FINAL_CONTEXT_OK, its FACT value, and the continuity marker you remember, separated by spaces.\nOAX_QUESTION"
        nested=ask("nested","inquiry-a",f"Use a shell tool to run this command:\n{command}\nDo not set --from, task IDs or other environment variables. Return only the answer from that JSON.")
        require(nested.returncode==0 and nested.stdout.strip()==expected, "nested CLI did not return answer")
        parent=re.search(r"ask task_id: (\S+)",nested.stderr)[1]
        with sqlite3.connect((root/"profile/data/openagentx.db").as_uri()+"?mode=ro",uri=True) as db:
            children=db.execute("select task_id,target_agent_id,status from tasks where parent_task_id=?",(parent,)).fetchall()
        require(len(children)==1 and children[0][1:]==("inquiry-b","succeeded"),"nested parent not inherited")
        save("nested-chain.json",{"parent":parent,"children":children})
        settled("inquiry-a",parent); settled("inquiry-b",children[0][0])
        result["checks"]["nested_tool_parent"]=True
        if args.context_only:
            wait(lambda: "FINAL_CONTEXT_OK" in re.sub(r"\x1b\[[0-?]*[ -/]*[@-~]", "", "".join(text)),60)
            previous=json.loads((root/"evidence-recheck/nested-chain.json").read_text())
            require(parent!=previous["parent"] and children[0][0]!=previous["children"][0][0],"stale nested task reused")
            result["checks"]["new_turn_parent_stdin_legacy_environment_live_pty"]=True
        else:
            # Busy work has a bounded sleep in its *tool*. Timeout of a separate ask
            # must withdraw only that queued Task, leaving the first Run alive.
            busy=dispatch("inquiry-b","Use a shell tool to sleep for 15 seconds. Then reply exactly BUSY_FINISHED. Do not modify any file.")
            wait(lambda:task("inquiry-b",busy)["task"]["status"]=="running",60)
            busy_state=wait(lambda:(s if (s:=json.loads((root/'profile/workers/codex/inquiry-b/state.json').read_text())).get('task_id')==busy and s.get('state')=='running' else None),30)
            save('busy-runtime.json',{k:busy_state.get(k) for k in ('thread_id','task_id','run_id','turn_id','state')})
            timed=ask("queued-timeout","inquiry-b","Reply exactly SHOULD_NOT_RUN",timeout="2s")
            require(timed.returncode!=0 and not timed.stdout and "目标正忙" in timed.stderr,"queued timeout contract")
            canceled=re.search(r"ask task_id: (\S+)",timed.stderr)[1]
            require(settled("inquiry-b",canceled)["task"]["status"]=="canceled" and not run_proof(canceled)['runs'],"queued task not canceled before execution")
            queued=ask("busy-queue","inquiry-b","Reply exactly QUEUE_FINISHED")
            require(queued.returncode==0 and queued.stdout.strip()=="QUEUE_FINISHED" and '目标正忙，排队等待中' in queued.stderr,"busy query stdout/stderr contract")
            require(any(o['key'][0]=='queued' for o in queued.observations),'positive ask not observed queued')
            qid=re.search(r"ask task_id: (\S+)",queued.stderr)[1]
            settled('inquiry-b',qid);qproof=run_proof(qid)
            require(len(qproof['runs'])==1 and qproof['runs'][0][1]=='succeeded' and not qproof['cancel_events'],'queued ask not exactly once')
            save('busy-queue-proof.json',qproof)
            wait(lambda:'QUEUE_FINISHED' in re.sub(r"\x1b\[[0-?]*[ -/]*[@-~]",'', ''.join(text)),15)
            require(settled("inquiry-b",busy)["task"]["status"]=="succeeded","busy Run was interrupted")
            result["checks"]["busy_queue_and_queued_timeout"]=True
            running=ask("running-timeout","inquiry-b","Use a shell tool to sleep for 8 seconds. Then reply exactly RUNNING_FINISHED. Do not modify any file.",timeout="4s")
            require(running.returncode!=0 and not running.stdout,"running timeout stdout")
            rid=re.search(r"ask task_id: (\S+)",running.stderr)[1]
            timed_snapshot=task('inquiry-b',rid);save('running-at-timeout.json',timed_snapshot)
            require(timed_snapshot['task']['status']=='running','timeout did not occur during running')
            runtime_state=json.loads((root/'profile/workers/codex/inquiry-b/state.json').read_text())
            safe_state={k:runtime_state.get(k) for k in ('thread_id','task_id','run_id','turn_id','state')}
            save('runtime-at-timeout.json',safe_state)
            require(safe_state['task_id']==rid and safe_state['thread_id']==result['initial_threads']['inquiry-b'] and safe_state['state']=='running','Runtime was not active in original thread at timeout')
            before_run=run_proof(rid)
            require(len(before_run['runs'])==1,'missing original run at timeout')
            final=settled("inquiry-b",rid);after_run=run_proof(rid)
            require(final["task"]["status"]=="succeeded" and after_run['runs']==[(before_run['runs'][0][0],'succeeded')] and not after_run['cancel_events'],"running query was canceled/replayed")
            require('RUNNING_FINISHED' in json.dumps(final),'running result unavailable')
            save('running-timeout-proof.json',{'before':before_run,'after':after_run})
            wait(lambda:'RUNNING_FINISHED' in re.sub(r"\x1b\[[0-?]*[ -/]*[@-~]",'', ''.join(text)),15)
            result["checks"]["running_timeout_no_kill"]=True
            before=count_tasks()
            missing=ask("unknown","missing-agent","question")
            selfask=ask("self","inquiry-b","question",extra=["--from","inquiry-b"])
            require(missing.returncode!=0 and selfask.returncode!=0 and not missing.stdout and not selfask.stdout and count_tasks()==before,"negative ask inserted work")
            result["checks"]["unknown_self_no_enqueue"]=True
        for agent in configs:
            state=json.loads((root/"profile/workers/codex"/agent/"state.json").read_text())
            require(state["thread_id"]==result["initial_threads"][agent],"thread replaced")
            require((root/agent/"fact.txt").read_text()=="SCHEMA_VERSION=7\nFACT=RESIDENT_INQUIRY_OK\n","workspace changed")
            require(api('/api/console/v1/attach?agent_id='+agent).get('worker_status')=='online','Worker no longer resident')
        result['checks']['same_threads_workspace_and_resident_workers']=True
        result["status"]="passed"
    except Exception as e:
        result["status"]="failed";result["error"]=str(e).replace(setup.password,"[REDACTED]")[:600]
    finally:
        if front is not None:
            stop_reader.set();reader_thread.join(timeout=2)
            (setup.out/"native.pty.txt").write_text("".join(text).replace(setup.password,"[REDACTED]"))
            front.terminate(force=True)
        for p in reversed(processes):
            if p.poll() is None:
                p.terminate()
                try:p.wait(timeout=20)
                except subprocess.TimeoutExpired:p.kill();p.wait(timeout=10)
        copied_auth = root / "codex-home/auth.json"
        if copied_auth.exists(): copied_auth.unlink()
        if model_fixture is not None: model_fixture.close()
        result["candidate_sha256"]=hashlib.sha256(args.binary.read_bytes()).hexdigest()
        result["codex_version"]=subprocess.check_output(["codex","--version"],text=True).strip()
        save("result.json",result)
        print(json.dumps(result,ensure_ascii=False),flush=True)
    return 0 if result["status"]=="passed" else 1

if __name__=="__main__":
    p=argparse.ArgumentParser();p.add_argument("--success-wait",type=int,default=180,help="positive model/queue wait budget in seconds; negative 2s/4s cases are fixed");p.add_argument("--context-only",action="store_true",help="with --reuse, verify final candidate new-turn nested stdin/JSON and live PTY only");p.add_argument("--reuse",action="store_true");p.add_argument("--root",type=Path,required=True);p.add_argument("--binary",type=Path,required=True);p.add_argument("--web",type=Path,required=True);p.add_argument("--runtime-env",type=Path);p.add_argument("--codex-auth",type=Path);p.add_argument('--model-fixture',action='store_true',help='real Codex with deterministic loopback model and real tools; no credentials')
    args=p.parse_args()
    if args.success_wait<=0 or args.success_wait>600:p.error("--success-wait must be 1..600")
    if args.context_only and not args.reuse:p.error("--context-only requires --reuse")
    if args.model_fixture and (args.reuse or args.runtime_env or args.codex_auth):p.error('--model-fixture requires a fresh profile without host credentials/environment')
    if not args.model_fixture and not (args.runtime_env and args.codex_auth):p.error('live model requires --runtime-env and --codex-auth')
    sys.exit(main(args))
