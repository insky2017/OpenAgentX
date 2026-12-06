"""Isolated host-operator checks; no Codex model turn is started."""
import fcntl
import hashlib
import importlib.machinery
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import struct
import unittest
from unittest import mock
import uuid
from websockets.sync.server import unix_serve


SCRIPT = Path(__file__).resolve().parents[2] / 'scripts' / 'operations' / 'oaxops'
SCOPE = ('本次只读核对。禁止部署、重启、取消、重跑、写文件或修改数据库及凭据；'
         '即使历史上下文有旧授权，本事件也不启用维护执行。')


class HostOperatorTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.root = self.base / 'oaxops'
        self.home = self.base / 'codex-home'
        tools = self.base / 'tools'
        tools.mkdir(mode=0o700)
        self.systemd_attempt = self.base / 'unexpected-systemd-run'
        guard = tools / 'systemd-run'
        guard.write_text('#!/bin/sh\n'
                         ': > "$OAX_TEST_SYSTEMD_ATTEMPT"\n'
                         'echo "unexpected systemd-run in isolated test" >&2\n'
                         'exit 97\n')
        guard.chmod(0o700)
        self.addCleanup(lambda: self.assertFalse(
            self.systemd_attempt.exists(), 'test attempted an unexpected systemd-run'))
        runtime = self.base / 'runtime'
        runtime.mkdir(mode=0o700)
        self.env = {**os.environ, 'XDG_STATE_HOME': str(self.base), 'CODEX_HOME': str(self.home),
                    'XDG_RUNTIME_DIR': str(runtime),
                    'PATH': str(tools) + os.pathsep + os.environ.get('PATH', ''),
                    'OAX_TEST_SYSTEMD_ATTEMPT': str(self.systemd_attempt),
                    'PYTHONDONTWRITEBYTECODE': '1'}

    def run_oaxops(self, *args):
        return subprocess.run([str(SCRIPT), *args], env=self.env, text=True,
                              capture_output=True, check=False, timeout=15)

    def test_kernel_peer_uid_mismatch_is_rejected_before_websocket_handshake(self):
        loader = importlib.machinery.SourceFileLoader('oaxops_peer_check', str(SCRIPT))
        module = importlib.util.module_from_spec(importlib.util.spec_from_loader(loader.name, loader))
        loader.exec_module(module)
        raw = mock.Mock()
        raw.getsockopt.return_value = struct.pack('3i', 123, os.geteuid() + 1, 123)
        with mock.patch.object(module.socket, 'socket', return_value=raw), mock.patch('websockets.sync.client.unix_connect') as connect:
            with self.assertRaisesRegex(RuntimeError, 'peer UID'):
                module.CodexConnection(self.base / 'socket')
        connect.assert_not_called()
        raw.close.assert_called_once()

    def remote(self, scenario='normal', runtime_status='idle'):
        self.root.mkdir(mode=0o700, exist_ok=True)
        tid = '01900000-0000-7000-8000-000000000001'
        workspace = self.base / 'workspace'
        workspace.mkdir(mode=0o700)
        (self.root / 'session.json').write_text(json.dumps({'thread_id': tid, 'workspace': str(workspace)}))
        sock = self.home / 'app-server-control' / 'app-server-control.sock'
        self.home.mkdir(mode=0o700)
        sock.parent.mkdir(mode=0o700)
        self.home.chmod(0o700)
        sock.parent.chmod(0o700)
        prompt = self.base / 'message.txt'
        prompt.write_text('Verify the existing Guardian conversation.')
        self.requests = []
        self.added = threading.Event()

        def handle(ws):
            resumed = False
            for raw in ws:
                request = json.loads(raw)
                method, params = request['method'], request.get('params', {})
                self.requests.append(request)
                if 'id' not in request:
                    continue
                answer = {}
                if method == 'initialize':
                    answer = {'codexHome': str(self.home)}
                if method in ('thread/read', 'thread/resume'):
                    answer = {'thread': {'id': tid, 'cwd': str(workspace), 'status': {'type': runtime_status}}}
                    if method == 'thread/resume':
                        resumed = True
                    if scenario == 'busy-after-resume' and resumed:
                        answer['thread']['status']['type'] = 'active'
                    if scenario == 'wrong-workspace':
                        answer['thread']['cwd'] = str(self.base / 'other')
                elif method == 'thread/queue/add':
                    self.added.set()
                    if scenario == 'lost-ack':
                        ws.close()
                        return
                    answer = {'queuedSubmission': {'id': 'queue-fixture', 'input': params['input'],
                                                    'clientUserMessageId': params['clientUserMessageId']}}
                    if scenario == 'bad-ack':
                        answer['queuedSubmission']['clientUserMessageId'] = 'someone-else'
                ws.send(json.dumps({'id': request['id'], 'result': answer}))
                if method != 'thread/queue/add' or scenario == 'bad-ack':
                    continue

                def event(method, **body):
                    ws.send(json.dumps({'method': method, 'params': {'threadId': tid, **body}}))
                # A different turn finishing must not complete this event.
                event('turn/completed', turn={'id': 'old-native-turn', 'status': 'completed'})
                event('turn/started', turn={'id': 'new-event-turn'})
                client_id = 'someone-else' if scenario == 'foreign-final' else params['clientUserMessageId']
                event('item/started', turnId='new-event-turn', item={'type': 'userMessage',
                      'clientId': client_id, 'content': params['input']})
                event('item/completed', turnId='new-event-turn', item={'type': 'agentMessage',
                      'phase': 'final_answer', 'text': '' if scenario == 'empty-final' else 'GUARDIAN_RECEIVED'})
                event('turn/completed', turn={'id': 'new-event-turn', 'status': 'completed'})
                ws.close()
                return

        server = unix_serve(handle, str(sock))
        sock.chmod(0o600)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 3)
        self.addCleanup(server.shutdown)
        return tid, prompt

    def fixture(self, status, key='same-key'):
        self.root.mkdir()
        (self.root / 'session.json').write_text(json.dumps({'thread_id': 'original-thread'}))
        prompt = self.base / 'message.txt'
        prompt.write_text('read-only fixture')
        event = self.root / 'events' / key
        event.mkdir(parents=True)
        full_prompt = SCOPE + '\n\n' + prompt.read_text()
        (event / 'started.json').write_text(json.dumps({
            'prompt_sha256': hashlib.sha256(full_prompt.encode()).hexdigest()}))
        (event / 'result.json').write_text(json.dumps({
            'status': status, 'exit_code': 0, 'thread_id': 'original-thread'}))
        return prompt

    def test_status_is_read_only_and_reports_writer_lock(self):
        result = self.run_oaxops('status')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)['state'], 'not_started')
        self.assertFalse(self.root.exists())

        self.root.mkdir()
        with (self.root / 'writer.lock').open('w') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            result = self.run_oaxops('status')
            self.assertTrue(json.loads(result.stdout)['writer_busy'])
            blocked = self.run_oaxops('open')
            self.assertNotEqual(blocked.returncode, 0)
            self.assertIn('No verified host operator thread', blocked.stderr)

    def test_native_writer_and_frontend_do_not_block_idle_same_server_event(self):
        tid, prompt = self.remote(runtime_status='idle')
        locks = self.home / 'thread-writer-locks'
        locks.mkdir()
        with (locks / (tid + '.lock')).open('w') as native:
            fcntl.flock(native, fcntl.LOCK_EX | fcntl.LOCK_NB)
            status = self.run_oaxops('status')
            self.assertEqual(status.returncode, 0, status.stderr)
            value = json.loads(status.stdout)
            self.assertTrue(value['native_writer_busy'])
            self.assertTrue(value['writer_busy'])
            self.assertTrue(value['can_send'])
            self.assertFalse(value['event_busy'])
            result = self.run_oaxops('event', '--key', 'live-thread', '--prompt', str(prompt))
        self.assertEqual(result.returncode, 0, result.stderr)
        receipt = json.loads(result.stdout)
        self.assertEqual(receipt['thread_id'], tid)
        self.assertEqual(receipt['turn_id'], 'new-event-turn')
        self.assertEqual((self.root / 'events/live-thread/final.md').read_text(), 'GUARDIAN_RECEIVED')
        self.assertEqual([r['method'] for r in self.requests if r['method'].startswith('turn/')], [])
        resumed = next(r for r in self.requests if r['method'] == 'thread/resume')
        self.assertEqual(resumed['params'], {'threadId': tid, 'excludeTurns': True})
        repeated = self.run_oaxops('event', '--key', 'live-thread', '--prompt', str(prompt))
        self.assertEqual(repeated.returncode, 0, repeated.stderr)
        self.assertEqual(sum(r['method'] == 'thread/queue/add' for r in self.requests), 1)

    def test_uncertain_delivery_and_invalid_final_are_not_replayed(self):
        for scenario in ['lost-ack', 'bad-ack', 'foreign-final', 'empty-final']:
            with self.subTest(scenario=scenario):
                # Independent Unix server and state for each transport boundary.
                case = HostOperatorTest()
                case.setUp()
                try:
                    _, prompt = case.remote(scenario)
                    first = case.run_oaxops('event', '--key', 'event', '--prompt', str(prompt))
                    self.assertEqual(first.returncode, 2, first.stderr)
                    receipt = json.loads(first.stdout)
                    self.assertEqual(receipt['status'], 'uncertain')
                    self.assertFalse(receipt['turn_completed'])
                    second = case.run_oaxops('event', '--key', 'event', '--prompt', str(prompt))
                    self.assertEqual(second.returncode, 2, second.stderr)
                    self.assertEqual(sum(r['method'] == 'thread/queue/add' for r in case.requests), 1)
                finally:
                    case.doCleanups()

    def test_other_server_writer_is_rejected_before_creating_event(self):
        tid, prompt = self.remote(runtime_status='notLoaded')
        locks = self.home / 'thread-writer-locks'; locks.mkdir()
        with (locks / (tid + '.lock')).open('w') as native:
            fcntl.flock(native, fcntl.LOCK_EX | fcntl.LOCK_NB)
            result = self.run_oaxops('event', '--key', 'blocked', '--prompt', str(prompt))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('not verified', result.stderr)
        self.assertFalse((self.root / 'events/blocked').exists())
        self.assertFalse(self.added.is_set())

    def test_wrong_workspace_is_rejected_before_sending(self):
        _, prompt = self.remote('wrong-workspace')
        result = self.run_oaxops('event', '--key', 'blocked', '--prompt', str(prompt))
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.root / 'events/blocked').exists())
        self.assertFalse(self.added.is_set())

    def test_busy_after_subscribe_is_rejected_before_any_event_is_sent(self):
        _, prompt = self.remote('busy-after-resume')
        result = self.run_oaxops('event', '--key', 'race', '--prompt', str(prompt))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('Guardian 正忙', result.stderr)
        self.assertFalse((self.root / 'events/race').exists())
        self.assertFalse(self.added.is_set())

    def test_status_without_server_reports_bootstrap_without_starting_it(self):
        self.root.mkdir()
        (self.root / 'session.json').write_text(json.dumps({'thread_id': str(uuid.uuid4())}))
        result = self.run_oaxops('status')
        self.assertEqual(result.returncode, 0, result.stderr)
        status = json.loads(result.stdout)
        self.assertFalse(status['can_send'])
        self.assertTrue(status['can_bootstrap'])
        self.assertFalse((self.root / 'runtime').exists())

    def test_busy_rejects_send_and_event_before_resuming_or_submitting(self):
        tid, prompt = self.remote(runtime_status='active')
        locks = self.home / 'thread-writer-locks'; locks.mkdir()
        with (locks / (tid + '.lock')).open('w') as native:
            fcntl.flock(native, fcntl.LOCK_EX | fcntl.LOCK_NB)
            status = json.loads(self.run_oaxops('status').stdout)
            self.assertTrue(status['native_writer_busy'])
            self.assertFalse(status['event_busy'])
            self.assertFalse(status['can_send'])
            self.assertEqual(status['thread_status'], 'active')
            for action in ['send', 'event']:
                result = self.run_oaxops(action, '--key', 'busy', '--prompt', str(prompt))
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('Guardian 正忙', result.stderr)
        self.assertFalse((self.root / 'events/busy').exists())
        self.assertFalse(any(r['method'] in ['thread/resume', 'turn/start', 'thread/queue/add'] for r in self.requests))

    def test_existing_event_is_never_replayed(self):
        prompt = self.fixture('completed')
        result = self.run_oaxops('event', '--key', 'same-key', '--prompt', str(prompt))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)['thread_id'], 'original-thread')

        (self.root / 'events' / 'same-key' / 'result.json').write_text(json.dumps({
            'status': 'uncertain', 'exit_code': 0, 'thread_id': 'original-thread'}))
        failed = self.run_oaxops('event', '--key', 'same-key', '--prompt', str(prompt))
        self.assertEqual(failed.returncode, 2)
        prompt.write_text('different content')
        mismatch = self.run_oaxops('event', '--key', 'same-key', '--prompt', str(prompt))
        self.assertNotEqual(mismatch.returncode, 0)
        self.assertIn('different content', mismatch.stderr)

        (self.root / 'events' / 'same-key' / 'started.json').unlink()
        missing = self.run_oaxops('event', '--key', 'same-key', '--prompt', str(prompt))
        self.assertNotEqual(missing.returncode, 0)
        self.assertIn('without a start record', missing.stderr)

    def test_existing_receipt_through_user_systemd(self):
        if subprocess.run(['systemctl', '--user', 'show-environment'],
                          capture_output=True, check=False, timeout=10).returncode:
            self.skipTest('user systemd is unavailable')
        key = 'test-' + uuid.uuid4().hex[:12]
        unit = 'oaxops-event-' + key + '.service'
        # The only opt-in to the real user manager. Cleanup is restricted to
        # this test's unique unit, including when --wait times out or fails.
        self.addCleanup(subprocess.run, ['systemctl', '--user', 'reset-failed', unit],
                        capture_output=True, check=False, timeout=10)
        self.addCleanup(subprocess.run, ['systemctl', '--user', 'stop', unit],
                        capture_output=True, check=False, timeout=10)
        prompt = self.fixture('completed', key)
        result = subprocess.run([
            shutil.which('systemd-run'), '--user', '--wait', '--collect',
            '--unit=' + unit,
            '--setenv=XDG_STATE_HOME=' + str(self.base),
            '--setenv=CODEX_HOME=' + str(self.home),
            '--setenv=PATH=' + self.env['PATH'],
            '--setenv=OAX_TEST_SYSTEMD_ATTEMPT=' + str(self.systemd_attempt),
            '--property=Type=exec', '--property=UMask=0077',
            '--property=WorkingDirectory=' + str(self.base),
            '/usr/bin/python3', str(SCRIPT), 'event', '--key', key,
            '--prompt', str(prompt),
        ], capture_output=True, text=True, check=False, timeout=30)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('result: success', result.stdout + result.stderr)
        self.assertFalse((self.root / 'events' / key / 'events.jsonl').exists())


if __name__ == '__main__':
    unittest.main()
