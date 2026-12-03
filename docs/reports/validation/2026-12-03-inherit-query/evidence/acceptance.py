#!/usr/bin/env python3
"""Independent, single-query G1 apply -> ordinary G2 restart acceptance.

Uses only a new private profile. No production service manager or native TUI.
The binary hash must be supplied by the coordinating agent before execution.
"""
import argparse
import datetime
import hashlib
import http.client
import http.cookies
import json
import os
from pathlib import Path
import secrets
import shlex
import shutil
import signal
import socket
import sqlite3
import subprocess
import sys
import time
import yaml


def now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat()


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def require(condition, text):
    if not condition:
        raise RuntimeError(text)


def safe_policy(policy):
    result = dict(policy or {})
    proof = result.pop("inherit_evidence", "")
    result["inherit_evidence_present"] = bool(proof)
    if proof:
        result["inherit_evidence_sha256"] = hashlib.sha256(proof.encode()).hexdigest()
    return result


def safe_binding(binding):
    result = dict(binding)
    result["inherit_policy"] = safe_policy(result.get("inherit_policy"))
    return result


def execute(args):
    os.umask(0o077)
    require(sha(args.binary) == args.sha256, "candidate SHA differs from the authorized candidate")
    require(not args.profile.exists(), "profile must be a new private path")
    sys.path.insert(0, str(args.repo / "scripts/validation"))
    from codex_local_setup import Setup
    setup = Setup(args)
    setup.aid = "inherit-query-" + secrets.token_hex(4)
    setup.env = {k:v for k,v in setup.env.items() if k not in {"TMUX", "TMUX_PANE", "CODEX_THREAD_ID", "CODEX_SESSION_ID"}}
    owned = []
    report = {"started_at":now(), "passed":False, "candidate_sha256":args.sha256,
              "harness_sha256":sha(__file__), "source_commit":args.commit,
              "agent_id":setup.aid, "profile":str(setup.root),
              "scope":"real isolated v7 daemon and Codex Worker; G1 explicit inherit apply, G2 ordinary restart, exactly one CLI query; no native TUI or production endpoints"}
    def save(name, value):
        (setup.out / name).write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n")
    def cli(label, argv, timeout=180):
        result = subprocess.run([str(args.binary),*argv], env=setup.env, cwd=str(setup.root),
                                capture_output=True, text=True, timeout=timeout)
        save(label+".json", {"at":now(), "argv":argv, "exit_code":result.returncode,
                             "stdout":result.stdout.replace(setup.password,"[REDACTED]"),
                             "stderr":result.stderr.replace(setup.password,"[REDACTED]")})
        require(result.returncode == 0, label+" returned nonzero; see redacted CLI evidence")
        return result
    def uds(path):
        conn = http.client.HTTPConnection("unix", timeout=10)
        conn.sock = socket.socket(socket.AF_UNIX,socket.SOCK_STREAM)
        conn.sock.settimeout(10)
        conn.sock.connect(str(setup.socket))
        try:
            conn.request("GET",path)
            response=conn.getresponse();data=response.read()
            require(response.status==200,"UDS HTTP "+str(response.status)+" "+path)
            return json.loads(data)
        finally:conn.close()
    cookie = ""
    def web(path, body=None):
        nonlocal cookie
        conn=http.client.HTTPConnection("127.0.0.1",setup.port,timeout=15)
        try:
            headers={"Content-Type":"application/json"}
            if cookie:headers["Cookie"]=cookie
            conn.request("POST" if body is not None else "GET",path,
                         body=None if body is None else json.dumps(body),headers=headers)
            response=conn.getresponse();data=response.read()
            if path=="/api/auth/v1/login":
                parsed=http.cookies.SimpleCookie()
                for key,value in response.getheaders():
                    if key.lower()=="set-cookie":parsed.load(value)
                cookie="; ".join(key+"="+item.value for key,item in parsed.items())
            require(response.status==200,"Web HTTP "+str(response.status)+" "+path)
            return json.loads(data)
        finally:conn.close()
    def attach():return uds("/api/console/v1/attach?agent_id="+setup.aid)
    def binding():
        choices=[b for b in web("/api/observe/v1/network-profiles")["bindings"]
                 if b["agent_id"]==setup.aid and b["backend_id"]=="codex"]
        require(len(choices)==1,"expected exactly one inherit binding")
        return choices[0]
    def stop(process,label):
        if process.poll() is None:
            os.killpg(process.pid,signal.SIGTERM)
            try:process.wait(timeout=30)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid,signal.SIGKILL);process.wait()
        save(label+"-stop.json",{"at":now(),"pid":process.pid,"exit_code":process.returncode})
        return process.returncode
    try:
        home=setup.root/"codex-home";home.mkdir(mode=0o700)
        shutil.copyfile(args.codex_auth,home/"auth.json");(home/"auth.json").chmod(0o600)
        (home/"config.toml").write_text('model = "gpt-6-astra"\nmodel_reasoning_effort = "high"\napproval_policy = "never"\n')
        setup.env["CODEX_HOME"]=str(home)
        workspace=setup.root/"workspace";workspace.mkdir()
        (workspace/"ROLE.md").write_text("You are a one-shot isolated network-restart acceptance Agent. Never use tools, read files, send messages, or modify anything. Answer only the supplied arithmetic question in its exact format.\n")
        setup.cli("01-join",["agent","join","--id",setup.aid,"--name","inherit restart query","--workspace",str(workspace),"--role",str(workspace/"ROLE.md"),"--model","gpt-6-astra","--prepare"])
        setup.cli("02-init",["init"])
        cfg=setup.root/"profile/workers"/(setup.aid+".yaml")
        config=yaml.safe_load(cfg.read_text())
        require(config["runtime_backends"][0].get("network",{}).get("mode","inherit")=="inherit","fixture is not inherit")
        setup.cli("03-identity",["agent","apply","--file",str(cfg.parent/"identities"/(setup.aid+".yaml"))])
        daemon=setup.start("daemon",[str(args.binary),"serve","--http-addr","127.0.0.1:"+str(setup.port),"--web-dir",str(args.web)])
        owned.append((daemon,"daemon"));setup.wait(lambda:setup.socket.exists())
        for line in cfg.with_suffix(".env").read_text().splitlines():
            if line.strip() and not line.startswith("#"):
                fields=shlex.split(line);require(len(fields)==1,"invalid generated fixture env")
                key,value=fields[0].split("=",1);setup.env[key]=value
        worker1=setup.start("worker-g1",[str(args.binary),"worker","run","--config",str(cfg)])
        owned.append((worker1,"worker-g1"))
        setup.wait(lambda:attach().get("worker_status")=="online",90)
        web("/api/auth/v1/login",{"username":"owner","password":setup.password})
        cli("04-baseline-resume",["agent","resume",setup.aid,"--no-open","--wait","3m"])
        g1=attach();b1=binding()
        require(g1["readiness"]["ready"] and b1["mode"]=="inherit" and b1["desired_status"]=="applied","G1 not actually applied")
        require(b1.get("inherit_policy",{}).get("inherit_evidence"),"G1 lacks local inherit evidence")
        save("g1.json",{"attach":g1,"binding":safe_binding(b1)})
        require(stop(worker1,"worker-g1")==0,"G1 ordinary stop was not clean")
        # Critical regression route: no second resume/test/publish invocation.
        worker2=setup.start("worker-g2",[str(args.binary),"worker","run","--config",str(cfg)])
        owned.append((worker2,"worker-g2"))
        def new_ready():
            current=attach()
            return current if current.get("generation",0)>g1["generation"] and current.get("readiness",{}).get("ready") else None
        g2=setup.wait(new_ready,120);b2=binding()
        require(g2["generation"]==g1["generation"]+1 and g2["worker_instance_id"]!=g1["worker_instance_id"],"ordinary restart did not establish next generation")
        for key in ["mode","version","policy_version","manifest_digest","runtime_identity","inherit_policy"]:
            require(b2.get(key)==b1.get(key),"restart altered published binding field "+key)
        require(b2["applied_worker_id"]==g2["worker_instance_id"] and b2["applied_generation"]==g2["generation"],"G2 did not own applied binding")
        save("g2.json",{"attach":g2,"binding":safe_binding(b2),"resume_after_restart":False})
        dbpath=setup.root/"profile/data/openagentx.db"
        def database():return sqlite3.connect("file:"+str(dbpath)+"?mode=ro",uri=True)
        with database() as db:
            require(db.execute("SELECT version FROM schema_meta").fetchone()[0]==7,"fixture schema is not v7")
            require(db.execute("SELECT COUNT(*) FROM tasks").fetchone()[0]==0,"fixture already has model tasks")
            registration=json.loads(db.execute("SELECT network_json FROM runtime_backend_registrations WHERE worker_instance_id=? AND backend_id='codex'",(g2["worker_instance_id"],)).fetchone()[0])
        require(registration.get("inherit_evidence")==b1["inherit_policy"]["inherit_evidence"],"registered G2 proof differs")
        save("g2-registration-network.json",safe_policy(registration))
        nonce=secrets.token_hex(6);expected="INHERIT_RESTART_"+nonce+"=408"
        query=setup.root/"question.txt";query.write_text("Do not use any tools. What is 17 multiplied by 24? Reply exactly INHERIT_RESTART_"+nonce+"=<answer> with no extra text.\n")
        key="inherit-restart-query-"+nonce
        receipt=json.loads(cli("05-dispatch",["dispatch",setup.aid,"@"+str(query),"--intent","query","--key",key]).stdout)
        task=receipt["task_id"];report["task_id"]=task
        cli("06-task-wait",["task","wait",setup.aid,task,"--timeout","5m"],timeout=330)
        detail=web("/api/observe/v1/tasks/"+task)
        save("task-detail.json",detail)
        require(detail["task"]["status"]=="succeeded" and detail["task"].get("result","").strip()==expected,"query reply or Task terminal differs")
        require(len(detail["run_attempts"])==1,"query created more than one Run")
        run=detail["run_attempts"][0];runid=run["run_id"]
        require(run["status"]=="succeeded" and run["worker_instance_id"]==g2["worker_instance_id"],"Run did not succeed on G2")
        require(detail.get("events"),"formal task Journal is missing")
        save("run-detail.json",web("/api/observe/v1/run-attempts/"+runid))
        with database() as db:
            row=db.execute("SELECT resolved_execution_json,result_json FROM run_attempts WHERE run_id=?",(runid,)).fetchone()
            frozen=json.loads(row[0])["spec"]["network"];result=json.loads(row[1])
            counts={table:db.execute("SELECT COUNT(*) FROM "+table).fetchone()[0] for table in ["tasks","run_attempts"]}
        require(not frozen.get("inherit_evidence"),"frozen execution unexpectedly includes local evidence")
        for field,expected_field in [("mode","mode"),("policy_version","policy_version"),("manifest_digest","manifest_digest"),("runtime_identity","runtime_identity")]:
            require(frozen.get(field)==b2.get(expected_field),"frozen published network differs: "+field)
        require(frozen["binding_revision"]==b2["version"] and counts=={"tasks":1,"run_attempts":1},"frozen version or model budget differs")
        save("frozen-network.json",{"network":safe_policy(frozen),"task_run_count":counts,"provider_session_id":result.get("provider_session_id"),"provider_turn_id":result.get("provider_turn_id")})
        report.update(passed=True,run_id=runid,reply=detail["task"]["result"],g1_instance=g1["worker_instance_id"],g1_generation=g1["generation"],g2_instance=g2["worker_instance_id"],g2_generation=g2["generation"],unchanged_binding_version=b2["version"],unchanged_policy_version=b2["policy_version"],frozen_local_evidence_absent=True,task_run_count=counts,post_restart_resume=False)
    except Exception as error:
        report.update(error_type=type(error).__name__,error=str(error).replace(setup.password,"[REDACTED]")[:300])
    finally:
        codes={}
        for process,label in reversed(owned):
            codes[label]=stop(process,label)
        (setup.root/"codex-home/auth.json").unlink(missing_ok=True)
        report.update(finished_at=now(),owned_exit_codes=codes,temporary_auth_removed=not(setup.root/"codex-home/auth.json").exists())
        report["passed"]=report["passed"] and all(code==0 for code in codes.values())
        save("result.json",report)
        print(json.dumps({"report":str(setup.out/"result.json"),"passed":report["passed"]}))
    return 0 if report["passed"] else 1


if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    for name in ["binary","repo","web","profile","evidence","codex-auth"]:
        parser.add_argument("--"+name,type=Path,required=True)
    parser.add_argument("--sha256",required=True)
    parser.add_argument("--commit",required=True)
    raise SystemExit(execute(parser.parse_args()))
