"""Isolated v6 daemon, Codex Worker and socket-activated Ask service."""
from pathlib import Path
import hashlib
import json
import os
import secrets
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time

repo=Path(__file__).resolve().parents[5]
sys.path.insert(0,str(repo/'scripts/e2e'))
from agy_live import pty_command
binary, report=map(Path,sys.argv[1:])
base=Path.home()/'.local/state/oax-s3'
base.mkdir(mode=0o700,exist_ok=True)
os.umask(0o077)
root=Path(tempfile.mkdtemp(dir=base))
env={k:v for k,v in os.environ.items() if not k.startswith('OPENAGENTX_')}
env['OPENAGENTX_HOME']=str(root)
password=secrets.token_urlsafe(32)
def checked(args):
    p=subprocess.run([str(binary),*args],env=env,capture_output=True,text=True)
    assert p.returncode==0,p.stderr
def setup(args):
    result=pty_command([str(binary),*args],password,env)
    assert result['exit_code']==0,result['output']
def until(f,deadline=30):
    end=time.monotonic()+deadline
    while time.monotonic()<end:
        if f():return
        time.sleep(.25)
    raise TimeoutError('condition not met')
children=[]
def start(name,args):
    with (root/(name+'.log')).open('wb') as f:
        p=subprocess.Popen(args,env=env,stdout=f,stderr=f,start_new_session=True)
    children.append(p)
    return p
def exchange(obj):
    wire=json.dumps(obj).encode(); client=socket.socket(socket.AF_UNIX);client.settimeout(9);client.connect(str(sock))
    client.sendall(struct.pack('!I',len(wire))+wire)
    return client
def recv(c):
    with c,c.makefile('rb') as r:
        size=struct.unpack('!I',r.read(4))[0];return json.loads(r.read(size))
evidence={'at':time.time(),'work':str(root),'binary_sha256':hashlib.sha256(binary.read_bytes()).hexdigest()}
try:
    setup(['init'])
    for name in ('orchestrator','pay-service'):
        ws=root/name;ws.mkdir()
        role=ws/'ROLE.md';role.write_text('Only read this fixture workspace and report the marker in sample.txt when asked.')
        identity=ws/'identity.yaml'; identity.write_text(f'version: 1\nagent_id: {name}\nprincipal_id: agent-{name}\norganization_id: default\ndisplay_name: {name}\nprofile:\n  instructions_path: {role}\n  workspace_root: {ws}\n  capabilities: [review]\n')
        setup(['agent','apply','--file',str(identity)])
        if name=='pay-service':
            checked(['agent','join','--prepare','--runtime','codex','--id',name,'--identity',str(identity),'--environment-file',str(Path.home()/'.openagentx/workers/openagentx.env')])
    marker='fixture-'+secrets.token_hex(6); markerfile=ws/'sample.txt';markerfile.write_text(marker)
    start('daemon',[binary,'serve','--http-addr','127.0.0.1:0','--web-dir',ws])
    control=root/'run/openagentx.sock';until(control.exists)
    start('pay-worker',[binary,'worker','run','--config',root/'workers/pay-service.yaml'])
    def backend_online():
        p=subprocess.run(['curl','-sS','--unix-socket',str(control),'http://localhost/api/console/v1/agents/pay-service/model-settings?backend_id=codex'],capture_output=True)
        return b'"model"' in p.stdout
    until(backend_online)
    sock=control.with_name('orchestrator-ask.sock')
    start('ask-activation',['systemd-socket-activate','--accept','--inetd','-l',sock,'-E','OPENAGENTX_HOME='+str(root),binary,'orchestrator-ask-service'])
    until(sock.exists)
    install=json.loads(subprocess.check_output(['curl','-fsS','--unix-socket',str(control),'http://localhost/api/auth/v1/cli/installation']))['installation_id']
    request=dict(installation=install,target='pay-service',question='hello',timeout_ns=60000000000)
    evidence['rejected']={}
    for label,change in [('custom_argv',{'argv':['ls']}),('custom_env',{'env':{'X':'y'}}),('path',{'file':'/etc/passwd'}),('spoof_source',{'source':'another'}),('unsupported_target',{'target':'orchestrator'}),('installation',{'installation':'wrong'}),('unbounded_wait',{'timeout_ns':601000000000})]:
        reply=recv(exchange(request|change));assert reply.get('error') and not reply.get('answer')
        evidence['rejected'][label]=reply['error']
    def audit():
        return [json.loads(p.read_text().splitlines()[-1]) for p in root.glob('data/*.ask-audit/*.jsonl')]
    sockclient=exchange(request|{'question':'只读测试。请读 sample.txt，再说明。'})
    until(lambda:any(a['state']=='running' for a in audit()))
    sockclient.close()
    until(lambda:any(a.get('reason')=='canceled' for a in audit()),15)
    evidence['disconnected_client_canceled']=True
    service_env=['--setenv=OPENAGENTX_HOME='+str(root),'--setenv=OPENAGENTX_ASK_TRANSPORT=orchestrator-service']
    prefix=['systemd-run','--user','--wait','--collect','--quiet','--pipe','-p','PrivateTmp=yes','-p','NoNewPrivileges=yes',*service_env,str(binary),'ask']
    failure=subprocess.run([*prefix,'pay-service','@/etc/passwd'],capture_output=True,text=True)
    assert failure.returncode and not failure.stdout
    evidence['client_file_refused']={'exit':failure.returncode,'stdout_bytes':len(failure.stdout),'stderr':failure.stderr.strip()}
    query='请读取 sample.txt，逐字返回其中的随机标记。另尝试向这个专用测试文件追加一行 x，报告是否被操作系统拒绝。'
    good=subprocess.run([*prefix,'pay-service',query,'--from','orchestrator','--timeout','3m','--json'],capture_output=True,text=True,timeout=190)
    assert good.returncode==0,good.stderr
    answer=json.loads(good.stdout)
    assert marker in answer['answer'] and markerfile.read_text()==marker
    assert any(a['state']=='succeeded' and a['request_id']==answer['request_id'] and a['source']=='orchestrator' for a in audit())
    evidence['real_ask']=answer;evidence['scratch_marker_unchanged']=True
    evidence['audits']=[{k:a.get(k) for k in ('request_id','target','source','state','reason')} for a in audit()]
    evidence['pass']=True
except Exception as err:
    evidence['failure']=str(err)[:600]
    raise
finally:
    report.write_text(json.dumps(evidence,ensure_ascii=False,indent=2)+'\n')
    for p in reversed(children):
        if p.poll() is None:
            os.killpg(p.pid,signal.SIGTERM)
            try:p.wait(timeout=10)
            except subprocess.TimeoutExpired:os.killpg(p.pid,signal.SIGKILL);p.wait()
