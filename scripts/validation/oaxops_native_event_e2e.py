#!/usr/bin/env python3
"""Real isolated Codex + PTY + oaxops; only the Responses model is deterministic."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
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
    env.update(CODEX_HOME=str(home), XDG_STATE_HOME=str(root / 'state'), OPENAI_BASE_URL=model.base_url,
               PYTHONDONTWRITEBYTECODE='1', TERM='xterm-256color')
    endpoint = home / 'app-server-control/app-server-control.sock'
    endpoint.parent.mkdir()
    server_log = (args.out / 'server.log').open('w')
    codex = '/home/sky/.local/bin/codex'
    server = subprocess.Popen([codex, 'app-server', '--listen', 'unix://' + str(endpoint)], cwd=workspace,
                              env=env, stdout=server_log, stderr=server_log)
    ws, front, reader = None, None, None
    protocol, screen, result = [], [], {'status': 'failed', 'source_sha256': hashlib.sha256(args.oaxops.read_bytes()).hexdigest()}

    def command(label, *options):
        completed = subprocess.run([str(args.oaxops.resolve()), *options], cwd=workspace, env=env,
                                   text=True, capture_output=True, timeout=60)
        (args.out / (label + '.json')).write_text(json.dumps({'argv': list(options), 'exit_code': completed.returncode,
                                                            'stdout': completed.stdout, 'stderr': completed.stderr}, indent=2))
        if completed.returncode:
            raise RuntimeError(label + ': ' + completed.stderr)
        return completed

    try:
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
        (state / 'session.json').write_text(json.dumps({'thread_id': thread, 'workspace': str(workspace)}))
        initial = request('turn/start', {'threadId': thread, 'input': [{'type': 'text', 'text': 'Remember the exact continuity marker OAX_RESIDENT_MEMORY.'}]})['turn']['id']
        wait_turn(initial)
        front = pexpect.spawn(codex, ['resume', '--remote', 'unix://' + str(endpoint), '--no-alt-screen', thread],
                              cwd=str(workspace), env=env, encoding='utf-8', codec_errors='replace', dimensions=(40, 140))

        def pump():
            while front.isalive():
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
        (workspace / 'fact.txt').write_text('FACT=RESIDENT_INQUIRY_OK\n')
        prompt = root / 'prompt.txt'; prompt.write_text('Read fact.txt and reply RESIDENT_INQUIRY_OK.')
        start = len(screen)
        direct = json.loads(command('direct', 'event', '--key', 'direct', '--prompt', str(prompt)).stdout)
        assert direct['status'] == 'completed' and direct['thread_id'] == thread, direct
        visible('RESIDENT_INQUIRY_OK', start)
        prompt.write_text('Reply exactly QUEUE_FINISHED.')
        queued_screen_start = len(screen)
        busy = request('turn/start', {'threadId': thread, 'input': [{'type': 'text', 'text': 'Use a shell tool to sleep for 8 seconds. Then reply RUNNING_FINISHED.'}]})['turn']['id']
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
        after = request('thread/read', {'threadId': thread, 'includeTurns': True})['thread']['turns']
        assert len(after) == len(history)
        assert server.poll() is None and front.isalive() and front.pid == frontend_pid
        assert native_lock.stat().st_ino == lock_inode
        result.update(status='passed', thread_id=thread, direct=direct, busy_turn_id=busy, queued=queued,
                      no_duplicate_turn=True, same_writer_and_frontend=True, server_pid=server.pid, frontend_pid=front.pid,
                      boundary='real Codex 0.174.0 app-server, tools, PTY and systemd send; deterministic loopback model only')
    except Exception:
        result['error'] = traceback.format_exc()
        raise
    finally:
        if front and front.isalive():
            front.terminate(force=True)
        if reader:
            reader.join(3)
        if ws:
            ws.close()
        server.terminate()
        try:
            server.wait(timeout=5)
        except subprocess.TimeoutExpired:
            server.kill(); server.wait()
        server_log.close(); model.close()
        shutil.copytree(state, args.out / 'state', dirs_exist_ok=True)
        (args.out / 'pty.log').write_text(''.join(screen))
        (args.out / 'protocol.json').write_text(json.dumps(protocol, indent=2))
        (args.out / 'result.json').write_text(json.dumps(result, indent=2))
        private.cleanup()
    print(json.dumps(result, ensure_ascii=False))


if __name__ == '__main__':
    main()
