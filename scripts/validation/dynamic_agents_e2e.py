#!/usr/bin/env python3
"""Real isolated daemon/Worker/Codex/HTTPS dynamic Agent acceptance.

Only the Responses model and host service manager transport are fixtures. The
CLI, registration, Worker, tools, tasks, sessions, journal and browser are real.
Run only on an owned candidate, never an installed user profile.
"""
from contextlib import closing
import argparse
import hashlib
import http.client
import http.server
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import socket
import sqlite3
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import uuid
import yaml

import pexpect
from codex_local_setup import Setup
from resident_model_fixture import ModelFixture


def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def main(a):
    os.umask(0o077)
    a.profile, a.evidence = a.root, a.root/'evidence'
    s = Setup(a)
    root, out = s.root, s.out
    profile=root/'fixture-home/.openagentx'
    dynamic_id='v-dynamic-'+uuid.uuid4().hex[:8]
    private_work=Path(tempfile.mkdtemp(prefix='oax-v-dynamic-work-'))
    result = {'status':'running','scope':'real isolated CLI/daemon/Worker/official Codex/HTTPS/Chromium; deterministic model and private process service adapter',
              'binary_sha256':sha(a.binary),'checks':{},'commands':[]}
    processes, browser, tls, model = [], None, None, None
    secrets = [s.password]

    def save(name, data):
        def redact(value):
            if isinstance(value,dict):
                return {k:('[REDACTED]' if re.search(r'password|token|cookie|csrf|fencing|authorization|secret',k,re.I) else redact(v)) for k,v in value.items()}
            if isinstance(value,list):return [redact(v) for v in value]
            return value
        text = json.dumps(redact(data),ensure_ascii=False,indent=2)
        for value in secrets:
            text = text.replace(value,'[REDACTED]')
        (out/name).write_text(text+'\n')

    def require(ok, name, **details):
        result['checks'][name] = {'passed':bool(ok),**details}
        if not ok:
            raise AssertionError(name)

    def wait(fn, seconds=90):
        deadline = time.monotonic()+seconds
        while time.monotonic()<deadline:
            if value := fn():
                return value
            time.sleep(.4)
        raise TimeoutError('isolated checkpoint deadline')

    def run(label, args, timeout=180):
        argv = [str(installed), *map(str,args)]
        r = subprocess.run(argv,env=s.env,cwd=root,capture_output=True,text=True,timeout=timeout)
        entry = {'argv':argv,'exit_code':r.returncode,'stdout':r.stdout,'stderr':r.stderr,'timeout_seconds':timeout}
        save(label+'.json',entry)
        result['commands'].append({'label':label,'exit_code':r.returncode})
        require(r.returncode==0,label)
        return r

    def cli(label,args):
        child=pexpect.spawn(str(installed),list(map(str,args)),env=s.env,cwd=str(root),encoding='utf-8',timeout=40,dimensions=(36,130))
        transcript=[]
        try:
            while True:
                which=child.expect([r'(?i)password[^:\r\n]*:',r'密码[^：\r\n]*：',r'(?i)username:',pexpect.EOF,pexpect.TIMEOUT])
                transcript.append(child.before)
                if which in (0,1):child.sendline(s.password)
                elif which==2:child.sendline('owner')
                elif which==3:break
                else:raise TimeoutError(label)
        finally:
            if child.isalive():child.terminate(force=True)
            child.close()
            save(label+'.json',{'argv':[str(installed),*map(str,args)],'exit_code':child.exitstatus,'transcript':''.join(transcript)})
        require(child.exitstatus==0,label)

    def api(path, body=None, headers=None, want=200, tcp=False):
        if tcp:
            conn = http.client.HTTPConnection('127.0.0.1',s.port,timeout=10)
        else:
            conn = http.client.HTTPConnection('unix',timeout=10)
            conn.sock = socket.socket(socket.AF_UNIX,socket.SOCK_STREAM)
            conn.sock.settimeout(10);conn.sock.connect(str(s.socket))
        hd = {'Content-Type':'application/json',**(headers or {})}
        if body is not None and path not in ('/api/auth/v1/cli/login','/api/auth/v1/login','/api/control/v1/agents/register'):
            body.setdefault('meta',{}).setdefault('idempotency_key','v-'+uuid.uuid4().hex)
            hd['Idempotency-Key']=body['meta']['idempotency_key']
        try:
            conn.request('GET' if body is None else 'POST',path,None if body is None else json.dumps(body),hd)
            r=conn.getresponse();raw=r.read()
            try:data=json.loads(raw) if raw else {}
            except ValueError:data={'error':raw.decode(errors='replace')}
            for key in ('token','csrf_token','session_token'):
                if data.get(key):secrets.append(data[key])
            if r.status!=want:
                raise AssertionError(f'{path}: HTTP {r.status}, expected {want}: '+str(data)[:250])
            return data
        finally:conn.close()

    def task(agent,tid):
        return api(f'/api/console/v1/agents/{agent}/tasks/{tid}')

    def settle(agent,tid):
        data=wait(lambda:(x if (x:=task(agent,tid))['task']['status'] in ('succeeded','failed','canceled','uncertain') else None),180)
        save(tid+'.json',data)
        require(data['task']['status']=='succeeded','task-'+tid)
        return data

    def counts():
        with closing(sqlite3.connect((profile/'data/openagentx.db').as_uri()+'?mode=ro',uri=True)) as db, db:
            return {table:db.execute('SELECT count(*) FROM '+table).fetchone()[0] for table in ('tasks','run_attempts','agent_sessions')}

    def start_worker(agent):
        p=s.start('worker-'+agent,[str(installed),'worker','run','--config',str(profile/'workers'/f'{agent}.yaml')])
        processes.append(p)
        wait(lambda:api('/api/console/v1/attach?agent_id='+agent).get('worker_status')=='online')
        run('resume-'+agent,['agent','resume',agent,'--no-open','--wait','2m'])
        return p

    def native(label,argv):
        before=counts();calls=len(model.records)
        child=pexpect.spawn(str(installed),list(map(str,argv)),env=s.env,cwd=str(private_work),encoding='utf-8',codec_errors='replace',dimensions=(42,150),timeout=1)
        text=[];deadline=time.monotonic()+120;seen=False
        try:
            while time.monotonic()<deadline:
                try:
                    chunk=child.read_nonblocking(65536,timeout=.5);text.append(chunk)
                    if '\x1b[6n' in chunk:child.send('\x1b[1;1R')
                    alltext=''.join(text)
                    if 'Hooks need review' in alltext and not getattr(child,'hooks_skipped',False):
                        child.hooks_skipped=True;child.send('\x1b')
                    if 'OpenAI Codex' in alltext:
                        seen=True;break
                except pexpect.TIMEOUT:continue
                except pexpect.EOF:break
            require(seen,label+'-official-tui')
            session=api('/api/console/v1/agents/v-open/session?backend_id=codex')
            state=json.loads((profile/'workers/codex/v-open/state.json').read_text())
            require(bool(state.get('thread_id')),label+'-state-thread')
            require(counts()['tasks']==before['tasks'] and counts()['run_attempts']==before['run_attempts'],label+'-no-task-or-run')
            require(len(model.records)==calls,label+'-no-model-post',requests_before=calls,requests_after=len(model.records))
            save(label+'-session.json',{'formal_session':session,'state':{k:state.get(k) for k in ('thread_id','task_id','run_id','state')},'counts_before':before,'counts_after':counts()})
            return state['thread_id']
        finally:
            if child.isalive():
                # Detach only this fixture's tmux client, retaining its resident
                # native pane for the next real open/profile-identity check.
                context=json.loads((root/'host-context.json').read_text())
                subprocess.run(['/usr/bin/tmux','-L',context['tmux_name'],'detach-client','-s','OAX'],capture_output=True,timeout=10)
                try:child.expect(pexpect.EOF,timeout=4)
                except pexpect.TIMEOUT:child.terminate(force=True)
            child.close()
            save(label+'-pty.json',{'argv':[str(installed),*map(str,argv)],'transcript':''.join(text),'exit_code':child.exitstatus,'signal':child.signalstatus})

    def install_adapter():
        context={'root':str(root),'home':str(fixture_home),'binary':str(installed),'profile':str(profile),'tmux_name':'oax-dynamic-v-'+uuid.uuid4().hex[:10]}
        (root/'host-context.json').write_text(json.dumps(context))
        s.env['OAX_DYNAMIC_HOST_CONTEXT']=str(root/'host-context.json')
        adapter=Path(__file__).with_name('dynamic_agents_host_adapter.py')
        for name in ('systemctl','systemd-run','tmux'):
            target=localbin/name;target.write_text(adapter.read_text());target.chmod(0o700)

    def open_sequence():
        first_open=['agent','create','--id','v-open','--name','V 首次原生','--workspace',str(private_work/'new-parent/v-open'),'--mkdir','--role','Isolated first native session; do not launch model work without an explicit request.','--summary','首次原生会话无模型验收','--model','gpt-6-astra','--runtime-binary',str(a.codex),'--capabilities','coding','--open','--json']
        first_thread=native('first-open',first_open)
        reopen_thread=native('reopen',['agent','open','v-open','--native'])
        require(reopen_thread==first_thread,'reopen-keeps-thread')
        open_entry=next(json.loads(line) for line in (root/'host-processes.jsonl').read_text().splitlines() if json.loads(line)['agent']=='v-open')
        proc=Path('/proc')/str(open_entry['pid'])
        require(proc.joinpath('stat').read_text().rsplit(')',1)[1].split()[19]==open_entry['starttime'],'owned-open-worker-before-restart')
        os.killpg(open_entry['pid'],signal.SIGTERM)
        wait(lambda:not proc.exists() or proc.joinpath('stat').read_text().rsplit(')',1)[1].split()[0]=='Z',20)
        start_worker('v-open')
        restarted_thread=native('restart-reopen',['agent','open','v-open','--native'])
        require(restarted_thread==first_thread,'restart-keeps-initial-thread')
        (private_work/'new-parent/v-open/fact.txt').write_text('FACT=RESIDENT_INQUIRY_OK\n')
        receipt=json.loads(run('native-first-task',['dispatch','v-open','Read fact.txt and reply with only its FACT value.','--intent','query']).stdout)
        settled=settle('v-open',receipt['task_id'])
        require(settled['task'].get('result','').strip()=='RESIDENT_INQUIRY_OK','native-first-task-result')
        state=json.loads((profile/'workers/codex/v-open/state.json').read_text())
        require(state.get('thread_id')==first_thread,'native-first-task-same-thread')

    try:
        s.env={k:v for k,v in s.env.items() if not k.startswith(('TMUX','DBUS_')) and not any(x in k.lower() for x in ('token','secret','password','cookie','credential'))}
        fixture_home=root/'fixture-home';fixture_home.mkdir()
        localbin=fixture_home/'.local/bin';localbin.mkdir(parents=True)
        installed=localbin/'openagentx';shutil.copyfile(a.binary,installed);installed.chmod(0o700)
        installed_web=root/'installed-web';shutil.copytree(a.web,installed_web)
        installed_web.chmod(0o700)
        for copied in installed_web.rglob('*'):copied.chmod(0o700 if copied.is_dir() else 0o600)
        # HOME remains a user home; this is the private child profile, not shell state.
        for name in ('xdg-config','xdg-state','xdg-runtime','codex-home'):(root/name).mkdir(mode=0o700)
        s.env.update(HOME=str(fixture_home),OPENAGENTX_HOME=str(profile),XDG_CONFIG_HOME=str(root/'xdg-config'),XDG_STATE_HOME=str(root/'xdg-state'),
                     XDG_RUNTIME_DIR=str(root/'xdg-runtime'),CODEX_HOME=str(root/'codex-home'),
                     DBUS_SESSION_BUS_ADDRESS='unix:path='+str(root/'xdg-runtime/absent-bus'),
                     PATH=str(localbin)+':/home/sky/tools/go/bin:/home/sky/.nvm/versions/node/v20.19.4/bin:'+s.env['PATH'])
        model=ModelFixture(out/'model-fixture.json')
        (root/'codex-home/config.toml').write_text('model = "gpt-6-astra"\nmodel_reasoning_effort = "high"\napproval_policy = "never"\nsandbox_mode = "danger-full-access"\nmodel_provider = "fixture"\n[model_providers.fixture]\nname = "isolated deterministic model"\nbase_url = '+json.dumps(model.base_url)+'\nwire_api = "responses"\nrequires_openai_auth = false\nsupports_websockets = false\n')
        s.env['OPENAI_BASE_URL']=model.base_url
        s.env.pop('OPENAI_API_KEY',None)
        for label,argv in (('codex-version',['--version']),('codex-help',['--help']),('codex-app-server-help',['app-server','--help'])):
            probe=subprocess.run([str(a.codex),*argv],env=s.env,cwd=root,capture_output=True,text=True,timeout=20)
            save(label+'.json',{'argv':[str(a.codex),*argv],'exit_code':probe.returncode,'stdout':probe.stdout,'stderr':probe.stderr})
            require(probe.returncode==0,label)
        result['runtime_contract']={'binary':str(a.codex),'binary_sha256':sha(a.codex),'model':'gpt-6-astra','reasoning_effort':'high','approval_policy':'never','sandbox_mode':'danger-full-access','model_provider':'isolated loopback Responses fixture','credential_source':'no production auth copied'}
        if getattr(a, 'shared_codex', False):
            s.env.update(OPENAGENTX_CODEX_SHARED_DAEMON='1', CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED='1')
            shared = s.start('shared-codex', [str(a.codex), 'app-server', '--listen', 'unix://', '--managed-daemon'])
            processes.append(shared)
            wait(lambda: (root/'codex-home/app-server-control/app-server-control.sock').exists(), 15)
            result['shared_codex_pid'] = shared.pid
        cli('init',['init'])
        for role in ('caller','viewer','operator','agent-manager'):
            cli('user-'+role,['user','create','--username',role,'--role','caller' if role=='caller' else 'viewer'])
        with closing(sqlite3.connect(profile/'data/openagentx.db')) as db, db:
            db.execute('UPDATE web_users SET roles_json=? WHERE username=?',('["operator"]','operator'))
        result['fixture_exception']='operator role seeded only in isolated DB before daemon start; all business mutations use formal APIs'
        workspace=private_work/'orchestrator';workspace.mkdir()
        (workspace/'fact.txt').write_text('FACT=RESIDENT_INQUIRY_OK\n')
        role=workspace/'ROLE.md';role.write_text((a.repo/'agents/orchestrator/ROLE.md').read_text()+'\n本次隔离验收只访问本fixture目录和本fixture已登记领域，不访问正式服务。\n')
        cli('prepare-orchestrator',['agent','join','--id','orchestrator','--name','总指挥','--workspace',str(workspace),'--role',str(role),'--model','gpt-6-astra','--runtime-binary',str(a.codex),'--prepare'])
        cli('apply-orchestrator',['agent','apply','--file',str(profile/'workers/identities/orchestrator.yaml')])
        if a.deploy_package:
            offline=private_work/'offline';offline.mkdir();(offline/'ROLE.md').write_text('Offline isolated domain. Never start during deployment.\n')
            cli('prepare-offline',['agent','join','--id','offline-domain','--name','离线验收','--workspace',str(offline),'--role',str(offline/'ROLE.md'),'--model','gpt-6-astra','--runtime-binary',str(a.codex),'--prepare'])
            cli('apply-offline',['agent','apply','--file',str(profile/'workers/identities/offline-domain.yaml')])
        with closing(sqlite3.connect(profile/'data/openagentx.db')) as db, db:
            db.execute('UPDATE web_users SET principal_id=?,roles_json=? WHERE username=?',('agent-orchestrator','["owner"]','agent-manager'))
        result['fixture_exception'] += '; agent-manager web credential maps to the real isolated agent principal solely to probe the human-owner transaction gate'
        daemon=s.start('daemon',[str(installed),'serve','--http-addr',f'127.0.0.1:{s.port}','--web-dir',str(installed_web)])
        processes.append(daemon);wait(lambda:s.socket.exists(),30)
        if a.native_only:
            install_adapter();open_sequence()
            require(daemon.poll() is None,'daemon-kept-through-native')
            result['status']='PASS'
            return
        orchestrator=start_worker('orchestrator')
        initial=api('/api/control/v1/tasks',{'target_agent_id':'orchestrator','organization_id':'default','dispatch_mode':'coordinated','intent':'query','content':'Remember the exact continuity marker OAX_RESIDENT_MEMORY. Do not use tools. Reply exactly OAX_RESIDENT_MEMORY.'})
        settle('orchestrator',initial['task_id'])
        baseline={'daemon_pid':daemon.pid,'orchestrator_pid':orchestrator.pid,'state':json.loads((profile/'workers/codex/orchestrator/state.json').read_text())['thread_id']}
        result['before']=baseline
        if a.deploy_package:
            from deploy_real_process import execute
            execute(a,s,daemon,orchestrator,api,wait,settle,save,require)
            result['status']='PASS'
            return
        install_adapter()
        cert=subprocess.run(['openssl','req','-x509','-newkey','rsa:2048','-nodes','-days','1','-keyout',str(root/'key.pem'),'-out',str(root/'cert.pem'),'-subj','/CN=127.0.0.1','-addext','subjectAltName=IP:127.0.0.1'],capture_output=True,timeout=30)
        require(cert.returncode==0,'tls-certificate')

        class Proxy(http.server.BaseHTTPRequestHandler):
            def log_message(self,*unused):pass
            def forward(self):
                c=http.client.HTTPConnection('127.0.0.1',s.port,timeout=30)
                try:
                    body=self.rfile.read(int(self.headers.get('Content-Length','0')))
                    c.request(self.command,self.path,body=body,headers={k:v for k,v in self.headers.items() if k.lower()!='connection'})
                    r=c.getresponse();stream='text/event-stream' in r.getheader('Content-Type','');raw=b'' if stream else r.read()
                    self.send_response(r.status)
                    for k,v in r.getheaders():
                        if k.lower() not in ('connection','transfer-encoding','content-length'):self.send_header(k,v)
                    if not stream:self.send_header('Content-Length',str(len(raw)))
                    self.end_headers()
                    if stream:
                        while chunk:=r.read1(4096):self.wfile.write(chunk);self.wfile.flush()
                    else:self.wfile.write(raw)
                except (OSError,TimeoutError,http.client.IncompleteRead):pass
                finally:c.close()
            do_GET=do_POST=do_PUT=forward

        tls=http.server.ThreadingHTTPServer(('127.0.0.1',0),Proxy)
        ctx=ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER);ctx.load_cert_chain(root/'cert.pem',root/'key.pem')
        tls.socket=ctx.wrap_socket(tls.socket,server_side=True)
        threading.Thread(target=tls.serve_forever,daemon=True).start()
        browserout=out/'browser';browserout.mkdir()
        browserenv=dict(s.env,PLAYWRIGHT_MODULE_ROOT=str(a.playwright),PLAYWRIGHT_CHROMIUM_EXECUTABLE=str(a.chromium))
        browserlog=(out/'browser.stdout').open('w');browsererr=(out/'browser.stderr').open('w')
        browser=subprocess.Popen(['node',str(Path(__file__).with_name('dynamic_agents_https_browser.mjs'))],env=browserenv,stdin=subprocess.PIPE,stdout=browserlog,stderr=browsererr,text=True,start_new_session=True)
        browser.stdin.write(json.dumps({'evidence':str(browserout),'url':f'https://127.0.0.1:{tls.server_port}','password':s.password,'display_name':'V 热注册','summary':'独立热注册事实核查与受控交办'}));browser.stdin.close()
        wait(lambda:(browserout/'browser-ready.json').exists() or (browser.poll() is not None and (_ for _ in ()).throw(RuntimeError('browser startup failed'))),60)
        dynamic=private_work/'dynamic';dynamic.mkdir();dynamic.chmod(0o775);(dynamic/'fact.txt').write_text('FACT=RESIDENT_INQUIRY_OK\n')
        create=['agent','create','--id',dynamic_id,'--name','V 热注册','--workspace',str(dynamic),'--role','Only work in this isolated directory. Read fact.txt when asked.','--summary','独立热注册事实核查与受控交办','--model','gpt-6-astra','--runtime-binary',str(a.codex),'--capabilities','coding','--start','--json']
        run('hot-create',create)
        (browserout/'creation-complete.json').write_text(json.dumps({'created':True,'agent_id':dynamic_id}))
        require(daemon.poll() is None and orchestrator.poll() is None,'resident-processes-unchanged',**baseline)
        directory=json.loads(run('hot-list',['agent','list','--json']).stdout)
        require(any(x['agent_id']==dynamic_id and x['summary']=='独立热注册事实核查与受控交办' for x in directory['agents']),'live-directory')
        definition=yaml.safe_load((profile/'workers/identities'/f'{dynamic_id}.yaml').read_text())
        permission={}
        for username in ('owner','caller','viewer','operator','agent-manager'):
            login=api('/api/auth/v1/cli/login',{'username':username,'password':s.password})
            token=login['token']
            expected=200 if username=='owner' else 403
            body={'definition':definition} if username in ('owner','agent-manager') else {'malformed':True}
            response=api('/api/control/v1/agents/register',body,{'Authorization':'Bearer '+token},want=expected)
            permission[username]={'status':expected,'replayed':response.get('replayed')}
            if username=='owner':
                require(response.get('replayed') is True,'owner-valid-cli-replay')
                api('/api/control/v1/agents/register',{'definition':definition},{'Authorization':'Bearer '+token},want=403,tcp=True)
                permission['tcp-owner']={'status':403}
        api('/api/control/v1/agents/register',{'definition':definition},{'Authorization':'Bearer invalid-v-proof'},want=401)
        permission['invalid-explicit-no-fallback']={'status':401}
        save('permissions.json',permission)
        require(True,'owner-only-uds-registration')
        require(browser.wait(timeout=120)==0,'real-https-browser')
        browserlog.close();browsererr.close()
        # A resident turn discovers the target from the live directory and uses
        # the ordinary CLI. Only the upstream model chooses this deterministic tool.
        dispatchcode="import json,subprocess; d=json.loads(subprocess.check_output(['openagentx','agent','list','--json'],text=True)); a=next(x['agent_id'] for x in d['agents'] if x.get('summary')=='独立热注册事实核查与受控交办'); r=json.loads(subprocess.check_output(['openagentx','dispatch',a,'Read fact.txt and reply with only its FACT value.','--intent','query'],text=True)); subprocess.run(['openagentx','task','wait',a,r['task_id'],'--timeout','2m'],check=True)"
        dispatch=run('resident-discover-dispatch',['ask','orchestrator','Use a shell tool to run this command:\npython3 -c '+shlex.quote(dispatchcode)+'\nDo not set --from, task IDs or other environment variables. Return only the answer from that JSON.','--timeout','3m'])
        settle('orchestrator',re.search(r'ask task_id: (\S+)',dispatch.stderr)[1])
        code="import json,subprocess; d=json.loads(subprocess.check_output(['openagentx','agent','list','--json'],text=True)); a=next(x['agent_id'] for x in d['agents'] if x.get('summary')=='独立热注册事实核查与受控交办'); print('DISCOVERED='+a); subprocess.run(['openagentx','ask',a,'Read fact.txt and reply with only its FACT value.','--json'],check=True)"
        command='python3 -c '+shlex.quote(code)
        nested=run('resident-discover-ask',['ask','orchestrator','Use a shell tool to run this command:\n'+command+'\nDo not set --from, task IDs or other environment variables. Return only the answer from that JSON.','--timeout','3m'])
        parent=re.search(r'ask task_id: (\S+)',nested.stderr)[1];settle('orchestrator',parent)
        with closing(sqlite3.connect((profile/'data/openagentx.db').as_uri()+'?mode=ro',uri=True)) as db, db:
            children=db.execute('SELECT task_id,target_agent_id,status FROM tasks WHERE parent_task_id=?',(parent,)).fetchall()
        require(len(children)==1 and children[0][1:]==(dynamic_id,'succeeded'),'resident-dynamic-ask-parent-chain',children=children)
        require(daemon.poll() is None and orchestrator.poll() is None,'resident-pids-kept-after-tools')
        resident_thread=json.loads((profile/'workers/codex/orchestrator/state.json').read_text())['thread_id']
        require(resident_thread==baseline['state'],'resident-original-thread-kept')
        open_sequence()
        require(daemon.poll() is None and orchestrator.poll() is None,'daemon-orchestrator-kept-through-native')
        result['after']={'daemon_pid':daemon.pid,'orchestrator_pid':orchestrator.pid,'thread_id':resident_thread,'counts':counts()}
        result['status']='PASS'
    except BaseException as error:
        result['status']='ABORTED' if isinstance(error,KeyboardInterrupt) else 'FAIL';result['error']=type(error).__name__+': '+str(error)
        raise
    finally:
        if browser is not None and browser.poll() is None:
            os.killpg(browser.pid,signal.SIGTERM);browser.wait(timeout=15)
        if tls:tls.shutdown();tls.server_close()
        if model:model.close()
        owned=[]
        if (root/'host-processes.jsonl').exists():
            owned=[json.loads(line) for line in (root/'host-processes.jsonl').read_text().splitlines()]
        owned_cleanup=[]
        for entry in reversed(owned):
            proc=Path('/proc')/str(entry['pid'])
            def alive():
                try:fields=proc.joinpath('stat').read_text().rsplit(')',1)[1].split()
                except FileNotFoundError:return False
                if fields[19]!=entry['starttime']:raise RuntimeError('PID reused; refusing cleanup')
                return fields[0]!='Z'
            if alive():
                try:os.killpg(entry['pid'],signal.SIGTERM)
                except ProcessLookupError:pass
                deadline=time.monotonic()+15
                while alive() and time.monotonic()<deadline:time.sleep(.2)
                if alive():os.killpg(entry['pid'],signal.SIGKILL)
            owned_cleanup.append({'pid':entry['pid'],'agent':entry['agent'],'exited':not alive()})
        for p in reversed(processes):
            if p.poll() is None:
                os.killpg(p.pid,signal.SIGTERM)
                try:p.wait(timeout=15)
                except subprocess.TimeoutExpired:os.killpg(p.pid,signal.SIGKILL);p.wait()
        if (root/'host-context.json').exists():
            name=json.loads((root/'host-context.json').read_text())['tmux_name']
            subprocess.run(['/usr/bin/tmux','-L',name,'kill-server'],capture_output=True,timeout=10)
        try:s.socket.unlink()
        except FileNotFoundError:pass
        result['cleanup']={'owned_processes_exited':all(p.poll() is not None for p in processes),'service_children':owned_cleanup}
        save('result.json',result)
        shutil.rmtree(private_work)


if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    for key in ('binary','web','repo','root'):p.add_argument('--'+key,type=Path,required=True)
    p.add_argument('--codex',type=Path,default=Path('/home/sky/.local/bin/codex'))
    p.add_argument('--playwright',type=Path,default=Path('/home/sky/.cache/codex-runtimes/codex-primary-runtime/dependencies/node/node_modules'))
    p.add_argument('--chromium',type=Path,default=Path('/home/sky/.cache/ms-playwright/chromium-1243/chrome-linux64/chrome'))
    p.add_argument('--native-only',action='store_true',help='Target only first native session, reopen, restart and first real task')
    p.add_argument('--shared-codex', action='store_true', help='Use a private managed Codex daemon for this isolated run')
    p.add_argument('--build-again', action='store_true', help='Repeat deployment from source using explicit cache paths')
    p.add_argument('--deploy-package',type=Path,help='Use --binary/--web as old baseline and exercise this fixed candidate package with real OAX processes')
    p.add_argument('--existing-install-permissions',action='store_true',help='Only in the newly created private deployment fixture, exercise existing group-writable artifacts under its owner-only root')
    main(p.parse_args())
