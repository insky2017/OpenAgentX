#!/usr/bin/env python3
"""Real isolated daemon + Worker restart; no host services, tmux or credentials.

Official Codex executes one task against the resident deterministic model fixture.
The caller must provide a new private root and a candidate binary.
"""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import subprocess
import time
import uuid

import pexpect
import yaml
from resident_model_fixture import ModelFixture


def main(a):
    os.umask(0o077)
    root=a.root.resolve();root.mkdir(parents=True,exist_ok=False)
    for name in ('home','profile','workspace','codex-home','web'):(root/name).mkdir()
    binary=a.binary.resolve(strict=True)
    socket_path=Path('/tmp')/('oax-drain-'+secrets.token_hex(5)+'.sock')
    env={k:v for k,v in os.environ.items() if 'proxy' not in k.lower() and not k.startswith(('OPENAGENTX_','OAX_','CODEX_','AGY_','OPENAI_','TMUX','DBUS_'))}
    env.update(HOME=str(root/'home'),OPENAGENTX_HOME=str(root/'profile'),OPENAGENTX_SOCKET_PATH=str(socket_path),CODEX_HOME=str(root/'codex-home'),TERM='xterm-256color')
    model=ModelFixture(root/'model-fixture.json')
    env['OPENAI_BASE_URL']=model.base_url
    (root/'codex-home/config.toml').write_text('model = "gpt-6-astra"\nmodel_reasoning_effort = "high"\napproval_policy = "never"\nsandbox_mode = "danger-full-access"\nmodel_provider = "fixture"\n[model_providers.fixture]\nname = "isolated deterministic model"\nbase_url = '+json.dumps(model.base_url)+'\nwire_api = "responses"\nrequires_openai_auth = false\nsupports_websockets = false\n')
    (root/'workspace/fact.txt').write_text('FACT=RESIDENT_INQUIRY_OK\n')
    password=secrets.token_urlsafe(28)
    processes=[];w=None;result={'status':'running','rounds':[],'binary_sha256':hashlib.sha256(binary.read_bytes()).hexdigest(),'production_touched':False}
    def save(): (root/'result.json').write_text(json.dumps(result,indent=2)+'\n')
    def start(label,argv):
        with (root/(label+'.stdout')).open('wb') as out,(root/(label+'.stderr')).open('wb') as err:
            p=subprocess.Popen(argv,env=env,stdout=out,stderr=err,start_new_session=True)
        processes.append(p);return p
    def stop(p):
        if p.poll() is None:
            p.terminate()
            try:p.wait(timeout=8)
            except subprocess.TimeoutExpired:os.killpg(p.pid,signal.SIGKILL);p.wait(timeout=3)
    def api(path,body=None):
        conn=http.client.HTTPConnection('unix',timeout=4)
        conn.sock=socket.socket(socket.AF_UNIX,socket.SOCK_STREAM);conn.sock.settimeout(4);conn.sock.connect(str(socket_path))
        try:
            headers={'Content-Type':'application/json'}
            if body is not None:
                body.setdefault('meta',{}).setdefault('idempotency_key',uuid.uuid4().hex)
                headers['Idempotency-Key']=body['meta']['idempotency_key']
            conn.request('GET' if body is None else 'POST',path,None if body is None else json.dumps(body),headers)
            response=conn.getresponse();raw=response.read()
            if response.status!=200:raise RuntimeError(f'{path}: HTTP {response.status}')
            return json.loads(raw)
        finally:conn.close()
    def wait(fn,seconds=30):
        until=time.monotonic()+seconds
        while time.monotonic()<until:
            try:value=fn()
            except (ConnectionError,OSError,http.client.HTTPException):value=None
            if value:return value
            time.sleep(.1)
        raise TimeoutError('isolated checkpoint deadline')
    def attach():return api('/api/console/v1/attach?agent_id=drain-agent')
    def cli(label,args):
        p=subprocess.run([str(binary),*args],env=env,capture_output=True,text=True,timeout=30)
        (root/(label+'.json')).write_text(json.dumps({'argv':args,'exit_code':p.returncode,'stdout':p.stdout,'stderr':p.stderr},ensure_ascii=False,indent=2)+'\n')
        if p.returncode:raise RuntimeError(label+' failed')
    def daemon(label):
        with socket.socket() as s:s.bind(('127.0.0.1',0));port=s.getsockname()[1]
        return start(label,[str(binary),'serve','--http-addr','127.0.0.1:'+str(port),'--web-dir',str(root/'web')])
    try:
        init=pexpect.spawn(str(binary),['init'],env=env,encoding='utf-8',timeout=30)
        for _ in range(2):init.expect(r'(?i)(?:password[^:\r\n]*|[^:\r\n]*密码[^:\r\n]*)[:：]');init.sendline(password)
        init.expect(pexpect.EOF);init.close()
        if init.exitstatus!=0:raise RuntimeError('init failed')
        d=daemon('daemon-0');wait(lambda:socket_path.exists() and api('/api/observe/v1/agents'))
        cli('create',['agent','create','--id','drain-agent','--workspace',str(root/'workspace'),'--role','Own this isolated daemon reconnect verification. Read fact.txt when asked.','--runtime','codex','--model','gpt-6-astra','--json'])
        config=root/'profile/workers/drain-agent.yaml'
        cfg=yaml.safe_load(config.read_text());cfg.update(mailbox_wait='12s',control_wait='12s',heartbeat_interval='500ms')
        config.write_text(yaml.safe_dump(cfg));config.chmod(0o600)
        w=start('worker',[str(binary),'worker','run','--config',str(config)])
        initial=wait(lambda:(x if (x:=attach()).get('worker_status')=='online' else None))
        test=api('/api/control/v1/network-bindings/mode/tests',{'agent_id':'drain-agent','backend_id':'codex','mode':'inherit','worker_instance_id':initial['worker_instance_id'],'generation':initial['generation'],'meta':{'expected_version':0}})
        receipt=test['receipt'];receipt=json.loads(receipt) if isinstance(receipt,str) else receipt
        test_id=receipt['test_id']
        wait(lambda:any(x['test_id']==test_id and x['state']=='succeeded' for x in api('/api/observe/v1/network-profiles?agent_id=drain-agent')['mode_tests']))
        api('/api/control/v1/network-bindings/mode/publish',{'test_id':test_id,'worker_instance_id':initial['worker_instance_id'],'generation':initial['generation'],'meta':{'expected_version':0}})
        wait(lambda:any(x['desired_status']=='applied' for x in api('/api/observe/v1/network-profiles?agent_id=drain-agent')['bindings']))
        for n in range(a.rounds):
            # Mailbox/control long polls are 12 seconds. The deterministic UDS
            # integration separately synchronizes exactly at idle subscription.
            time.sleep(1)
            before=attach();old_pid=d.pid;started=time.monotonic()
            d.terminate();d.wait(timeout=6)
            elapsed=time.monotonic()-started
            if d.returncode!=0 or elapsed>=5 or w.poll() is not None:raise RuntimeError('graceful shutdown lost Worker or exceeded grace')
            # Hold the daemon absent across multiple heartbeat periods so the
            # Worker must exercise safe connect-failure recovery, not just a
            # fast listener replacement. This remains inside its 30s lease.
            time.sleep(2)
            if w.poll() is not None:raise RuntimeError('Worker exited during daemon outage')
            d=daemon('daemon-'+str(n+1))
            after=wait(lambda:(x if (x:=attach()).get('last_heartbeat_at','')>before['last_heartbeat_at'] else None))
            if w.poll() is not None or after['worker_instance_id']!=initial['worker_instance_id'] or after['generation']!=initial['generation'] or after['worker_status']!='online':raise RuntimeError('restart changed Worker identity or availability')
            result['rounds'].append({'old_daemon_pid':old_pid,'new_daemon_pid':d.pid,'shutdown_seconds':round(elapsed,3),'daemon_absent_seconds':2,'worker_pid':w.pid,'worker_instance_id':after['worker_instance_id'],'generation':after['generation'],'new_heartbeat_observed':True});save()
        task=api('/api/control/v1/tasks',{'target_agent_id':'drain-agent','organization_id':'default','dispatch_mode':'coordinated','intent':'query','content':'Read fact.txt and reply with only its FACT value.'})['task_id']
        end=wait(lambda:(x if (x:=api('/api/console/v1/agents/drain-agent/tasks/'+task))['task']['status'] in ('succeeded','failed','uncertain','canceled') else None),90)
        if end['task']['status']!='succeeded' or end['task'].get('result','').strip()!='RESIDENT_INQUIRY_OK' or w.poll() is not None:raise RuntimeError('post-restart real task failed')
        run=end['latest_run']
        if run['worker_instance_id']!=initial['worker_instance_id'] or run['worker_generation']!=initial['generation']:raise RuntimeError('post-restart task changed Worker identity')
        result.update(status='PASS',post_restart_task={'task_id':task,'run_id':run['run_id'],'status':'succeeded','result':'RESIDENT_INQUIRY_OK','worker_instance_id':run['worker_instance_id'],'generation':run['worker_generation']},worker_pid=w.pid,official_codex_version=subprocess.check_output(['codex','--version'],env=env,text=True).strip())
    except Exception as e:
        result.update(status='FAIL',error=type(e).__name__+': '+str(e));raise
    finally:
        if w is not None:stop(w)
        for p in reversed(processes):
            if p is not w:stop(p)
        model.close()
        result['cleanup']=[{'pid':p.pid,'exit_code':p.poll()} for p in processes];save()
        if socket_path.exists():socket_path.unlink()

if __name__=='__main__':
    p=argparse.ArgumentParser();p.add_argument('--binary',type=Path,required=True);p.add_argument('--root',type=Path,required=True);p.add_argument('--rounds',type=int,default=2);main(p.parse_args())
