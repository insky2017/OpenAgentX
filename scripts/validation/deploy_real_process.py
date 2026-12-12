"""Real OAX/Codex deploy suite called by dynamic_agents_e2e --deploy-package.

Service management is an owned process adapter. No HTTP, Runtime, task or
readiness result is mocked. /proc artifacts are independently checked here.
"""
from contextlib import closing
import hashlib
import http.client
import json
import os
from pathlib import Path
import shutil
import sqlite3
import subprocess
import sys
import time


def digest(path):
    h=hashlib.sha256()
    with Path(path).open('rb') as f:
        while block:=f.read(8<<20):h.update(block)
    return h.hexdigest()


def execute(a,s,daemon,worker,api,wait,settle,save,require):
    root=s.root;profile=Path(s.env['OPENAGENTX_HOME']);installed=Path(s.env['HOME'])/'.local/bin'
    web=root/'installed-web';package=a.deploy_package.resolve();tool=package/'oax-deploy'
    supervisor=root/'supervisor';supervisor.mkdir(mode=0o700);(supervisor/'control').mkdir(mode=0o700)
    adapter=root/'real-systemctl'
    subprocess.run([sys.executable,str(a.repo/'tests/operations/test_oax_deploy.py'),'--materialize-adapter',str(adapter),str(supervisor)],check=True,timeout=15)
    verifier=profile/'operations/verify_agent_readiness.py';verifier.parent.mkdir(mode=0o700,exist_ok=True)
    shutil.copyfile(package/'verify_agent_readiness.py',verifier);verifier.chmod(0o700)
    shutil.copyfile(tool,installed/'oax-deploy');(installed/'oax-deploy').chmod(0o700)
    commands={
        'openagentx.service':{'argv':[str(installed/'openagentx'),'serve','--db',str(profile/'data/openagentx.db'),'--socket',str(s.socket),'--http-addr',f'127.0.0.1:{s.port}','--web-dir',str(web)],'cwd':str(root),'env':s.env,'ready_socket':str(s.socket),'log_file':str(root/'deploy-daemon.log')},
        'openagentx-worker@orchestrator.service':{'argv':[str(installed/'openagentx'),'worker','run','--config',str(profile/'workers/orchestrator.yaml')],'cwd':str(root),'env':s.env,'log_file':str(root/'deploy-worker.log')},
    }
    (supervisor/'control.json').write_text(json.dumps({'process_commands':commands}));(supervisor/'control.json').chmod(0o600)
    for unit,p in (('openagentx.service',daemon),('openagentx-worker@orchestrator.service',worker)):
        ticks=int(Path(f'/proc/{p.pid}/stat').read_text().rsplit(')',1)[1].split()[19])
        f=supervisor/'control'/(unit+'.json');f.write_text(json.dumps({'active':True,'pid':p.pid,'start_ticks':ticks,'generation':1,'started':time.monotonic_ns()}));f.chmod(0o600)
    base=[sys.executable,str(tool),'--home',str(profile),'--bin-dir',str(installed),'--socket',str(s.socket),'--database',str(profile/'data/openagentx.db'),'--web-dir',str(web),'--http-url',f'http://127.0.0.1:{s.port}','--state-dir',str(root/'receipts'),'--backup-dir',str(root/'backups'),'--verifier',str(verifier),'--systemctl',str(adapter),'--systemd-run',str(root/'deny-systemd-run'),'--operator-thread','','--drain-timeout','0s','--readiness-timeout','90s','--service-timeout','30s','--detached-child','--json']
    guard=root/'deny-systemd-run';guard.write_text('#!/bin/sh\nexit 97\n');guard.chmod(0o700)
    env=dict(s.env);env.pop('CODEX_THREAD_ID',None);env.pop('OPENAGENTX_OPERATOR_ENDPOINT',None)

    if a.build_again:
        for key in ('GOMODCACHE', 'GOCACHE', 'npm_config_cache'):
            env[key] = os.environ[key]

    def state(unit):
        f=supervisor/'control'/(unit+'.json')
        return json.loads(f.read_text()) if f.exists() else {'active':False,'pid':0}

    def processes():
        return {k:state(k)['pid'] for k in commands}

    def artifacts(label,expected_daemon,expected_worker):
        pids=processes();actual={k:digest(Path('/proc')/str(pid)/'exe') for k,pid in pids.items()}
        require(actual['openagentx.service']==expected_daemon and actual['openagentx-worker@orchestrator.service']==expected_worker,label+'-running-artifacts',pids=pids,sha256=actual)
        require(not state('openagentx-worker@offline-domain.service')['active'],label+'-offline-not-started')
        connection=http.client.HTTPConnection('127.0.0.1',s.port,timeout=10)
        try:
            connection.request('GET','/assets/app.js');response=connection.getresponse();body=response.read()
            actual_http=hashlib.sha256(body).hexdigest()
            require(response.status==200 and actual_http==digest(web/'assets/app.js'),label+'-http-served-artifact',http_status=response.status,sha256=actual_http)
        finally:connection.close()
        view=api('/api/console/v1/attach?agent_id=orchestrator')
        overview=api('/api/observe/v1/network-profiles')
        binding=next(b for b in overview['bindings'] if b['agent_id']=='orchestrator' and b['backend_id']=='codex')
        require(binding['mode']=='inherit' and binding['desired_status']=='applied' and binding['applied_worker_id']==view['worker_instance_id'] and binding['applied_generation']==view['generation'] and binding['applied_binding_revision']==binding['version'],label+'-network-proof-current-generation')
        keys=('agent_id','backend_id','mode','version','policy_version','test_id','desired_status','applied_worker_id','applied_generation','applied_binding_revision','diagnostic')
        tests=[{k:t.get(k) for k in ('test_id','agent_id','backend_id','mode','state','worker_instance_id','generation','binding_revision','diagnostic_code')} for t in overview['mode_tests']]
        save(label+'-network-proof.json',{'binding':{k:binding.get(k) for k in keys},'mode_tests':tests})
        return pids

    def run(label,arguments,expected=0):
        p=subprocess.run([*base,*map(str,arguments)],env=env,cwd=root,capture_output=True,text=True,timeout=240)
        try:receipt=json.loads(p.stdout)
        except ValueError:receipt={'invalid_stdout':p.stdout}
        save(label+'.json',{'argv':[*base,*map(str,arguments)],'exit_code':p.returncode,'receipt':receipt,'stderr':p.stderr})
        if p.returncode:
            diagnostic={'attach':{}}
            for agent in ('orchestrator','offline-domain'):
                try:
                    view=api('/api/console/v1/attach?agent_id='+agent)
                    diagnostic['attach'][agent]={key:view.get(key) for key in ('agent_id','worker_status','worker_instance_id','generation','backend_health','readiness')}
                except Exception as error:
                    diagnostic['attach'][agent]={'unavailable':type(error).__name__}
            status=subprocess.run([str(installed/'openagentx'),'agent','status','--json'],env=env,cwd=root,capture_output=True,text=True,timeout=20)
            diagnostic['agent_status']={'exit_code':status.returncode,'stdout':status.stdout,'stderr':status.stderr}
            save(label+'-failure-readiness.json',diagnostic)
        require(p.returncode==expected,label+'-exit',exit_code=p.returncode)
        require(receipt.get('status')==('succeeded' if expected==0 else 'failed'),label+'-receipt')
        return receipt

    old=digest(installed/'openagentx');new=digest(package/'openagentx');original=processes();oldweb=digest(web/'assets/app.js')
    try:
        require(old!=new,'baseline-and-candidate-distinct')
        if getattr(a, 'existing_install_permissions', False):
            # The harness creates root with exist_ok=False. Never change a
            # supplied package or any path outside this fresh private fixture.
            root_info = root.stat()
            require(root_info.st_uid == os.getuid() and root_info.st_mode & 0o077 == 0, 'permission-fixture-private-root')
            targets = [installed / 'openagentx', installed / 'oax-deploy', verifier, web, *web.rglob('*')]
            require(not package.is_relative_to(root.resolve()) and all(not path.is_symlink() and path.resolve().is_relative_to(root.resolve()) for path in targets), 'permission-fixture-owned-paths')
            modes = []
            for path in targets:
                before_hash = digest(path) if path.is_file() else None
                mode = 0o775 if path.is_dir() or path in (installed / 'openagentx', installed / 'oax-deploy', verifier) else 0o664
                path.chmod(mode)
                require(not path.is_file() or digest(path) == before_hash, 'permission-fixture-artifact-bytes-kept')
                modes.append({'path': str(path.relative_to(root)), 'mode': oct(path.stat().st_mode & 0o777), 'sha256': before_hash})
            save('existing-install-permissions.json', {'private_root_mode': oct(root_info.st_mode & 0o777), 'artifacts': modes, 'candidate_untouched': True})
        before_dirs={str(x.relative_to(root)) for x in root.rglob('*') if x.is_dir()}
        checked=run('deploy-check',['--from',package,'--check'])
        require(checked['checks']['safe_to_apply'] is True,'real-check-idle')
        require(not (root/'receipts').exists() and not (root/'backups').exists(),'check-no-created-state')
        artifacts('check',old,old)
        busy=api('/api/control/v1/tasks',{'target_agent_id':'orchestrator','organization_id':'default','dispatch_mode':'coordinated','intent':'query','content':'Use a shell tool to sleep for 15 seconds. Then reply exactly BUSY_FINISHED. Do not modify any file.'})['task_id']
        wait(lambda:api('/api/console/v1/agents/orchestrator/tasks/'+busy)['task']['status']=='running',60)
        blocked=run('deploy-busy-refusal',['--from',package],1)
        require(not blocked['rollback']['attempted'] and processes()==original and digest(installed/'openagentx')==old,'busy-no-install-or-restart')
        settle('orchestrator',busy)
        release=run('deploy-package',['--from',package])
        upgraded=artifacts('package',new,new)
        require(all(upgraded[u]!=original[u] for u in original),'full-replacement')
        again=run('deploy-again',['--repo',a.repo] if a.build_again else ['--from',package])
        after=artifacts('again',new,new)
        require(all(after[u]!=upgraded[u] for u in upgraded),'same-build-replaces-every-process')
        require(again['original_online_agents']==['orchestrator'],'online-set-preserved')
        restored=run('rollback-package',['--rollback',release['id']])
        artifacts('rollback-package',old,old)
        require(digest(web/'assets/app.js')==oldweb,'rollback-web-effect')
        bad=root/'bad-candidate';shutil.copytree(package,bad)
        (bad/'openagentx').write_text('#!/bin/sh\nexit 67\n');(bad/'openagentx').chmod(0o700)
        manifest=json.loads((bad/'manifest.json').read_text());manifest['files']['openagentx']=digest(bad/'openagentx');(bad/'manifest.json').write_text(json.dumps(manifest));(bad/'manifest.json').chmod(0o600)
        broken=run('deploy-bad-auto-rollback',['--from',bad],1)
        require(broken['rollback']['attempted'] and broken['rollback']['succeeded'],'bad-candidate-automatic-recovery')
        artifacts('bad-recovered',old,old)
        if a.shared_codex:
            states=[r['checks']['shared_daemons'] for r in (release, again, broken)]
            require(states[0] == states[1] == states[2] and 'orchestrator' in states[0], 'shared-daemon-preserved')
        # Prove the recovered real worker can still consume the next genuine task.
        recovered=api('/api/control/v1/tasks',{'target_agent_id':'orchestrator','organization_id':'default','dispatch_mode':'coordinated','intent':'query','content':'Read fact.txt and reply with only its FACT value.'})['task_id']
        outcome=settle('orchestrator',recovered)
        require(outcome['task'].get('result','').strip()=='RESIDENT_INQUIRY_OK','recovered-next-task')
        with closing(sqlite3.connect((profile/'data/openagentx.db').as_uri()+'?mode=ro',uri=True)) as db:
            events=[dict(zip(('sequence','event_type','actor_principal_id'),row)) for row in db.execute("SELECT sequence,event_type,actor_principal_id FROM event_journal WHERE event_type LIKE 'network.%' ORDER BY sequence")]
            released={row[0] for row in db.execute("SELECT aggregate_id FROM event_journal WHERE event_type='worker.released'")}
        handoffs=[item for result in (release,again,restored,broken) for item in result['checks']['worker_handoffs']]
        require(all(item['previous_instance'] in released for item in handoffs),'formal-worker-release-before-replacement')
        # A released Worker can transfer its verified inherit policy to the next
        # generation unchanged. Count the original publish and any explicit rechecks.
        published=1+sum(e['status']=='applied' for result in (release,again,restored,broken)
                        for e in result['checks'].get('network_revalidations',[]))
        require(all(sum(e['event_type']==event for e in events)==published
                    for event in ('network.mode_test_requested','network.mode_binding_pending')),
                'deploy-owner-network-test-publish-journal')
        save('deploy-network-journal.json',{'events':events})
        save('deploy-suite.json',{'status':'PASS','baseline_sha256':old,'candidate_sha256':new,'final_pids':processes(),'offline_domain_started':False,'initial_directory_count':len(before_dirs)})
    finally:
        cleanup=[]
        for unit in reversed(list(commands)):
            p=subprocess.run([str(adapter),'--user','stop',unit],env=env,capture_output=True,text=True,timeout=30)
            cleanup.append({'unit':unit,'exit_code':p.returncode,'state':state(unit)})
        save('deploy-cleanup.json',cleanup)
