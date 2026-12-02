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
  tid=(await rpc(a,'thread/start',dict(cwd=str(d),model='gpt-5',approvalPolicy='never',sandbox='read-only')))['thread']['id']
  print('thread',tid,flush=True)

  def inp(txt):return [dict(type='text',text=txt)]
  start=await rpc(a,'turn/start',dict(threadId=tid,input=inp('foreground marker')))
  print('front',start['turn']['id'],flush=True)
  await asyncio.sleep(1)
  await rpc(b,'thread/resume',dict(threadId=tid,excludeTurns=True))
  q=await rpc(b,'thread/queue/add',dict(threadId=tid,input=inp('queue marker'),clientUserMessageId='oax-run-probe'))
  print('add',q,flush=True)
  qid=q.get('queuedSubmission',{}).get('id','unknown')
  print('qstartbusy',await rpc(b,'thread/queue/start',dict(threadId=tid,queuedSubmissionId=qid)),flush=True)
  print('qlist',await rpc(b,'thread/queue/list',dict(threadId=tid)),flush=True)
  await rpc(a,'turn/interrupt',dict(threadId=tid,turnId=start['turn']['id']))
  await asyncio.sleep(2)
  print('qlist after front close',await rpc(b,'thread/queue/list',dict(threadId=tid)),flush=True)
  print('status after first', (await rpc(b,'thread/read',dict(threadId=tid,includeTurns=False)))['thread']['status'],flush=True)
  q2=await rpc(b,'thread/queue/add',dict(threadId=tid,input=inp('another queue marker'),clientUserMessageId='oax-run-probe2'))
  print('add2',q2,flush=True)
  print('qstartidle',await rpc(b,'thread/queue/start',dict(threadId=tid,queuedSubmissionId=q2.get('queuedSubmission',{}).get('id','unknown'))),flush=True)
  await asyncio.sleep(1)
  print('qlist after idle',await rpc(b,'thread/queue/list',dict(threadId=tid)),flush=True)
 finally:
  proc.kill();proc.wait(timeout=10)
asyncio.run(main())
