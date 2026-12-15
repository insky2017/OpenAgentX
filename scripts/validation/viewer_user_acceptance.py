#!/usr/bin/env python3
"""Real isolated user-admin CLI + HTTPS/oaxctl acceptance; never uses production.

Build the candidate separately, then pass --binary /absolute/path/openagentx.
Passwords stay in memory/controlled child environment; reports redact all secrets.
The daemon binds loopback, a TLS proxy preserves real server responses, and the
known Task is submitted through the owner API to an Agent with no Worker.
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
    parser.add_argument('--role', choices=('viewer', 'caller'), default='viewer')
    args = parser.parse_args()
    os.umask(0o077)
    binary = args.binary.resolve(strict=True)
    account = 'acceptance-' + args.role
    evidence = args.evidence.resolve()
    evidence.mkdir(parents=True, exist_ok=False, mode=0o700)
    private = Path(tempfile.mkdtemp(prefix='oax-viewer-'))
    db, uds = private/'db.sqlite', private/'daemon.sock'
    for name in ('profile', 'runtime', 'web', 'workspace'):
        (private/name).mkdir(mode=0o700)
    env = {k: os.environ[k] for k in ('PATH', 'LANG', 'TERM') if k in os.environ}
    env.update(OPENAGENTX_HOME=str(private/'profile'), XDG_CONFIG_HOME=str(private/'config'),
               XDG_STATE_HOME=str(private/'state'), XDG_RUNTIME_DIR=str(private/'runtime'),
               DBUS_SESSION_BUS_ADDRESS='unix:path='+str(private/'runtime/absent-bus'))
    owner_password, viewer_password = secrets.token_urlsafe(32), secrets.token_urlsafe(32)
    secret_values = [owner_password, viewer_password]
    report = {'started_at': dt.datetime.now(dt.timezone.utc).isoformat(),
              'binary': str(binary), 'binary_sha256': sha(binary), 'harness_sha256': sha(Path(__file__)),
              'private_fixture': str(private), 'transport': 'real HTTPS proxy to isolated real HTTP daemon',
              'scope': 'CLI, PTY, HTTP, HTTPS, oaxctl; no Worker/model/browser', 'role': args.role,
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
        (private/'ROLE.md').write_text('Isolated read-only acceptance Agent; no Worker is launched.\n')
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
        owner_cookie = cookie(owner_state)
        owner_before_status, owner_before = request('/api/auth/v1/session', owner_cookie)
        check('owner_session_before', owner_before_status == 200)
        created = run([ROOT/'clients/oaxctl', 'dispatch', 'viewer-fixture', 'Known isolated Task; no Worker.',
                       '--key', 'viewer-known-task'], owner_env)
        check('known_task_created_via_owner_api', created.returncode == 0)
        task_id = json.loads(created.stdout)['task_id']
        report['known_task_id'] = task_id
        create = [binary, 'user', 'create', '--db', db, '--username', account, '--role', args.role]
        viewer_create = pty_run(create, [owner_password, viewer_password, viewer_password])
        check('viewer_created_hidden_pty', viewer_create['exit_code'] == 0 and viewer_create['password_prompts_answered'] == 3)
        states = []
        for number in (1, 2):
            state, child = client('viewer'+str(number), account, viewer_password)
            check('viewer_login_'+str(number), run([ROOT/'clients/oaxctl', 'login'], child).returncode == 0)
            token = cookie(state)
            states.append((state, child, token))
        check('two_distinct_viewer_cookies', states[0][2] != states[1][2])
        state, viewer_env, viewer_cookie = states[0]
        for argv in (['whoami'], ['agents', '--json'], ['tasks', '--json'], ['show', task_id]):
            result = run([ROOT/'clients/oaxctl', *argv], viewer_env)
            check('viewer_'+argv[0], result.returncode == 0)
            data = json.loads(result.stdout)
            if argv[0] == 'whoami':
                check('viewer_role_is_exact', data['principal']['roles'] == [args.role])
            elif argv[0] == 'show':
                check('viewer_show_known_task', data['task']['id'] == task_id)

        if args.role == 'caller':
            for agent_id in ('orchestrator', 'pay-service', 'openagentx'):
                definition = json.loads((private/'agent.yaml').read_text())
                definition.update(agent_id=agent_id, principal_id='agent-'+agent_id, display_name=agent_id)
                definition_path = private/(agent_id+'.yaml')
                definition_path.write_text(json.dumps(definition))
                check('register_'+agent_id, pty_run([binary, 'agent', 'apply', '--db', db, '--file', definition_path], [owner_password])['exit_code'] == 0)
            created = run([ROOT/'clients/oaxctl', 'dispatch', 'orchestrator', 'Isolated caller request.', '--key', 'caller-orchestrator'], viewer_env)
            check('caller_dispatch_orchestrator', created.returncode == 0)
            orchestrator_task = json.loads(created.stdout)['task_id']
            duplicate_dispatch = run([ROOT/'clients/oaxctl', 'dispatch', 'orchestrator', 'Isolated caller request.', '--key', 'caller-orchestrator'], viewer_env)
            check('caller_dispatch_idempotency', duplicate_dispatch.returncode == 0 and json.loads(duplicate_dispatch.stdout)['task_id'] == orchestrator_task)
            # A queued follow-up requires an advertised live backend. Exercise
            # the real Worker registration/heartbeat API without consuming work
            # or starting a model; this is explicitly a protocol fixture.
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
                    if response.status >= 300:
                        raise RuntimeError('isolated_worker_protocol_'+str(response.status))
                    return json.loads(payload) if payload else {}
                finally:
                    connection.close()
            descriptor = {'adapter_id':'codex-acp','backend_type':'codex','version':'1','launch_protocol':'acp',
                'models':['default'],'reasoning_modes':['backend_default'],'session_modes':['new','resume'],
                'steer':'native','approval':'native','cancel':'native','network_modes':['inherit','direct'],
                'streams':True,'max_concurrency':1}
            session = worker_request('/api/v1/workers/register', {'contract_version':'v1', 'agent_id':'orchestrator',
                'worker_instance_id':'caller-fixture-worker','transport':'unix','capabilities':['coding'],
                'backends':[{'backend_id':'local','descriptor':descriptor,'health':'healthy'}]})
            worker = session['worker']
            worker_request('/api/v1/workers/caller-fixture-worker/heartbeat', {'worker_instance_id':'caller-fixture-worker',
                'generation':worker['generation'],'fencing_token':worker['fencing_token'], 'status':'online',
                'backend_health':{'local':'healthy'}}, session['session_token'])
            report['followup_backend'] = 'isolated registration/heartbeat protocol fixture; no mailbox consumption or model'
            check('caller_say_orchestrator', run([ROOT/'clients/oaxctl', 'say', orchestrator_task, 'Additional isolated instruction.'], viewer_env).returncode == 0)
            wait = run([ROOT/'clients/oaxctl', 'wait', orchestrator_task, '--timeout', '1', '--interval', '1'], viewer_env)
            check('caller_wait_reads_queued_task', wait.returncode == 3 and 'client wait expired' in wait.stderr)
            non_orchestrator = {}
            for target in ('pay-service', 'openagentx'):
                seeded = run([ROOT/'clients/oaxctl', 'dispatch', target, 'Owner-only fixture task.'], owner_env)
                check('owner_dispatch_'+target, seeded.returncode == 0)
                non_orchestrator[target] = json.loads(seeded.stdout)['task_id']
            def ledger_snapshot():
                with sqlite3.connect(db.as_uri()+'?mode=ro', uri=True) as c:
                    return {table: sha_bytes(json.dumps(c.execute('SELECT * FROM '+table+' ORDER BY 1').fetchall()).encode())
                            for table in ('tasks','messages','mailbox_items','event_journal')}
            def sha_bytes(value):
                return hashlib.sha256(value).hexdigest()
            before_denials = ledger_snapshot()
            for target, other_task in non_orchestrator.items():
                for argv in (['dispatch', target, 'Forbidden.'], ['say', other_task, 'Forbidden.']):
                    rejected = run([ROOT/'clients/oaxctl', *argv], viewer_env)
                    check('caller_forbidden_'+argv[0]+'_'+target, rejected.returncode != 0 and 'HTTP 403' in rejected.stderr)
            csrf = json.loads((state/'oaxctl/session.json').read_text())['csrf_token']
            for path, method in (
                ('/api/control/v1/tasks/'+orchestrator_task+'/cancel', 'POST'),
                ('/api/control/v1/tasks/'+orchestrator_task+'/review', 'POST'),
                ('/api/control/v1/approvals/missing/decisions', 'POST'),
                ('/api/console/v1/agents/orchestrator/model-settings', 'PUT'),
                ('/api/control/v1/network-profiles', 'POST'),
                ('/api/control/v1/network-bindings/mode/publish', 'POST'),
                ('/api/console/v1/web-sessions/revoke', 'POST'),
                ('/api/admin/v1/workers/missing/stop', 'POST'),
                ('/api/control/v1/tasks/missing/messages', 'POST')):
                status, _ = request(path, viewer_cookie, method, {}, csrf)
                check('caller_403_'+path, status == 403, status=status)
            status, _ = request('/api/control/v1/tasks', viewer_cookie, 'POST',
                {'target_agent_id':'orchestrator', 'new_session':{}, 'meta':{'idempotency_key':'caller-new-session'}}, csrf)
            check('caller_new_session_forbidden', status == 403)
            status, _ = request('/api/control/v1/tasks', viewer_cookie, 'POST', {'target_agent_id':'orchestrator'})
            check('caller_csrf_required', status == 403)
            check('forbidden_writes_leave_ledger_unchanged', before_denials == ledger_snapshot())
            stream = http.client.HTTPConnection('127.0.0.1', http_port, timeout=5)
            stream.request('GET', '/api/observe/v1/events/stream?after_sequence=0', headers={'Cookie':'openagentx_session='+viewer_cookie})
            response = stream.getresponse()
            check('caller_normal_sse', response.status == 200 and 'text/event-stream' in response.getheader('Content-Type','') and bool(response.fp.readline()))
            stream.close()
            status, _ = request('/api/observe/v1/events/stream?mode=diagnostic', viewer_cookie)
            check('caller_diagnostic_sse_forbidden', status == 403)

        before_dispatch = len(report['http'])
        rejected = run([ROOT/'clients/oaxctl', 'dispatch', 'viewer-fixture', 'Viewer forbidden command.',
                        '--key', 'viewer-denied'], viewer_env)
        requests = report['http'][before_dispatch:]
        check('viewer_dispatch_reaches_server_403', rejected.returncode != 0 and 'HTTP 403' in rejected.stderr and
              any(r == {'method': 'POST', 'path': '/api/control/v1/tasks', 'status': 403} for r in requests))
        duplicate = pty_run(create, [owner_password, viewer_password, viewer_password])
        check('same_username_rejected', duplicate['exit_code'] != 0)
        owner_collision = pty_run([binary, 'user', 'create', '--db', db, '--username', 'owner', '--role', 'viewer'],
                                  [owner_password, viewer_password, viewer_password])
        check('owner_username_collision_rejected', owner_collision['exit_code'] != 0)
        forbidden_owner = pty_run([binary, 'user', 'disable', '--db', db, '--username', 'owner'], [owner_password])
        check('owner_disable_rejected', forbidden_owner['exit_code'] != 0)
        disable = [binary, 'user', 'disable', '--db', db, '--username', account]
        check('viewer_disable', pty_run(disable, [owner_password])['exit_code'] == 0)
        for number, (_, _, token) in enumerate(states, 1):
            for path in ('/api/auth/v1/session', '/api/observe/v1/overview', '/api/observe/v1/tasks/'+task_id):
                status, _ = request(path, token)
                check('disabled_cookie_'+str(number)+'_'+path.rsplit('/', 1)[-1], status == 401, http_status=status)
        status, _ = request('/api/control/v1/tasks', states[0][2], 'POST', {'target_agent_id':'orchestrator'})
        check('disabled_cookie_write_401', status == 401)
        status, _ = request('/api/auth/v1/login', method='POST', body={'username': account, 'password': viewer_password})
        check('disabled_viewer_new_login_rejected', status == 401, http_status=status)
        def administration_snapshot():
            with sqlite3.connect(db.as_uri()+'?mode=ro', uri=True) as connection:
                return {table: hashlib.sha256(json.dumps(connection.execute('SELECT * FROM '+table+' ORDER BY 1').fetchall()).encode()).hexdigest()
                        for table in ('web_users', 'principals', 'web_sessions', 'event_journal')}
        before_repeat = administration_snapshot()
        repeated = pty_run(disable, [owner_password])
        check('repeated_disable_idempotent', repeated['exit_code'] == 0 and before_repeat == administration_snapshot(),
              unchanged_tables=sorted(before_repeat))
        status, owner_after = request('/api/auth/v1/session', owner_cookie)
        check('owner_original_cookie_still_valid', status == 200 and owner_before['principal'] == owner_after['principal'] and cookie(owner_state) == owner_cookie)
        status, tasks = request('/api/observe/v1/tasks?limit=100', owner_cookie)
        check('denied_dispatch_has_no_task_effect', status == 200 and len(tasks['tasks']) == (4 if args.role == 'caller' else 1) and task_id in [t['id'] for t in tasks['tasks']])
        with sqlite3.connect(db.as_uri()+'?mode=ro', uri=True) as connection:
            report['schema_version'] = connection.execute('SELECT version FROM schema_meta WHERE singleton=1').fetchone()[0]
            statuses = connection.execute('SELECT u.username,u.status,p.status FROM web_users u JOIN principals p ON u.principal_id=p.principal_id ORDER BY u.username').fetchall()
            check('web_user_and_principal_status_agree', statuses == [(account, 'disabled', 'disabled'), ('owner', 'active', 'active')], statuses=statuses)
            session_counts = connection.execute('SELECT u.username,count(*),sum(s.revoked_at IS NOT NULL) FROM web_sessions s JOIN web_users u ON s.web_user_id=u.web_user_id GROUP BY u.username ORDER BY u.username').fetchall()
            check('viewer_sessions_revoked_owner_session_unchanged', session_counts == [(account, 2, 2), ('owner', 1, 0)], counts=session_counts)
            journal_counts = dict(connection.execute('SELECT event_type,count(*) FROM event_journal GROUP BY event_type'))
            check('one_viewer_create_and_disable_event', journal_counts.get('web_user.created') == 2 and journal_counts.get('web_user.disabled') == 1, counts=journal_counts)
            tables = {row[0] for row in connection.execute("SELECT name FROM sqlite_master WHERE type='table'")}
            if 'run_attempts' in tables:
                check('no_model_run_attempt', connection.execute('SELECT count(*) FROM run_attempts').fetchone()[0] == 0)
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
