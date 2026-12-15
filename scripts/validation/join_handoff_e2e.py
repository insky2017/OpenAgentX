#!/usr/bin/env python3
"""Private real Codex handoff. Uses mcp_fixture's loopback model, no host units."""
import argparse
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import uuid

import websocket

from mcp_fixture import Fixture
from mcp_onboarding import cleanup, install, resume_prepared


class Front:
    def __init__(self, home):
        peer = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        peer.settimeout(10)
        peer.connect(str((home / 'app-server-control/app-server-control.sock').resolve()))
        self.socket = websocket.create_connection('ws://localhost', socket=peer, timeout=10)
        self.counter = 0
        self.call('initialize', dict(clientInfo=dict(name='oax_test_front', version='1'),
                                     capabilities=dict(experimentalApi=True)))
        self.socket.send(json.dumps(dict(method='initialized', params={})))

    def call(self, method, params):
        self.counter += 1
        self.socket.send(json.dumps(dict(id=self.counter, method=method, params=params)))
        while True:
            reply = json.loads(self.socket.recv())
            if reply.get('id') == self.counter:
                assert 'error' not in reply, method
                return reply['result']


def exercise(f, report):
    def run(argv, data=None, reject=False, **env):
        p = subprocess.run(argv, cwd=f.work, env={**f.env, **env}, capture_output=True,
                           input=json.dumps(data).encode() if data else b'', timeout=40)
        report['cli'].append(dict(argv=argv, exit=p.returncode, stdin='data' if data else 'empty',
                                  stdout_size=len(p.stdout), stderr_size=len(p.stderr), timeout=40))
        assert p.returncode == int(reject), argv[:3]
        return json.loads(p.stdout) if p.stdout else {}

    def check(name, ok):
        report['checks'][name] = bool(ok)
        assert ok, name

    agent = 'v-dynamic-' + uuid.uuid4().hex[:8]
    if f.args.shared:
        f.env.update(OPENAGENTX_CODEX_SHARED_DAEMON='1')
        argv = [str(f.args.codex), 'app-server', '--listen', 'unix://', '--managed-daemon']
        daemon = subprocess.Popen(argv, cwd=f.work, env=f.env, stdin=subprocess.DEVNULL,
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
        f.children.append(daemon)
        report['processes'].append(dict(argv=argv, pid=daemon.pid, streams='discarded'))
        home = Path(f.env['CODEX_HOME'])
        f.wait(daemon, lambda: (home / 'app-server-control/app-server-control.sock').exists())
        front = Front(home)
        threads = []
        for name in ['front', 'side']:
            started = front.call('thread/start', dict(cwd=str(f.work), model='gpt-6-astra', sandbox='read-only'))
            tid = started['thread']['id']
            front.call('thread/name/set', dict(threadId=tid, name=name))
            threads.append(tid)
        tid = threads[0]
        lock = home / 'thread-writer-locks' / (tid + '.lock')
        initial_inode = lock.stat().st_ino
        report['runtime']['front_sandbox'] = 'read-only'
    else:
        events = f.cli('exec', '--json', '--skip-git-repo-check', '-C', f.work,
                       'Remember the exact continuity marker OAX_RESIDENT_MEMORY.', binary=f.args.codex)
        messages = [json.loads(line) for line in events.splitlines()]
        tid, = [item['thread_id'] for item in messages if item.get('type') == 'thread.started']
        check('original-turn-completed', any(x['type'] == 'turn.completed' for x in messages))

    fields = dict(agent_id=agent, name='隔离交接', role='Check isolated preparation.', summary='Check isolated handoff',
                  capabilities=['research'], runtime='codex', history='current')
    status = ['openagentx', 'agent', 'status', agent, '--json']
    code = run(['oax-join', 'draft', '--here'], fields, CODEX_THREAD_ID=tid)['code']
    check('pending-confirmation', run(status)['state'] == 'pending_confirmation')
    result = run(['oax-join', 'confirm', code])
    check('local-prepared', result['state'] == 'local_prepared')
    visible = run(['openagentx', 'agent', 'list', '--json'])['agents']
    check('no-live-agent', not any(x['agent_id'] == agent for x in visible))
    current = run(status)
    report['preflight'] = current
    check('current-can-handoff', not current['registered'] and not current['ready'] and current['handoff']['can_handoff'])
    pending = run(['openagentx', 'agent', 'list', '--include-pending', '--json'])['agents']
    check('one-private-pending', sum(x['agent_id'] == agent and not x['registered'] for x in pending) == 1)
    resume = result['next_commands']['resume']['argv']
    inspect = result['next_commands']['handoff']['argv']
    run(resume, reject=True)
    check('no-register-on-pipe', not f.rows('SELECT agent_id FROM agents WHERE agent_id=?', agent))
    if f.args.shared:
        blocked = run(inspect, reject=True, OPENAGENTX_CODEX_SHARED_DAEMON='0')
        check('idle-held-blocked-for-dedicated', not blocked['handoff']['can_handoff']
              and blocked['handoff']['writer'] == 'same_daemon')

        def busy():
            front.call('turn/start', dict(threadId=tid, input=[dict(type='text', text='MCP_HOLD')]))
            assert f.model.waiting.wait(20)
            blocked = run(inspect, reject=True)
            check('active-blocked', blocked['handoff']['thread_status'] == 'active')
        try:
            resume_prepared(f, result, before_approval=busy, exit_code=1)
            check('busy-after-confirmation-blocked', not f.rows('SELECT agent_id FROM agents WHERE agent_id=?', agent))
        finally:
            f.model.release.set()
        f.wait(daemon, lambda: front.call('thread/read', dict(threadId=tid, includeTurns=False))
               ['thread']['status']['type'] == 'idle')

    def concurrent():
        run(resume, reject=True)
        check('rejected-concurrent-resume', True)

    before = len(f.model.records)
    f.env['OAX_DYNAMIC_FAIL_START'] = agent
    resume_prepared(f, result, before_approval=concurrent, exit_code=1)
    del f.env['OAX_DYNAMIC_FAIL_START']
    partial = run(status)
    check('registration-survives-start-failure', partial['registered'] and not partial['ready']
          and not partial['can_start_now'] and partial['state'] == 'registered')
    resume_prepared(f, result, registered=True)
    active = run(status)
    check('active-status', active['registered'] and active['ready'] and active['can_start_now'])
    state = json.loads((f.profile / f'workers/codex/{agent}/state.json').read_text())
    check('same-thread', state['joined_thread_id'] == tid and state['thread_id'] == tid)
    check('single-registration', len(f.rows("SELECT 1 FROM event_journal WHERE aggregate_id=? AND event_type='agent.created'", agent)) == 1)
    if f.args.shared:
        check('same-daemon-locked', state['pid'] == daemon.pid and lock.stat().st_ino == initial_inode)
        check('both-threads-intact', all(front.call('thread/read', dict(threadId=t, includeTurns=False))
              ['thread']['status']['type'] == 'idle' for t in threads))
        front.socket.close()
    check('no-task-no-implicit-turn', not f.rows('SELECT 1 FROM tasks WHERE target_agent_id=?', agent)
          and before == len(f.model.records))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for key in ('binary', 'web', 'codex', 'node', 'evidence'):
        parser.add_argument('--' + key, type=Path, required=True)
    parser.add_argument('--shared', action='store_true')
    args = parser.parse_args()
    os.umask(0o077)
    report = {'checks': {}, 'status': 'unconfirmed'}
    with args.evidence.open('x') as out:
        try:
            with tempfile.TemporaryDirectory(prefix='oax-isolated-join-') as td:
                with Fixture(args, Path(td), report) as f:
                    f.env.update(CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED='1')
                    for argv in (('--version',), ('--help',), ('app-server', '--help')):
                        f.cli(*argv, binary=args.codex)
                    f.cli('init', prompt=True)
                    f.serve()
                    install(f)
                    try:
                        exercise(f, report)
                    finally:
                        cleanup(f)
            report['status'] = 'passed'
        finally:
            json.dump(report, out, ensure_ascii=False, indent=2)
            print(report['status'], report['checks'])


if __name__ == '__main__':
    main()
