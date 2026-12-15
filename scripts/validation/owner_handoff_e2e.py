#!/usr/bin/env python3
"""One private owner recovery and Web handoff, real TLS/PTY/Codex, no host units."""
import argparse
from contextlib import contextmanager
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile
import traceback
import uuid

import httpx
import pexpect
from join_handoff_e2e import Front
from mcp_fixture import Fixture
from mcp_onboarding import cleanup, install

LOGIN = '/api/auth/v1/login'
SESSION = '/api/auth/v1/session'
BASE = '/api/control/v1/handoffs'


@contextmanager
def logged_in(f, user, password):
    with httpx.Client(base_url=f.tls.base, trust_env=False, timeout=30, verify=f.tls.client) as client:
        res = client.post(LOGIN, json=dict(username=user, password=password))
        assert res.status_code == 200
        client.headers['X-CSRF-Token'] = res.json()['csrf_token']
        yield client


def recover(f, report):
    cmd = [str(f.bin), 'user', 'reset-password']
    old, new = f.password, secrets.token_urlsafe(32)

    def reset(phrase, passwords, expected):
        c = pexpect.spawn(cmd[0], cmd[1:], cwd=str(f.path), env=f.env, encoding='utf-8', timeout=15)
        try:
            c.expect_exact('请输入 reset owner ：')
            c.sendline(phrase)
            for prompt, value in zip(('新密码（至少 12 个字符）：', '再次输入新密码：'), passwords):
                c.expect_exact(prompt)
                assert c.waitnoecho(timeout=2) and old not in c.before and new not in c.before
                c.sendline(value)
            c.expect(pexpect.EOF)
            assert old not in c.before and new not in c.before
        finally:
            c.close(force=True)
        assert c.exitstatus == expected

    with logged_in(f, 'owner', old) as owner, logged_in(f, 'reader', old) as reader:
        assert subprocess.run(cmd, env=f.env, input=b'reset owner\n', capture_output=True, timeout=5).returncode == 1
        managed = pexpect.spawn(cmd[0], cmd[1:], cwd=str(f.path), env=dict(f.env, CODEX_THREAD_ID='fixture'), timeout=5)
        try:
            managed.expect(pexpect.EOF)
        finally:
            managed.close(force=True)
        assert managed.exitstatus == 1
        reset('cancel', [], 1)
        for pair in ((old, old), (old, new), ('short', 'short')):
            reset('reset owner', pair, 1)
        assert owner.get(SESSION).status_code == 200
        report['checks'].append('reject-pipe-managed-pty-cancel-weak-reused-mismatch')
        reset('reset owner', (new, new), 0)
        assert owner.get(SESSION).status_code == 401 and reader.get(SESSION).status_code == 200
        assert f.web.post(LOGIN, json=dict(username='owner', password=old)).status_code == 401
        assert len(f.rows("SELECT sequence FROM event_journal WHERE event_type='web_user.password_reset'")) == 1
        report['checks'].append('hidden-local-reset-old-password-and-cookie-401-reader-200')
    return new


def verify(f, report):
    checks = report['checks']
    agent = 'v-dynamic-' + uuid.uuid4().hex[:8]
    home = Path(f.env['CODEX_HOME'])
    cmd = [str(f.args.codex), 'app-server', '--listen', 'unix://', '--managed-daemon']
    daemon = subprocess.Popen(cmd, cwd=f.work, env=f.env, stdin=subprocess.DEVNULL,
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
    f.children.append(daemon)
    report['processes'].append(dict(argv=cmd, pid=daemon.pid, streams='discarded'))
    f.wait(daemon, lambda: (home/'app-server-control/app-server-control.sock').exists())
    front = Front(home)

    def original(name):
        t = front.call('thread/start', dict(cwd=str(f.work), model='gpt-6-astra', sandbox='read-only'))['thread']['id']
        front.call('thread/name/set', dict(threadId=t, name=name))
        return t

    def idle(t):
        return front.call('thread/read', dict(threadId=t, includeTurns=False))['thread']['status']['type'] == 'idle'

    tid, side = original('front'), original('side')
    lock = home/'thread-writer-locks'/(tid + '.lock')
    inode = lock.stat().st_ino
    f.cli('init', prompt=True)
    for name, role in [('reader', 'viewer'), ('caller', 'caller')]:
        f.cli('user', 'create', '--username', name, '--role', role, prompt=True)
    f.serve()
    owner_password = recover(f, report)
    fields = dict(agent_id=agent, name='文档检索负责人', summary='核对技术文档，回答接口与版本问题。',
                  role='PRIVATE_ROLE_FIXTURE', capabilities=['research'], runtime='codex', history='current')
    env = dict(f.env, CODEX_THREAD_ID=tid)
    proc = subprocess.run(['oax-join', 'draft', '--here'], input=json.dumps(fields).encode(),
                          env=env, cwd=f.work, capture_output=True, timeout=35, check=True)
    code = json.loads(proc.stdout)['code']
    preview, confirm = f'{BASE}/{agent}', f'{BASE}/{agent}/confirm'
    assert f.web.get(BASE).status_code == 401
    assert f.control.get(BASE).status_code in (403, 404)
    with logged_in(f, 'owner', owner_password) as owner, logged_in(f, 'owner', owner_password) as other:
        assert owner.get(BASE).json()['handoffs'] == []
        result = subprocess.run(['oax-join', 'confirm', code], env=f.env, cwd=f.work, capture_output=True,
                                stdin=subprocess.DEVNULL, timeout=60, check=True)
        assert json.loads(result.stdout)['state'] == 'local_prepared'
        response = owner.get(BASE)
        assert response.headers['cache-control'] == 'no-store'
        entry, = response.json()['handoffs']
        assert entry['agent_id'] == agent and entry['draft'] == code and not entry['registered']
        assert all(value not in response.text for value in (str(f.work), tid, fields['role'], 'CODEX_HOME'))
        checks.append('only-confirmed-private-draft-visible-to-owner')
        for name in ('reader', 'caller'):
            with logged_in(f, name, f.password) as limited:
                assert limited.get(BASE).status_code == limited.get(preview).status_code == 403
                assert limited.post(confirm, json={'revision': 'test'}).status_code == 403
        assert owner.get(BASE, headers={'Authorization': 'Bearer unsupported'}).status_code == 403
        assert owner.get(preview, headers={'X-CSRF-Token': ''}).status_code == 403
        assert owner.post(confirm, json={'revision': 'unknown', 'workspace': str(f.work)}).status_code == 400
        checks.append('anonymous-uds-mixed-identity-limited-roles-csrf-and-arbitrary-path-denied')
        # A retired Worker has a private closed snapshot without agent_id.
        # Its unrelated thread must neither block the handoff nor be rewritten.
        peer = f.profile/'workers'/'codex'/'retired-payment'/'state.json'
        peer.parent.mkdir(mode=0o700, parents=True)
        unrelated = json.dumps(dict(state='closed', thread_id=side)).encode()
        peer.write_bytes(unrelated)
        cli = json.loads(f.cli('agent', 'handoff', agent, '--check', '--json'))
        assert cli['handoff']['can_handoff'] and not cli['registered']
        assert owner.get(preview).json()['can_handoff'] and peer.read_bytes() == unrelated
        checks.append('unrelated-closed-snapshot-cli-and-web')
        # Recheck ownership during confirmation, even after a successful preview.
        conflict = json.dumps(dict(state='closed', thread_id=tid)).encode()
        stale = dict(revision=owner.get(preview).json()['revision'])
        peer.write_bytes(conflict)
        assert owner.post(confirm, json=stale).status_code == 409
        blocked = owner.get(preview).json()
        assert not blocked['can_handoff'] and 'revision' not in blocked
        assert '原会话已关联其他负责人' in blocked['reason']
        assert all(x not in json.dumps(blocked) for x in (tid, str(f.path), peer.parent.name))
        peer.write_bytes(b'{')
        invalid = owner.get(preview).json()
        assert not invalid['can_handoff'] and '无法核实本机后台的会话记录' in invalid['reason']
        peer.write_bytes(unrelated)
        checks.append('changed-thread-owner-at-confirmation-and-invalid-record-denied')
        # Keep the confirmed draft intact. Change just one private input per check.
        worker = f.profile/'workers'/(agent + '.yaml')
        role_file = f.profile/'workers'/'identities'/(agent + '.role.md')
        for path, changed, reason in [
            (worker, worker.read_bytes().replace(str(f.work).encode(), str(f.path).encode()), '工作区与原草案或原会话不一致'),
            (role_file, role_file.read_bytes() + b'\n', '交接资料与原草案不一致'),
        ]:
            original_bytes = path.read_bytes()
            assert changed != original_bytes
            try:
                path.write_bytes(changed)
                blocked = owner.get(preview).json()
                assert not blocked['can_handoff'] and 'revision' not in blocked and reason in blocked['reason']
                assert str(f.path) not in blocked['reason']
            finally:
                path.write_bytes(original_bytes)
        checks.append('workspace-and-intake-diagnostics-are-distinct')
        view = owner.get(preview).json()
        assert view['can_handoff'] and view['writer'] == 'same_daemon' and view['thread_status'] == 'idle'
        action = dict(revision=view['revision'])
        assert other.post(confirm, json=action).status_code == 409
        assert owner.post(confirm, json=action, headers={'X-CSRF-Token': ''}).status_code == 403
        assert owner.post(confirm, json=dict(action, password='incorrect')).status_code == 403
        try:
            front.call('turn/start', dict(threadId=tid, input=[dict(type='text', text='MCP_HOLD')]))
            assert f.model.waiting.wait(20)
            assert owner.post(confirm, json=action).status_code == 409
            blocked = owner.get(preview).json()
            assert blocked['thread_status'] == 'active' and not blocked['can_handoff'] and 'revision' not in blocked
        finally:
            f.model.release.set()
        f.wait(daemon, lambda: idle(tid))
        assert owner.post(confirm, json=action).status_code == 409
        action = dict(revision=owner.get(preview).json()['revision'])
        updated = owner.get(preview).json()
        assert updated['revision'] != action['revision']
        assert owner.post(confirm, json=action).status_code == 409
        action = dict(revision=updated['revision'])
        env_path = f.profile/'workers'/(agent + '.env')
        saved = env_path.read_bytes()
        try:
            env_path.write_bytes(saved + b'\n')
            assert owner.post(confirm, json=action).status_code == 409
        finally:
            env_path.write_bytes(saved)
        assert not f.rows('SELECT agent_id FROM agents WHERE agent_id=?', agent)
        checks.append('other-session-busy-after-preview-replay-and-config-change-no-registration')
        (f.path/(agent + '.fail-start-once')).touch()
        before = len(f.model.records)
        script = Path(__file__).with_name('owner_handoff_browser.mjs')
        peer.write_bytes(conflict)
        config = dict(url=f.tls.base, userPassword=f.password, ownerPassword=owner_password, id=agent,
                      peerFile=str(peer), unrelated=unrelated.decode(),
                      name=fields['name'], summary=fields['summary'], output=str(f.args.evidence), age=f.args.age)
        browser = subprocess.run([f.args.node, script], input=json.dumps(config).encode(), capture_output=True,
                                 cwd=f.path, timeout=490 if f.args.age else 175,
                                 env={**f.env, **{k: os.environ[k] for k in
                                      ('PLAYWRIGHT_MODULE_ROOT', 'PLAYWRIGHT_CHROMIUM_EXECUTABLE')}})
        assert browser.returncode == 0, 'see browser.json'
        assert peer.read_bytes() == unrelated
        assert owner.get(BASE).json()['handoffs'] == []
        assert owner.get(preview).status_code == 404
        assert owner.get(SESSION).status_code == 200 and f.daemon.poll() is None
        state = json.loads((f.profile/'workers/codex'/agent/'state.json').read_text())
        assert state['pid'] == daemon.pid and state['joined_thread_id'] == tid == state['thread_id']
        assert lock.stat().st_ino == inode and idle(tid) and idle(side)
        status = json.loads(f.cli('agent', 'status', agent, '--json'))
        assert status['ready'] and status['can_start_now'] and status['registered']
        assert len(f.rows("""SELECT 1 FROM event_journal WHERE aggregate_id=? AND event_type='agent.created'
                 AND json_extract(payload_json,'$.handoff_via')='command_center'""", agent)) == 1
        assert len((f.path/'host-processes.jsonl').read_text().splitlines()) == 1
        assert not f.rows('SELECT 1 FROM tasks') and before == len(f.model.records)
        checks += ['same-daemon-and-writer-inode-both-threads-intact', 'one-registration-one-worker-no-task',
                   'no-implicit-model-turn', 'registered-ready-can-start-now']
        front.socket.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for key in ('binary', 'web', 'codex', 'node', 'evidence'):
        parser.add_argument('--' + key, type=Path, required=True)
    parser.add_argument('--age', action='store_true', help='also wait for a real five-minute login to age')
    args = parser.parse_args()
    os.umask(0o077)
    args.evidence.mkdir()
    report = {'checks': [], 'status': 'unconfirmed'}
    try:
        with tempfile.TemporaryDirectory(prefix='oax-own-', dir='/tmp') as root:
            with Fixture(args, Path(root), report) as f:
                f.env.update(OPENAGENTX_CODEX_SHARED_DAEMON='1', CODEX_INTERNAL_APP_SERVER_REMOTE_CONTROL_DISABLED='1',
                             TERM='tmux-256color')
                install(f)
                try:
                    verify(f, report)
                finally:
                    cleanup(f)
        report['status'] = 'passed'
    except Exception as error:
        # pexpect exceptions can carry terminal content. Only emit locations.
        report['failure'] = [type(error).__name__, [(Path(t.filename).name, t.lineno)
                                                     for t in traceback.extract_tb(error.__traceback__)]]
        raise SystemExit(1) from None
    finally:
        (args.evidence/'result.json').write_text(json.dumps(report, ensure_ascii=False, indent=2))
        print(report['status'], report['checks'], report.get('failure', ''))


if __name__ == '__main__':
    main()
