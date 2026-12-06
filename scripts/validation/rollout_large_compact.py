#!/usr/bin/env python3
"""Real isolated OAX maintenance over a copied production backup.

The original backup is only read. A controlled candidate runs the real compact
command and then exits nonzero to exercise pre-reopen database recovery.
"""
import argparse
from contextlib import closing
import hashlib
import http.client
import json
import os
from pathlib import Path
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time

from rollout_real_process import digest

BUSINESS=('tasks','run_attempts','messages','mailbox_items','session_bindings','agent_sessions','agents','agent_profiles','principals','approval_requests','approval_decisions','artifacts','external_messages','external_session_bindings','organizations','execution_profiles')


def snapshot(path):
    result={}
    with closing(sqlite3.connect(path.as_uri()+'?mode=ro',uri=True)) as db:
        for table in BUSINESS:
            rows=db.execute('SELECT * FROM '+table+' ORDER BY rowid')
            h=hashlib.sha256();count=0
            for row in rows:
                h.update(json.dumps(row,ensure_ascii=False,separators=(',',':'),default=lambda x:x.hex()).encode());h.update(b'\n');count+=1
            result[table]={'rows':count,'sha256':h.hexdigest()}
        result['journal']={'rows':db.execute('SELECT count(*) FROM event_journal').fetchone()[0],
                           'heartbeat_rows':db.execute("SELECT count(*) FROM event_journal WHERE event_type='worker.heartbeat'").fetchone()[0],
                           'max_sequence':db.execute('SELECT max(sequence) FROM event_journal').fetchone()[0],
                           'sqlite_sequence':db.execute("SELECT seq FROM sqlite_sequence WHERE name='event_journal'").fetchone()[0]}
        h=hashlib.sha256()
        for row in db.execute("SELECT * FROM event_journal WHERE event_type!='worker.heartbeat' ORDER BY sequence"):
            h.update(json.dumps(row,ensure_ascii=False,separators=(',',':'),default=lambda x:x.hex()).encode());h.update(b'\n')
        result['journal']['non_heartbeat_sha256']=h.hexdigest()
        result['integrity']=db.execute('PRAGMA integrity_check').fetchone()[0]
    result['database_bytes']=path.stat().st_size
    return result


def main(a):
    os.umask(0o077)
    root=a.root.resolve();root.mkdir(parents=True,mode=0o700,exist_ok=False)
    out=root/'evidence';out.mkdir(mode=0o700)
    package=a.package.resolve();profile=root/'home';profile.mkdir(mode=0o700)
    (profile/'data').mkdir(mode=0o700);binarydir=root/'bin';binarydir.mkdir(mode=0o700)
    for name in ('openagentx','oax-rollout'):shutil.copyfile(package/name,binarydir/name);(binarydir/name).chmod(0o700)
    web=profile/'web';shutil.copytree(package/'web',web)
    verifier=profile/'operations/verify_agent_readiness.py';verifier.parent.mkdir();shutil.copyfile(package/'verify_agent_readiness.py',verifier);verifier.chmod(0o700)
    database=profile/'data/openagentx.db';original_hash=digest(a.backup);shutil.copyfile(a.backup,database);database.chmod(0o600)
    assert digest(database)==original_hash
    socketdir=Path(tempfile.mkdtemp(prefix='oax-v-compact-'));uds=socketdir/'daemon.sock'
    supervisor=root/'supervisor';supervisor.mkdir();(supervisor/'control').mkdir()
    adapter=root/'systemctl-adapter'
    subprocess.run([sys.executable,str(a.repo/'tests/operations/test_oax_rollout.py'),'--materialize-adapter',str(adapter),str(supervisor)],check=True,timeout=15)
    env={k:v for k,v in os.environ.items() if not k.startswith(('OPENAGENTX_','OAX_','CODEX_','AGY_','DBUS_','TMUX')) and not any(s in k.lower() for s in ('token','secret','password','cookie','proxy','credential'))}
    for d in ('xdg-config','xdg-state','xdg-runtime','codex'):(root/d).mkdir()
    env.update(OPENAGENTX_HOME=str(profile),OPENAGENTX_SOCKET_PATH=str(uds),XDG_CONFIG_HOME=str(root/'xdg-config'),XDG_STATE_HOME=str(root/'xdg-state'),XDG_RUNTIME_DIR=str(root/'xdg-runtime'),CODEX_HOME=str(root/'codex'),DBUS_SESSION_BUS_ADDRESS='unix:path='+str(root/'xdg-runtime/no-bus'))
    with socket.socket() as reservation:
        reservation.bind(('127.0.0.1',0));http_port=reservation.getsockname()[1]
    command={'argv':[str(binarydir/'openagentx'),'serve','--db',str(database),'--socket',str(uds),'--http-addr',f'127.0.0.1:{http_port}','--web-dir',str(web)],'cwd':str(root),'env':env,'ready_socket':str(uds),'log_file':str(root/'daemon.log')}
    (supervisor/'control.json').write_text(json.dumps({'process_commands':{'openagentx.service':command}}));(supervisor/'control.json').chmod(0o600)
    deny=root/'deny';deny.mkdir()
    for name in ('systemctl','systemd-run','tmux'):
        f=deny/name;f.write_text('#!/bin/sh\nexit 97\n');f.chmod(0o700)
    env['PATH']=str(deny)+':'+env.get('PATH','')
    base=[sys.executable,str(package/'oax-rollout'),'--home',str(profile),'--bin-dir',str(binarydir),'--socket',str(uds),'--database',str(database),'--web-dir',str(web),'--http-url',f'http://127.0.0.1:{http_port}','--state-dir',str(root/'receipts'),'--backup-dir',str(root/'backups'),'--verifier',str(verifier),'--systemctl',str(adapter),'--systemd-run',str(deny/'systemd-run'),'--operator-thread','','--drain-timeout','0s','--readiness-timeout','30s','--service-timeout','30s','--compact-timeout','10m','--detached-child','--json']
    report={'status':'RUNNING','source_backup':str(a.backup),'source_backup_sha256':original_hash,'candidate_manifest':json.loads((package/'manifest.json').read_text()),'cases':[]}

    def save(name,obj):(out/name).write_text(json.dumps(obj,ensure_ascii=False,indent=2)+'\n')
    def check(name,ok):
        report['cases'].append({'name':name,'passed':bool(ok)})
        if not ok:raise AssertionError(name)
    def run(label,args,expected=0):
        begin=time.monotonic();p=subprocess.run([*base,*map(str,args)],env=env,cwd=root,capture_output=True,text=True,timeout=900)
        receipt=json.loads(p.stdout)
        save(label+'.json',{'argv':[*base,*map(str,args)],'exit_code':p.returncode,'elapsed_seconds':time.monotonic()-begin,'receipt':receipt,'stderr':p.stderr})
        check(label+'-exit',p.returncode==expected)
        return receipt
    def http_artifact(label):
        connection=http.client.HTTPConnection('127.0.0.1',http_port,timeout=10)
        try:
            connection.request('GET','/assets/app.js');response=connection.getresponse();data=response.read()
            value=hashlib.sha256(data).hexdigest()
            check(label+'-http-artifact',response.status==200 and value==digest(web/'assets/app.js'))
            save(label+'-http.json',{'url':f'http://127.0.0.1:{http_port}/assets/app.js','status':response.status,'sha256':value})
        finally:connection.close()

    try:
        subprocess.run([str(adapter),'--user','start','openagentx.service'],env=env,check=True,timeout=30)
        http_artifact('initial')
        before=snapshot(database);save('before.json',before)
        check('source-is-large',database.stat().st_size>1_000_000_000)
        bad=root/'fail-after-real-compact';shutil.copytree(package,bad)
        marker=root/'real-compact-before-injected-failure.json'
        diagnostic=root/'real-compact-child-result.json'
        wrapper='#!/usr/bin/python3\nimport os,sys,subprocess,json\nfrom pathlib import Path\nreal='+repr(str(package/'openagentx'))+'\nif sys.argv[1:3]==["admin","compact-journal"]:\n p=subprocess.run([real,*sys.argv[1:]],capture_output=True,text=True)\n Path('+repr(str(diagnostic))+').write_text(json.dumps({"exit_code":p.returncode,"stdout":p.stdout,"stderr":p.stderr}))\n sys.stdout.write(p.stdout);sys.stderr.write(p.stderr)\n if p.returncode==0:\n  Path('+repr(str(marker))+').write_text(p.stdout)\n  sys.exit(70)\n sys.exit(p.returncode)\nos.execv(real,[real,*sys.argv[1:]])\n'
        (bad/'openagentx').write_text(wrapper);(bad/'openagentx').chmod(0o700)
        manifest=json.loads((bad/'manifest.json').read_text());manifest['files']['openagentx']=digest(bad/'openagentx');(bad/'manifest.json').write_text(json.dumps(manifest));(bad/'manifest.json').chmod(0o600)
        failed=run('compact-injected-postcommit-failure',['--from',bad,'--compact-journal'],1)
        check('real-compact-completed-before-failure',marker.exists() and json.loads(marker.read_text())['deleted_events']>0)
        check('automatic-database-restored',failed['rollback']['attempted'] and failed['rollback']['succeeded'] and failed['checks'].get('database_rollback')=='current offline maintenance snapshot')
        restored=snapshot(database);save('restored.json',restored)
        check('restored-business-identical',all(restored[t]==before[t] for t in BUSINESS))
        check('restored-journal-and-watermark-identical',restored['journal']==before['journal'])
        check('restored-integrity',restored['integrity']=='ok')
        http_artifact('restored')
        succeeded=run('compact-success',['--compact-journal'])
        check('compact-receipt-success',succeeded['status']=='succeeded')
        after=snapshot(database);save('after.json',after)
        check('compact-business-identical',all(after[t]==before[t] for t in BUSINESS))
        check('compact-nonheartbeat-identical',after['journal']['non_heartbeat_sha256']==before['journal']['non_heartbeat_sha256'])
        check('compact-watermark-not-rewound',after['journal']['max_sequence']>=before['journal']['max_sequence'] and after['journal']['sqlite_sequence']>=before['journal']['sqlite_sequence'])
        check('compact-shrank-large-db',after['database_bytes']<before['database_bytes']/2 and after['journal']['rows']<before['journal']['rows'])
        check('compact-integrity',after['integrity']=='ok')
        http_artifact('compacted')
        # Historical rollback must preserve the already compacted database.
        run('historical-artifact-rollback',['--rollback',succeeded['id']])
        historical=snapshot(database);save('historical-rollback.json',historical)
        check('historical-rollback-no-db-rewind',historical['journal']==after['journal'] and all(historical[t]==after[t] for t in BUSINESS))
        report['status']='PASS'
    except BaseException as error:
        report['status']='FAIL';report['error']=type(error).__name__+': '+str(error);raise
    finally:
        cleanup=subprocess.run([str(adapter),'--user','stop','openagentx.service'],env=env,capture_output=True,text=True,timeout=30)
        report['cleanup_exit']=cleanup.returncode
        report['original_backup_unchanged']=digest(a.backup)==original_hash
        save('result.json',report)
        shutil.rmtree(socketdir)


if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    for name in ('package','repo','backup','root'):p.add_argument('--'+name,required=True,type=Path)
    main(p.parse_args())
