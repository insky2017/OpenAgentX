#!/usr/bin/env python3
"""Real isolated CLI/Worker/Codex/tmux/PTY acceptance. Only model is a fixture.
Never accesses installed OAX services or the default tmux server.
"""
import argparse
import fcntl
import hashlib
import http.client
import json
import os
from pathlib import Path
import shlex
import signal
import socket
import subprocess
import sys
import threading
import time
import uuid
import pexpect

sys.dont_write_bytecode = True
from codex_local_setup import Setup
from resident_model_fixture import ModelFixture


def main(args):
    os.umask(0o077)
    setup = Setup(args)
    server = 'oax-u3-' + uuid.uuid4().hex[:12]
    report = {'passed': False, 'production_touched': False, 'tmux_server': server,
              'binary_sha256': hashlib.sha256(args.binary.read_bytes()).hexdigest(),
              'boundary': 'real CLI/daemon/Worker/official Codex/isolated tmux/PTY; deterministic loopback model only', 'checks': {}, 'versions': {name: subprocess.check_output(command, text=True).strip() for name, command in [('tmux',['/usr/bin/tmux','-V']),('codex',['codex','--version'])]}}
    processes, clients = [], []
    model = ModelFixture(setup.out / 'model.json')
    def save(name, value):
        (setup.out / name).write_text(json.dumps(value, ensure_ascii=False, indent=2) + '\n')
    def require(value, message):
        if not value:
            raise AssertionError(message)
    def wait(fn, seconds=60):
        end = time.monotonic() + seconds
        while time.monotonic() < end:
            value = fn()
            if value:
                return value
            time.sleep(.2)
        raise TimeoutError('checkpoint: ' + str(fn))
    def tmux(*argv, check=True):
        p = subprocess.run(['/usr/bin/tmux', '-f', '/dev/null', '-L', server, *argv], env=setup.env, text=True, capture_output=True, timeout=15)
        if check:
            require(p.returncode == 0, 'tmux: ' + p.stderr)
        return p.stdout.strip()
    def api(path, body=None):
        c = http.client.HTTPConnection('unix', timeout=15)
        c.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        c.sock.connect(str(setup.socket))
        headers = {'Content-Type': 'application/json'}
        if body is not None:
            body.setdefault('meta', {})['idempotency_key'] = 'u3-' + uuid.uuid4().hex
            headers['Idempotency-Key'] = body['meta']['idempotency_key']
        try:
            c.request('GET' if body is None else 'POST', path, None if body is None else json.dumps(body), headers)
            r = c.getresponse(); data = r.read()
            require(r.status == 200, f'{path}: {r.status}: {data[:200]}')
            return json.loads(data)
        finally:
            c.close()
    def cli(label, argv):
        p = subprocess.run([str(args.binary), *argv], env=setup.env, text=True, capture_output=True, timeout=30)
        save(label+'.json', {'argv': argv, 'exit': p.returncode, 'stdout': p.stdout, 'stderr': p.stderr})
        return p
    def pty(label, executable, argv):
        child = pexpect.spawn(executable, argv, env=setup.env, cwd=str(setup.root), encoding='utf-8', codec_errors='replace', dimensions=(42,150), timeout=1)
        log = (setup.out / (label+'.pty.txt')).open('w')
        def pump():
            while child.isalive():
                try:
                    text = child.read_nonblocking(65536, timeout=.3)
                    log.write(text); log.flush()
                    if '\x1b[6n' in text:
                        child.send('\x1b[1;1R')
                except pexpect.TIMEOUT:
                    continue
                except pexpect.EOF:
                    break
            log.close()
        thread = threading.Thread(target=pump, daemon=True); thread.start()
        clients.append((child, thread))
        return child
    def layout():
        return tmux('list-panes', '-a', '-F', '#{window_id}\t#{window_name}\t#{pane_id}\t#{pane_pid}')
    def native(agent):
        raw = tmux('capture-pane', '-p', '-t', 'OAX:'+agent+'.0', check=False)
        return 'OpenAI Codex' in raw or ('codex' in raw.lower() and 'gpt-6-astra' in raw)
    try:
        for key in list(setup.env):
            if key.startswith(('TMUX', 'OPENAI_', 'CODEX_')):
                setup.env.pop(key)
        home = setup.root / 'codex-home'; home.mkdir()
        (home/'config.toml').write_text('model = "gpt-6-astra"\nmodel_reasoning_effort = "high"\napproval_policy = "never"\nsandbox_mode = "danger-full-access"\nmodel_provider = "fixture"\n[model_providers.fixture]\nname = "isolated deterministic model"\nbase_url = '+json.dumps(model.base_url)+'\nwire_api = "responses"\nrequires_openai_auth = false\nsupports_websockets = false\n')
        setup.env.update(CODEX_HOME=str(home), OPENAI_BASE_URL=model.base_url)
        bindir = setup.root/'bin'; bindir.mkdir()
        wrapper = bindir/'tmux'; wrapper.write_text('#!/bin/sh\nexec /usr/bin/tmux -f /dev/null -L '+shlex.quote(server)+' "$@"\n'); wrapper.chmod(0o700)
        (bindir/'openagentx').symlink_to(args.binary)
        setup.env['PATH'] = str(bindir)+os.pathsep+setup.env['PATH']
        setup.cli('init', ['init'])
        for agent in ('quote', 'risk'):
            workspace = setup.root/agent; workspace.mkdir()
            role = workspace/'ROLE.md'; role.write_text('Isolated terminal acceptance. Reply to initialization only. No tools, no delegation, no file or service changes.\n')
            setup.cli('join-'+agent, ['agent','join','--id',agent,'--name',agent,'--workspace',str(workspace),'--role',str(role),'--model','gpt-6-astra','--prepare'])
            setup.cli('apply-'+agent, ['agent','apply','--file',str(setup.root/'profile/workers/identities'/(agent+'.yaml'))])
        processes.append(setup.start('daemon', [str(args.binary),'serve','--http-addr',f'127.0.0.1:{setup.port}','--web-dir',str(args.web)]))
        wait(lambda: setup.socket.exists())
        for agent in ('quote','risk'):
            processes.append(setup.start('worker-'+agent,[str(args.binary),'worker','run','--config',str(setup.root/'profile/workers'/(agent+'.yaml'))]))
            wait(lambda: api('/api/console/v1/attach?agent_id='+agent).get('worker_status')=='online')
            setup.cli('resume-'+agent,['agent','resume',agent,'--no-open','--wait','3m'])
            tid=api('/api/control/v1/tasks',{'target_agent_id':agent,'organization_id':'default','dispatch_mode':'coordinated','intent':'query','content':'Remember the exact continuity marker OAX_RESIDENT_MEMORY. Do not use tools. Reply exactly OAX_RESIDENT_MEMORY.'})['task_id']
            detail=wait(lambda: (d if (d:=api('/api/console/v1/agents/'+agent+'/tasks/'+tid))['task']['status'] in ('succeeded','failed','canceled','uncertain') else None),180)
            save('task-'+agent+'.json',detail)
            require(detail['task']['status']=='succeeded','initialization failed')
        # Piped default remains a link and does not create a tmux server/session.
        p=cli('noninteractive-default',['agent','open','quote','--web-url','http://127.0.0.1:'+str(setup.port)])
        require(p.returncode==0 and '工作台:' in p.stdout,'noninteractive compatibility')
        require(subprocess.run(['/usr/bin/tmux','-L',server,'has-session','-t','=OAX'],capture_output=True).returncode != 0,'noninteractive created a session')
        report['checks']['noninteractive_default_link_only']=True
        # A second creator must fail under the same real profile creation lock.
        with (setup.root/'profile/workers/quote.yaml').open('rb') as guard:
            fcntl.flock(guard.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            rejected=pty('same-profile-creator-lock',str(args.binary),['agent','open','quote','--native'])
            wait(lambda:not rejected.isalive())
            require('正在创建' in (setup.out/'same-profile-creator-lock.pty.txt').read_text(),'creator contention was not rejected')
            require(subprocess.run(['/usr/bin/tmux','-L',server,'has-session','-t','=OAX'],capture_output=True).returncode != 0,'contended creator left a session')
        report['checks']['same_profile_creation_lock_rejects_without_window']=True
        # Outside tmux: session missing, default TTY creates exactly one Agent window.
        front=pty('outside-default',str(args.binary),['agent','open','quote'])
        wait(lambda:native('quote'))
        require(tmux('list-windows','-t','=OAX','-F','#{window_name}')=='quote','created extra windows')
        tmux('set-option','-t','OAX','default-shell','/bin/sh')
        before=layout(); save('outside-created.json',{'layout':before})
        front.send('\x02d'); wait(lambda:not front.isalive())
        report['checks']['default_tty_session_missing_single_window']=True
        again=pty('outside-existing',str(args.binary),['agent','open','quote','--native'])
        wait(lambda:bool(tmux('list-clients','-F','#{pane_id}')))
        require(layout()==before,'outside reattach replaced a pane')
        again.send('\x02d'); wait(lambda:not again.isalive())
        report['checks']['outside_existing_native_attach']=True
        # New overview shell remains untouched while a missing target is created.
        overview=tmux('new-window','-d','-P','-F','#{pane_id}','-t','=OAX','-n','overview','/bin/sh')
        tmux('set-option','-w','-t',overview,'automatic-rename','off')
        other=tmux('split-window','-d','-P','-F','#{pane_id}','-t',overview,'sleep','300')
        source_pid=tmux('display-message','-p','-t',overview,'#{pane_pid}')
        side_pid=tmux('display-message','-p','-t',other,'#{pane_pid}')
        tmux('select-pane','-t',overview)
        client=pty('overview-create','/usr/bin/tmux',['-L',server,'attach-session','-t',overview])
        wait(lambda:tmux('list-clients','-F','#{pane_id}')==overview)
        tmux('send-keys','-t',overview,'-l',shlex.join([str(args.binary),'agent','open','risk']))
        tmux('send-keys','-t',overview,'Enter')
        wait(lambda:native('risk'))
        riskpane=tmux('display-message','-p','-t','OAX:risk.0','#{pane_id}')
        wait(lambda:tmux('list-clients','-F','#{pane_id}')==riskpane)
        require(tmux('display-message','-p','-t',overview,'#{pane_pid}')==source_pid,'source PID changed')
        require(tmux('display-message','-p','-t',other,'#{pane_pid}')==side_pid,'split PID changed')
        report['checks']['overview_missing_window_preserves_split']=True
        # A second invocation only switches to the same proved native process.
        tmux('switch-client','-t',overview)
        before=layout()
        tmux('send-keys','-t',overview,'-l',shlex.join([str(args.binary),'agent','open','quote']))
        tmux('send-keys','-t',overview,'Enter')
        quote=tmux('display-message','-p','-t','OAX:quote.0','#{pane_id}')
        wait(lambda:tmux('list-clients','-F','#{pane_id}')==quote)
        require(layout()==before,'jump replaced a pane')
        report['checks']['existing_native_jump_preserves_processes']=True
        # Explicit web from a real TTY must not switch or create native panes.
        tmux('switch-client','-t',overview)
        tmux('send-keys','-t',overview,'-l',shlex.join([str(args.binary),'agent','open','quote','--web','--web-url',f'http://127.0.0.1:{setup.port}'])+'; printf \"U3_WEB_EXIT=%s\\n\" \"$?\"')
        tmux('send-keys','-t',overview,'Enter')
        wait(lambda:'U3_WEB_EXIT=0' in tmux('capture-pane','-p','-t',overview))
        require('工作台:' in tmux('capture-pane','-p','-t',overview),'web link missing')
        require(tmux('list-clients','-F','#{pane_id}')==overview,'web switched pane')
        require(layout()==before,'web changed layout')
        report['checks']['explicit_web_tty_compatibility']=True
        # Release this owned terminal normally, then remove only its own idle window.
        # A registered/online Agent with absent local config must not leave a
        # destination behind when opened from overview.
        tmux('send-keys','-t',quote,'C-c'); time.sleep(.5)
        tmux('send-keys','-t',quote,'C-c')
        wait(lambda:tmux('display-message','-p','-t',quote,'#{pane_current_command}')=='sh')
        tmux('kill-window','-t',quote)
        before=layout()
        missing=setup.root/'empty-workers'; missing.mkdir()
        tmux('send-keys','-t',overview,'-l',shlex.join([str(args.binary),'agent','open','quote','--native','--worker-dir',str(missing)])+'; printf \"U3_REJECTED_EXIT=%s\\n\" \"$?\"')
        tmux('send-keys','-t',overview,'Enter')
        wait(lambda:'U3_REJECTED_EXIT=1' in tmux('capture-pane','-p','-t',overview))
        require(layout()==before,'rejected profile changed window')
        report['checks']['preflight_missing_config_no_window_residue']=True
        save('final-layout.json',{'layout':layout()})
        report['passed']=True
    finally:
        for child, thread in clients:
            if child.isalive(): child.terminate(force=True)
            thread.join(timeout=2)
        # Only the dedicated server and subprocess groups created above.
        tmux('kill-server',check=False)
        for process in reversed(processes):
            if process.poll() is None:
                os.killpg(process.pid,signal.SIGTERM)
                try: process.wait(timeout=10)
                except subprocess.TimeoutExpired: os.killpg(process.pid,signal.SIGKILL);process.wait(timeout=5)
        model.close()
        save('report.json',report)
    print(json.dumps(report,ensure_ascii=False))

if __name__=='__main__':
    parser=argparse.ArgumentParser()
    for name in ('binary','web','profile','evidence'):parser.add_argument('--'+name,type=Path,required=True)
    main(parser.parse_args())
