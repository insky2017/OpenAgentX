#!/usr/bin/env python3
"""Isolated real-process orchestration tests. Never contact host systemd.

This fixture implements the HTTP/WS boundaries with small real processes, not
real OpenAgentX scheduling. The release gate separately uses real daemon,
Workers and the production-copy database.
"""
import base64
from contextlib import closing
import fcntl
import hashlib
import http.server
import importlib.machinery
import importlib.util
import inspect
import json
import os
from pathlib import Path
import signal
import socket
import socketserver
import sqlite3
import struct
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock
from urllib.parse import parse_qs, urlsplit

HERE = Path(__file__).resolve()
ROOT = HERE.parents[2]
TOOL = ROOT / 'scripts/operations/oax-deploy'
loader = importlib.machinery.SourceFileLoader('oax_deploy', str(TOOL))
spec = importlib.util.spec_from_loader(loader.name, loader)
deploy = importlib.util.module_from_spec(spec)
loader.exec_module(deploy)
REAL_ADAPTER = False


def write(path, data):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    path.write_text(json.dumps(data))
    path.chmod(0o600)


def read(path, default=None):
    try:
        return json.loads(Path(path).read_text())
    except FileNotFoundError:
        return default


def unit_file(root, name):
    return root / 'control' / (name + '.json')


def process_identity(pid):
    try:
        directory = Path('/proc') / str(pid)
        if directory.stat().st_uid != os.getuid():
            return None
        fields = (directory / 'stat').read_text().rsplit(')', 1)[1].split()
        if fields[0] == 'Z':
            return None
        return int(fields[19])
    except (OSError, ValueError, IndexError):
        return None


def unit_state(root, name):
    value = read(unit_file(root, name), {'active': False, 'pid': 0, 'generation': 0, 'started': 0, 'start_ticks': None})
    if value['active'] and (process_identity(value['pid']) is None or process_identity(value['pid']) != value.get('start_ticks')):
        value = dict(value, active=False, pid=0)
    return value


def control(root):
    return read(root / 'control.json', {})


def busy_fixture(root, agent, unit):
    return (unit['active'] and unit['generation'] > 1 and
            control(root).get('busy_on_restart') == agent)


def cli_fixture(root, version, args):
    if args[:2] == ['schema', 'migrate']:
        staged = Path(args[args.index('--db') + 1])
        if staged.name != 'upgrade.db' or staged.resolve() == (root / 'home/data/openagentx.db').resolve():
            return 4
        if control(root).get('false_schema_ack'):
            print('OpenAgentX schema v8 verified')
            return 0
        return subprocess.call([root / 'schema-cli', *args])
    if args[:2] == ['agent', 'pause']:
        if control(root).get('refuse_pause') == args[2]:
            return 1
        return ctl_fixture(root, ['--user', 'stop', 'openagentx-worker@' + args[2] + '.service'])
    if args[:2] == ['agent', 'status']:
        for agent in ('alpha', 'beta', 'gamma'):
            value = unit_state(root, 'openagentx-worker@' + agent + '.service')
            readiness = {'ready': value['active'], 'can_start_now': value['active'], 'reason': '可开始工作'}
            if busy_fixture(root, agent, value):
                readiness.update(can_start_now=False, reason_code='READY_BUSY', reason='正在工作，新任务将排队')
            print(json.dumps({'agent_id': agent, 'readiness': readiness}))
    elif args[:2] == ['admin', 'compact-journal']:
        db = args[args.index('--db') + 1]
        con = sqlite3.connect(db)
        con.execute("DELETE FROM events WHERE kind='heartbeat'")
        con.commit()
        if control(root).get('compact_fail'):
            con.close()
            return 3
        con.execute('VACUUM')
        con.close()
        print(json.dumps({'preview': False, 'vacuumed': True, 'total_events': 121, 'heartbeat_events': 120, 'removable_events': 120, 'deleted_events': 120, 'latest_sequence': 121, 'non_heartbeat_sha256': 'a' * 64}))
    else:
        return 2
    return 0


def ctl_fixture(root, args):
    action, unit = args[1:3]
    value = unit_state(root, unit)
    if action == 'show':
        if control(root).get('transition') and not (root / 'transition-observed').exists():
            (root / 'transition-observed').touch()
            print('ActiveState=activating')
        else:
            print('ActiveState=' + ('active' if value['active'] else 'inactive'))
        print('MainPID=' + str(value['pid']))
        print('ExecMainStartTimestampMonotonic=' + str(value['started']))
        return 0
    with (root / 'actions.jsonl').open('a') as stream:
        stream.write(json.dumps({'action': action, 'unit': unit}) + '\n')
    if action in ('stop', 'restart') and value['active']:
        fd = os.pidfd_open(value['pid'])
        try:
            if process_identity(value['pid']) != value['start_ticks']:
                return 5
            signal.pidfd_send_signal(fd, signal.SIGTERM)
        finally:
            os.close(fd)
        stop_started = time.monotonic()
        stop_deadline = stop_started + 30
        while process_identity(value['pid']) == value['start_ticks']:
            remaining = stop_deadline - time.monotonic()
            if remaining <= 0:
                break
            time.sleep(min(0.05, remaining))
        exited = process_identity(value['pid']) != value['start_ticks']
        observation = {'unit': unit, 'pid': value['pid'], 'start_ticks': value['start_ticks'],
                       'elapsed_seconds': time.monotonic() - stop_started,
                       'timeout_seconds': 30, 'exited': exited, 'signal': 'SIGTERM'}
        with (root / 'stop-observations.jsonl').open('a') as stream:
            os.chmod(stream.name, 0o600)
            stream.write(json.dumps(observation) + '\n')
        if not exited:
            return 3
        value.update(active=False, pid=0)
        if unit != 'openagentx.service' and control(root).get('lease_delay'):
            value['lease_pending_until'] = time.monotonic() + control(root)['lease_delay']
        write(unit_file(root, unit), value)
    if action in ('start', 'restart'):
        if value['active']:
            return 0
        if value.get('lease_pending_until', 0) > time.monotonic():
            return 8
        if not REAL_ADAPTER and unit == 'openagentx.service' and control(root).get('fail_bad_daemon') and 'BAD_CANDIDATE' in (root / 'bin/openagentx').read_text():
            return 7
        component = 'daemon' if unit == 'openagentx.service' else unit.split('@')[1].split('.')[0]
        process_spec = control(root).get('process_commands', {}).get(unit)
        if REAL_ADAPTER and not process_spec:
            return 6
        command = process_spec['argv'] if process_spec else [sys.executable, str(HERE), '--fixture', 'server', str(root), component]
        child_env = dict(os.environ, **(process_spec.get('env', {}) if process_spec else {}))
        log = None
        if process_spec and process_spec.get('log_file'):
            log = open(process_spec['log_file'], 'ab')
            os.chmod(log.name, 0o600)
        try:
            proc = subprocess.Popen(command, cwd=process_spec.get('cwd') if process_spec else None, env=child_env, umask=0o077, stdin=subprocess.DEVNULL, stdout=log or subprocess.DEVNULL, stderr=log or subprocess.DEVNULL, start_new_session=True)
        finally:
            if log:
                log.close()
        value.update(active=True, pid=proc.pid, generation=value['generation'] + 1, started=time.monotonic_ns(), start_ticks=process_identity(proc.pid))
        write(unit_file(root, unit), value)
        endpoint = root / 'home/run/openagentx.sock' if component == 'daemon' else root / ('runtime-' + component + '.sock')
        if not process_spec and component != 'daemon' and root.stat().st_mode & 0o077:
            endpoint = root / 'home/run' / endpoint.name
        if process_spec:
            if not process_spec.get('ready_socket'):
                return 0 if proc.poll() is None else 7
            endpoint = Path(process_spec['ready_socket'])
        for _ in range(200):
            if proc.poll() is not None:
                value.update(active=False, pid=0)
                write(unit_file(root, unit), value)
                return 7
            if endpoint.exists():
                try:
                    probe = socket.socket(socket.AF_UNIX)
                    probe.connect(str(endpoint))
                    probe.close()
                    return 0
                except OSError:
                    pass
            time.sleep(0.01)
        return 4
    return 0


def network_fixture(root):
    values = read(root / 'network.json')
    if values is None or not control(root).get('network_recheck'):
        bindings = []
        for agent in ('alpha', 'beta'):
            unit = unit_state(root, 'openagentx-worker@' + agent + '.service')
            backend = 'agy' if control(root).get('batch') == agent else 'codex'
            bindings.append({'agent_id': agent, 'backend_id': backend, 'mode': 'inherit', 'version': 1, 'policy_version': 1,
                             'desired_status': 'applied', 'applied_worker_id': agent + '-' + str(unit['generation']),
                             'applied_generation': unit['generation'], 'applied_mode': 'inherit', 'applied_policy_version': 1,
                             'applied_binding_revision': 1})
        values = {'bindings': bindings, 'mode_tests': []}
    return values


class FixtureHTTP(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        root = self.server.root
        route = urlsplit(self.path)
        query = parse_qs(route.query)
        state = control(root)
        if route.path == '/api/observe/v1/network-profiles':
            obj = network_fixture(root)
        elif route.path == '/api/console/v1/agents':
            obj = {'agents': [{'agent_id': a, 'workspace_root': str(root / 'workspace')} for a in ('alpha', 'beta', 'gamma')], 'has_more': False}
        elif route.path == '/api/console/v1/attach':
            a = query['agent_id'][0]
            unit = unit_state(root, 'openagentx-worker@' + a + '.service')
            bad = 'BAD_CANDIDATE' in (root / 'bin/openagentx').read_text()
            network_ready = not state.get('network_recheck') or any(b['agent_id'] == a and b.get('applied_generation') == unit['generation'] and b.get('desired_status') == 'applied' for b in network_fixture(root)['bindings'])
            lease_active = unit.get('lease_pending_until', 0) > time.monotonic()
            obj = {'agent_id': a, 'worker_status': 'online' if unit['active'] or lease_active else 'offline', 'worker_instance_id': a + '-' + str(unit['generation']) if unit['generation'] else '', 'generation': unit['generation'], 'readiness': {'ready': unit['active'] and not bad and network_ready, 'can_start_now': unit['active'] and not bad and network_ready, 'reason': '可开始工作'}, 'backend_health': {'codex': 'healthy' if not bad and network_ready else 'unavailable'}}
            if unit['active']:
                obj['lease_until'] = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() + 30))
                if not network_ready and state.get('auto_recheck'):
                    obj['readiness'].update(reason_code='NETWORK_REVALIDATING')
                    # Complete on the next attach, retaining the old policy revision.
                    if getattr(self.server, 'probing', None) == a:
                        values = network_fixture(root)
                        binding = next(b for b in values['bindings'] if b['agent_id'] == a)
                        binding.update(applied_worker_id=obj['worker_instance_id'], applied_generation=unit['generation'])
                        write(root / 'network.json', values)
                    self.server.probing = a
                if not network_ready and state.get('degraded'):
                    obj['worker_status'] = 'degraded'
                    obj['readiness'].update(reason_code='NETWORK_OWNER_CONFIRMATION_REQUIRED')
                    tested = any(t['agent_id'] == a for t in network_fixture(root)['mode_tests'])
                    if state.get('expire_before') == a or (state.get('expire_after_test') == a and tested):
                        obj['lease_until'] = '2001-01-01T00:00:00Z'
            if state.get('batch') == a:
                obj['backend_health'] = {'agy': obj['backend_health']['codex']}
            if busy_fixture(root, a, unit):
                obj['active_run'] = {'run_id': 'already-working'}
                if obj['readiness']['ready']:
                    obj['readiness'].update(can_start_now=False, reason_code='READY_BUSY', reason='正在工作，新任务将排队')
            if state.get('lease_identity_changed') and lease_active and not unit['active']:
                obj.update(worker_instance_id='unexpected-worker', generation=unit['generation'] + 1)
        elif route.path.endswith('/session'):
            a = route.path.split('/')[-2]
            obj = {'agent_id': a, 'backend_id': 'codex', 'thread_id': '' if a in state.get('empty_threads', []) else a + '-thread', 'version': 0}
            if state.get('batch') == a:
                obj.update(backend_id=query['backend_id'][0], thread_id=state.get('batch_thread', a + '-thread'))
        elif route.path == '/api/observe/v1/tasks':
            self.send_error(403)
            return
        elif route.path.startswith('/api/console/v1/agents/') and route.path.endswith('/tasks'):
            agent = route.path.split('/')[-2]
            tasks = [{'task_id': t.get('task_id', t.get('id')), 'status': t.get('status')} for t in state.get('tasks', []) if t.get('agent_id', 'alpha') == agent]
            # Exercise real cursor traversal even for tiny fixture sets.
            offset = int(query.get('cursor', ['0'])[0])
            obj = {'tasks': tasks[offset:offset + 2], 'has_more': offset + 2 < len(tasks)}
            if obj['has_more']:
                obj['next_cursor'] = str(offset + 2)
        else:
            self.send_error(404)
            return
        raw = json.dumps(obj).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


    def do_POST(self):
        root, state = self.server.root, control(self.server.root)
        obj = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        values = network_fixture(root)
        with (root / 'network-commands.jsonl').open('a') as stream:
            os.chmod(stream.name, 0o600)
            stream.write(json.dumps({'path': self.path, 'body': obj}) + '\n')
        if self.headers.get('Idempotency-Key') != obj['meta']['idempotency_key']:
            self.send_error(400)
            return
        if state.get('network_reject'):
            self.send_error(403)
            return
        if self.path.endswith('/tests'):
            binding = next(b for b in values['bindings'] if b['agent_id'] == obj['agent_id'])
            if binding['version'] != obj['meta']['expected_version']:
                self.send_error(409)
                return
            test = dict(obj, test_id='test-' + obj['agent_id'] + '-' + str(obj['generation']), state='succeeded', binding_revision=obj['meta']['expected_version'])
            values['mode_tests'].append(test)
            result = {'test_id': test['test_id']}
            if state.get('network_concurrent'):
                binding['version'] += 1
        elif self.path.endswith('/publish'):
            test = next(t for t in values['mode_tests'] if t['test_id'] == obj['test_id'])
            binding = next(b for b in values['bindings'] if b['agent_id'] == test['agent_id'])
            if binding['version'] != obj['meta']['expected_version']:
                self.send_error(409)
                return
            binding.update(version=binding['version'] + 1, policy_version=binding['policy_version'] + 1,
                           applied_worker_id=obj['worker_instance_id'], applied_generation=obj['generation'])
            binding.update(applied_binding_revision=binding['version'], applied_policy_version=binding['policy_version'])
            if state.get('fail_apply') == test['agent_id']:
                binding['desired_status'] = 'failed'
            result = {'binding_revision': binding['version'], 'policy_version': binding['policy_version']}
        else:
            self.send_error(404)
            return
        write(root / 'network.json', values)
        if state.get('network_uncertain') or state.get('lost_response_for') == obj['worker_instance_id']:
            self.close_connection = True
            return
        raw = json.dumps({'receipt': result}).encode()
        self.send_response(200)
        self.send_header('Content-Length', str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


class FixtureStaticHTTP(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        root, state = self.server.root, control(self.server.root)
        if state.get('http_redirect'):
            self.send_response(302)
            self.send_header('Location', 'http://192.0.2.1/never-follow')
            self.end_headers()
            return
        relative = 'index.html' if self.path == '/' else self.path.lstrip('/')
        if relative not in ('index.html', 'assets/app.js'):
            self.send_error(404)
            return
        raw = (root / 'home/web' / relative).read_bytes()
        if state.get('http_bad_when_candidate') and (root / 'home/web/index.html').read_text() == 'candidate/web':
            raw = b'wrong HTTP deployment'
        self.send_response(200)
        self.send_header('Content-Length', str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


class FixtureWS(socketserver.StreamRequestHandler):
    def handle(self):
        try:
            request = self.rfile.readline()
            if not request:
                return
            headers = {}
            while True:
                line = self.rfile.readline()
                if line == b'\r\n':
                    break
                k, v = line.decode().split(':', 1)
                headers[k.lower()] = v.strip()
            accept = base64.b64encode(hashlib.sha1((headers['sec-websocket-key'] + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11').encode()).digest())
            self.wfile.write(b'HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ' + accept + b'\r\n\r\n')
            while True:
                header = self.rfile.read(2)
                if not header:
                    return
                a, b = header
                length = b & 127
                if length in (126, 127):
                    length = struct.unpack('!H' if length == 126 else '!Q', self.rfile.read(2 if length == 126 else 8))[0]
                mask = self.rfile.read(4)
                payload = self.rfile.read(length)
                obj = json.loads(bytes(v ^ mask[i % 4] for i, v in enumerate(payload)))
                if 'id' not in obj:
                    continue
                root, agent = self.server.root, self.server.agent
                if obj['method'] == 'initialize':
                    result = {}
                elif obj['method'] == 'thread/loaded/list':
                    result = {'data': control(root).get('loaded_threads', []), 'nextCursor': None}
                elif obj['method'] == 'thread/read' and obj['params']['includeTurns'] is False:
                    state = control(root)
                    result = {'thread': {'id': agent + '-thread', 'cwd': str(root / 'workspace'), 'status': {'type': state.get('runtime', {}).get(agent, 'idle')}}}
                else:
                    return
                data = json.dumps({'id': obj['id'], 'result': result}).encode()
                self.wfile.write(bytes([0x81, len(data)]) + data if len(data) < 126 else bytes([0x81, 126]) + struct.pack('!H', len(data)) + data)
        except (OSError, ValueError):
            return


class UnixServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True


def server_fixture(root, component):
    if component == 'daemon':
        endpoint = root / 'home/run/openagentx.sock'
        handler = FixtureHTTP
    else:
        endpoint = root / ('runtime-' + component + '.sock')
        if root.stat().st_mode & 0o077:
            endpoint = root / 'home/run' / endpoint.name
        handler = FixtureWS
    endpoint.unlink(missing_ok=True)
    endpoint.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    server = UnixServer(str(endpoint), handler)
    server.root, server.agent = root, component
    if component == 'daemon':
        port = read(root / 'http-endpoint.json', {}).get('port', 0)
        web = http.server.ThreadingHTTPServer(('127.0.0.1', port), FixtureStaticHTTP)
        web.root = root
        write(root / 'http-endpoint.json', {'port': web.server_port})
        threading.Thread(target=web.serve_forever, daemon=True).start()
    endpoint.chmod(0o600)
    if component != 'daemon':
        write(root / ('home/workers/codex/' + component + '/state.json'), {'agent_id': component, 'thread_id': component + '-thread', 'endpoint': 'unix://' + str(endpoint)})
    try:
        server.serve_forever(poll_interval=0.1)
    finally:
        server.server_close()
        endpoint.unlink(missing_ok=True)


class ProcessFixture:
    def __init__(self, root):
        self.root = Path(root)
        self.root.chmod(0o700)
        for name in ('home/web/assets', 'home/data', 'home/run', 'home/operations', 'bin', 'control', 'workspace', 'candidate/web/assets', 'deny'):
            (self.root / name).mkdir(parents=True, exist_ok=True, mode=0o700)
        write(self.root / 'control.json', {})
        self.binary(self.root / 'bin/openagentx', 'OLD')
        self.binary(self.root / 'candidate/openagentx', 'NEW')
        for parent in ('home/web', 'candidate/web'):
            (self.root / parent / 'index.html').write_text(parent)
            (self.root / parent / 'assets/app.js').write_text(parent + ' JS')
        for parent in ('bin', 'candidate'):
            (self.root / parent / 'oax-deploy').write_bytes(TOOL.read_bytes())
            (self.root / parent / 'oax-deploy').chmod(0o755)
        self.verifier = self.root / 'home/operations/verify_agent_readiness.py'
        self.verifier.write_bytes((ROOT / 'scripts/validation/verify_agent_readiness.py').read_bytes())
        (self.root / 'candidate/verify_agent_readiness.py').write_bytes(self.verifier.read_bytes())
        self.package()
        con = sqlite3.connect(self.root / 'home/data/openagentx.db')
        con.executescript('CREATE TABLE schema_meta(singleton INTEGER,version INTEGER); INSERT INTO schema_meta VALUES(1,8); CREATE TABLE events(kind TEXT); CREATE TABLE business(result TEXT); INSERT INTO business VALUES("keep");')
        con.executemany('INSERT INTO events VALUES(?)', [('heartbeat',)] * 120 + [('task',)])
        con.commit()
        con.close()
        self.adapter = self.root / 'systemctl-fixture'
        materialize_adapter(self.adapter, self.root, real=False)
        for name in ('systemctl', 'systemd-run'):
            deny = self.root / 'deny' / name
            deny.write_text('#!/bin/sh\nexit 97\n')
            deny.chmod(0o700)
        self.env = dict(os.environ, PATH=str(self.root / 'deny') + ':' + os.environ.get('PATH', ''), OPENAGENTX_HOME=str(self.root / 'home'))
        self.env.pop('CODEX_THREAD_ID', None)
        self.env.pop('OPENAGENTX_OPERATOR_ENDPOINT', None)
        # Explicit permissions make unsafe caller umasks an actual product test,
        # rather than accidentally creating an invalid candidate fixture.
        for path in self.root.rglob('*'):
            path.chmod(0o700 if path.is_dir() else 0o755 if path.stat().st_mode & 0o111 else 0o600)
        for unit in ('openagentx.service', 'openagentx-worker@alpha.service', 'openagentx-worker@beta.service'):
            self.ctl('start', unit)
        (self.root / 'actions.jsonl').write_text('')
        (self.root / 'actions.jsonl').chmod(0o600)
        self.http_url = 'http://127.0.0.1:' + str(read(self.root / 'http-endpoint.json')['port'])
        write(self.root / 'network.json', network_fixture(self.root))

    def binary(self, path, version):
        path.write_text('#!' + sys.executable + '\nimport sys,runpy\n# ' + version + '\nsys.argv=' + repr([str(HERE), '--fixture', 'cli', str(self.root), version]) + '+sys.argv[1:]\nrunpy.run_path(' + repr(str(HERE)) + ',run_name="__main__")\n')
        path.chmod(0o755)

    def package(self):
        root = self.root / 'candidate'
        write(root / 'manifest.json', {'format_version': 1, 'schema_version': 8, 'source_commit': '4' * 40, 'files': {p.relative_to(root).as_posix(): deploy.digest(p) for p in root.rglob('*') if p.is_file() and p.name != 'manifest.json'}})

    def ctl(self, action, unit):
        subprocess.run([str(self.adapter), '--user', action, unit], check=True, stdout=subprocess.DEVNULL, env=self.env, timeout=15)

    def run(self, *args, detached=True):
        argv = [sys.executable, str(TOOL), '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--state-dir', str(self.root / 'receipts'), '--backup-dir', str(self.root / 'backups'), '--systemctl', str(self.adapter), '--systemd-run', str(self.root / 'deny/systemd-run'), '--http-url', self.http_url, '--readiness-timeout', '1s', '--drain-timeout', '0s', '--json', *args]
        if detached:
            argv.append('--detached-child')
        result = subprocess.run(argv, capture_output=True, text=True, timeout=90, env=self.env)
        return result.returncode, json.loads(result.stdout)

    def actions(self):
        return [json.loads(line) for line in (self.root / 'actions.jsonl').read_text().splitlines()]

    def close(self):
        for file in (self.root / 'control').glob('*.json'):
            value = read(file)
            if value['active']:
                try:
                    os.kill(value['pid'], signal.SIGTERM)
                except ProcessLookupError:
                    pass


class PathIsolationTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='oax-path-isolation-')
        self.root = Path(self.temp.name)
        self.shared = self.root / 'group-writable'
        self.shared.mkdir()
        self.shared.chmod(0o775)
        self.private = self.shared / 'batch'
        self.private.mkdir(mode=0o700)
        self.leaf = self.private / 'manifest.json'
        self.leaf.write_text('{}')
        self.leaf.chmod(0o600)

    def tearDown(self):
        self.temp.cleanup()

    def test_owned_private_ancestor_is_effective_access_barrier(self):
        self.root.chmod(0o700)
        before = {p: p.stat().st_mode for p in (self.root, self.shared, self.private, self.leaf)}
        self.assertEqual(deploy.secure(self.leaf, private=True), self.leaf)
        self.assertEqual(deploy.secure(self.private, private=True, directory=True), self.private)
        self.assertEqual(before, {p: p.stat().st_mode for p in before})

    def test_private_directory_creation_keeps_all_new_components_private(self):
        self.root.chmod(0o700)
        destination = self.shared / 'new' / 'nested' / 'leaf'
        previous = os.umask(0o002)
        try:
            deploy.mkdir_private(destination)
        finally:
            os.umask(previous)
        self.assertEqual(self.shared.stat().st_mode & 0o777, 0o775)
        for directory in (self.shared / 'new', self.shared / 'new/nested', destination):
            self.assertEqual(directory.stat().st_mode & 0o777, 0o700)
        self.root.chmod(0o755)
        blocked = self.shared / 'must-not-create'
        with self.assertRaises(deploy.DeployError):
            deploy.mkdir_private(blocked)
        self.assertFalse(blocked.exists())

    def test_unshielded_writable_ancestor_is_rejected(self):
        self.root.chmod(0o755)
        # The deeper 0700 batch does not protect its replaceable parent.
        with self.assertRaisesRegex(deploy.DeployError, 'writable path rejected'):
            deploy.secure(self.leaf, private=True)

    def test_barrier_does_not_relax_leaf_permissions_or_private_requirement(self):
        self.root.chmod(0o700)
        self.leaf.chmod(0o660)
        with self.assertRaisesRegex(deploy.DeployError, 'writable path rejected'):
            deploy.secure(self.leaf)
        self.leaf.chmod(0o644)
        with self.assertRaisesRegex(deploy.DeployError, 'private file permissions required'):
            deploy.secure(self.leaf, private=True)
        self.private.chmod(0o755)
        with self.assertRaisesRegex(deploy.DeployError, 'private file permissions required'):
            deploy.secure(self.private, private=True, directory=True)

    def test_existing_web_group_write_requires_prior_private_barrier(self):
        self.leaf.chmod(0o664)
        before = {p: (p.stat().st_mode, p.stat().st_mtime_ns) for p in (self.root, self.shared, self.private, self.leaf)}
        self.assertEqual(deploy.secure_existing_artifact(self.leaf), self.leaf)
        self.assertEqual(deploy.secure_existing_artifact(self.shared, directory=True), self.shared)
        self.assertEqual(before, {p: (p.stat().st_mode, p.stat().st_mtime_ns) for p in before})
        with self.assertRaises(deploy.DeployError):
            deploy.secure(self.leaf)
        with self.assertRaises(deploy.DeployError):
            deploy.secure(self.leaf, private=True)
        self.root.chmod(0o750)
        with self.assertRaises(deploy.DeployError):
            deploy.secure_existing_artifact(self.leaf)

    def test_existing_web_rejects_symlink_foreign_owner_world_write_and_hardlink(self):
        self.leaf.chmod(0o664)
        alias = self.private / 'link'
        alias.symlink_to(self.leaf)
        with self.assertRaisesRegex(deploy.DeployError, 'symlink'):
            deploy.secure_existing_artifact(alias)
        actual_lstat = Path.lstat
        def foreign_lstat(path):
            value = actual_lstat(path)
            if path == self.leaf:
                fields = list(value)
                fields[4] = os.getuid() + 1
                return os.stat_result(fields)
            return value
        # Foreign ownership needs elevated chown; vary only that metadata field
        # while all actual paths, permissions, links and ancestry stay real.
        with mock.patch.object(Path, 'lstat', foreign_lstat):
            with self.assertRaisesRegex(deploy.DeployError, 'foreign-owned'):
                deploy.secure_existing_artifact(self.leaf)
        self.leaf.chmod(0o666)
        with self.assertRaises(deploy.DeployError):
            deploy.secure_existing_artifact(self.leaf)
        self.leaf.chmod(0o664)
        hardlink = self.private / 'hardlink'
        hardlink.hardlink_to(self.leaf)
        with self.assertRaisesRegex(deploy.DeployError, 'linked writable file'):
            deploy.secure_existing_artifact(self.leaf)

    def test_barrier_does_not_allow_symlink_or_parent_traversal(self):
        self.root.chmod(0o700)
        alias = self.root / 'alias'
        alias.symlink_to(self.shared, target_is_directory=True)
        with self.assertRaisesRegex(deploy.DeployError, 'symlink path rejected'):
            deploy.secure(alias / 'batch/manifest.json')
        with self.assertRaisesRegex(deploy.DeployError, 'parent traversal path rejected'):
            deploy.secure(self.private / '../batch/manifest.json')


class DeploymentTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='oax-deploy-')
        self.fixture = ProcessFixture(self.temp.name)
        self.root = Path(self.temp.name)

    def tearDown(self):
        self.fixture.close()
        self.temp.cleanup()

    def run_mode(self, *extra):
        return self.fixture.run('--from', str(self.root / 'candidate'), *extra)

    def assert_success(self, result):
        code, receipt = result
        self.assertEqual(code, 0, receipt)
        self.assertEqual(receipt['status'], 'succeeded', receipt)
        return receipt

    def test_check_is_read_only_and_busy_is_reported(self):
        write(self.root / 'control.json', {'tasks': [{'id': 'done' + str(i), 'status': 'succeeded'} for i in range(4)] + [{'id': 'busy-on-page-3', 'status': 'running'}], 'runtime': {'alpha': 'active'}})
        before = {str(p): (p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')}
        receipt = self.assert_success(self.run_mode('--check'))
        after = {str(p): (p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')}
        self.assertEqual(before, after)
        self.assertFalse(receipt['checks']['safe_to_apply'])
        self.assertEqual(len(receipt['checks']['blockers']), 2)
        self.assertEqual(self.fixture.actions(), [])

    def batch_fixture(self):
        write(self.root / 'control.json', {'batch': 'alpha'})
        db = self.root / 'home/data/openagentx.db'
        with sqlite3.connect(db) as con:
            con.executescript("""
                CREATE TABLE worker_instances(worker_instance_id,agent_id,generation);
                CREATE TABLE runtime_backend_registrations(worker_instance_id,backend_id,adapter_id,descriptor_json);
                INSERT INTO worker_instances VALUES('alpha-1','alpha',1),('alpha-2','alpha',2);
                INSERT INTO runtime_backend_registrations
                    SELECT worker_instance_id,'agy','agy-batch','{"backend_type":"agy","launch_protocol":"argv"}'
                    FROM worker_instances;
            """)
        con.close()
        argv = ['--from', str(self.root / 'candidate'), '--home', str(self.root / 'home'),
                '--bin-dir', str(self.root / 'bin'), '--state-dir', str(self.root / 'receipts'),
                '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url,
                '--operator-thread', '', '--drain-timeout', '0s']
        return deploy.Deployment(deploy.arguments(argv))

    def test_mixed_batch_and_codex_drain_preserves_session_and_rechecks_generation(self):
        op = self.batch_fixture()
        # The isolated service adapter has no systemd cgroup. Only substitute
        # the kernel probe, keeping CLI, API, database and process lifecycle.
        with mock.patch.object(op, 'worker_alone', return_value=False) as alone:
            op.preflight()
            self.assertEqual(op.receipt['checks']['blockers'],
                             [{'kind': 'runtime', 'agent_id': 'alpha', 'status': 'unverified'}])
            self.assertEqual(op.receipt['checks']['batch_workers']['alpha']['reason'], 'cgroup_not_empty')
            self.assertEqual(self.fixture.actions(), [])
            alone.return_value = True
            result = op.execute()
        self.assertEqual(result['status'], 'succeeded', result)
        self.assertEqual(result['checks']['batch_workers']['alpha'],
                         {'adapter': 'agy-batch', 'generation': 2, 'idle': True})
        self.assertEqual(op.observed_threads, {'beta-thread'})
        self.assertEqual(op.batch_sessions['alpha'], ('agy', 'alpha-thread', 0, 'agy-batch'))
        self.assertNotEqual(alone.call_args_list[0].args[0]['MainPID'], alone.call_args.args[0]['MainPID'])

    def test_acp_requires_matching_protocol_and_empty_worker_cgroup(self):
        op = self.batch_fixture()
        with closing(sqlite3.connect(op.args.database)) as db, mock.patch.object(
                op, 'worker_alone', return_value=False) as alone:
            db.execute("UPDATE runtime_backend_registrations SET adapter_id='agy-acp'")
            db.commit()
            with self.assertRaisesRegex(deploy.DeployError, 'unverified batch Worker adapter'):
                op.preflight()
            db.execute("""UPDATE runtime_backend_registrations
                SET descriptor_json='{"backend_type":"agy","launch_protocol":"acp-stdio"}'""")
            db.commit()
            op.preflight()
            self.assertEqual(op.receipt['checks']['batch_workers']['alpha'],
                             {'adapter': 'agy-acp', 'generation': 1, 'idle': False,
                              'reason': 'cgroup_not_empty'})
            self.assertEqual(self.fixture.actions(), [])
            alone.return_value = True
            self.assertEqual(op.execute()['status'], 'succeeded')
            self.assertEqual(op.batch_sessions['alpha'], ('agy', 'alpha-thread', 0, 'agy-acp'))

    def test_batch_unverified_cgroup_session_or_registration_refuses_switch(self):
        op = self.batch_fixture()
        with self.assertRaisesRegex(deploy.DeployError, 'cgroup'):
            op.preflight()
        with mock.patch.object(op, 'worker_alone', return_value=True):
            op.preflight()
            write(self.root / 'control.json', {'batch': 'alpha', 'batch_thread': 'other'})
            with self.assertRaisesRegex(deploy.DeployError, 'session changed'):
                op.observe_drain()
            with sqlite3.connect(op.args.database) as con:
                con.execute("UPDATE runtime_backend_registrations SET adapter_id='codex-app-server'")
            con.close()
            with self.assertRaisesRegex(deploy.DeployError, 'unverified batch Worker adapter'):
                op.observe_drain()
        self.assertEqual(self.fixture.actions(), [])

    def test_batch_transient_child_requires_a_fresh_empty_cgroup_and_matching_lease(self):
        op = self.batch_fixture()
        with mock.patch.object(op, 'worker_alone', side_effect=[False, True, True]) as sample:
            op.preflight()
            self.assertEqual(sample.call_count, 3)
        self.assertEqual(op.receipt['checks']['blockers'], [])
        self.assertEqual(op.receipt['checks']['batch_resamples'], {'alpha': 1})
        with mock.patch.object(op, 'worker_alone', side_effect=[False, True, False]):
            self.assertEqual(op.observe_drain(), [{'kind': 'runtime', 'agent_id': 'alpha', 'status': 'unverified'}])
        self.assertEqual(self.fixture.actions(), [])

    def test_recovered_busy_batch_worker_does_not_pause_peers(self):
        op = self.batch_fixture()
        write(self.root / 'control.json', {'batch': 'alpha', 'busy_on_restart': 'alpha'})
        with mock.patch.object(op, 'worker_alone', return_value=True):
            receipt = op.execute()
        self.assertEqual(receipt['status'], 'succeeded', receipt)
        self.assertEqual(receipt['checks']['ready_busy'], ['alpha'])
        self.assertEqual([item['status'] for item in receipt['checks']['worker_handoffs']], ['ready_busy', 'ready'])
        self.assertTrue(any(item['kind'] == 'run' and item['agent_id'] == 'alpha'
                            for item in receipt['checks']['post_start_activity']))
        self.assertFalse(receipt['rollback']['attempted'])
        self.assertEqual([a['action'] for a in self.fixture.actions()], ['stop'] * 3 + ['start'] * 3)
        self.assertFalse(unit_state(self.root, 'openagentx-worker@gamma.service')['active'])

    def test_unexplained_batch_process_cannot_pass_or_block_peer_recovery(self):
        op = self.batch_fixture()
        original = unit_state(self.root, 'openagentx-worker@alpha.service')['pid']
        with mock.patch.object(op, 'worker_alone', side_effect=lambda unit: int(unit['MainPID']) == original):
            receipt = op.execute()
        self.assertEqual(receipt['status'], 'failed')
        self.assertEqual(receipt['checks']['batch_workers']['alpha']['reason'], 'cgroup_not_empty')
        self.assertEqual(set(receipt['checks']['worker_failures']), {'alpha'})
        self.assertEqual(receipt['checks']['worker_handoffs'][1]['status'], 'ready')
        self.assertFalse(receipt['rollback']['attempted'])
        self.assertEqual([a['action'] for a in self.fixture.actions()], ['stop'] * 3 + ['start'] * 3)

    def test_batch_drain_checks_whole_unit_not_only_main_pid(self):
        proc = self.root / 'proc/217'
        group = self.root / 'cgroup/alpha.service'
        proc.mkdir(parents=True)
        group.mkdir(parents=True)
        (proc / 'cgroup').write_text('0::/alpha.service\n')
        unit = {'ControlGroup': '/alpha.service', 'MainPID': '217'}
        roots = {'/proc': proc.parent, '/sys/fs/cgroup': group.parent}
        with mock.patch.object(deploy, 'Path', side_effect=lambda name: roots.get(name, Path(name))):
            members = group / 'cgroup.procs'
            members.write_text('217\n')
            self.assertTrue(deploy.Deployment.worker_alone(unit))
            members.write_text('217\n218\n')
            self.assertFalse(deploy.Deployment.worker_alone(unit))
            members.write_text('217\n')
            (group / 'tools').mkdir()
            self.assertFalse(deploy.Deployment.worker_alone(unit))
            (proc / 'cgroup').write_text('0::/other.service\n')
            with self.assertRaisesRegex(deploy.DeployError, 'identity mismatch'):
                deploy.Deployment.worker_alone(unit)

    def prepare_v7(self, build=True):
        db = self.root / 'home/data/openagentx.db'
        with sqlite3.connect(db) as con:
            con.execute('PRAGMA journal_mode=WAL')
            con.execute('DROP TABLE schema_meta')
            sql = ROOT / 'internal/persistence/sqlite/migrations'
            for migration in sorted(sql.glob('00[1-7]_*.sql')):
                con.executescript(migration.read_text())
            con.executescript("""
                INSERT INTO installation_metadata VALUES(1,'installation','2026-01-01T00:00:00Z');
                INSERT INTO principals VALUES('p','agent','Agent','active','t','t');
                INSERT INTO event_journal VALUES(42,'old',NULL,'worker_instance','w','worker.registered','p','{}','t');
            """)
        con.close()
        if build:
            subprocess.run(['go', 'build', '-mod=readonly', '-o', self.root / 'schema-cli', './cmd/openagentx'],
                           cwd=ROOT, check=True, timeout=120)
        return db

    def test_schema_upgrade_requires_explicit_offline_deployment(self):
        db = self.prepare_v7()
        before = deploy.digest(db)
        receipt = self.assert_success(self.run_mode('--check'))
        self.assertFalse(receipt['checks']['safe_to_apply'])
        self.assertTrue(receipt['checks']['schema_migration_required'])
        self.assertTrue(self.assert_success(self.run_mode('--check', '--migrate-v7-to-v8'))['checks']['safe_to_apply'])
        self.assertEqual(self.run_mode()[0], 1)
        self.assertEqual(self.run_mode('--compact-journal', '--migrate-v7-to-v8')[0], 1)
        self.assertEqual(self.fixture.actions(), [])
        self.assertEqual(deploy.digest(db), before)
        receipt = self.assert_success(self.run_mode('--migrate-v7-to-v8'))
        checks = receipt['checks']
        self.assertEqual((checks['schema_version_before'], checks['schema_version']), (7, 8))
        self.assertTrue(checks['schema_migrated_offline'])
        backup = Path(receipt['backup_dir']) / 'database-final.db'
        self.assertEqual(deploy.digest(backup), checks['offline_backup_sha256'])
        self.assertEqual(deploy.checkpoint_schema(backup), 7)
        self.assertEqual(deploy.checkpoint_schema(db), 8)
        with sqlite3.connect(db) as con:
            self.assertEqual(con.execute('SELECT sequence,event_id FROM event_journal').fetchall(), [(42, 'old')])
            self.assertEqual(con.execute('SELECT count(*) FROM worker_operation_receipts').fetchone(), (0,))
        con.close()
        actions = self.fixture.actions()
        code, refused = self.fixture.run('--rollback', receipt['id'])
        self.assertEqual(code, 1, refused)
        self.assertIn('cross-schema', refused['error'])
        self.assertEqual(self.fixture.actions(), actions)

    def test_false_schema_ack_restores_artifacts_without_publishing(self):
        db = self.prepare_v7(build=False)
        old = deploy.digest(self.root / 'bin/openagentx')
        write(self.root / 'control.json', {'false_schema_ack': True})
        code, receipt = self.run_mode('--migrate-v7-to-v8')
        self.assertEqual(code, 1, receipt)
        self.assertIn('migrated copy failed', receipt['error'])
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        self.assertEqual(deploy.digest(self.root / 'bin/openagentx'), old)
        self.assertEqual(deploy.checkpoint_schema(db), 7)

    def test_schema_publication_fault_recovers_locked_offline_snapshot(self):
        db = self.prepare_v7()
        argv = ['--from', str(self.root / 'candidate'), '--migrate-v7-to-v8',
                '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'),
                '--state-dir', str(self.root / 'receipts'), '--systemctl', str(self.fixture.adapter),
                '--http-url', self.fixture.http_url, '--operator-thread', '']
        operation = deploy.Deployment(deploy.arguments(argv))
        original_backup = operation.backup
        original_copy = deploy.copy_database

        def write_after_online_backup():
            folder = original_backup()
            with sqlite3.connect(db) as con:
                con.execute("INSERT INTO business VALUES('last-write')")
            con.close()
            return folder

        def fail_after_publish(src, dst, expected):
            original_copy(src, dst, expected)
            if expected == 8:
                raise deploy.DeployError('injected post-copy failure')

        operation.backup = write_after_online_backup
        with mock.patch.object(deploy, 'copy_database', side_effect=fail_after_publish):
            receipt = operation.execute()
        self.assertEqual(receipt['error'], 'injected post-copy failure', receipt)
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        self.assertTrue(receipt['checks']['schema_publication_reverted'])
        self.assertEqual(deploy.checkpoint_schema(db), 7)
        with sqlite3.connect(db) as con:
            self.assertEqual(con.execute('SELECT result FROM business ORDER BY rowid').fetchall(),
                             [('keep',), ('last-write',)])
        con.close()

    def test_schema_publication_blocks_automatic_downgrade(self):
        db = self.prepare_v7()
        self.fixture.binary(self.root / 'candidate/openagentx', 'BAD_CANDIDATE')
        self.fixture.package()
        write(self.root / 'control.json', {'fail_bad_daemon': True})
        code, receipt = self.run_mode('--migrate-v7-to-v8')
        self.assertEqual(code, 1, receipt)
        self.assertTrue(receipt['checks']['schema_migrated_offline'], receipt)
        self.assertFalse(receipt['rollback']['succeeded'])
        self.assertIn('v7 artifact rollback', receipt['rollback']['error'])
        self.assertEqual(deploy.checkpoint_schema(db), 8)
        self.assertEqual(deploy.digest(self.root / 'bin/openagentx'), deploy.digest(self.root / 'candidate/openagentx'))

    def test_schema_upgrade_requires_lifecycle_and_sqlite_exclusion(self):
        db = self.prepare_v7(build=False)
        lock_file = Path(str(db) + '.lifecycle.lock')
        with lock_file.open('a') as lock:
            os.fchmod(lock.fileno(), 0o600)
            fcntl.flock(lock, fcntl.LOCK_SH)
            with self.assertRaises(BlockingIOError), deploy.exclusive_database(db):
                self.fail('active lifecycle lock bypassed')
        with sqlite3.connect(db) as other:
            other.execute('SELECT * FROM schema_meta').fetchall()
            with self.assertRaises(sqlite3.OperationalError), deploy.exclusive_database(db):
                self.fail('idle WAL connection bypassed')
        other.close()
        self.assertEqual(deploy.checkpoint_schema(db), 7)

    def test_failed_daemon_start_restores_full_original_set(self):
        write(self.root / 'control.json', {'fail_bad_daemon': True})
        self.fixture.binary(self.root / 'candidate/openagentx', 'BAD_CANDIDATE')
        self.fixture.package()
        code, receipt = self.run_mode()
        self.assertEqual(code, 1)
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        self.assertEqual(set(receipt['checks']['after_workers']), {'alpha', 'beta'})

    def test_pause_failure_only_restores_confirmed_stops(self):
        write(self.root / 'control.json', {'refuse_pause': 'beta'})
        code, receipt = self.run_mode()
        self.assertEqual(code, 1)
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        self.assertEqual(self.fixture.actions(), [{'action': action, 'unit': 'openagentx-worker@alpha.service'}
                                                  for action in ('stop', 'start')])

    def test_work_arriving_mid_shutdown_restores_paused_peer_without_touching_busy_service(self):
        op = self.batch_fixture()
        stop = op.stop_worker
        before_pid = unit_state(self.root, 'openagentx-worker@beta.service')['pid']

        def pause(agent):
            stop(agent)
            if agent == 'alpha':
                write(self.root / 'control.json', {'batch': 'alpha', 'runtime': {'beta': 'active'},
                    'tasks': [{'id': 'beta-work', 'agent_id': 'beta', 'status': 'running'}]})

        with mock.patch.object(op, 'worker_alone', return_value=True), mock.patch.object(op, 'stop_worker', pause):
            receipt = op.execute()
        self.assertEqual(receipt['status'], 'failed')
        self.assertIn('safe drain blocked', receipt['error'])
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        self.assertEqual(receipt['stopped_agents'], [])
        self.assertEqual(self.fixture.actions(), [{'action': m, 'unit': 'openagentx-worker@alpha.service'}
                                                 for m in ('stop', 'start')])
        self.assertEqual(unit_state(self.root, 'openagentx-worker@beta.service')['pid'], before_pid)

    def test_residual_process_blocks_install(self):
        argv = ['--from', str(self.root / 'candidate'), '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'),
                '--state-dir', str(self.root / 'receipts'), '--systemctl', str(self.fixture.adapter),
                '--http-url', self.fixture.http_url, '--operator-thread', '']
        operation = deploy.Deployment(deploy.arguments(argv))
        original = deploy.digest(self.root / 'bin/openagentx')
        with mock.patch.object(deploy, 'process_gone', return_value=False):
            receipt = operation.execute()
        self.assertIn('old process still alive', receipt['error'])
        self.assertEqual(deploy.digest(self.root / 'bin/openagentx'), original)
        self.assertFalse(any(a['action'] == 'start' for a in self.fixture.actions()))

    def test_private_installed_web_group_permissions_check_backup_and_restore(self):
        self.root.chmod(0o750)
        # Match the host's 0750 outer home without weakening Runtime sockets:
        # their own parent remains the independently private home/run directory.
        for agent in ('alpha', 'beta'):
            endpoint = self.root / ('runtime-' + agent + '.sock')
            private_endpoint = self.root / 'home/run' / endpoint.name
            endpoint.rename(private_endpoint)
            state_path = self.root / 'home/workers/codex' / agent / 'state.json'
            state = read(state_path)
            state['endpoint'] = 'unix://' + str(private_endpoint)
            write(state_path, state)
        web = self.root / 'home/web'
        for path in [web, *web.rglob('*')]:
            path.chmod(0o775 if path.is_dir() else 0o664)
        original = {p.relative_to(web).as_posix(): deploy.digest(p) for p in web.rglob('*') if p.is_file()}
        before = {str(p): (p.stat().st_mode, p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')}
        self.assert_success(self.run_mode('--check'))
        self.assertEqual(before, {str(p): (p.stat().st_mode, p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')})
        args = deploy.arguments(['--check', '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--backup-dir', str(self.root / 'read-backup'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', ''])
        operation = deploy.Deployment(args)
        operation.preflight()
        source_before = {p: (p.stat().st_mode, p.stat().st_mtime_ns) for p in [web, *web.rglob('*')]}
        backup = operation.backup()
        self.assertEqual(source_before, {p: (p.stat().st_mode, p.stat().st_mtime_ns) for p in source_before})
        for path in [backup / 'web', *(backup / 'web').rglob('*')]:
            self.assertEqual(path.stat().st_mode & 0o777, 0o700 if path.is_dir() else 0o600)
            deploy.secure(path, private=True, directory=path.is_dir())
        release = self.assert_success(self.run_mode())
        self.assert_success(self.fixture.run('--rollback', release['id']))
        self.assertEqual(original, {p.relative_to(web).as_posix(): deploy.digest(p) for p in web.rglob('*') if p.is_file()})
        self.assertEqual(len(self.fixture.actions()), 12)
        candidate_file = self.root / 'candidate/web/assets/app.js'
        candidate_file.chmod(0o664)
        code, receipt = self.run_mode('--check')
        self.assertEqual(code, 1, receipt)
        self.assertIn('writable path rejected', receipt['error'])
        candidate_file.chmod(0o600)
        (self.root / 'bin/openagentx').chmod(0o777)
        code, receipt = self.run_mode('--check')
        self.assertEqual(code, 1, receipt)
        self.assertIn('private isolation', receipt['error'])

    def test_private_installed_binary_permissions_check_backup_apply_and_rollback(self):
        (self.root / 'bin').chmod(0o755)
        artifacts = [self.root / 'bin/openagentx', self.root / 'bin/oax-deploy', self.fixture.verifier]
        for path in artifacts:
            path.chmod(0o775)
        hashes = {path: deploy.digest(path) for path in artifacts}
        before = {str(p): (p.stat().st_mode, p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')}
        self.assert_success(self.run_mode('--check'))
        self.assertEqual(before, {str(p): (p.stat().st_mode, p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')})
        args = deploy.arguments(['--check', '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', ''])
        operation = deploy.Deployment(args)
        operation.preflight()
        source_before = {p: (p.stat().st_mode, p.stat().st_mtime_ns, deploy.digest(p)) for p in artifacts}
        operation.backup()
        self.assertEqual(source_before, {p: (p.stat().st_mode, p.stat().st_mtime_ns, deploy.digest(p)) for p in artifacts})
        database = self.root / 'home/data/openagentx.db'
        database.chmod(0o664)
        code, receipt = self.run_mode('--check')
        self.assertEqual(code, 1, receipt)
        self.assertIn('writable path rejected', receipt['error'])
        database.chmod(0o600)
        release = self.assert_success(self.run_mode())
        backup = Path(release['backup_dir'])
        for path in artifacts:
            self.assertEqual(path.stat().st_mode & 0o777, 0o755)
            saved = backup / path.name
            self.assertEqual(saved.stat().st_mode & 0o777, 0o700)
            self.assertEqual(deploy.digest(saved), hashes[path])
            deploy.secure(saved, private=True)
        actions = self.fixture.actions()
        (backup / 'openagentx').chmod(0o775)
        code, receipt = self.fixture.run('--rollback', release['id'])
        self.assertEqual(code, 1, receipt)
        self.assertIn('writable path rejected', receipt['error'])
        self.assertEqual(self.fixture.actions(), actions)
        (backup / 'openagentx').chmod(0o700)
        self.assert_success(self.fixture.run('--rollback', release['id']))
        for path in artifacts:
            self.assertEqual(deploy.digest(path), hashes[path])
            self.assertEqual(path.stat().st_mode & 0o777, 0o755)
        self.assertFalse(unit_state(self.root, 'openagentx-worker@gamma.service')['active'])

    def test_installed_binary_without_private_barrier_and_group_writable_candidate_rejected(self):
        self.root.chmod(0o750)
        (self.root / 'bin').chmod(0o755)
        (self.root / 'bin/openagentx').chmod(0o775)
        code, receipt = self.run_mode('--check')
        self.assertEqual(code, 1, receipt)
        self.assertIn('private isolation', receipt['error'])
        (self.root / 'bin/openagentx').chmod(0o755)
        (self.root / 'candidate/openagentx').chmod(0o775)
        code, receipt = self.run_mode('--check')
        self.assertEqual(code, 1, receipt)
        self.assertIn('writable path rejected', receipt['error'])
        self.assertEqual(self.fixture.actions(), [])

    def test_busy_timeout_has_no_switch(self):
        write(self.root / 'control.json', {'runtime': {'beta': 'active'}})
        old = deploy.digest(self.root / 'bin/openagentx')
        code, receipt = self.run_mode()
        self.assertEqual(code, 1, receipt)
        self.assertEqual(receipt['status'], 'failed')
        self.assertEqual(deploy.digest(self.root / 'bin/openagentx'), old)
        self.assertEqual(self.fixture.actions(), [])
        self.assertFalse((self.root / 'backups').exists())

    def test_full_shutdown_precedes_every_start_even_same_package(self):
        write(self.root / 'control.json', {'transition': True})
        (self.root / 'home/web/stale').write_text('stale')
        for _ in range(2):
            receipt = self.assert_success(self.run_mode())
            self.assertFalse((self.root / 'home/web/stale').exists())
            self.assertTrue(all(item['new_generation'] > item['previous_generation'] for item in receipt['checks']['worker_handoffs']))
        workers = ['openagentx-worker@' + a + '.service' for a in ('alpha', 'beta')]
        units = workers + ['openagentx.service']
        expected = [{'action': 'stop', 'unit': u} for u in units] + [{'action': 'start', 'unit': u} for u in units[-1:] + workers]
        self.assertEqual(self.fixture.actions(), expected * 2)
        self.assertFalse(unit_state(self.root, 'openagentx-worker@gamma.service')['active'])

    def test_bad_candidate_recovers_old_artifacts(self):
        old = deploy.digest(self.root / 'bin/openagentx')
        self.fixture.binary(self.root / 'candidate/openagentx', 'BAD_CANDIDATE')
        self.fixture.package()
        code, receipt = self.run_mode()
        self.assertEqual(code, 1, receipt)
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        self.assertEqual(deploy.digest(self.root / 'bin/openagentx'), old)
        self.assertEqual(set(receipt['checks']['worker_failures']), {'alpha', 'beta'})
        self.assertEqual([x['action'] for x in self.fixture.actions()], (['stop'] * 3 + ['start'] * 3) * 2)

    def test_compact_failure_restores_final_database(self):
        write(self.root / 'control.json', {'compact_fail': True})
        code, receipt = self.fixture.run('--compact-journal')
        self.assertEqual(code, 1, receipt)
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        with sqlite3.connect(self.root / 'home/data/openagentx.db') as con:
            self.assertEqual(con.execute('SELECT count(*) FROM events').fetchone(), (121,))
            self.assertEqual(con.execute('SELECT result FROM business').fetchone(), ('keep',))
        self.assertFalse(unit_state(self.root, 'openagentx-worker@gamma.service')['active'])

    def test_compact_success_and_historical_rollback_preserve_database(self):
        receipt = self.assert_success(self.fixture.run('--compact-journal'))
        with sqlite3.connect(self.root / 'home/data/openagentx.db') as con:
            self.assertEqual(con.execute('SELECT count(*) FROM events').fetchone(), (1,))
            con.execute('INSERT INTO business VALUES("new-work")')
        restored = self.assert_success(self.fixture.run('--rollback', receipt['id']))
        self.assertIn('artifacts only', restored['checks']['database_rollback'])
        with sqlite3.connect(self.root / 'home/data/openagentx.db') as con:
            self.assertEqual(con.execute('SELECT count(*) FROM business').fetchone(), (2,))

    def test_manifest_paths_and_symlinks_fail_closed(self):
        target = self.root / 'candidate/web/assets/app.js'
        target.unlink()
        target.symlink_to(self.root / 'home/web/assets/app.js')
        code, receipt = self.run_mode('--check')
        self.assertEqual(code, 1, receipt)
        self.assertEqual(self.fixture.actions(), [])
        self.assertFalse((self.root / 'receipts').exists())

    def test_web_exchange_failure_keeps_live_directory(self):
        old = deploy.digest(self.root / 'home/web/assets/app.js')
        fake = mock.Mock()
        fake.renameat2.return_value = -1
        with mock.patch.object(deploy.ctypes, 'CDLL', return_value=fake):
            with self.assertRaises(deploy.DeployError):
                deploy.atomic_web(self.root / 'candidate/web', self.root / 'home/web')
        self.assertEqual(deploy.digest(self.root / 'home/web/assets/app.js'), old)
        self.assertEqual(list((self.root / 'home').glob('.web.*')), [])

    def test_new_task_race_after_backup_aborts_before_switch(self):
        argv = ['--from', str(self.root / 'candidate'), '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--state-dir', str(self.root / 'receipts'), '--backup-dir', str(self.root / 'backups'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', '', '--drain-timeout', '0s']
        operation = deploy.Deployment(deploy.arguments(argv))
        original_backup = operation.backup
        def raced_backup():
            folder = original_backup()
            write(self.root / 'control.json', {'tasks': [{'id': 'raced-task', 'status': 'queued'}]})
            return folder
        operation.backup = raced_backup
        old = deploy.digest(self.root / 'bin/openagentx')
        receipt = operation.execute()
        self.assertEqual(receipt['status'], 'failed', receipt)
        self.assertEqual(deploy.digest(self.root / 'bin/openagentx'), old)
        self.assertEqual(self.fixture.actions(), [])

    def test_empty_initial_thread_requires_official_empty_loaded_state(self):
        write(self.root / 'control.json', {'empty_threads': ['alpha']})
        state_path = self.root / 'home/workers/codex/alpha/state.json'
        state = read(state_path)
        state.update(thread_id='', state='idle')
        write(state_path, state)
        receipt = self.assert_success(self.run_mode('--check'))
        self.assertTrue(receipt['checks']['safe_to_apply'])
        write(self.root / 'control.json', {'empty_threads': ['alpha'], 'loaded_threads': ['unknown-thread']})
        self.assertEqual(self.run_mode('--check')[0], 1)
        write(self.root / 'control.json', {'empty_threads': ['alpha']})
        state['initial_start_pending'] = True
        write(state_path, state)
        self.assertEqual(self.run_mode('--check')[0], 1)

    def test_rollback_blocks_new_work_after_switch(self):
        argv = ['--from', str(self.root / 'candidate'), '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--state-dir', str(self.root / 'receipts'), '--backup-dir', str(self.root / 'backups'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', '', '--drain-timeout', '0s']
        operation = deploy.Deployment(deploy.arguments(argv))
        original_install = operation.install
        def raced_install():
            original_install()
            write(self.root / 'control.json', {'tasks': [{'id': 'new-work', 'status': 'running'}]})
        operation.install = raced_install
        receipt = operation.execute()
        self.assertEqual(receipt['status'], 'failed')
        self.assertFalse(receipt['rollback']['attempted'])
        self.assertFalse(receipt['rollback']['succeeded'])
        self.assertEqual(receipt['stopped_agents'], ['alpha'])
        self.assertEqual(receipt['checks']['worker_handoffs'][0]['blockers'][0]['id'], 'new-work')
        self.assertEqual([x['action'] for x in self.fixture.actions()], ['stop'] * 3 + ['start'] * 2)
        self.assertEqual(self.fixture.actions()[-1], {'action': 'start', 'unit': 'openagentx-worker@beta.service'})
        self.assertEqual(receipt['checks']['worker_handoffs'][1]['status'], 'ready')

    def test_background_receipt_and_no_credential_values_in_argv(self):
        args = deploy.arguments(['--from', str(self.root / 'candidate'), '--state-dir', str(self.root / 'background')])
        captured = []
        with mock.patch.object(deploy, 'run', side_effect=lambda argv, **kw: captured.extend(argv)), mock.patch.dict(os.environ, {'OPENAGENTX_SECRET_EXAMPLE': 'must-never-enter-argv'}):
            response = deploy.detach(args)
        self.assertEqual(response['status'], 'accepted')
        self.assertNotIn('must-never-enter-argv', ' '.join(captured))
        self.assertIn('--setenv=OPENAGENTX_SECRET_EXAMPLE', captured)
        self.assertIn('--detached-child', captured)
        receipt_path = Path(response['receipt_path'])
        self.assertEqual(receipt_path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(receipt_path.parent.stat().st_mode & 0o777, 0o700)
        self.assertEqual(read(receipt_path)['status'], 'checking')

    def test_materialized_adapter_runs_real_process_and_rejects_pid_reuse(self):
        state = self.root / 'real-supervisor'
        state.mkdir(mode=0o700)
        (state / 'control').mkdir(mode=0o700)
        adapter = state / 'systemctl'
        materialize_adapter(adapter, state)
        ready_file = state / 'ready'
        child = """import os,pathlib,signal,sys,time
def stop(signum, frame):
 time.sleep(1.25)
 raise SystemExit(0)
signal.signal(signal.SIGTERM, stop)
pathlib.Path(sys.argv[1]).write_text(str(os.getpid()))
while True: time.sleep(0.05)
"""
        write(state / 'control.json', {'process_commands': {'openagentx.service': {'argv': [sys.executable, '-c', child, str(ready_file)], 'cwd': str(state)}}})
        def wait_handler(pid):
            deadline = time.monotonic() + 5
            while not ready_file.exists() or ready_file.read_text() != str(pid):
                self.assertLess(time.monotonic(), deadline)
                time.sleep(0.02)
        def ctl(action):
            return subprocess.run([str(adapter), '--user', action, 'openagentx.service'], check=True, capture_output=True, text=True, timeout=15)
        try:
            ctl('start')
            first = unit_state(state, 'openagentx.service')
            wait_handler(first['pid'])
            self.assertTrue(first['active'])
            self.assertGreater(first['start_ticks'], 0)
            self.assertIn('MainPID=' + str(first['pid']), ctl('show').stdout)
            ctl('restart')
            second = unit_state(state, 'openagentx.service')
            wait_handler(second['pid'])
            self.assertNotEqual(first['pid'], second['pid'])
            self.assertEqual(process_identity(first['pid']), None)
            corrupt = dict(second, start_ticks=second['start_ticks'] + 1)
            write(unit_file(state, 'openagentx.service'), corrupt)
            self.assertIn('ActiveState=inactive', ctl('show').stdout)
            self.assertEqual(process_identity(second['pid']), second['start_ticks'])
            write(unit_file(state, 'openagentx.service'), second)
        finally:
            ctl('stop')
        self.assertIn('MainPID=0', ctl('show').stdout)
        observations = [json.loads(line) for line in (state / 'stop-observations.jsonl').read_text().splitlines()]
        self.assertEqual(len(observations), 2)
        self.assertTrue(all(item['exited'] and 1 <= item['elapsed_seconds'] < 30 and item['signal'] == 'SIGTERM' for item in observations))
        print(json.dumps({'fixture_graceful_stop_observations': observations}))

    def test_service_binding_rejects_other_installation(self):
        args = deploy.arguments(['--check', '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--operator-thread', ''])
        operation = deploy.Deployment(args)
        operation.original = {}
        prefix = '{ path=' + str(self.root / 'bin/openagentx') + ' ; argv[]='
        command = str(self.root / 'bin/openagentx') + ' serve --db ' + args.database + ' --socket ' + args.socket + ' --web-dir ' + args.web_dir
        with mock.patch.object(deploy, 'run', return_value=(prefix + command + ' ; ignore_errors=no ; }').encode()):
            operation.verify_service_bindings()
        with mock.patch.object(deploy, 'run', return_value=(prefix + command.replace(args.database, '/other/database.db') + ' ; ignore_errors=no ; }').encode()):
            with self.assertRaises(deploy.DeployError):
                operation.verify_service_bindings()

    def test_console_all_agents_pagination_rejects_duplicate_tasks(self):
        tasks = [{'id': 'done-' + str(i), 'status': 'succeeded', 'agent_id': 'gamma'} for i in range(5)]
        tasks.append({'id': 'queued-offline-page-three', 'status': 'queued', 'agent_id': 'gamma'})
        write(self.root / 'control.json', {'tasks': tasks})
        receipt = self.assert_success(self.run_mode('--check'))
        self.assertFalse(receipt['checks']['safe_to_apply'])
        self.assertEqual(receipt['checks']['blockers'][0]['id'], 'queued-offline-page-three')
        tasks.append({'id': 'done-0', 'status': 'succeeded', 'agent_id': 'gamma'})
        write(self.root / 'control.json', {'tasks': tasks})
        code, failed = self.run_mode('--check')
        self.assertEqual(code, 1)
        self.assertIn('duplicate task', failed['error'])
        self.assertEqual(self.fixture.actions(), [])

    def test_http_wrong_candidate_content_rolls_web_back(self):
        self.fixture.env.update(HTTP_PROXY='http://192.0.2.1:1', http_proxy='http://192.0.2.1:1', NO_PROXY='', no_proxy='')
        write(self.root / 'control.json', {'http_bad_when_candidate': True})
        old = deploy.digest(self.root / 'home/web/assets/app.js')
        code, receipt = self.run_mode()
        self.assertEqual(code, 1, receipt)
        self.assertIn('HTTP asset SHA256 mismatch', receipt['error'])
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        self.assertEqual(deploy.digest(self.root / 'home/web/assets/app.js'), old)
        self.assertTrue(receipt['checks']['http_after']['assets/app.js']['matched'])
        self.assertEqual(len(receipt['checks']['after_workers']), 2)

    def test_http_redirect_and_nonloopback_are_rejected(self):
        write(self.root / 'control.json', {'http_redirect': True})
        code, receipt = self.run_mode('--check')
        self.assertEqual(code, 1)
        self.assertIn('HTTP 302', receipt['error'])
        for origin in ('http://192.0.2.1:80', 'https://127.0.0.1', 'http://user:password@127.0.0.1', 'http://127.0.0.1/?token=secret'):
            with self.assertRaises((deploy.DeployError, ValueError)):
                deploy.http_endpoint(origin)
        self.assertEqual(self.fixture.actions(), [])

    def test_stopped_process_waits_for_official_offline_before_single_start(self):
        write(self.root / 'control.json', {'lease_delay': 0.3, 'network_recheck': True})
        receipt = self.assert_success(self.run_mode())
        handoffs = receipt['checks']['worker_handoffs']
        self.assertEqual([x['status'] for x in handoffs], ['ready', 'ready'])
        self.assertTrue(all(x['previous_generation'] == 1 and x['observed_status'] == 'offline' and x['offline_confirmed_at'] <= x['started_once_at'] for x in handoffs))
        starts = [x['unit'] for x in self.fixture.actions() if x['action'] == 'start']
        self.assertEqual(starts, ['openagentx.service', 'openagentx-worker@alpha.service', 'openagentx-worker@beta.service'])
        self.assertEqual([x['status'] for x in receipt['checks']['network_revalidations']], ['applied', 'applied'])

    def test_worker_revalidation_avoids_second_publication(self):
        write(self.root / 'control.json', {'network_recheck': True, 'auto_recheck': True})
        receipt = self.assert_success(self.run_mode())
        self.assertFalse(receipt['checks'].get('network_revalidations'))
        values = network_fixture(self.root)
        self.assertEqual(values['mode_tests'], [])
        self.assertEqual([(b['version'], b['applied_generation']) for b in values['bindings']], [(1, 2), (1, 2)])

    def test_degraded_network_recovery_precedes_readiness(self):
        write(self.root / 'control.json', {'network_recheck': True, 'degraded': True})
        receipt = self.assert_success(self.run_mode())
        self.assertEqual([x['status'] for x in receipt['checks']['worker_handoffs']], ['ready', 'ready'])
        self.assertEqual([(x['agent_id'], x['generation'], x['status'])
                          for x in receipt['checks']['network_revalidations']],
                         [('alpha', 2, 'applied'), ('beta', 2, 'applied')])
        self.assertFalse(unit_state(self.root, 'openagentx-worker@gamma.service')['active'])

    def test_retired_backend_does_not_block_or_receive_current_generation(self):
        write(self.root / 'control.json', {'network_recheck': True, 'degraded': True})
        values = network_fixture(self.root)
        retired = dict(values['bindings'][0], backend_id='primary', applied_worker_id='retired', version=7,
                       applied_binding_revision=7)
        values['bindings'].append(retired)
        write(self.root / 'network.json', values)
        receipt = self.assert_success(self.run_mode())
        checks = receipt['checks']
        self.assertEqual([(b['agent_id'], b['backend_id']) for b in checks['original_network_bindings']],
                         [('alpha', 'codex'), ('beta', 'codex')])
        self.assertEqual(checks['inactive_network_bindings'], [{'agent_id': 'alpha', 'backend_id': 'primary', 'version': 7}])
        self.assertEqual(network_fixture(self.root)['bindings'][-1], retired)
        self.assertEqual([(b['backend_id'], b['generation'], b['status']) for b in checks['network_revalidations']],
                         [('codex', 2, 'applied'), ('codex', 2, 'applied')])

    def test_retired_binding_cannot_replace_missing_active_backend_before_shutdown(self):
        write(self.root / 'control.json', {'network_recheck': True})
        values = network_fixture(self.root)
        values['bindings'][0].update(backend_id='primary')
        write(self.root / 'network.json', values)
        code, receipt = self.run_mode()
        self.assertEqual(code, 1, receipt)
        self.assertIn('published network binding required', receipt['error'])
        self.assertEqual(self.fixture.actions(), [])
        self.assertFalse((self.root / 'network-commands.jsonl').exists())

    def test_active_lease_timeout_never_attempts_registration(self):
        write(self.root / 'control.json', {'lease_delay': 20})
        code, receipt = self.run_mode()
        self.assertEqual(code, 1, receipt)
        self.assertIn('lease did not become offline', receipt['error'])
        self.assertFalse(any(x['action'] == 'start' for x in self.fixture.actions()))
        self.assertFalse(receipt['rollback']['succeeded'])
        self.assertTrue(all(x['status'] == 'waiting_offline' for x in receipt['checks']['worker_handoffs']))

    def test_managed_operator_keeps_verified_binding_during_stop(self):
        receipt = self.assert_success(self.run_mode('--operator-thread', 'alpha-thread', '--operator-endpoint', 'unix://' + str(self.root / 'missing-external.sock')))
        self.assertEqual(receipt['checks']['blockers'], [])

    def test_worker_identity_change_during_lease_handoff_blocks_start(self):
        write(self.root / 'control.json', {'lease_delay': 20, 'lease_identity_changed': True})
        code, receipt = self.run_mode()
        self.assertEqual(code, 1, receipt)
        self.assertIn('identity changed during lease handoff', receipt['error'])
        self.assertFalse(any(x['action'] == 'start' for x in self.fixture.actions()))
        first = receipt['checks']['worker_handoffs'][0]
        self.assertEqual(first['previous_instance'], 'alpha-1')
        self.assertEqual(first['previous_generation'], 1)
        self.assertEqual(first['status'], 'waiting_offline')

    def test_network_concurrent_change_and_unknown_post_fail_closed(self):
        for flag in ('network_concurrent', 'network_uncertain', 'network_reject'):
            with self.subTest(flag=flag):
                # Each subcase gets an independent install, since the previous
                # case deliberately leaves a failed recovery for inspection.
                with tempfile.TemporaryDirectory(prefix='oax-network-boundary-') as directory:
                    fixture = ProcessFixture(directory)
                    try:
                        write(fixture.root / 'control.json', {'network_recheck': True, flag: True})
                        code, receipt = fixture.run('--from', str(fixture.root / 'candidate'))
                        self.assertEqual(code, 1, receipt)
                        commands = [json.loads(line) for line in (fixture.root / 'network-commands.jsonl').read_text().splitlines()]
                        self.assertTrue(all(c['path'].endswith('/tests') for c in commands), commands)
                        self.assertFalse(receipt['rollback']['succeeded'])
                        if flag == 'network_uncertain':
                            self.assertEqual([c['body']['worker_instance_id'] for c in commands], ['alpha-2', 'beta-2'])
                            self.assertEqual([x['status'] for x in receipt['checks']['network_revalidations']],
                                             ['tests_uncertain', 'tests_uncertain'])
                    finally:
                        fixture.close()

    def test_missing_and_named_bindings_never_select_a_new_policy(self):
        write(self.root / 'control.json', {'network_recheck': True})
        values = network_fixture(self.root)
        values['bindings'][0].update(mode='named', profile_id='original-profile', profile_version=3)
        write(self.root / 'network.json', values)
        code, receipt = self.run_mode()
        self.assertEqual(code, 1, receipt)
        self.assertIn('named network', receipt['error'])
        commands = (self.root / 'network-commands.jsonl').read_text().splitlines()
        self.assertEqual([(json.loads(c)['body']['worker_instance_id'], json.loads(c)['path'].split('/')[-1])
                          for c in commands], [('beta-2', 'tests'), ('beta-2', 'publish')])
        self.assertFalse(receipt['rollback']['attempted'])
        values['bindings'] = []
        write(self.root / 'network.json', values)
        code, receipt = self.run_mode()
        self.assertEqual(code, 1, receipt)
        self.assertIn('published network binding required', receipt['error'])
        self.assertEqual((self.root / 'network-commands.jsonl').read_text().splitlines(), commands)

    def test_local_network_failure_preserves_other_recovered_workers(self):
        for fault, alpha_commands in (({'busy_on_restart': 'alpha'}, []),
                                      ({'expire_before': 'alpha'}, []),
                                      ({'expire_after_test': 'alpha'}, [('alpha-2', 'tests')]),
                                      ({'fail_apply': 'alpha'}, [('alpha-2', 'tests'), ('alpha-2', 'publish')]),
                                      ({'lost_response_for': 'alpha-2'}, [('alpha-2', 'tests')])):
            with self.subTest(fault=fault), tempfile.TemporaryDirectory(prefix='oax-peer-') as directory:
                fixture = ProcessFixture(directory)
                try:
                    write(fixture.root / 'control.json', dict(network_recheck=True, degraded=True, **fault))
                    code, receipt = fixture.run('--from', str(fixture.root / 'candidate'))
                    self.assertEqual(code, 1, receipt)
                    commands = [json.loads(c) for c in (fixture.root / 'network-commands.jsonl').read_text().splitlines()]
                    self.assertEqual([(c['body']['worker_instance_id'], c['path'].split('/')[-1]) for c in commands],
                                     alpha_commands + [('beta-2', 'tests'), ('beta-2', 'publish')])
                    self.assertEqual(set(receipt['checks']['worker_failures']), {'alpha'})
                    if 'fail_apply' in fault:
                        self.assertIn('network application failed', receipt['checks']['worker_failures']['alpha'])
                    if 'expire_before' in fault or 'expire_after_test' in fault:
                        self.assertIn('expired Worker lease', receipt['checks']['worker_failures']['alpha'])
                    self.assertEqual(receipt['checks']['worker_handoffs'][1]['status'], 'ready')
                    self.assertFalse(receipt['rollback']['attempted'])
                    self.assertEqual([x['action'] for x in fixture.actions()], ['stop'] * 3 + ['start'] * 3)
                    self.assertEqual(unit_state(fixture.root, 'openagentx-worker@beta.service')['generation'], 2)
                finally:
                    fixture.close()

    def test_default_test_commands_cannot_reach_systemd(self):
        for name in ('systemctl', 'systemd-run'):
            result = subprocess.run([name, '--user', 'restart', 'should-never-exist'], env=self.fixture.env)
            self.assertEqual(result.returncode, 97)


def materialize_adapter(destination, fixture_root, real=True):
    destination = Path(destination)
    source = '#!' + sys.executable + ' -S\nimport json,os,signal,socket,subprocess,sys,time\nfrom pathlib import Path\nREAL_ADAPTER = True\nHERE = Path(__file__)\n'
    if not real:
        source += 'REAL_ADAPTER = False\nHERE = Path(' + repr(str(HERE)) + ')\n'
    for function in (write, read, unit_file, process_identity, unit_state, control, ctl_fixture):
        source += '\n' + inspect.getsource(function)
    source += '\nsys.exit(ctl_fixture(Path(' + repr(str(Path(fixture_root).absolute())) + '), sys.argv[1:]))\n'
    destination.write_text(source)
    destination.chmod(0o700)


if __name__ == '__main__':
    if len(sys.argv) > 1 and sys.argv[1] == '--materialize-adapter':
        materialize_adapter(sys.argv[2], sys.argv[3])
    elif len(sys.argv) > 1 and sys.argv[1] == '--fixture':
        action, directory = sys.argv[2:4]
        root = Path(directory)
        if action == 'ctl':
            sys.exit(ctl_fixture(root, sys.argv[4:]))
        if action == 'server':
            server_fixture(root, sys.argv[4])
        elif action == 'cli':
            sys.exit(cli_fixture(root, sys.argv[4], sys.argv[5:]))
    else:
        unittest.main()
