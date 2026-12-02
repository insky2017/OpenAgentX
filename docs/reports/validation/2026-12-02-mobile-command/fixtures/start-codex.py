import os,json,time,subprocess,urllib.request,secrets
from probe import root,url,get,client,jar
from pathlib import Path
r=root.resolve();dir=r/'identity-service'
from shutil import copyfile
ch=r/'isolated-codex';ch.mkdir(mode=0o700)
for name in ['auth.json','models_cache.json']:
 source=Path.home()/'.codex'/name
 if source.exists():copyfile(source,ch/name);(ch/name).chmod(0o600)
(ch/'config.toml').write_text('model = "gpt-6-astra"\nmodel_reasoning_effort = "high"\n')
cfg=dir/'worker.yaml';cfg.write_text((r/'quote-service'/'worker.yaml').read_text().split('    options:')[0].replace('agent_id: quote-service','agent_id: identity-service').replace('/quote-service/network','/identity-service/network').replace('adapter_id: fake','adapter_id: codex-app-server')+f"""    options:
      binary: {Path.home()}/.local/bin/codex
      models: [gpt-6-astra]
      working_dir: {dir}
      state_dir: {dir}/state
      timeout: 150s
""")
env={**os.environ,'CODEX_HOME':str(ch),'OPENAGENTX_HOME':str(r/'profile'),'HTTPS_PROXY':'http://127.0.0.1:7897','HTTP_PROXY':'http://127.0.0.1:7897','NO_PROXY':'localhost,127.0.0.1'}
with open(dir/'runtime.log','w') as log:p=subprocess.Popen([str(Path.home()/'.local/bin/openagentx'),'worker','run','--config',str(cfg)],env=env,start_new_session=True,stdout=log,stderr=log)
registry=r/'processes.json';procs=json.loads(registry.read_text());procs.append(dict(label='codex-worker',pid=p.pid,starttime=Path('/proc/'+str(p.pid)+'/stat').read_text().split()[21]));registry.write_text(json.dumps(procs))
def wait(fn):
 for i in range(35):
  if v:=fn(): return v
  time.sleep(1)
 raise TimeoutError()
s=get('/api/auth/v1/session')
def post(path,data):
 key=secrets.token_hex(12)
 req=urllib.request.Request(url+path,data=json.dumps(dict(data,meta={'idempotency_key':key})).encode(),headers={'Cookie':'; '.join(c.name+'='+c.value for c in jar),'Content-Type':'application/json','X-CSRF-Token':s['csrf_token'],'Idempotency-Key':key})
 return json.load(client.open(req))
w=wait(lambda: next((w for w in get('/api/observe/v1/overview')['workers'] if w['agent_id']=='identity-service'),None))
meta={'worker_instance_id':w['worker_instance_id'],'generation':w['generation']}
t=post('/api/control/v1/network-bindings/mode/tests',dict(meta,agent_id='identity-service',backend_id='primary',mode='inherit'))['receipt']['test_id']
wait(lambda:any(x['test_id']==t and x['state']=='succeeded' for x in get('/api/observe/v1/network-profiles').get('mode_tests',[])))
post('/api/control/v1/network-bindings/mode/publish',dict(meta,test_id=t))
print('codex worker ready')
