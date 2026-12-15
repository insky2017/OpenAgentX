"""Exercise the installed onboarding links through real isolated Workers and MCP."""
import json
import os
from pathlib import Path
import shlex
import shutil
import signal
import subprocess
import time
import uuid

import pexpect


def install(f):
    executable = f.home / '.local/bin'
    executable.mkdir(parents=True)
    binary = executable / 'openagentx'
    shutil.copy2(f.bin, binary)
    (executable / 'codex').symlink_to(f.args.codex)
    context = f.path / 'host-context.json'
    context.write_text(json.dumps(dict(root=str(f.path), home=str(f.home), binary=str(binary),
                                       profile=str(f.profile), tmux_name='oax-private-' + uuid.uuid4().hex)))
    adapter = Path(__file__).with_name('dynamic_agents_host_adapter.py')
    for tool in ('systemctl', 'systemd-run', 'tmux'):
        shutil.copyfile(adapter, executable / tool)
        (executable / tool).chmod(0o700)
    f.env.update(OAX_DYNAMIC_HOST_CONTEXT=str(context), PATH=f"{executable}:{f.env['PATH']}")
    installer = Path(__file__).resolve().parents[1] / 'oax-skill.py'
    for outcome in ('linked', 'already_linked'):
        report = json.loads(f.cli(installer, 'install', '--scope', 'user', '--all-hosts', binary='/usr/bin/python3'))
        assert report['ok'] and len(report['skills']) == 5 and all(x['result'] == outcome for x in report['skills'])


def cleanup(f):
    records = f.path / 'host-processes.jsonl'
    if not records.exists():
        return
    for line in records.read_text().splitlines():
        child = json.loads(line)
        stat = Path('/proc') / str(child['pid']) / 'stat'

        def alive():
            try:
                fields = stat.read_text().rsplit(')', 1)[1].split()
                return fields[19] == child['starttime'] and fields[0] != 'Z'
            except FileNotFoundError:
                return False

        if alive():
            os.killpg(child['pid'], signal.SIGTERM)
        until = time.monotonic() + 10
        while alive() and time.monotonic() < until:
            time.sleep(.2)
        assert not alive()


def resume_prepared(f, result, *, registered=False, before_approval=None, exit_code=0):
    """Exercise the exact independent TTY instructions, never pipe an approval."""
    agent = result['agent_id']
    argv = result['next_commands']['resume']['argv']
    assert Path(argv[0]) == f.home / '.local/bin/openagentx'
    assert argv[1:4] == ['agent', 'resume', agent] and '--no-open' in argv
    child = pexpect.spawn(argv[0], argv[1:], cwd=str(f.path), env=f.env,
                          encoding='utf-8', timeout=70, echo=False)
    try:
        child.expect(r'请输入 (handoff ' + agent + r' [a-f0-9]{12}) ：')
        answer = child.match.group(1)
        if before_approval:
            before_approval()
        child.sendline(answer)
        if not registered:
            child.expect('Owner password:')
            child.sendline(f.password)
        child.expect(pexpect.EOF)
    finally:
        child.close(force=True)
        f.report['cli'].append(dict(argv=argv, timeout=70, stdin='private owner PTY', exit=child.exitstatus))
    assert child.exitstatus == exit_code


async def validate(f, first, second, request, settled, ledger, check):
    base = f.work / 'orchestrator'
    project = base / 'research'
    project.mkdir()
    (project / 'AGENTS.md').write_text('Example research notes')
    (project / 'fact.txt').write_text('FACT=RESIDENT_INQUIRY_OK\n')
    (base / 'archive').mkdir()
    (base / 'archive/README.md').write_text('Example retired notes')
    (base / 'external').symlink_to(f.work / 'pay')
    fields = dict(agent_id='v-open', name='研究', role='Read the isolated research project only.',
                  summary='Verify research', capabilities=['research'], runtime='codex', history='new')

    def run(*argv, data=None, reject=False, **env):
        proc = subprocess.run(['oax-join', *argv], env={**f.env, **env}, cwd=project, timeout=65,
                              input=json.dumps(data).encode() if data else b'', capture_output=True)
        row = dict(argv=['oax-join', *argv], exit=proc.returncode, stdout_bytes=len(proc.stdout),
                   stderr_bytes=len(proc.stderr), timeout=65)
        f.report['cli'].append(row)
        assert proc.returncode == int(reject)
        return json.loads(proc.stderr if reject else proc.stdout)

    found = run('discover', 'example')
    assert not found['unique'] and {m['project'] for m in found['matches']} == {'archive', 'research'}
    for project_name in ('external', '../pay'):
        run('draft', '--project', project_name, data=fields, reject=True)
    run('draft', '--project', 'research', data=dict(fields, history='current'), reject=True)
    run('draft', '--here', data=dict(fields, runtime='agy', history='current'), reject=True)
    run('draft', '--here', data=dict(fields, capabilities=['x', 'x']), reject=True)
    run('draft', '--here', data=dict(fields, workspace='/'), reject=True)
    assert run('draft', '--here', data=dict(fields, runtime='agy'))['runtime'] == 'agy'
    # The model fixture supplies the local command. The MCP caller knows
    # neither the host path nor the private profile.
    tool = shlex.join(['env', 'HOME=' + str(f.home), 'PATH=' + f.env['PATH'],
                       'OPENAGENTX_HOME=' + str(f.profile), 'OPENAGENTX_SOCKET_PATH=' + str(f.socket), 'oax-join'])
    f.model.onboarding_command = (tool + " discover research | grep -q 'research' && printf '%s' " +
                                  shlex.quote(json.dumps(fields)) + ' | ' + tool + ' draft --project research')
    receipt = await first('dispatch', **request('MCP_ONBOARD_RESEARCH', target='orchestrator', intent='mutation'))
    change = await settled(second, receipt['task_id'], 'uncertain')
    assert change['run_status'] == 'succeeded' and not change['completion_basis']
    drafts = f.profile / 'workers/onboarding'
    remote, = [p for p in drafts.glob('*.json') if json.loads(p.read_text())['project'] == 'research']
    draft = run('draft', '--project', 'research', data=fields)
    assert remote.stem == draft['code']
    check('mcp_to_orchestrator_private_draft_verified', **ledger(f, change, 'RESIDENT_INQUIRY_OK'))
    assert draft['state'] == 'pending_confirmation' and not draft['ready']
    assert str(project) not in json.dumps(draft) and draft == run('draft', '--project', 'research', data=fields)
    code = draft['code']
    assert run('show', code)['workspace'] == str(project)
    run('confirm', code, OPENAGENTX_AGENT_ID='orchestrator', reject=True)
    run('confirm', code, OPENAGENTX_TASK_CONTEXT='worker', reject=True)
    binding, = f.rows("SELECT provider_session_id FROM session_bindings WHERE agent_id=? AND state='active'",
                      'orchestrator')
    run('confirm', code, CODEX_THREAD_ID=binding['provider_session_id'], reject=True)
    project.rename(base / 'moved')
    project.mkdir()
    run('confirm', code, reject=True)
    project.rmdir()
    (base / 'moved').rename(project)
    check('installed_discovery_ambiguity_scope_and_confirmation_guards')

    # An independent CLI really writes the history and exits before transfer.
    events = f.cli('exec', '--json', '--skip-git-repo-check', '-C', project,
                   'Remember the exact continuity marker OAX_RESIDENT_MEMORY.',
                   binary=f.args.codex)
    messages = [json.loads(line) for line in events.splitlines()]
    uid, = [item['thread_id'] for item in messages if item['type'] == 'thread.started']
    assert any(item['type'] == 'turn.completed' for item in messages)
    carry = dict(fields, agent_id='v-dynamic-' + uuid.uuid4().hex[:8], history='current')
    run('draft', '--here', data=carry, reject=True)
    run('draft', '--here', data=carry, CODEX_THREAD_ID=uid, CODEX_SESSION_ID=str(uuid.uuid4()), reject=True)
    handoff = run('draft', '--here', data=carry, CODEX_THREAD_ID=uid)
    run('confirm', handoff['code'], CODEX_THREAD_ID=str(uuid.uuid4()), reject=True)
    result = run('confirm', handoff['code'], CODEX_THREAD_ID=uid)
    assert result['state'] == 'local_prepared' and not result['ready'] and result['thread']['thread_id'] == uid
    assert '--credentials' not in result['next_commands']['resume']['argv']
    identity = json.loads((Path(result['intake_dir']) / 'identity.yaml').read_text())
    assert identity['profile']['capabilities'] == fields['capabilities']
    assert identity['profile']['summary'] == fields['summary']
    check('local_existing_codex_prepared_no_writer_takeover')

    before = await first('list_maintainers')
    assert {a['agent_id'] for a in before['maintainers']} == {'orchestrator', 'offline', 'pay'}
    ready = run('confirm', code)
    assert ready['ready'] and not ready['replayed']
    assert run('confirm', code)['replayed']
    run('draft', '--here', data=fields, reject=True)
    after = await first('list_maintainers')
    row, = [a for a in after['maintainers'] if a['agent_id'] == 'v-open']
    assert row['ready'] and row['summary'] == fields['summary'] and row['capabilities'] == fields['capabilities']
    assert row == await second('get_maintainer', agent_id='v-open')
    assert str(project) not in json.dumps(row)
    check('hot_add_visible_in_open_mcp_clients_without_restart')
    receipt = await first('dispatch', **request(target='v-open'))
    task = await settled(second, receipt['task_id'])
    check('new_worker_real_mcp_query', **ledger(f, task, 'RESIDENT_INQUIRY_OK'))
    assert (await second('get_maintainer', agent_id='v-open'))['can_start_now']
    assert len((f.path / 'host-processes.jsonl').read_text().splitlines()) == 1
    assert {p.name for p in project.iterdir()} == {'fact.txt', 'AGENTS.md'}

    # Exercise the actual returned command and the isolated owner's prompt.
    pending = json.loads(f.cli('agent', 'list', '--include-pending', '--json'))['agents']
    staged, = [a for a in pending if a['agent_id'] == carry['agent_id']]
    assert staged['state'] == 'local_prepared' and not staged['registered'] and not staged['ready']
    handoff_check = result['next_commands']['handoff']['argv']
    evidence = json.loads(f.cli(*handoff_check[1:], binary=handoff_check[0]))
    assert evidence['handoff']['can_handoff'] and evidence['handoff']['writer'] == 'released'
    resume_prepared(f, result)
    original = await first('get_maintainer', agent_id=carry['agent_id'])
    assert original['ready'] and original['summary'] == carry['summary']
    msg = 'Read fact.txt and verify the continuity marker in our previous conversation.'
    receipt = await first('dispatch', **request(msg, target=carry['agent_id']))
    task = await settled(second, receipt['task_id'])
    record = ledger(f, task, 'RESIDENT_INQUIRY_OK OAX_RESIDENT_MEMORY')
    binding, = f.rows("SELECT provider_session_id FROM session_bindings WHERE agent_id=? AND state='active'",
                      carry['agent_id'])
    assert binding['provider_session_id'] == uid
    check('existing_codex_history_and_exact_thread_preserved', **record)
