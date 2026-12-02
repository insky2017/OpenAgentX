import json,http.cookiejar,urllib.request,sys
from pathlib import Path
root=Path('.validation-private/fixture')
url=json.loads((root/'handoff.json').read_text())['url']
jar=http.cookiejar.CookieJar();client=urllib.request.build_opener(urllib.request.ProxyHandler({}),urllib.request.HTTPCookieProcessor(jar))
req=urllib.request.Request(url+'/api/auth/v1/login',data=json.dumps(dict(username='owner',password=(root/'password').read_text())).encode(),headers={'Content-Type':'application/json'})
client.open(req).read()
def get(path):
 req=urllib.request.Request(url+path,headers={'Cookie':'; '.join(c.name+'='+c.value for c in jar)})
 return json.load(client.open(req))
if __name__=='__main__':
 task=get('/api/observe/v1/tasks/'+(root/'baseline-task').read_text())
 print({k: task['task'].get(k) for k in ('status','error','result')})
 for r in task['run_attempts']: print(r['status'],str(r.get('turn_result',{}).get('error',''))[:200])
 print([(a['id'],a['readiness']) for a in get('/api/observe/v1/overview')['agents']])
