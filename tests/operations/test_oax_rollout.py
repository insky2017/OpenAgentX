#!/usr/bin/env python3
"""Isolated real-process orchestration tests. Never contact host systemd.

This fixture implements the HTTP/WS boundaries with small real processes, not
real OpenAgentX scheduling. The release gate separately uses real daemon,
Workers and the production-copy database.
"""
import base64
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
TOOL = ROOT / 'scripts/operations/oax-rollout'
loader = importlib.machinery.SourceFileLoader('oax_rollout', str(TOOL))
spec = importlib.util.spec_from_loader(loader.name, loader)
rollout = importlib.util.module_from_spec(spec)
loader.exec_module(rollout)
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


def cli_fixture(root, version, args):
    if args[:2] == ['agent', 'status']:
        for agent in ('alpha', 'beta', 'gamma'):
            value = unit_state(root, 'openagentx-worker@' + agent + '.service')
            print(json.dumps({'agent_id': agent, 'readiness': {'ready': value['active'], 'can_start_now': value['active'], 'reason': '可开始工作'}}))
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
            for agent in ('alpha', 'beta'):
                worker = unit_state(root, 'openagentx-worker@' + agent + '.service')
                if worker['active']:
                    os.kill(worker['pid'], signal.SIGUSR1)
            deadline = time.monotonic() + 1
            while any((root / ('runtime-' + a + '.sock')).exists() for a in ('alpha', 'beta')) and time.monotonic() < deadline:
                time.sleep(0.01)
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
                    if component == 'daemon' and not process_spec and ((control(root).get('stop_workers_on_bad_daemon') and 'BAD_CANDIDATE' in (root / 'bin/openagentx').read_text()) or (control(root).get('stop_workers_on_new_daemon') and '# NEW\n' in (root / 'bin/openagentx').read_text())):
                        for agent in ('alpha', 'beta'):
                            code = ctl_fixture(root, ['--user', 'stop', 'openagentx-worker@' + agent + '.service'])
                            if code:
                                return code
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
            bindings.append({'agent_id': agent, 'backend_id': 'codex', 'mode': 'inherit', 'version': 1, 'policy_version': 1,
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
            if state.get('lease_identity_changed') and lease_active and not unit['active']:
                obj.update(worker_instance_id='unexpected-worker', generation=unit['generation'] + 1)
        elif route.path.endswith('/session'):
            a = route.path.split('/')[-2]
            obj = {'agent_id': a, 'backend_id': 'codex', 'thread_id': '' if a in state.get('empty_threads', []) else a + '-thread', 'version': 0}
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
            result = {'binding_revision': binding['version'], 'policy_version': binding['policy_version']}
        else:
            self.send_error(404)
            return
        write(root / 'network.json', values)
        if state.get('network_uncertain'):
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
        def delayed_runtime_shutdown(signum, frame):
            state = control(root)
            hidden = endpoint.with_name(endpoint.name + '.waiting')
            if state.get('runtime_shutdown_recovers'):
                endpoint.rename(hidden)
            else:
                endpoint.unlink(missing_ok=True)
            if state.get('runtime_shutdown_wait_for_probe'):
                deadline = time.monotonic() + 10
                while not (root / 'runtime-probe-observed').exists() and time.monotonic() < deadline:
                    time.sleep(0.01)
            time.sleep(state.get('runtime_shutdown_delay', 1.2))
            if state.get('runtime_shutdown_recovers'):
                hidden.rename(endpoint)
                return
            os._exit(0)
        signal.signal(signal.SIGUSR1, delayed_runtime_shutdown)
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
            (self.root / parent / 'oax-rollout').write_bytes(TOOL.read_bytes())
            (self.root / parent / 'oax-rollout').chmod(0o755)
        self.verifier = self.root / 'home/operations/verify_agent_readiness.py'
        self.verifier.write_bytes((ROOT / 'scripts/validation/verify_agent_readiness.py').read_bytes())
        (self.root / 'candidate/verify_agent_readiness.py').write_bytes(self.verifier.read_bytes())
        self.package()
        con = sqlite3.connect(self.root / 'home/data/openagentx.db')
        con.executescript('CREATE TABLE schema_meta(singleton INTEGER,version INTEGER); INSERT INTO schema_meta VALUES(1,7); CREATE TABLE events(kind TEXT); CREATE TABLE business(result TEXT); INSERT INTO business VALUES("keep");')
        con.executemany('INSERT INTO events VALUES(?)', [('heartbeat',)] * 120 + [('task',)])
        con.commit()
        con.close()
        self.adapter = self.root / 'systemctl-fixture'
        self.adapter.write_text('#!' + sys.executable + '\nimport sys\nimport runpy\nsys.argv=' + repr([str(HERE), '--fixture', 'ctl', str(self.root)]) + '+sys.argv[1:]\nrunpy.run_path(' + repr(str(HERE)) + ',run_name="__main__")\n')
        self.adapter.chmod(0o700)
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
        write(root / 'manifest.json', {'format_version': 1, 'schema_version': 7, 'source_commit': '4' * 40, 'files': {p.relative_to(root).as_posix(): rollout.digest(p) for p in root.rglob('*') if p.is_file() and p.name != 'manifest.json'}})

    def ctl(self, action, unit):
        subprocess.run([str(self.adapter), '--user', action, unit], check=True, stdout=subprocess.DEVNULL, env=self.env, timeout=15)

    def run(self, *args, detached=True):
        argv = [sys.executable, str(TOOL), '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--state-dir', str(self.root / 'receipts'), '--backup-dir', str(self.root / 'backups'), '--systemctl', str(self.adapter), '--systemd-run', str(self.root / 'deny/systemd-run'), '--http-url', self.http_url, '--readiness-timeout', '1s', '--drain-timeout', '0s', '--json', *args]
        if detached:
            argv.append('--detached-child')
        result = subprocess.run(argv, capture_output=True, text=True, timeout=40, env=self.env)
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
        self.assertEqual(rollout.secure(self.leaf, private=True), self.leaf)
        self.assertEqual(rollout.secure(self.private, private=True, directory=True), self.private)
        self.assertEqual(before, {p: p.stat().st_mode for p in before})

    def test_private_directory_creation_keeps_all_new_components_private(self):
        self.root.chmod(0o700)
        destination = self.shared / 'new' / 'nested' / 'leaf'
        previous = os.umask(0o002)
        try:
            rollout.mkdir_private(destination)
        finally:
            os.umask(previous)
        self.assertEqual(self.shared.stat().st_mode & 0o777, 0o775)
        for directory in (self.shared / 'new', self.shared / 'new/nested', destination):
            self.assertEqual(directory.stat().st_mode & 0o777, 0o700)
        self.root.chmod(0o755)
        blocked = self.shared / 'must-not-create'
        with self.assertRaises(rollout.RolloutError):
            rollout.mkdir_private(blocked)
        self.assertFalse(blocked.exists())

    def test_unshielded_writable_ancestor_is_rejected(self):
        self.root.chmod(0o755)
        # The deeper 0700 batch does not protect its replaceable parent.
        with self.assertRaisesRegex(rollout.RolloutError, 'writable path rejected'):
            rollout.secure(self.leaf, private=True)

    def test_barrier_does_not_relax_leaf_permissions_or_private_requirement(self):
        self.root.chmod(0o700)
        self.leaf.chmod(0o660)
        with self.assertRaisesRegex(rollout.RolloutError, 'writable path rejected'):
            rollout.secure(self.leaf)
        self.leaf.chmod(0o644)
        with self.assertRaisesRegex(rollout.RolloutError, 'private file permissions required'):
            rollout.secure(self.leaf, private=True)
        self.private.chmod(0o755)
        with self.assertRaisesRegex(rollout.RolloutError, 'private file permissions required'):
            rollout.secure(self.private, private=True, directory=True)

    def test_existing_web_group_write_requires_prior_private_barrier(self):
        self.leaf.chmod(0o664)
        before = {p: (p.stat().st_mode, p.stat().st_mtime_ns) for p in (self.root, self.shared, self.private, self.leaf)}
        self.assertEqual(rollout.secure_existing_artifact(self.leaf), self.leaf)
        self.assertEqual(rollout.secure_existing_artifact(self.shared, directory=True), self.shared)
        self.assertEqual(before, {p: (p.stat().st_mode, p.stat().st_mtime_ns) for p in before})
        with self.assertRaises(rollout.RolloutError):
            rollout.secure(self.leaf)
        with self.assertRaises(rollout.RolloutError):
            rollout.secure(self.leaf, private=True)
        self.root.chmod(0o750)
        with self.assertRaises(rollout.RolloutError):
            rollout.secure_existing_artifact(self.leaf)

    def test_existing_web_rejects_symlink_foreign_owner_world_write_and_hardlink(self):
        self.leaf.chmod(0o664)
        alias = self.private / 'link'
        alias.symlink_to(self.leaf)
        with self.assertRaisesRegex(rollout.RolloutError, 'symlink'):
            rollout.secure_existing_artifact(alias)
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
            with self.assertRaisesRegex(rollout.RolloutError, 'foreign-owned'):
                rollout.secure_existing_artifact(self.leaf)
        self.leaf.chmod(0o666)
        with self.assertRaises(rollout.RolloutError):
            rollout.secure_existing_artifact(self.leaf)
        self.leaf.chmod(0o664)
        hardlink = self.private / 'hardlink'
        hardlink.hardlink_to(self.leaf)
        with self.assertRaisesRegex(rollout.RolloutError, 'linked writable file'):
            rollout.secure_existing_artifact(self.leaf)

    def test_barrier_does_not_allow_symlink_or_parent_traversal(self):
        self.root.chmod(0o700)
        alias = self.root / 'alias'
        alias.symlink_to(self.shared, target_is_directory=True)
        with self.assertRaisesRegex(rollout.RolloutError, 'symlink path rejected'):
            rollout.secure(alias / 'batch/manifest.json')
        with self.assertRaisesRegex(rollout.RolloutError, 'parent traversal path rejected'):
            rollout.secure(self.private / '../batch/manifest.json')


class RolloutTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='oax-rollout-')
        self.fixture = ProcessFixture(self.temp.name)
        self.root = Path(self.temp.name)

    def tearDown(self):
        self.fixture.close()
        self.temp.cleanup()

    def run_mode(self, mode, *extra):
        return self.fixture.run('--from', str(self.root / 'candidate'), mode, *extra)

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

    def test_failed_daemon_restart_waits_for_original_runtime_stop_or_recovery(self):
        self.fixture.binary(self.root / 'candidate/openagentx', 'BAD_CANDIDATE')
        self.fixture.package()
        original = rollout.digest(self.root / 'bin/openagentx')
        for recovers in (False, True):
            with self.subTest(runtime_recovers=recovers):
                write(self.root / 'control.json', {'fail_bad_daemon': True, 'runtime_shutdown_delay': 0.1, 'runtime_shutdown_recovers': recovers, 'runtime_shutdown_wait_for_probe': True})
                (self.root / 'runtime-probe-observed').unlink(missing_ok=True)
                before = {a: unit_state(self.root, 'openagentx-worker@' + a + '.service')['pid'] for a in ('alpha', 'beta')}
                (self.root / 'actions.jsonl').write_text('')
                args = rollout.arguments(['--apply', '--from', str(self.root / 'candidate'), '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--state-dir', str(self.root / 'receipts'), '--backup-dir', str(self.root / 'backups'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--readiness-timeout', '4s', '--operator-thread', 'alpha-thread'])
                actual_probe = rollout.thread_status
                def observed_probe(*args):
                    try:
                        return actual_probe(*args)
                    except FileNotFoundError:
                        # The real socket lookup failed. Only then let the real
                        # fixture process exit/recover, making this race exact.
                        (self.root / 'runtime-probe-observed').write_text('observed')
                        raise
                with mock.patch.object(rollout, 'thread_status', observed_probe):
                    receipt = rollout.Rollout(args).execute()
                self.assertEqual(receipt['status'], 'failed', receipt)
                self.assertEqual(receipt['error'], 'subprocess failed (exit 7)')
                self.assertTrue(receipt['rollback']['succeeded'], receipt)
                attempts = receipt['checks']['daemon_restart_attempts']
                self.assertFalse(attempts[0]['command_succeeded'])
                self.assertTrue(attempts[0]['observed_change'])
                self.assertTrue(attempts[-1]['command_succeeded'])
                waits = receipt['checks']['rollback_runtime_waits']
                self.assertTrue(any(x['unknown_reads'] > 0 for x in waits), waits)
                self.assertTrue(any(x['status'] == ('runtime_idle' if recovers else 'service_inactive') for x in waits), waits)
                self.assertEqual(rollout.digest(self.root / 'bin/openagentx'), original)
                after = {a: unit_state(self.root, 'openagentx-worker@' + a + '.service')['pid'] for a in ('alpha', 'beta')}
                self.assertEqual(before == after, recovers)
                if recovers:
                    self.assertFalse(any(x['unit'].startswith('openagentx-worker@') for x in self.fixture.actions()))
                print(json.dumps({'rollback_runtime_recovers': recovers, 'attempts': attempts, 'waits': waits}))

    def test_unknown_original_runtime_timeout_does_not_restore_or_restart(self):
        self.fixture.binary(self.root / 'candidate/openagentx', 'BAD_CANDIDATE')
        self.fixture.package()
        write(self.root / 'control.json', {'fail_bad_daemon': True, 'runtime_shutdown_delay': 20})
        candidate = rollout.digest(self.root / 'candidate/openagentx')
        code, receipt = self.run_mode('--apply', '--readiness-timeout', '0.2s')
        self.assertEqual(code, 1, receipt)
        self.assertFalse(receipt['rollback']['succeeded'])
        self.assertIn('Runtime remained unknown', receipt['rollback']['error'])
        self.assertEqual(rollout.digest(self.root / 'bin/openagentx'), candidate)
        self.assertEqual(self.fixture.actions(), [{'action': 'restart', 'unit': 'openagentx.service'}])

    def test_rollback_rejects_same_pid_with_changed_start_identity(self):
        args = rollout.arguments(['--check', '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', ''])
        operation = rollout.Rollout(args)
        operation.preflight()
        operation.service('stop')
        path = unit_file(self.root, 'openagentx-worker@alpha.service')
        value = read(path)
        value['started'] += 1
        write(path, value)
        before = self.fixture.actions()
        try:
            with self.assertRaisesRegex(rollout.RolloutError, 'original process identity changed'):
                operation.rollback_gate()
            write(path, dict(value, active=False, pid=0))
            with self.assertRaisesRegex(rollout.RolloutError, 'stopped service start identity changed'):
                operation.rollback_gate()
            self.assertEqual(self.fixture.actions(), before)
        finally:
            value['started'] -= 1
            write(path, value)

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
        original = {p.relative_to(web).as_posix(): rollout.digest(p) for p in web.rglob('*') if p.is_file()}
        before = {str(p): (p.stat().st_mode, p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')}
        self.assert_success(self.run_mode('--check'))
        self.assertEqual(before, {str(p): (p.stat().st_mode, p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')})
        args = rollout.arguments(['--check', '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--backup-dir', str(self.root / 'read-backup'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', ''])
        operation = rollout.Rollout(args)
        operation.preflight()
        source_before = {p: (p.stat().st_mode, p.stat().st_mtime_ns) for p in [web, *web.rglob('*')]}
        backup = operation.backup()
        self.assertEqual(source_before, {p: (p.stat().st_mode, p.stat().st_mtime_ns) for p in source_before})
        for path in [backup / 'web', *(backup / 'web').rglob('*')]:
            self.assertEqual(path.stat().st_mode & 0o777, 0o700 if path.is_dir() else 0o600)
            rollout.secure(path, private=True, directory=path.is_dir())
        release = self.assert_success(self.run_mode('--web-only'))
        self.assert_success(self.fixture.run('--rollback', release['id']))
        self.assertEqual(original, {p.relative_to(web).as_posix(): rollout.digest(p) for p in web.rglob('*') if p.is_file()})
        self.assertEqual(self.fixture.actions(), [])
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
        artifacts = [self.root / 'bin/openagentx', self.root / 'bin/oax-rollout', self.fixture.verifier]
        for path in artifacts:
            path.chmod(0o775)
        hashes = {path: rollout.digest(path) for path in artifacts}
        before = {str(p): (p.stat().st_mode, p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')}
        self.assert_success(self.run_mode('--check'))
        self.assertEqual(before, {str(p): (p.stat().st_mode, p.stat().st_mtime_ns, p.stat().st_size) for p in self.root.rglob('*')})
        args = rollout.arguments(['--check', '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', ''])
        operation = rollout.Rollout(args)
        operation.preflight()
        source_before = {p: (p.stat().st_mode, p.stat().st_mtime_ns, rollout.digest(p)) for p in artifacts}
        operation.backup()
        self.assertEqual(source_before, {p: (p.stat().st_mode, p.stat().st_mtime_ns, rollout.digest(p)) for p in artifacts})
        database = self.root / 'home/data/openagentx.db'
        database.chmod(0o664)
        code, receipt = self.run_mode('--check')
        self.assertEqual(code, 1, receipt)
        self.assertIn('writable path rejected', receipt['error'])
        database.chmod(0o600)
        release = self.assert_success(self.run_mode('--apply'))
        backup = Path(release['backup_dir'])
        for path in artifacts:
            self.assertEqual(path.stat().st_mode & 0o777, 0o755)
            saved = backup / path.name
            self.assertEqual(saved.stat().st_mode & 0o777, 0o700)
            self.assertEqual(rollout.digest(saved), hashes[path])
            rollout.secure(saved, private=True)
        actions = self.fixture.actions()
        (backup / 'openagentx').chmod(0o775)
        code, receipt = self.fixture.run('--rollback', release['id'])
        self.assertEqual(code, 1, receipt)
        self.assertIn('writable path rejected', receipt['error'])
        self.assertEqual(self.fixture.actions(), actions)
        (backup / 'openagentx').chmod(0o700)
        self.assert_success(self.fixture.run('--rollback', release['id']))
        for path in artifacts:
            self.assertEqual(rollout.digest(path), hashes[path])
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
        old = rollout.digest(self.root / 'bin/openagentx')
        code, receipt = self.run_mode('--apply')
        self.assertEqual(code, 1, receipt)
        self.assertEqual(receipt['status'], 'failed')
        self.assertEqual(rollout.digest(self.root / 'bin/openagentx'), old)
        self.assertEqual(self.fixture.actions(), [])
        self.assertFalse((self.root / 'backups').exists())

    def test_web_only_exchange_no_restart_then_manual_rollback(self):
        old = rollout.digest(self.root / 'home/web/assets/app.js')
        receipt = self.assert_success(self.run_mode('--web-only'))
        self.assertNotEqual(rollout.digest(self.root / 'home/web/assets/app.js'), old)
        self.assertEqual(self.fixture.actions(), [])
        self.assert_success(self.fixture.run('--rollback', receipt['id']))
        self.assertEqual(rollout.digest(self.root / 'home/web/assets/app.js'), old)
        self.assertEqual(self.fixture.actions(), [])

    def test_daemon_only_preserves_worker_processes(self):
        before = {a: unit_state(self.root, 'openagentx-worker@' + a + '.service')['pid'] for a in ('alpha', 'beta')}
        self.assert_success(self.run_mode('--daemon-only'))
        after = {a: unit_state(self.root, 'openagentx-worker@' + a + '.service')['pid'] for a in ('alpha', 'beta')}
        self.assertEqual(before, after)
        self.assertEqual(self.fixture.actions(), [{'action': 'restart', 'unit': 'openagentx.service'}])

    def test_apply_rolls_online_only(self):
        self.assert_success(self.run_mode('--apply'))
        self.assertEqual(self.fixture.actions(), [{'action': 'restart', 'unit': 'openagentx.service'}] + [{'action': action, 'unit': 'openagentx-worker@' + agent + '.service'} for agent in ('alpha', 'beta') for action in ('stop', 'start')])
        self.assertFalse(unit_state(self.root, 'openagentx-worker@gamma.service')['active'])

    def test_bad_candidate_recovers_old_artifacts(self):
        old = rollout.digest(self.root / 'bin/openagentx')
        self.fixture.binary(self.root / 'candidate/openagentx', 'BAD_CANDIDATE')
        self.fixture.package()
        code, receipt = self.run_mode('--apply')
        self.assertEqual(code, 1, receipt)
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        self.assertEqual(rollout.digest(self.root / 'bin/openagentx'), old)
        self.assertEqual(self.fixture.actions(), 2 * [{'action': 'restart', 'unit': 'openagentx.service'}, {'action': 'stop', 'unit': 'openagentx-worker@alpha.service'}, {'action': 'start', 'unit': 'openagentx-worker@alpha.service'}])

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
        old = rollout.digest(self.root / 'home/web/assets/app.js')
        fake = mock.Mock()
        fake.renameat2.return_value = -1
        with mock.patch.object(rollout.ctypes, 'CDLL', return_value=fake):
            with self.assertRaises(rollout.RolloutError):
                rollout.atomic_web(self.root / 'candidate/web', self.root / 'home/web')
        self.assertEqual(rollout.digest(self.root / 'home/web/assets/app.js'), old)
        self.assertEqual(list((self.root / 'home').glob('.web.*')), [])

    def test_new_task_race_after_backup_aborts_before_switch(self):
        argv = ['--apply', '--from', str(self.root / 'candidate'), '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--state-dir', str(self.root / 'receipts'), '--backup-dir', str(self.root / 'backups'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', '', '--drain-timeout', '0s']
        operation = rollout.Rollout(rollout.arguments(argv))
        original_backup = operation.backup
        def raced_backup():
            folder = original_backup()
            write(self.root / 'control.json', {'tasks': [{'id': 'raced-task', 'status': 'queued'}]})
            return folder
        operation.backup = raced_backup
        old = rollout.digest(self.root / 'bin/openagentx')
        receipt = operation.execute()
        self.assertEqual(receipt['status'], 'failed', receipt)
        self.assertEqual(rollout.digest(self.root / 'bin/openagentx'), old)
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
        argv = ['--apply', '--from', str(self.root / 'candidate'), '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--state-dir', str(self.root / 'receipts'), '--backup-dir', str(self.root / 'backups'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', '', '--drain-timeout', '0s']
        operation = rollout.Rollout(rollout.arguments(argv))
        original_install = operation.install
        def raced_install():
            original_install()
            write(self.root / 'control.json', {'tasks': [{'id': 'new-work', 'status': 'running'}]})
        operation.install = raced_install
        receipt = operation.execute()
        self.assertEqual(receipt['status'], 'failed')
        self.assertTrue(receipt['rollback']['attempted'])
        self.assertFalse(receipt['rollback']['succeeded'])
        self.assertEqual(self.fixture.actions(), [])

    def test_background_receipt_and_no_credential_values_in_argv(self):
        args = rollout.arguments(['--apply', '--from', str(self.root / 'candidate'), '--state-dir', str(self.root / 'background')])
        captured = []
        with mock.patch.object(rollout, 'run', side_effect=lambda argv, **kw: captured.extend(argv)), mock.patch.dict(os.environ, {'OPENAGENTX_SECRET_EXAMPLE': 'must-never-enter-argv'}):
            response = rollout.detach(args)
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
        args = rollout.arguments(['--check', '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--operator-thread', ''])
        operation = rollout.Rollout(args)
        operation.original = {}
        prefix = '{ path=' + str(self.root / 'bin/openagentx') + ' ; argv[]='
        command = str(self.root / 'bin/openagentx') + ' serve --db ' + args.database + ' --socket ' + args.socket + ' --web-dir ' + args.web_dir
        with mock.patch.object(rollout, 'run', return_value=(prefix + command + ' ; ignore_errors=no ; }').encode()):
            operation.verify_service_bindings()
        with mock.patch.object(rollout, 'run', return_value=(prefix + command.replace(args.database, '/other/database.db') + ' ; ignore_errors=no ; }').encode()):
            with self.assertRaises(rollout.RolloutError):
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
        old = rollout.digest(self.root / 'home/web/assets/app.js')
        code, receipt = self.run_mode('--web-only')
        self.assertEqual(code, 1, receipt)
        self.assertIn('HTTP asset SHA256 mismatch', receipt['error'])
        self.assertTrue(receipt['rollback']['succeeded'], receipt)
        self.assertEqual(rollout.digest(self.root / 'home/web/assets/app.js'), old)
        self.assertTrue(receipt['checks']['http_after']['assets/app.js']['matched'])
        self.assertEqual(self.fixture.actions(), [])

    def test_http_redirect_and_nonloopback_are_rejected(self):
        write(self.root / 'control.json', {'http_redirect': True})
        code, receipt = self.run_mode('--check')
        self.assertEqual(code, 1)
        self.assertIn('HTTP 302', receipt['error'])
        for origin in ('http://192.0.2.1:80', 'https://127.0.0.1', 'http://user:password@127.0.0.1', 'http://127.0.0.1/?token=secret'):
            with self.assertRaises((rollout.RolloutError, ValueError)):
                rollout.http_endpoint(origin)
        self.assertEqual(self.fixture.actions(), [])

    def test_rollback_restores_original_workers_exited_during_bad_daemon(self):
        self.fixture.binary(self.root / 'candidate/openagentx', 'BAD_CANDIDATE')
        self.fixture.package()
        write(self.root / 'control.json', {'stop_workers_on_bad_daemon': True})
        for mode in ('--daemon-only', '--apply'):
            with self.subTest(mode=mode):
                code, receipt = self.run_mode(mode)
                self.assertEqual(code, 1, receipt)
                self.assertTrue(receipt['rollback']['succeeded'], receipt)
                self.assertEqual(receipt['checks']['rollback_restarted_agents'], ['alpha', 'beta'])
                self.assertEqual(receipt['rollback']['worker_identity_changed'], ['alpha', 'beta'])
                self.assertFalse(unit_state(self.root, 'openagentx-worker@gamma.service')['active'])

    def test_first_apply_recovers_daemon_interrupted_workers_but_daemon_only_stays_strict(self):
        write(self.root / 'control.json', {'stop_workers_on_new_daemon': True, 'network_recheck': True})
        code, failed = self.run_mode('--daemon-only')
        self.assertEqual(code, 1, failed)
        self.assertTrue(failed['rollback']['succeeded'], failed)
        self.assertEqual(failed['rollback']['worker_identity_changed'], ['alpha', 'beta'])
        (self.root / 'actions.jsonl').write_text('')
        receipt = self.assert_success(self.run_mode('--apply'))
        self.assertEqual(receipt['checks']['daemon_interrupted_agents'], ['alpha', 'beta'])
        self.assertEqual([x['status'] for x in receipt['checks']['network_revalidations']], ['applied', 'applied'])
        self.assertEqual([x['mode'] for x in receipt['checks']['network_revalidations']], ['inherit', 'inherit'])
        self.assertTrue(receipt['checks']['http_daemon_ready']['assets/app.js']['matched'])
        self.assertFalse(unit_state(self.root, 'openagentx-worker@gamma.service')['active'])
        self.assertEqual(self.fixture.actions(), [
            {'action': 'restart', 'unit': 'openagentx.service'},
            {'action': 'stop', 'unit': 'openagentx-worker@alpha.service'},
            {'action': 'stop', 'unit': 'openagentx-worker@beta.service'},
            {'action': 'stop', 'unit': 'openagentx-worker@alpha.service'},
            {'action': 'start', 'unit': 'openagentx-worker@alpha.service'},
            {'action': 'stop', 'unit': 'openagentx-worker@beta.service'},
            {'action': 'start', 'unit': 'openagentx-worker@beta.service'},
        ])

    def test_stopped_process_waits_for_official_offline_before_single_start(self):
        write(self.root / 'control.json', {'lease_delay': 0.3, 'network_recheck': True})
        receipt = self.assert_success(self.run_mode('--apply'))
        handoffs = receipt['checks']['worker_handoffs']
        self.assertEqual([x['status'] for x in handoffs], ['ready', 'ready'])
        self.assertTrue(all(x['previous_generation'] == 1 and x['observed_status'] == 'offline' and x['offline_confirmed_at'] <= x['started_once_at'] for x in handoffs))
        starts = [x['unit'] for x in self.fixture.actions() if x['action'] == 'start']
        self.assertEqual(starts, ['openagentx-worker@alpha.service', 'openagentx-worker@beta.service'])
        self.assertEqual([x['status'] for x in receipt['checks']['network_revalidations']], ['applied', 'applied'])

    def test_active_lease_timeout_never_attempts_registration(self):
        write(self.root / 'control.json', {'lease_delay': 20})
        code, receipt = self.run_mode('--apply')
        self.assertEqual(code, 1, receipt)
        self.assertIn('lease did not become offline', receipt['error'])
        self.assertFalse(any(x['action'] == 'start' for x in self.fixture.actions()))
        self.assertFalse(receipt['rollback']['succeeded'])
        self.assertTrue(all(x['status'] == 'waiting_offline' for x in receipt['checks']['worker_handoffs']))

    def test_managed_operator_survives_observed_and_explicit_stop_windows(self):
        write(self.root / 'control.json', {'stop_workers_on_new_daemon': True, 'network_recheck': True})
        receipt = self.assert_success(self.run_mode('--apply', '--operator-thread', 'alpha-thread', '--operator-endpoint', 'unix://' + str(self.root / 'missing-external.sock')))
        observations = receipt['checks']['managed_operator_stop_observations']
        self.assertEqual(set(observations), {'explicitly_stopped', 'observed_inactive_after_daemon_restart'})
        self.assertTrue(all(x['agent_id'] == 'alpha' for x in observations.values()))
        self.assertEqual([x['status'] for x in receipt['checks']['worker_handoffs']], ['ready', 'ready'])

    def test_stopped_operator_requires_verified_ownership_and_resumes_runtime_checks(self):
        args = rollout.arguments(['--check', '--home', str(self.root / 'home'), '--bin-dir', str(self.root / 'bin'), '--systemctl', str(self.fixture.adapter), '--http-url', self.fixture.http_url, '--operator-thread', 'alpha-thread', '--operator-endpoint', 'unix://' + str(self.root / 'missing-external.sock')])
        operation = rollout.Rollout(args)
        operation.preflight()
        identity = operation.runtime_identities['alpha']
        operation.service('stop', 'alpha')
        operation.temporarily_stopped.add('alpha')
        self.assertEqual(operation.observe_drain(), [])
        self.assertIn('explicitly_stopped', operation.receipt['checks']['managed_operator_stop_observations'])
        operation.args.operator_thread = 'unknown-external-thread'
        with self.assertRaises((OSError, rollout.RolloutError)):
            operation.observe_drain()
        operation.args.operator_thread = 'alpha-thread'
        operation.runtime_identities.pop('alpha')
        with self.assertRaises((OSError, rollout.RolloutError)):
            operation.observe_drain()
        operation.runtime_identities['alpha'] = identity
        operation.stopped_by_operation.clear()
        with self.assertRaises((OSError, rollout.RolloutError)):
            operation.observe_drain()
        operation.stopped_by_operation.add('alpha')
        operation.service('start', 'alpha')
        operation.temporarily_stopped.discard('alpha')
        self.assertNotIn('alpha', operation.stopped_by_operation)
        self.assertNotIn('alpha', operation.inactive_after_daemon_restart)
        write(self.root / 'control.json', {'runtime': {'alpha': 'active'}})
        self.assertIn({'kind': 'runtime', 'agent_id': 'alpha', 'status': 'active'}, operation.observe_drain())

    def test_worker_identity_change_during_lease_handoff_blocks_start(self):
        write(self.root / 'control.json', {'lease_delay': 20, 'lease_identity_changed': True})
        code, receipt = self.run_mode('--apply')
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
                        code, receipt = fixture.run('--apply', '--from', str(fixture.root / 'candidate'))
                        self.assertEqual(code, 1, receipt)
                        commands = [json.loads(line) for line in (fixture.root / 'network-commands.jsonl').read_text().splitlines()]
                        self.assertTrue(all(c['path'].endswith('/tests') for c in commands), commands)
                        self.assertFalse(receipt['rollback']['succeeded'])
                        if flag == 'network_uncertain':
                            self.assertEqual(len(commands), 1)
                            self.assertEqual(receipt['checks']['network_revalidations'][0]['status'], 'tests_uncertain')
                    finally:
                        fixture.close()

    def test_missing_and_named_bindings_never_select_a_new_policy(self):
        write(self.root / 'control.json', {'network_recheck': True})
        values = network_fixture(self.root)
        values['bindings'][0].update(mode='named', profile_id='original-profile', profile_version=3)
        write(self.root / 'network.json', values)
        code, receipt = self.run_mode('--apply')
        self.assertEqual(code, 1, receipt)
        self.assertIn('named network', receipt['error'])
        self.assertFalse((self.root / 'network-commands.jsonl').exists())
        values['bindings'] = []
        write(self.root / 'network.json', values)
        code, receipt = self.run_mode('--apply')
        self.assertEqual(code, 1, receipt)
        self.assertIn('published network binding required', receipt['error'])
        self.assertFalse((self.root / 'network-commands.jsonl').exists())

    def test_default_test_commands_cannot_reach_systemd(self):
        for name in ('systemctl', 'systemd-run'):
            result = subprocess.run([name, '--user', 'restart', 'should-never-exist'], env=self.fixture.env)
            self.assertEqual(result.returncode, 97)


def materialize_adapter(destination, fixture_root):
    destination = Path(destination)
    source = '#!' + sys.executable + '\nimport json,os,signal,socket,subprocess,sys,time\nfrom pathlib import Path\nREAL_ADAPTER = True\nHERE = Path(__file__)\n'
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
