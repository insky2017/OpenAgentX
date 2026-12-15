#!/usr/bin/env python3
"""Real isolated user-list and approval/cancel HTTPS acceptance; never uses production.

Build the candidate separately, then pass --binary /absolute/path/openagentx.
Passwords stay in memory/controlled child environment; reports redact all secrets.
The daemon binds loopback, a TLS proxy preserves real server responses, and the
known Tasks and approvals use the Control/Worker APIs with a protocol fixture.
No model process or production service is started.
"""
import argparse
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
    parser.add_argument('--probe-stale', action='store_true', help='record the pre-fix stale-version behavior')
    args = parser.parse_args()
    os.umask(0o077)
    binary = args.binary.resolve(strict=True)
    evidence = args.evidence.resolve()
    evidence.mkdir(parents=True, exist_ok=False, mode=0o700)
    private = Path(tempfile.mkdtemp(prefix='oax-accounts-'))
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
              'scope': 'CLI, PTY, real HTTP/HTTPS daemon and Worker protocol fixture; no model/browser', 'role': 'owner/operator/caller/viewer',
              'cases': [], 'commands': [], 'http': []}
    daemon = proxy = None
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
        (private/'agent.yaml').write_text(json.dumps({'version': 1, 'agent_id': 'viewer-fixture',
            'principal_id': 'agent-viewer-fixture', 'organization_id': 'default', 'display_name': 'Viewer fixture',
            'profile': {'instructions_path': str(private/'ROLE.md'), 'workspace_root': str(private/'workspace'),
                        'capabilities': ['coding']}}))
        agent = pty_run([binary, 'agent', 'apply', '--db', db, '--file', private/'agent.yaml'], [owner_password])
        check('agent_apply', agent['exit_code'] == 0)
        with socket.socket() as reservation:
            reservation.bind(('127.0.0.1', 0))
            http_port = reservation.getsockname()[1]
        serve = [str(binary), 'serve', '--db', str(db), '--socket', str(uds),
                 '--http-addr', f'127.0.0.1:{http_port}', '--web-dir', str(private/'web')]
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
                connection = http.client.HTTPConnection('127.0.0.1', http_port, timeout=10)
                try:
                    body = self.rfile.read(int(self.headers.get('Content-Length', '0')))
                    headers = {k: v for k, v in self.headers.items() if k.lower() != 'connection'}
                    connection.request(self.command, self.path, body=body, headers=headers)
                    response = connection.getresponse()
                    raw = response.read()
                    report['http'].append({'method': self.command, 'path': self.path,
                                           'status': response.status})
                    self.send_response(response.status)
                    for name, value in response.getheaders():
                        if name.lower() not in ('connection', 'transfer-encoding', 'content-length'):
                            self.send_header(name, value)
                    self.send_header('Content-Length', str(len(raw)))
                    self.end_headers()
                    self.wfile.write(raw)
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
        for role in ('operator', 'caller', 'viewer'):
            password = secrets.token_urlsafe(32)
            secret_values.append(password)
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

        def snapshot():
            with sqlite3.connect(db.as_uri()+'?mode=ro', uri=True) as connection:
                return {table: hashlib.sha256(json.dumps(connection.execute('SELECT * FROM '+table+' ORDER BY 1').fetchall()).encode()).hexdigest()
                        for table in ('tasks', 'run_attempts', 'approval_requests', 'approval_decisions', 'mailbox_items', 'event_journal')}

        def list_snapshot():
            with sqlite3.connect(db.as_uri()+'?mode=ro', uri=True) as connection:
                return hashlib.sha256('\n'.join(connection.iterdump()).encode()).hexdigest()
        before_list = list_snapshot()
        with sqlite3.connect(db.as_uri()+'?mode=ro', uri=True) as connection:
            digests = [row[0] for row in connection.execute('SELECT password_hash FROM web_users')]
        secret_values.extend(digests)
        for output_args in ([], ['--json']):
            listed = run([binary, 'user', 'list', '--db', db, *output_args])
            check('list_'+('json' if output_args else 'table'), listed.returncode == 0)
            check('list_has_no_secrets_'+str(bool(output_args)), not any(d in listed.stdout+listed.stderr for d in digests)
                  and 'password' not in listed.stdout and 'argon2id' not in listed.stdout)
            if output_args:
                values = json.loads(listed.stdout)
                check('list_safe_fields_and_all_roles', len(values) == 4 and all(set(v) == {'username', 'display_name', 'roles', 'status', 'created_at', 'updated_at'} for v in values)
                      and {v['username']:v['roles'] for v in values} == {r:[r] for r in roles})
        check('list_no_database_changes', before_list == list_snapshot())
        missing = private/'absent'/'db.sqlite'
        check('list_missing_does_not_create', run([binary, 'user', 'list', '--db', missing]).returncode != 0 and not missing.parent.exists())
        malformed = private/'malformed.db'
        with sqlite3.connect(malformed) as connection:
            connection.execute('CREATE TABLE marker(value TEXT)')
        malformed_before = sha(malformed)
        check('list_old_schema_no_migration', run([binary, 'user', 'list', '--db', malformed]).returncode != 0 and sha(malformed) == malformed_before)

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
        session = worker_request('/api/v1/workers/register', {'contract_version':'v1', 'agent_id':'viewer-fixture',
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
             'agent_id':'viewer-fixture','backend_id':'local','mode':'inherit',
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

        def dispatch(label):
            result = run([ROOT/'clients/oaxctl', 'dispatch', 'viewer-fixture', 'Isolated '+label,
                          '--key', 'accounts-'+label], owner_env)
            check('dispatch_'+label, result.returncode == 0)
            return json.loads(result.stdout)['task_id']

        def approval(label):
            task_id = dispatch(label)
            item = worker_request('/api/v1/workers/accounts-fixture-worker/mailbox/claim',
                {**guard, 'agent_id':'viewer-fixture', 'work_capacity':1, 'wait_seconds':0}, token)['item']
            check('claim_'+label, item['task_id'] == task_id)
            turn = worker_request('/api/v1/mailbox/'+item['mailbox_item_id']+'/begin-attempt',
                {**guard, 'agent_id':'viewer-fixture', 'expected_item_state':'claimed'}, token)['turn']
            run_id = turn['run_attempt']['run_id']
            approval_id = 'approval-'+label
            worker_request('/api/v1/run-attempts/'+run_id+'/events', {**guard,
                'expected_run_version':turn['run_attempt']['version'], 'events':[{'type':'approval.requested',
                'payload':{'approval_request_id':approval_id,'scope_digest':'scope-'+label,
                           'expires_at':(dt.datetime.now(dt.timezone.utc)+dt.timedelta(hours=1)).isoformat()},
                'occurred_at':dt.datetime.now(dt.timezone.utc).isoformat()}]}, token)
            detail = json.loads(run([ROOT/'clients/oaxctl', 'show', task_id], owner_env).stdout)
            return task_id, approval_id, detail['task']['version'], run_id

        def finish(run_id):
            # The protocol fixture consumes the approval delivery; no model executes it.
            item = worker_request('/api/v1/workers/accounts-fixture-worker/mailbox/claim',
                {**guard, 'agent_id':'viewer-fixture', 'work_capacity':0, 'wait_seconds':0}, token).get('item')
            check('approval_delivery_claimed_'+run_id, item is not None and item['kind'] == 'approval' and item['target_run_id'] == run_id)
            worker_request('/api/v1/mailbox/'+item['mailbox_item_id']+'/accept',
                {**guard, 'expected_item_state':'claimed', 'outcome':'accepted'}, token)
            # Release the fixture's active run using the real Worker API before next claim.
            with sqlite3.connect(db.as_uri()+'?mode=ro', uri=True) as connection:
                version, task_version = connection.execute('SELECT r.version,t.version FROM run_attempts r JOIN tasks t ON r.task_id=t.task_id WHERE r.run_id=?', (run_id,)).fetchone()
            worker_request('/api/v1/run-attempts/'+run_id+'/finish', {**guard, 'expected_run_version':version, 'expected_task_version':task_version,
                'result':{'status':'canceled','result':'Isolated protocol fixture cleanup', 'side_effects_known':True}}, token)

        for role in ('owner', 'operator'):
            for decision in ('approve', 'reject'):
                label = role+'-'+decision
                task_id, approval_id, version, run_id = approval(label)
                if args.probe_stale:
                    result = run([ROOT/'clients/oaxctl', decision, approval_id, '--expected-version', str(version+100), '--key', label+'-stale'], roles[role])
                    report['stale_probe'] = {'exit_code': result.returncode, 'task_version':version, 'sent_version':version+100}
                    with sqlite3.connect(db.as_uri()+'?mode=ro', uri=True) as connection:
                        report['stale_probe']['persisted_decisions'] = connection.execute('SELECT count(*) FROM approval_decisions WHERE approval_request_id=?', (approval_id,)).fetchone()[0]
                    check('stale_probe_reproduced', result.returncode == 0 and report['stale_probe']['persisted_decisions'] == 1)
                    finish(run_id)
                    break
                before = snapshot()
                for denied_role in ('viewer','caller'):
                    for action in ('approve','reject'):
                        denied = run([ROOT/'clients/oaxctl', action, approval_id, '--expected-version', str(version+100), '--key', label+'-'+denied_role+'-'+action], roles[denied_role])
                        check(denied_role+'_'+label+'_'+action+'_403', denied.returncode == 2 and 'HTTP 403' in denied.stderr)
                stale = run([ROOT/'clients/oaxctl', decision, approval_id, '--expected-version', str(version+100), '--key', label+'-stale'], roles[role])
                check(label+'_stale_rejected', stale.returncode == 2 and 'HTTP 409' in stale.stderr)
                check(label+'_denials_no_ledger_change', before == snapshot())
                argv = [ROOT/'clients/oaxctl', decision, approval_id, '--expected-version', str(version), '--key', label]
                accepted = run(argv, roles[role])
                check(label+'_accepted', accepted.returncode == 0)
                after = snapshot()
                replay = run(argv, roles[role])
                check(label+'_replay_no_effect', replay.returncode == 0 and snapshot() == after)
                with sqlite3.connect(db.as_uri()+'?mode=ro', uri=True) as connection:
                    row = connection.execute('SELECT decision,state FROM approval_decisions WHERE approval_request_id=?', (approval_id,)).fetchall()
                    check(label+'_persisted', row == [(decision,'persisted')])
                    check(label+'_mailbox_journal', connection.execute("SELECT count(*) FROM mailbox_items WHERE approval_decision_id IN (SELECT approval_decision_id FROM approval_decisions WHERE approval_request_id=?)", (approval_id,)).fetchone()[0] == 1 and connection.execute("SELECT count(*) FROM event_journal WHERE aggregate_id=? AND event_type='approval.decided'",(approval_id,)).fetchone()[0] == 1)
                finish(run_id)
                settled = snapshot()
                settled_replay = run(argv, roles[role])
                check(label+'_settled_replay_no_effect', settled_replay.returncode == 0 and snapshot() == settled)
                opposite = 'reject' if decision == 'approve' else 'approve'
                conflicting = run([ROOT/'clients/oaxctl', opposite, approval_id, '--expected-version', str(version), '--key', label], roles[role])
                check(label+'_same_key_conflict', conflicting.returncode == 2 and 'HTTP 409' in conflicting.stderr and snapshot() == settled)
            if args.probe_stale:
                break
            task_id = dispatch(role+'-cancel')
            version = json.loads(run([ROOT/'clients/oaxctl','show',task_id],owner_env).stdout)['task']['version']
            before = snapshot()
            for denied_role in ('caller','viewer'):
                denied = run([ROOT/'clients/oaxctl','cancel',task_id,'--expected-version',str(version+100),'--key',role+'-'+denied_role+'-cancel'],roles[denied_role])
                check(denied_role+'_'+role+'_cancel_403', denied.returncode == 2 and 'HTTP 403' in denied.stderr)
            stale = run([ROOT/'clients/oaxctl','cancel',task_id,'--expected-version',str(version+100),'--key',role+'-cancel-stale'],roles[role])
            check(role+'_cancel_stale_rejected', stale.returncode == 2)
            check(role+'_cancel_denials_unchanged', before == snapshot())
            argv = [ROOT/'clients/oaxctl','cancel',task_id,'--expected-version',str(version),'--key',role+'-cancel']
            check(role+'_cancel_accepted',run(argv,roles[role]).returncode == 0)
            after = snapshot()
            check(role+'_cancel_replay',run(argv,roles[role]).returncode == 0 and after == snapshot())
            with sqlite3.connect(db.as_uri()+'?mode=ro',uri=True) as connection:
                check(role+'_cancel_persisted', connection.execute('SELECT status FROM tasks WHERE task_id=?',(task_id,)).fetchone()[0] == 'canceled')
                check(role+'_cancel_journal', connection.execute("SELECT count(*) FROM event_journal WHERE aggregate_id=? AND event_type='task.cancel_requested'",(task_id,)).fetchone()[0] == 1)
        check('disable_list_fixture', pty_run([binary,'user','disable','--db',db,'--username','viewer'],[owner_password])['exit_code'] == 0)
        listed = json.loads(run([binary,'user','list','--db',db,'--json']).stdout)
        check('list_disabled_status', next(v for v in listed if v['username']=='viewer')['status'] == 'disabled')
        success = True
    except Exception as error:
        report['failure'] = {'type': type(error).__name__, 'message': redact(str(error))[:400]}
    finally:
        if proxy:
            proxy.shutdown()
            proxy.server_close()
        if daemon:
            daemon.terminate()
            try:
                daemon.wait(timeout=8)
            except subprocess.TimeoutExpired:
                daemon.kill()
                daemon.wait(timeout=3)
            report['cleanup'] = {'daemon_stopped': daemon.poll() is not None, 'exit_code': daemon.returncode}
            daemon_log.close()
        report['result'] = 'PASS' if success else 'FAIL'
        report['finished_at'] = dt.datetime.now(dt.timezone.utc).isoformat()
        (evidence/'result.json').write_text(json.dumps(report, ensure_ascii=False, indent=2)+'\n')
        (evidence/'SHA256SUMS').write_text(sha(evidence/'result.json')+'  result.json\n')
    print(json.dumps({'result': report['result'], 'evidence': str(evidence), 'case_count': len(report['cases']),
                      'failure': report.get('failure')}, ensure_ascii=False))
    return 0 if success else 1


if __name__ == '__main__':
    raise SystemExit(main())
