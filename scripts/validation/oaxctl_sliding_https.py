#!/usr/bin/env python3
"""Exercise independent oaxctl processes against the opt-in real HTTPS harness."""
import concurrent.futures
import datetime
import http.cookiejar
import json
import os
from pathlib import Path
import subprocess
import sys

root=Path(__file__).resolve().parents[2]
directory=Path(sys.argv[1]).resolve()
server=json.loads((directory/'server.json').read_text())
if not server['url'].startswith('https://127.0.0.1:'): raise RuntimeError('isolated loopback required')
env=dict(os.environ, XDG_STATE_HOME=str(directory/'client-state'), XDG_CONFIG_HOME=str(directory/'client-config'),
         OAXCTL_URL=server['url'], OAXCTL_USER='owner', OAXCTL_PASSWORD='sliding-test-password',SSL_CERT_FILE=str(directory/'ca.pem'))
client=root/'clients/oaxctl'
state=directory/'client-state/oaxctl'
def run(*args):
    result=subprocess.run([str(client),*args],env=env,capture_output=True,text=True,timeout=45)
    if result.returncode: raise RuntimeError(f'{args[0]} failed ({result.returncode}): {result.stderr}')
    return result

def expiry():
    jar=http.cookiejar.MozillaCookieJar(str(state/'cookies.txt'));jar.load()
    cookie=next(item for item in jar if item.name=='openagentx_session')
    return cookie.value,cookie.expires

cases={}
run('login'); original,old=expiry()
run('whoami'); token,new=expiry()
assert token==original and new>old
cases['separate_process_renews_same_cookie']=True
stable_cookie_stat=(state/'cookies.txt').stat()
saved=json.loads((state/'session.json').read_text())
assert abs(datetime.datetime.fromisoformat(saved['absolute_expires_at'].replace('Z','+00:00')).timestamp()-new)<2
cases['cookie_and_session_metadata_persist']=True
with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
    list(pool.map(lambda _:run('agents','--json'),range(4)))
assert expiry()==(token,new)
cases['concurrent_processes_preserve_cookie_and_throttle']=True
run('get','/api/observe/v1/health')
assert expiry()==(token,new)
cases['health_does_not_extend']=True
current_cookie_stat=(state/'cookies.txt').stat()
assert (stable_cookie_stat.st_ino,stable_cookie_stat.st_mtime_ns)==(current_cookie_stat.st_ino,current_cookie_stat.st_mtime_ns)
cases['ordinary_queries_health_and_throttling_preserve_cookie_inode_mtime']=True
run('login'); replacement,finite=expiry()
assert replacement!=token and finite<new
run('whoami'); replacement2,renewed=expiry()
assert replacement2==replacement and renewed==new
cases['explicit_new_login_replaces_prior_identity']=True
assert all((state/name).stat().st_mode&0o777==0o600 for name in ['cookies.txt','session.json','session.lock'])
cases['private_atomic_state']=True
(directory/'oaxctl-result.json').write_text(json.dumps({'cases':cases,'processes':9,'transport':'real HTTPS; isolated SQLite'},indent=2))
print(json.dumps(cases))
