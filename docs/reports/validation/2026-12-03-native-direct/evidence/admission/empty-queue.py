import tempfile,os,asyncio,json,subprocess,pathlib,sys
import websockets
async def main():
 d=pathlib.Path(tempfile.mkdtemp(prefix='oax-step4admission-'))
 os.chmod(d,0o700)
 log=(d/'server.log').open('w')
 proc=subprocess.Popen(['codex','-c','model_provider="probe"','-c','model_providers.probe.name="probe"','-c','model_providers.probe.base_url="http://127.0.0.1:1/v1"','-c','model_providers.probe.wire_api="responses"','app-server','--listen','unix://'+str(d/'app.sock')],env=dict(os.environ,CODEX_HOME=str(d),HOME=str(d)),cwd=d,stdout=log,stderr=log)
 def event(m):
  p=m.get('params',{});t=p.get('turn',{});i=p.get('item',{})
  if m.get('method') in ('turn/started','turn/completed','item/started','item/completed','thread/queue/changed','thread/status/changed','thread/settings/updated'):print('EVENT',m['method'],t.get('id',p.get('turnId')),i.get('type'),i.get('clientId'),str(i.get('content',''))[:140],p.get('status'),flush=True)
 async def con():
  ws=await websockets.unix_connect(str(d/'app.sock'))
  await ws.send(json.dumps(dict(id=1,method='initialize',params=dict(clientInfo=dict(name='codex_cli_rs',version='0.173.0'),capabilities=dict(experimentalApi=True)))))
  await ws.recv()
  await ws.send(json.dumps(dict(method='initialized',params={})));return ws
 async def rpc(ws,m,p):
  await ws.send(json.dumps(dict(id=123,method=m,params=p)))
  while True:
   r=json.loads(await ws.recv())
   if r.get('id')==123:
    if 'error' in r:print(m,'ERROR',r['error'],flush=True);return {}
    return r['result']
   event(r)
 try:
  for _ in range(120):
   if (d/'app.sock').exists():break
   await asyncio.sleep(.1)
  a,b=await con(),await con()
  started=await rpc(a,'thread/start',dict(cwd=str(d),model='gpt-5',approvalPolicy='never',sandbox='read-only'))
  tid=started['thread']['id']
  print('INITIAL',started['thread']['status'],{k:started.get(k) for k in ('model','reasoningEffort','sandbox','approvalPolicy')},flush=True)
  print('updatefresh', await rpc(a,'thread/settings/update',dict(threadId=tid,model='gpt-5',effort='high')),flush=True)
  print('thread',tid,flush=True)

  def inp(txt):return [dict(type='text',text=txt)]
  q=await rpc(a,'thread/queue/add',dict(threadId=tid,input=inp('cold queue marker'),clientUserMessageId='coldqueue'))
  qid=q['queuedSubmission']['id'];print('cold qid',qid)
  print('cold qstart',await rpc(a,'thread/queue/start',dict(threadId=tid,queuedSubmissionId=qid)))
  print('cold list',await rpc(a,'thread/queue/list',dict(threadId=tid)))
  for n in range(3):
   await asyncio.sleep(1)
   print('cold read',n,(await rpc(a,'thread/read',dict(threadId=tid,includeTurns=True))).get('thread',{}).get('turns',[]))
 finally:
  proc.kill();proc.wait(timeout=10)
asyncio.run(main())
