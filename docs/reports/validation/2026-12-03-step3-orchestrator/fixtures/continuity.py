import hashlib
import json
import subprocess
import sys
from pathlib import Path
from datetime import datetime, timezone

def call(*args):
    return subprocess.check_output(args,text=True).strip()
state=Path.home()/'.openagentx'
agents=['identity-service','oneaxe-voice','openagentx','quote-service','pay-service','rhythm','orchestrator']
units=['openagentx.service']+['openagentx-worker@'+a+'.service' for a in agents]
result={'at':datetime.now(timezone.utc).isoformat(),'units':{},'threads':{},'oaxops':{}}
for unit in units:
    rows=dict(x.split('=',1) for x in call('systemctl','--user','show',unit,'-p','ActiveState','-p','MainPID','-p','ExecMainStartTimestampMonotonic','-p','InvocationID').splitlines())
    pid=int(rows['MainPID'])
    if pid:
        rows['exe_sha256']=hashlib.sha256(Path(f'/proc/{pid}/exe').read_bytes()).hexdigest()
    result['units'][unit]=rows
for a in agents:
    for p in (state/'workers/codex'/a).glob('*.json'):
        s=json.loads(p.read_text())
        if isinstance(s,dict) and s.get('thread_id'):
            result['threads'][a]=s['thread_id']
oax=Path.home()/'.local/state/oaxops/session.json'
value=json.loads(oax.read_text())
result['oaxops']['thread_id']=value.get('thread_id')
result['oaxops']['tmux']=call('tmux','list-panes','-t','OAX:oaxops','-F','#{pane_id} #{pane_pid} #{pane_current_path} #{pane_current_command}')
result['oaxops']['session_has_thread']=bool(value.get('thread_id'))
Path(sys.argv[1]).write_text(json.dumps(result,indent=2)+'\n')
