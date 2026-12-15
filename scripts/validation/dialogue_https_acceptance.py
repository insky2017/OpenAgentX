#!/usr/bin/env python3
"""Independent isolated dialogue loading, TLS streaming and heartbeat acceptance.

Build one candidate separately; use --variant baseline/candidate with matching web.
Passwords stay in memory and controlled child stdin/environment. All task rows are
explicitly generated in a private database; Control/Worker protocol writes are
real and never launch a model. The TLS proxy streams SSE with read1/flush.
"""
import argparse
import gzip
import datetime as dt
import hashlib
import http.client
import http.cookiejar
import http.server
import json
import os
from pathlib import Path
import pty
import secrets
import select
import socket
import sqlite3
import ssl
import subprocess
import tempfile
import termios
import threading
import time

ROOT = Path(__file__).resolve().parents[2]


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--binary', required=True, type=Path)
    parser.add_argument('--evidence', required=True, type=Path)
    parser.add_argument('--web', required=True, type=Path)
    parser.add_argument('--variant', choices=['baseline','candidate'], required=True)
    parser.add_argument('--browser-script', type=Path, help='Optional targeted browser verifier')
    args = parser.parse_args()
    os.umask(0o077)
    binary = args.binary.resolve(strict=True)
    evidence = args.evidence.resolve()
    evidence.mkdir(parents=True, exist_ok=False, mode=0o700)
    private = Path(tempfile.mkdtemp(prefix='oax-dialogue-v-'))
    db, uds = private/'db.sqlite', private/'daemon.sock'
    for name in ('profile', 'runtime', 'web', 'workspace'):
        (private/name).mkdir(mode=0o700)
    env = {k: os.environ[k] for k in ('PATH', 'LANG', 'TERM') if k in os.environ}
    env.update(OPENAGENTX_HOME=str(private/'profile'), XDG_CONFIG_HOME=str(private/'config'),
               XDG_STATE_HOME=str(private/'state'), XDG_RUNTIME_DIR=str(private/'runtime'),
               DBUS_SESSION_BUS_ADDRESS='unix:path='+str(private/'runtime/absent-bus'))
    owner_password = secrets.token_urlsafe(32)
    secret_values = [owner_password]
    report = {'started_at': dt.datetime.now(dt.timezone.utc).isoformat(),
              'binary': str(binary), 'binary_sha256': sha(binary), 'harness_sha256': sha(Path(__file__)),
              'private_fixture': str(private), 'transport': 'real HTTPS proxy to isolated real HTTP daemon',
              'scope': 'real isolated daemon TLS Chromium; generated fixture only; no model', 'roles': ['owner','operator','caller','viewer'],
              'cases': [], 'commands': [], 'http': []}
    daemon = proxy = None
    browser_config = None
    success = False

    def redact(text):
        for secret in secret_values:
            text = text.replace(secret, '[REDACTED]')
        return text

    def check(name, ok, **data):
        report['cases'].append({'name': name, 'status': 'PASS' if ok else 'FAIL', **data})
        if not ok:
            raise RuntimeError(name)

    def run(argv, child_env=None):
        result = subprocess.run([str(x) for x in argv], stdin=subprocess.DEVNULL,
                                capture_output=True, text=True, env=child_env or env, cwd=private, timeout=40)
        report['commands'].append({'argv': [str(x) for x in argv], 'timeout_seconds': 40,
                                   'exit_code': result.returncode, 'stdout': redact(result.stdout),
                                   'stderr': redact(result.stderr)})
        return result

    def pty_run(argv, passwords):
        master, slave = pty.openpty()
        process = subprocess.Popen([str(x) for x in argv], stdin=slave, stdout=slave, stderr=slave,
                                   env=env, cwd=private, start_new_session=True)
        chunks, pending, answered, hidden = [], b'', 0, []
        deadline = time.monotonic()+35
        try:
            while time.monotonic() < deadline:
                if select.select([master], [], [], .1)[0]:
                    try:
                        chunk = os.read(master, 16384)
                    except OSError:
                        break
                    chunks.append(chunk)
                    pending += chunk
                    if answered < len(passwords) and (b'password: ' in pending.lower() or
                            ('密码'.encode() in pending and '：'.encode() in pending)):
                        # Prompt is printed immediately before ReadPassword disables ECHO.
                        limit = time.monotonic()+2
                        while termios.tcgetattr(slave)[3] & termios.ECHO and time.monotonic() < limit:
                            time.sleep(.01)
                        is_hidden = not bool(termios.tcgetattr(slave)[3] & termios.ECHO)
                        hidden.append(is_hidden)
                        if not is_hidden:
                            raise RuntimeError('password_prompt_did_not_disable_echo')
                        os.write(master, (passwords[answered]+'\n').encode())
                        answered += 1
                        pending = b''
                elif process.poll() is not None:
                    break
            code = process.wait(timeout=max(.1, deadline-time.monotonic()))
            output = b''.join(chunks).decode(errors='replace')
            leaked = any(value in output for value in secret_values)
            record = {'argv': [str(x) for x in argv], 'exit_code': code, 'timeout_seconds': 35,
                      'password_prompts_answered': answered, 'echo_disabled': hidden,
                      'secret_echo_detected': leaked, 'pty_output': redact(output)}
            report['commands'].append(record)
            check('pty_no_secret_echo_'+str(len(report['commands'])), not leaked)
            return record
        finally:
            if process.poll() is None:
                process.kill()
                process.wait()
            os.close(master)
            os.close(slave)

    def cookie(state):
        jar = http.cookiejar.MozillaCookieJar(str(state/'oaxctl/cookies.txt'))
        jar.load(ignore_discard=True, ignore_expires=True)
        value = next(c.value for c in jar if c.name == 'openagentx_session')
        if value not in secret_values:
            secret_values.append(value)
        meta = json.loads((state/'oaxctl/session.json').read_text())
        if meta.get('csrf_token') not in secret_values:
            secret_values.append(meta['csrf_token'])
        return value

    def request(path, token=None, method='GET', body=None, csrf=None):
        connection = http.client.HTTPSConnection('127.0.0.1', proxy.server_port,
                                                 context=ssl.create_default_context(cafile=str(private/'cert.pem')), timeout=5)
        headers = {'Accept': 'application/json', 'Origin': base}
        if token:
            headers['Cookie'] = 'openagentx_session='+token
        if csrf:
            headers['X-CSRF-Token'] = csrf
        if body is not None:
            headers['Content-Type'] = 'application/json'
            if body.get('meta', {}).get('idempotency_key'):
                headers['Idempotency-Key'] = body['meta']['idempotency_key']
        try:
            connection.request(method, path, body=None if body is None else json.dumps(body), headers=headers)
            response = connection.getresponse()
            raw = response.read()
            data = json.loads(raw) if raw.startswith(b'{') or raw.startswith(b'[') else {}
            if isinstance(data, dict) and data.get('csrf_token'):
                secret_values.append(data['csrf_token'])
            return response.status, data
        finally:
            connection.close()

    try:
        check('user_help', run([binary, 'user', '--help']).returncode == 0)
        check('oaxctl_help', run([ROOT/'clients/oaxctl', '--help']).returncode == 0)
        init = pty_run([binary, 'init', '--db', db], [owner_password, owner_password])
        check('init', init['exit_code'] == 0 and init['password_prompts_answered'] == 2)
        (private/'ROLE.md').write_text('Isolated acceptance Agent; protocol fixture only, no model is launched.\n')
        (private/'agent.yaml').write_text(json.dumps({'version': 1, 'agent_id': 'orchestrator',
            'principal_id': 'agent-orchestrator', 'organization_id': 'default', 'display_name': 'Viewer fixture',
            'profile': {'instructions_path': str(private/'ROLE.md'), 'workspace_root': str(private/'workspace'),
                        'capabilities': ['coding']}}))
        agent = pty_run([binary, 'agent', 'apply', '--db', db, '--file', private/'agent.yaml'], [owner_password])
        check('agent_apply', agent['exit_code'] == 0)
        spec = json.loads((private/'agent.yaml').read_text())
        spec.update(agent_id='quote-service', principal_id='agent-quote-service', display_name='Quote fixture')
        (private/'agent2.yaml').write_text(json.dumps(spec))
        check('agent2_apply', pty_run([binary,'agent','apply','--db',db,'--file',private/'agent2.yaml'],[owner_password])['exit_code']==0)
        with socket.socket() as reservation:
            reservation.bind(('127.0.0.1', 0))
            http_port = reservation.getsockname()[1]
        serve = [str(binary), 'serve', '--db', str(db), '--socket', str(uds),
                 '--http-addr', f'127.0.0.1:{http_port}', '--web-dir', str(args.web.resolve())]
        report['daemon_argv'] = serve
        daemon_log = open(private/'daemon.log', 'wb')
        daemon = subprocess.Popen(serve, stdin=subprocess.DEVNULL, stdout=daemon_log,
                                  stderr=daemon_log, env=env, cwd=private, start_new_session=True)
        report['daemon_pid'] = daemon.pid
        deadline = time.monotonic()+15
        while not uds.exists() and daemon.poll() is None and time.monotonic() < deadline:
            time.sleep(.1)
        check('isolated_daemon_ready', uds.exists() and daemon.poll() is None)
        cert = run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                    '-keyout', private/'key.pem', '-out', private/'cert.pem', '-subj', '/CN=127.0.0.1',
                    '-addext', 'subjectAltName=IP:127.0.0.1'])
        check('tls_certificate_created', cert.returncode == 0)

        class Proxy(http.server.BaseHTTPRequestHandler):
            def log_message(self, *unused):
                pass

            def forward(self):
                if self.path.endswith('/events/stream') or '/events/stream?' in self.path: time.sleep(1.5)
                elif self.path.startswith('/api/observe/'):
                    time.sleep(.8 if '/tasks/orchestrator-7?' in self.path else .12)
                connection = http.client.HTTPConnection('127.0.0.1', http_port, timeout=30)
                try:
                    body = self.rfile.read(int(self.headers.get('Content-Length', '0')))
                    headers = {k: v for k, v in self.headers.items() if k.lower() != 'connection'}
                    connection.request(self.command, self.path, body=body, headers=headers)
                    response = connection.getresponse()
                    streaming = 'text/event-stream' in response.getheader('Content-Type','')
                    raw = b'' if streaming else response.read()
                    report['http'].append({'method': self.command, 'path': self.path,
                                           'status': response.status})
                    self.send_response(response.status)
                    for name, value in response.getheaders():
                        if name.lower() not in ('connection', 'transfer-encoding', 'content-length'):
                            self.send_header(name, value)
                    if not streaming: self.send_header('Content-Length', str(len(raw)))
                    self.end_headers()
                    if streaming:
                        while True:
                            chunk = response.read1(4096)
                            if not chunk: break
                            self.wfile.write(chunk); self.wfile.flush()
                    else: self.wfile.write(raw)
                except (BrokenPipeError, ConnectionResetError, TimeoutError, http.client.IncompleteRead, ssl.SSLEOFError, ConnectionRefusedError): pass
                finally:
                    connection.close()

            do_GET = do_POST = do_PUT = forward

        proxy = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Proxy)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(private/'cert.pem', private/'key.pem')
        proxy.socket = context.wrap_socket(proxy.socket, server_side=True)
        threading.Thread(target=proxy.serve_forever, daemon=True).start()
        base = f'https://127.0.0.1:{proxy.server_port}'
        report['url'] = base

        def client(name, username, password):
            state = private/(name+'-state')
            child = dict(env, OAXCTL_URL=base, OAXCTL_USER=username, OAXCTL_PASSWORD=password,
                         XDG_STATE_HOME=str(state), SSL_CERT_FILE=str(private/'cert.pem'))
            return state, child

        owner_state, owner_env = client('owner', 'owner', owner_password)
        check('owner_login', run([ROOT/'clients/oaxctl', 'login'], owner_env).returncode == 0)
        roles = {'owner': owner_env}
        passwords = {'owner':owner_password}
        for role in ('operator', 'caller', 'viewer'):
            password = secrets.token_urlsafe(32)
            secret_values.append(password)
            passwords[role]=password
            check('create_'+role, pty_run([binary, 'user', 'create', '--db', db, '--username', role,
                  '--display-name', '验收 '+role, '--role', 'caller' if role == 'caller' else 'viewer'],
                  [owner_password, password, password])['exit_code'] == 0)
            if role == 'operator':
                # Isolated fixture only: production CLI intentionally cannot grant operator.
                with sqlite3.connect(db) as connection:
                    connection.execute("UPDATE web_users SET roles_json=? WHERE username='operator'", ('["operator"]',))
            state, child = client(role, role, password)
            roles[role] = child
            check('login_'+role, run([ROOT/'clients/oaxctl', 'login'], child).returncode == 0)
            cookie(state)  # Register session secrets for output redaction.
        cookie(owner_state)
        report['fixture_exception'] = 'operator role seeded only in isolated fixture database; all business writes use Control/Worker API'

        import itertools
        operation_ordinals = itertools.count(1)
        def worker_request(path, body, token=None):
            connection = http.client.HTTPConnection('localhost', timeout=5)
            connection.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            connection.sock.settimeout(5)
            connection.sock.connect(str(uds))
            headers = {'Content-Type': 'application/json'}
            if token:
                headers['X-OpenAgentX-Operation-Ordinal'] = str(next(operation_ordinals))
                headers['Authorization'] = 'Bearer '+token
            try:
                connection.request('POST', path, json.dumps(body), headers)
                response = connection.getresponse()
                payload = response.read()
                report['http'].append({'method':'POST','path':path,'status':response.status,'transport':'isolated UDS'})
                if response.status >= 300:
                    raise RuntimeError('worker_protocol_'+str(response.status)+' '+payload.decode()[:300])
                return json.loads(payload) if payload else {}
            finally:
                connection.close()

        descriptor = {'adapter_id':'codex-acp','backend_type':'codex','version':'1','launch_protocol':'acp',
            'models':['default'],'reasoning_modes':['backend_default'],'session_modes':['new','resume'],
            'steer':'native','approval':'native','cancel':'native','network_modes':['inherit','direct'],
            'streams':True,'max_concurrency':1, 'runtime_identity':{'adapter_id':'codex-acp','adapter_version':'1'}}
        session = worker_request('/api/v1/workers/register', {'contract_version':'v1', 'agent_id':'orchestrator',
            'worker_instance_id':'accounts-fixture-worker','transport':'unix','capabilities':['coding'],
            'backends':[{'backend_id':'local','descriptor':descriptor,'health':'healthy'}]})
        worker, token = session['worker'], session['session_token']
        secret_values.append(token)
        guard = {key:worker[key] for key in ('generation','fencing_token')}
        guard['worker_instance_id'] = 'accounts-fixture-worker'
        worker_request('/api/v1/workers/accounts-fixture-worker/heartbeat',
                       {**guard, 'status':'online', 'backend_health':{'local':'healthy'}}, token)

        # Protocol fixture bootstrap: use formal APIs to enable the declared inherit
        # backend; no external network or model claims are made by this fixture.
        owner_cookie = cookie(owner_state)
        csrf = json.loads((owner_state/'oaxctl/session.json').read_text())['csrf_token']
        status, mode = request('/api/control/v1/network-bindings/mode/tests', owner_cookie, 'POST',
            {'meta':{'idempotency_key':'fixture-network-test','expected_version':0},
             'agent_id':'orchestrator','backend_id':'local','mode':'inherit',
             'worker_instance_id':guard['worker_instance_id'],'generation':guard['generation']}, csrf)
        check('fixture_network_test', status == 200)
        work = worker_request('/api/v1/workers/accounts-fixture-worker/network-work/pull', guard, token)['work']['work']
        probes = [{'layer':layer,'state':state,**({'diagnostic_code':diagnostic} if diagnostic else {})}
            for layer,state,diagnostic in [('configuration','passed',''),('secret','not_verified','INHERITED_CONFIGURATION_UNVERIFIED'),
              ('endpoint','not_verified','INHERITED_CONFIGURATION_UNVERIFIED'),('direct_rules','not_applicable',''),
              ('runtime_health','passed',''),('network_effect','not_verified','NOT_VERIFIED'),('model_call','not_verified','NOT_VERIFIED')]]
        worker_request('/api/v1/network-work/'+work['work_id']+'/ack', {**guard,'state':'succeeded','probe_results':probes},token)
        status, _ = request('/api/control/v1/network-bindings/mode/publish',owner_cookie,'POST',
            {'meta':{'idempotency_key':'fixture-network-publish','expected_version':0},'test_id':mode['receipt']['test_id'],
             'worker_instance_id':guard['worker_instance_id'],'generation':guard['generation']},csrf)
        check('fixture_network_publish', status == 200)
        work = worker_request('/api/v1/workers/accounts-fixture-worker/network-work/pull',guard,token)['work']['work']
        policy = {key:work[key] for key in ('mode','policy_version','binding_revision','manifest_digest','runtime_identity')}
        worker_request('/api/v1/network-work/'+work['work_id']+'/ack',{**guard,'state':'succeeded','policy':policy},token)


        def journal_count():
            with sqlite3.connect(db.as_uri()+'?mode=ro',uri=True) as c:
                return c.execute("SELECT count(*) FROM event_journal WHERE event_type='worker.heartbeat'").fetchone()[0]
        before=journal_count()
        for i in range(5):
            worker_request('/api/v1/workers/accounts-fixture-worker/heartbeat',{**guard,'status':'online','backend_health':{'local':'healthy'}},token)
        report['pure_heartbeat_delta']=journal_count()-before
        check('pure_heartbeat_semantics',report['pure_heartbeat_delta']==(0 if args.variant=='candidate' else 5))
        before=journal_count()
        worker_request('/api/v1/workers/accounts-fixture-worker/heartbeat',{**guard,'status':'degraded','backend_health':{'local':'degraded'}},token)
        worker_request('/api/v1/workers/accounts-fixture-worker/heartbeat',{**guard,'status':'online','backend_health':{'local':'healthy'}},token)
        check('meaningful_heartbeat_events',journal_count()-before==2)
        # Isolated projection seed, explicitly not a live business write. Real API reads all rows.
        with sqlite3.connect(db) as c:
            principal=c.execute("SELECT principal_id FROM web_users WHERE username='owner'").fetchone()[0]
            for agent in ('orchestrator','quote-service'):
                for i in range(8):
                    tid=agent+'-'+str(i)
                    stamp='2026-12-06T00:00:%02dZ'%i
                    content='问题 '+tid+' '+('完整内容。'*60)
                    result='完整回复 '+tid+'\n\n'+('滚动保持验证。 '*90)
                    c.execute("INSERT INTO tasks(task_id,status,sender_principal_id,target_agent_id,dispatch_mode,intent,completion_basis,organization_id,idempotency_key,content,result,created_at,updated_at) VALUES(?, 'succeeded', ?, ?, 'direct','query','query_result_delivered','default',?,?, ?,?,?)",(tid,principal,agent,tid,content,result,stamp,stamp))
                    for j in range(130):
                        c.execute("INSERT INTO event_journal(event_id,organization_id,aggregate_type,aggregate_id,event_type,actor_principal_id,payload_json,created_at) VALUES(?,'default','task',?,'task.updated',?,?,?)",(tid+'-'+str(j),tid,principal,json.dumps({'task_id':tid,'content':'generated event '+str(j)+' '+('safe '*300)}),stamp))
        # An overview at its real 100-row cap exercises the global waiting index.
        with sqlite3.connect(db) as c:
            for i in range(84):
                tid='older-filler-'+str(i)
                c.execute("INSERT INTO tasks(task_id,status,sender_principal_id,target_agent_id,dispatch_mode,intent,completion_basis,organization_id,idempotency_key,content,result,created_at,updated_at) VALUES(?,'succeeded',?,'quote-service','direct','query','query_result_delivered','default',?,'Older generated task','Older generated reply','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')",(tid,principal,tid))
        report['wire_sizes']=[]
        for limit in ([0,60] if args.variant=='candidate' else [60]):
            for encoding in ('identity','gzip'):
                conn=http.client.HTTPSConnection('127.0.0.1',proxy.server_port,context=ssl._create_unverified_context(),timeout=10)
                conn.request('GET','/api/observe/v1/tasks/orchestrator-7?limit='+str(limit),headers={'Cookie':'openagentx_session='+owner_cookie,'Accept-Encoding':encoding})
                res=conn.getresponse();raw=res.read();is_gzip=res.getheader('Content-Encoding')=='gzip';plain=gzip.decompress(raw) if is_gzip else raw
                report['wire_sizes'].append({'limit':limit,'accept_encoding':encoding,'status':res.status,'content_encoding':res.getheader('Content-Encoding'),'wire_bytes':len(raw),'json_bytes':len(plain),'same_payload_gzip_bytes':len(gzip.compress(plain))});conn.close()
        conn=http.client.HTTPSConnection('127.0.0.1',proxy.server_port,context=ssl._create_unverified_context(),timeout=10)
        start=time.monotonic();conn.request('GET','/api/observe/v1/events/stream?mode=normal',headers={'Cookie':'openagentx_session='+owner_cookie,'Accept-Encoding':'gzip'});res=conn.getresponse();first=res.read1(2048)
        report['sse_first_frame']={'elapsed_seconds':time.monotonic()-start,'bytes':len(first),'content_type':res.getheader('Content-Type'),'content_encoding':res.getheader('Content-Encoding'),'status':res.status,'starts_with_comment_or_event':first.startswith((b':',b'id:',b'event:',b'data:'))}
        check('sse_stream_not_buffered_or_gzipped',res.status==200 and len(first)>0 and res.getheader('Content-Encoding') is None);conn.close()
        check('live_daemon_compaction_refused',run([binary,'admin','compact-journal','--db',db,'--json']).returncode!=0) if args.variant=='candidate' else None
        browser_config={'url':base,'passwords':passwords,'variant':args.variant,'evidence':str(evidence)}
        browser_env=dict(env,PLAYWRIGHT_MODULE_ROOT='/home/sky/.cache/codex-runtimes/codex-primary-runtime/dependencies/node/node_modules',PLAYWRIGHT_CHROMIUM_EXECUTABLE='/home/sky/.cache/ms-playwright/chromium-1243/chrome-linux64/chrome')
        browser_argv=['node',str(args.browser_script.resolve() if args.browser_script else ROOT/'scripts/validation/dialogue_https_browser.mjs')]
        report['browser_argv']=browser_argv
        proc=subprocess.run(browser_argv,input=json.dumps(browser_config),capture_output=True,text=True,env=browser_env,timeout=240)
        report['browser']={'exit_code':proc.returncode,'stdout':redact(proc.stdout),'stderr':redact(proc.stderr)}
        check('browser_complete',proc.returncode==0)
        success=True
    finally:
        if proxy: proxy.shutdown(); proxy.server_close()
        if daemon and daemon.poll() is None:
            daemon.terminate()
            try: daemon.wait(timeout=10)
            except subprocess.TimeoutExpired: daemon.kill(); daemon.wait()
        report['success']=success
        report['finished_at']=dt.datetime.now(dt.timezone.utc).isoformat()
        (evidence/'https-report.json').write_text(json.dumps(report,ensure_ascii=False,indent=2)+'\n')
        print(json.dumps({'success':success,'evidence':str(evidence)}))

if __name__=='__main__': main()
