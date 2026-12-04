#!/usr/bin/env python3
"""Real isolated Codex + PTY + oaxops; only the Responses model is deterministic."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import tempfile
import threading
import time
import traceback
import uuid

import pexpect
from websockets.sync.client import unix_connect
from resident_model_fixture import ModelFixture


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--out', required=True, type=Path)
    parser.add_argument('--oaxops', type=Path, default=Path(__file__).resolve().parents[1] / 'operations/oaxops')
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=False)
    private = tempfile.TemporaryDirectory(prefix='oax-guardian-', dir=os.environ.get('XDG_RUNTIME_DIR', '/tmp'))
    root = Path(private.name)
    home, workspace, state = root / 'home', root / 'workspace', root / 'state/oaxops'
    for path in (home, workspace, state):
        path.mkdir(parents=True)
    model = ModelFixture(args.out / 'model.json')
    config = ('model = "gpt-6-astra"\nmodel_reasoning_effort = "high"\napproval_policy = "never"\n'
              'sandbox_mode = "danger-full-access"\nmodel_provider = "fixture"\n'
              '[projects.' + json.dumps(str(workspace)) + ']\ntrust_level = "trusted"\n'
              '[model_providers.fixture]\nname = "isolated deterministic model"\nbase_url = ' + json.dumps(model.base_url) + '\n'
              'wire_api = "responses"\nrequires_openai_auth = false\nsupports_websockets = false\n')
    (home / 'config.toml').write_text(config)
    env = {k: v for k, v in os.environ.items() if not k.startswith(('OAX_', 'OPENAGENTX_', 'OPENAI_', 'CODEX_'))
           and k.lower() not in ('http_proxy', 'https_proxy', 'all_proxy')}
    (root / 'run').mkdir()
    env.update(CODEX_HOME=str(home), XDG_STATE_HOME=str(root / 'state'), XDG_RUNTIME_DIR=str(root / 'run'),
               DBUS_SESSION_BUS_ADDRESS=os.environ.get('DBUS_SESSION_BUS_ADDRESS', 'unix:path=/run/user/' + str(os.geteuid()) + '/bus'), OPENAI_BASE_URL=model.base_url,
               PYTHONDONTWRITEBYTECODE='1', TERM='xterm-256color')
    endpoint = home / 'custom-first.sock'
    codex = '/home/sky/.local/bin/codex'
    servers, server_logs = [], []

    def start_server(path, label):
        path.parent.mkdir(parents=True, exist_ok=True)
        log = (args.out / (label + '.log')).open('w')
        server_logs.append(log)
        proc = subprocess.Popen([codex, 'app-server', '--listen', 'unix://' + str(path)], cwd=workspace,
                                env=env, stdout=log, stderr=log)
        servers.append(proc)
        deadline = time.monotonic() + 15
        while not path.exists():
            if proc.poll() is not None or time.monotonic() > deadline:
                raise RuntimeError('isolated app-server did not start')
            time.sleep(.1)
        return proc

    server = None
    decoy = None
    ws, front, reader = None, None, None
    stop_reader = threading.Event()
    protocol, screen, result = [], [], {'status': 'failed', 'source_sha256': hashlib.sha256(args.oaxops.read_bytes()).hexdigest()}

    def command(label, *options, succeeds=True):
        completed = subprocess.run([str(args.oaxops.resolve()), *options], cwd=workspace, env=env,
                                   text=True, capture_output=True, timeout=60)
        (args.out / (label + '.json')).write_text(json.dumps({'argv': list(options), 'exit_code': completed.returncode,
                                                            'stdout': completed.stdout, 'stderr': completed.stderr}, indent=2))
        if bool(completed.returncode == 0) != succeeds:
            raise RuntimeError(label + ': ' + completed.stderr)
        return completed

    try:
        server = start_server(endpoint, 'server')
        deadline = time.monotonic() + 15
        while not endpoint.exists():
            if server.poll() is not None or time.monotonic() > deadline:
                raise RuntimeError('isolated app-server did not start')
            time.sleep(.1)
        ws = unix_connect(str(endpoint), uri='ws://localhost', open_timeout=5, close_timeout=2)
        counter = 0

        def request(method, params):
            nonlocal counter
            counter += 1
            ws.send(json.dumps({'id': counter, 'method': method, 'params': params}))
            deadline = time.monotonic() + 10
            while True:
                message = json.loads(ws.recv(timeout=max(.1, deadline - time.monotonic())))
                protocol.append(message)
                if message.get('id') == counter:
                    if 'error' in message:
                        raise RuntimeError(message['error'])
                    return message['result']

        def wait_turn(turn_id):
            deadline = time.monotonic() + 30
            while True:
                message = json.loads(ws.recv(timeout=max(.1, deadline - time.monotonic())))
                protocol.append(message)
                if message.get('method') == 'turn/completed' and message['params']['turn']['id'] == turn_id:
                    assert message['params']['turn']['status'] == 'completed'
                    return

        request('initialize', {'clientInfo': {'name': 'oaxops_isolated_e2e', 'version': '1'},
                               'capabilities': {'experimentalApi': True}})
        ws.send(json.dumps({'method': 'initialized', 'params': {}}))
        thread = request('thread/start', {'cwd': str(workspace), 'model': 'gpt-6-astra', 'approvalPolicy': 'never',
                                         'sandbox': 'danger-full-access', 'historyMode': 'legacy'})['thread']['id']
        (state / 'session.json').write_text(json.dumps({'thread_id': thread, 'workspace': str(workspace),
                                                       'app_server_socket': str(home / 'stale.sock')}))
        initial = request('turn/start', {'threadId': thread, 'input': [{'type': 'text', 'text': 'Remember the exact continuity marker OAX_RESIDENT_MEMORY.'}]})['turn']['id']
        wait_turn(initial)
        decoy = start_server(home / 'app-server-control/app-server-control.sock', 'decoy')
        front = pexpect.spawn(str(args.oaxops.resolve()), ['open'],
                              cwd=str(workspace), env=env, encoding='utf-8', codec_errors='replace', dimensions=(40, 140))

        def pump():
            while not stop_reader.is_set() and front.isalive():
                try:
                    text = front.read_nonblocking(65536, timeout=.5)
                    screen.append(text)
                    if '\x1b[6n' in text:
                        front.send('\x1b[1;1R')
                except pexpect.TIMEOUT:
                    pass
                except pexpect.EOF:
                    break

        reader = threading.Thread(target=pump, daemon=True); reader.start()

        def visible(text, after=0):
            deadline = time.monotonic() + 20
            while text not in ''.join(screen[after:]):
                if not front.isalive() or time.monotonic() > deadline:
                    raise RuntimeError('PTY did not display ' + text)
                time.sleep(.1)

        visible('OAX_RESIDENT_MEMORY')
        native_lock = home / 'thread-writer-locks' / (thread + '.lock')
        lock_inode = native_lock.stat().st_ino
        frontend_pid = front.pid
        status = json.loads(command('status', 'status').stdout)
        assert status['native_writer_busy'] and status['can_send'] and not status['event_busy'], status
        assert status['server_pid'] == server.pid and status['server_pid'] != decoy.pid, status
        (workspace / 'fact.txt').write_text('FACT=RESIDENT_INQUIRY_OK\n')
        prompt = root / 'prompt.txt'; prompt.write_text('Read fact.txt and reply RESIDENT_INQUIRY_OK.')
        start = len(screen)
        direct = json.loads(command('direct', 'event', '--key', 'direct', '--prompt', str(prompt)).stdout)
        assert direct['status'] == 'completed' and direct['thread_id'] == thread, direct
        visible('RESIDENT_INQUIRY_OK', start)
        prompt.write_text('Reply exactly QUEUE_FINISHED.')
        queued_screen_start = len(screen)
        busy = request('turn/start', {'threadId': thread, 'input': [{'type': 'text', 'text': 'Use a shell tool to sleep for 8 seconds. Then reply RUNNING_FINISHED.'}]})['turn']['id']
        busy_status = json.loads(command('busy-status', 'status').stdout)
        assert busy_status['thread_status'] == 'active' and not busy_status['can_send'], busy_status
        rejected = command('busy-send', 'send', '--key', 'busy-rejected', '--prompt', str(prompt), succeeds=False)
        assert 'Guardian 正忙' in rejected.stderr
        assert not (state / 'events/busy-rejected').exists()
        wait_turn(busy)
        key = 'isolated-' + uuid.uuid4().hex[:12]
        command('send', 'send', '--key', key, '--prompt', str(prompt))
        deadline = time.monotonic() + 45
        while not (state / 'events' / key / 'result.json').exists():
            if time.monotonic() > deadline:
                raise TimeoutError('queued event did not complete')
            time.sleep(.1)
        queued = json.loads((state / 'events' / key / 'result.json').read_text())
        assert queued['status'] == 'completed' and queued['thread_id'] == thread, queued
        assert queued['turn_id'] not in (busy, direct['turn_id'])
        visible('RUNNING_FINISHED', queued_screen_start)
        visible('QUEUE_FINISHED', queued_screen_start)
        history = request('thread/read', {'threadId': thread, 'includeTurns': True})['thread']['turns']
        old = next(t for t in history if t['id'] == busy)
        own = next(t for t in history if t['id'] == queued['turn_id'])
        assert own['startedAt'] >= old['completedAt'], (old, own)
        repeat = json.loads(command('repeat', 'event', '--key', key, '--prompt', str(prompt)).stdout)
        assert repeat['turn_id'] == queued['turn_id']
        prompt.write_text('Different content must not replay this event.')
        mismatch = command('sha-mismatch', 'event', '--key', key, '--prompt', str(prompt), succeeds=False)
        assert 'different content' in mismatch.stderr
        prompt.write_text('Reply exactly QUEUE_FINISHED.')
        after = request('thread/read', {'threadId': thread, 'includeTurns': True})['thread']['turns']
        assert len(after) == len(history)
        assert server.poll() is None and front.isalive() and front.pid == frontend_pid
        assert native_lock.stat().st_ino == lock_inode
        result.update(thread_id=thread, direct=direct, busy_turn_id=busy, queued=queued, busy_rejected=True,
                      no_duplicate_turn=True, same_writer_and_frontend=True, server_pid=server.pid, frontend_pid=front.pid,
                      boundary='real Codex 0.174.0 app-server, tools, PTY and systemd send; deterministic loopback model only')
        # Stop only this fixture's foreground and servers. The saved socket hint
        # is now stale; a different listener must be found from its actual loader.
        assert os.getsid(front.pid) == front.pid
        stop_reader.set()
        reader.join(3)
        assert not reader.is_alive(), 'PTY observer did not stop before closing its file descriptor'
        os.killpg(front.pid, signal.SIGTERM)
        front.close(force=True)
        reader = None
        ws.close(); ws = None
        server.terminate(); server.wait(timeout=5)
        replacement = start_server(home / 'custom-second.sock', 'replacement')
        ws = unix_connect(str(home / 'custom-second.sock'), uri='ws://localhost', open_timeout=5, close_timeout=2)
        request('initialize', {'clientInfo': {'name': 'oaxops_restart_probe', 'version': '1'}, 'capabilities': {'experimentalApi': True}})
        ws.send(json.dumps({'method': 'initialized', 'params': {}}))
        request('thread/resume', {'threadId': thread, 'excludeTurns': True})
        changed = json.loads(command('changed-listener', 'status').stdout)
        assert changed['server_pid'] == replacement.pid and changed['can_send'], changed
        result['rediscovered_after_restart'] = {'old_pid': server.pid, 'new_pid': replacement.pid, 'endpoint': changed['endpoint']}
        ws.close(); ws = None
        replacement.terminate(); replacement.wait(timeout=5)
        decoy.terminate(); decoy.wait(timeout=5)
        absent = json.loads(command('no-server', 'status').stdout)
        assert absent['can_bootstrap'] and not absent['can_send'], absent
        command('headless-send', 'send', '--key', 'headless', '--prompt', str(prompt))
        deadline = time.monotonic() + 45
        while not (state / 'events/headless/result.json').exists():
            if time.monotonic() > deadline:
                raise TimeoutError('headless event did not complete')
            time.sleep(.1)
        headless = json.loads((state / 'events/headless/result.json').read_text())
        assert headless['status'] == 'completed' and headless['thread_id'] == thread, headless
        result.update(status='passed', headless=headless)
    except Exception:
        result['error'] = traceback.format_exc()
        raise
    finally:
        stop_reader.set()
        if reader:
            reader.join(3)
        if front and front.isalive():
            assert os.getsid(front.pid) == front.pid
            os.killpg(front.pid, signal.SIGTERM)
            front.close(force=True)
        if ws:
            ws.close()
        # This unit name hashes only the newly created isolated state directory.
        unit = 'oaxops-runtime-' + hashlib.sha256(str(state).encode()).hexdigest()[:16] + '.service'
        subprocess.run(['systemctl', '--user', 'stop', unit], env=env, capture_output=True, timeout=10)
        for proc in servers:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill(); proc.wait()
        for log in server_logs:
            log.close()
        model.close()
        shutil.copytree(state, args.out / 'state', dirs_exist_ok=True)
        (args.out / 'pty.log').write_text(''.join(screen))
        (args.out / 'protocol.json').write_text(json.dumps(protocol, indent=2))
        (args.out / 'result.json').write_text(json.dumps(result, indent=2))
        private.cleanup()
    print(json.dumps(result, ensure_ascii=False))


if __name__ == '__main__':
    main()
