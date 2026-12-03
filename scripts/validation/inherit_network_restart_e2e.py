#!/usr/bin/env python3
"""Isolated v7 daemon + real Codex app-server, no model turn/service/tmux action."""
import argparse, json, os, secrets, shlex, shutil, signal, sqlite3, subprocess, sys, time
from pathlib import Path
sys.dont_write_bytecode = True
from codex_local_setup import Setup
from agy_live import owned_stop, write

class Run(Setup):
    def wait(self, fn, seconds=90):
        deadline=time.monotonic()+seconds
        while time.monotonic()<deadline:
            result=fn()
            if result:return result
            time.sleep(2)
        raise TimeoutError('isolated readiness deadline')
    def status(self, label, ready):
        result=subprocess.run([str(self.a.binary),'agent','status',self.aid,'--json'],env=self.env,capture_output=True,text=True,timeout=20)
        if result.returncode:raise RuntimeError('agent status failed')
        status=json.loads(result.stdout)
        if status['readiness']['ready'] is not ready or status['readiness']['can_start_now'] is not ready:raise RuntimeError('agent status readiness mismatch')
        write(self.out/(label+'.json'),status)
    def execute(self):
        self.aid='inherit-restart-'+secrets.token_hex(4)
        for key,value in os.environ.items():
            if key.lower() in {'http_proxy','https_proxy','all_proxy','no_proxy'}:self.env[key]=value
        home=self.root/'home';home.mkdir(mode=0o700)
        codexhome=self.root/'codex-home';codexhome.mkdir(mode=0o700)
        tools=self.root/'tools';tools.mkdir(mode=0o700)
        # Prevent even incidental Worker status projection from reaching tmux.
        for name in ['tmux','systemctl']:
            path=tools/name;path.write_text('#!/bin/sh\nexit 97\n');path.chmod(0o700)
        self.env.update(HOME=str(home),CODEX_HOME=str(codexhome),XDG_CACHE_HOME=str(self.root/'cache'),PATH=str(tools)+os.pathsep+self.env['PATH'])
        self.env.pop('OPENAI_API_KEY',None);self.env.pop('OPENAI_BASE_URL',None)
        w=self.root/'workspace';w.mkdir();(w/'ROLE.md').write_text('Isolated network lifecycle check. No model task is authorized.\n')
        self.cli('01-join',['agent','join','--id',self.aid,'--name',self.aid,'--workspace',str(w),'--role',str(w/'ROLE.md'),'--model','gpt-6-astra','--prepare'])
        self.cli('02-init',['init'])
        config=self.root/'profile/workers'/(self.aid+'.yaml')
        identity=config.parent/'identities'/(self.aid+'.yaml')
        self.cli('03-identity',['agent','apply','--file',str(identity)])
        # Generated file has no active thread; health only starts app-server.
        self.daemon=self.start('daemon',[str(self.a.binary),'serve','--http-addr','127.0.0.1:'+str(self.port),'--web-dir',str(self.a.web)])
        self.wait(lambda:self.socket.exists())
        login=self.api('/api/auth/v1/login',{'username':'owner','password':self.password},auth=True);self.csrf=login['csrf_token']
        for line in config.with_suffix('.env').read_text().splitlines():
            if line.strip() and not line.startswith('#'):
                key,value=shlex.split(line)[0].split('=',1);self.env[key]=value
        self.worker=self.start('worker-1',[str(self.a.binary),'worker','run','--config',str(config)])
        def attach():return self.api('/api/console/v1/attach?agent_id='+self.aid)
        first=self.wait(lambda:(a if (a:=attach()).get('worker_status')=='online' else None))
        if first['readiness']['ready']:raise RuntimeError('unbound generation falsely ready')
        body={'meta':{'expected_version':0},'agent_id':self.aid,'backend_id':'codex','mode':'inherit','worker_instance_id':first['worker_instance_id'],'generation':first['generation']}
        test=self.api('/api/control/v1/network-bindings/mode/tests',body)['receipt']
        def testdone():
            overview=self.api('/api/observe/v1/network-profiles?agent_id='+self.aid)
            return next((t for t in overview.get('mode_tests',[]) if t['test_id']==test['test_id'] and t['state']!='pending'),None)
        result=self.wait(testdone)
        if result['state']!='succeeded':raise RuntimeError('initial network test failed')
        self.api('/api/control/v1/network-bindings/mode/publish',{'meta':{'expected_version':0},'test_id':test['test_id'],'worker_instance_id':first['worker_instance_id'],'generation':first['generation']})
        current=self.wait(lambda:(a if (a:=attach())['readiness']['ready'] else None))
        self.cli('04-activate',['agent','resume',self.aid,'--password-file',str(self.root/'password'),'--no-open','--wait','3m'])
        generations=[current['generation']]
        for generation in [2,3]:
            self.status('status-before-'+str(generation),True)
            self.worker.send_signal(signal.SIGTERM);self.worker.wait(timeout=40)
            stopped=self.wait(lambda:(a if (a:=attach())['worker_status']=='offline' else None))
            self.worker=self.start('worker-'+str(generation),[str(self.a.binary),'worker','run','--config',str(config)])
            current=self.wait(lambda:(a if (a:=attach())['readiness']['ready'] and a['generation']>generations[-1] else None))
            generations.append(current['generation'])
            self.status('status-after-'+str(generation),True)
            write(self.out/('ready-generation-'+str(generation)+'.json'),current)
        # The same endpoint stays reachable, but a changed bypass policy must
        # invalidate inheritance. No explicit test/publish occurs on restarts.
        self.worker.send_signal(signal.SIGTERM);self.worker.wait(timeout=40)
        for key in ['NO_PROXY','no_proxy']:self.env[key]=self.env.get(key,'')+',changed.invalid'
        self.worker=self.start('worker-changed',[str(self.a.binary),'worker','run','--config',str(config)])
        changed=self.wait(lambda:(a if (a:=attach())['worker_status']=='online' and a['generation']>generations[-1] else None))
        self.wait(lambda:any(b['desired_status']=='failed' for b in self.api('/api/observe/v1/network-profiles?agent_id='+self.aid)['bindings']))
        changed=attach()
        if changed['readiness']['ready']:raise RuntimeError('changed network falsely ready')
        write(self.out/'changed-environment-attach.json',changed)
        self.status('changed-status',False)
        db=sqlite3.connect('file:'+str(self.root/'profile/data/openagentx.db')+'?mode=ro',uri=True)
        try:
            schema=db.execute('SELECT version FROM schema_meta').fetchone()[0]
            tasks=db.execute('SELECT COUNT(*) FROM tasks').fetchone()[0]
            rows=db.execute("SELECT event_type,payload_json FROM event_journal WHERE event_type LIKE 'network_binding.inherit_revalidated.%'").fetchall()
            evidence=[{'event_type':k,'payload':json.loads(v)} for k,v in rows]
            if tasks or len(evidence)!=3:raise RuntimeError('unexpected task/audit count')
        finally:db.close()
        write(self.out/'result.json',{'status':'PASS','generations':generations,'changed_generation':changed['generation'],'schema':schema,'model_tasks':tasks,'audit':evidence,'scope':'real daemon, real Worker generations, real Codex app-server health, real HTTPS transport; zero model turns; isolated profile','binary_sha256':__import__('hashlib').sha256(self.a.binary.read_bytes()).hexdigest()})
        print(json.dumps({'status':'PASS','root':str(self.root),'generations':generations,'model_tasks':tasks}))

if __name__=='__main__':
    p=argparse.ArgumentParser();p.add_argument('--binary',type=Path,required=True);p.add_argument('--web',type=Path,required=True);p.add_argument('--profile',type=Path,required=True);p.add_argument('--evidence',type=Path,required=True);args=p.parse_args();os.umask(0o077)
    run=Run(args)
    try:run.execute()
    except Exception as e:
        write(run.out/'failure.json',{'type':type(e).__name__,'message':str(e).replace(run.password,'[REDACTED]')});raise
    finally:write(run.out/'cleanup.json',owned_stop(run.root))
