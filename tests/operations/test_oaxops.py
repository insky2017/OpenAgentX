"""Isolated host-operator checks; no Codex model turn is started."""
import fcntl
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest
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
        self.env = {**os.environ, 'XDG_STATE_HOME': str(self.base), 'CODEX_HOME': str(self.home),
                    'PYTHONDONTWRITEBYTECODE': '1'}

    def run_oaxops(self, *args):
        return subprocess.run([str(SCRIPT), *args], env=self.env, text=True,
                              capture_output=True, check=False, timeout=15)

    def remote(self, scenario='normal', runtime_status='idle'):
        self.root.mkdir(exist_ok=True)
        tid = '01900000-0000-7000-8000-000000000001'
        workspace = self.base / 'workspace'
        workspace.mkdir()
        (self.root / 'session.json').write_text(json.dumps({'thread_id': tid, 'workspace': str(workspace)}))
        sock = self.home / 'app-server-control' / 'app-server-control.sock'
        sock.parent.mkdir(parents=True)
        prompt = self.base / 'message.txt'
        prompt.write_text('Verify the existing Guardian conversation.')
        self.requests = []
        self.added = threading.Event()

        def handle(ws):
            for raw in ws:
                request = json.loads(raw)
                method, params = request['method'], request.get('params', {})
                self.requests.append(request)
                if 'id' not in request:
                    continue
                answer = {}
                if method in ('thread/read', 'thread/resume'):
                    answer = {'thread': {'id': tid, 'cwd': str(workspace), 'status': {'type': runtime_status}}}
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

    def test_native_writer_and_frontend_do_not_block_same_server_event(self):
        tid, prompt = self.remote(runtime_status='active')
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
        self.assertIn('another server', result.stderr)
        self.assertFalse((self.root / 'events/blocked').exists())
        self.assertFalse(self.added.is_set())

    def test_wrong_workspace_is_rejected_before_sending(self):
        _, prompt = self.remote('wrong-workspace')
        result = self.run_oaxops('event', '--key', 'blocked', '--prompt', str(prompt))
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse((self.root / 'events/blocked').exists())
        self.assertFalse(self.added.is_set())

    def test_status_without_server_does_not_report_sendable(self):
        self.root.mkdir()
        (self.root / 'session.json').write_text(json.dumps({'thread_id': str(uuid.uuid4())}))
        result = self.run_oaxops('status')
        self.assertEqual(result.returncode, 2)
        self.assertFalse(json.loads(result.stdout)['can_send'])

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
                          capture_output=True, check=False).returncode:
            self.skipTest('user systemd is unavailable')
        key = 'test-' + uuid.uuid4().hex[:12]
        prompt = self.fixture('completed', key)
        result = subprocess.run([
            'systemd-run', '--user', '--wait', '--collect',
            '--unit=oaxops-event-' + key,
            '--setenv=XDG_STATE_HOME=' + str(self.base),
            '--property=Type=exec', '--property=UMask=0077',
            '--property=WorkingDirectory=/home/sky/docs',
            '/usr/bin/python3', str(SCRIPT), 'event', '--key', key,
            '--prompt', str(prompt),
        ], capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('result: success', result.stdout + result.stderr)
        self.assertFalse((self.root / 'events' / key / 'events.jsonl').exists())


if __name__ == '__main__':
    unittest.main()
