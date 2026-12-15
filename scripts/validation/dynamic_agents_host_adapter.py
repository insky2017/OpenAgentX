#!/usr/bin/python3
"""Private service transport for dynamic_agents_e2e, running real Workers.

No call reaches the host systemd manager. tmux always uses the named private
server, and refuses nested selectors. Paths are supplied only in a private file.
"""
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys

cfg=json.loads(Path(os.environ['OAX_DYNAMIC_HOST_CONTEXT']).read_text())
root=Path(cfg['root']);name=Path(sys.argv[0]).name;args=sys.argv[1:]
record={'tool':name,'argv':args,'boundary':'private transport; real child processes'}
with (root/'host-commands.jsonl').open('a') as out:out.write(json.dumps(record)+'\n')
if name=='tmux':
    if '-L' in args or '-S' in args:raise SystemExit('explicit tmux selector forbidden inside fixture adapter')
    os.execv('/usr/bin/tmux',['/usr/bin/tmux','-f','/dev/null','-L',cfg['tmux_name'],*args])
if name!='systemctl' or len(args)<2 or args[0]!='--user':raise SystemExit('host service command denied')
if args==['--user','daemon-reload']:raise SystemExit(0)
if len(args)<3 or not re.fullmatch(r'openagentx-worker@(?:v-dynamic-[0-9a-f]{8}|v-open)\.service',args[2]):
    raise SystemExit('non-fixture service denied')
agent=args[2].removeprefix('openagentx-worker@').removesuffix('.service')
config=Path(cfg['profile'])/'workers'/f'{agent}.yaml'
if args[1]=='show':
    properties={
        'LoadState':'loaded',
        'Environment':'OPENAGENTX_CODEX_SHARED_DAEMON='+os.environ.get('OPENAGENTX_CODEX_SHARED_DAEMON','0'),
        'ExecStart':'{ path='+cfg['binary']+' ; argv[]='+cfg['binary']+' worker run --config '+str(config)+' ; }',
        'WorkingDirectory':cfg['home'],
        'EnvironmentFiles':str(config.with_suffix('.env'))+' (ignore_errors=yes)',
        'ActiveState':'active' if (root/(agent+'.pid')).exists() else 'inactive',
    }
    prop=next((x.removeprefix('--property=') for x in args if x.startswith('--property=')),None)
    if prop not in properties:raise SystemExit('unsupported service property')
    print(properties[prop]);raise SystemExit(0)
if args[1]=='start' and len(args)==3:
    once = root / (agent + '.fail-start-once')
    if once.is_file():
        once.unlink()
        raise SystemExit('isolated first start failure')
    if os.getenv('OAX_DYNAMIC_FAIL_START') == agent:raise SystemExit('isolated start failure')
    if (root/(agent+'.pid')).exists():raise SystemExit('duplicate private worker start denied')
    env=dict(os.environ)
    if config.with_suffix('.env').exists():
        for line in config.with_suffix('.env').read_text().splitlines():
            if line.strip() and not line.lstrip().startswith('#'):
                fields=shlex.split(line)
                if len(fields)!=1 or '=' not in fields[0]:raise SystemExit('invalid environment file')
                key,value=fields[0].split('=',1);env[key]=value
    with (root/(agent+'.stdout')).open('wb') as stdout,(root/(agent+'.stderr')).open('wb') as stderr:
        child=subprocess.Popen([cfg['binary'],'worker','run','--config',str(config)],env=env,cwd=cfg['home'],
                               stdin=subprocess.DEVNULL,stdout=stdout,stderr=stderr,start_new_session=True)
    (root/(agent+'.pid')).write_text(str(child.pid))
    starttime=Path(f'/proc/{child.pid}/stat').read_text().rsplit(')',1)[1].split()[19]
    with (root/'host-processes.jsonl').open('a') as out:
        out.write(json.dumps({'pid':child.pid,'starttime':starttime,'agent':agent})+'\n')
    raise SystemExit(0)
if args[1]=='is-active':
    pidfile=root/(agent+'.pid')
    if pidfile.exists() and Path('/proc',pidfile.read_text()).exists():print('active');raise SystemExit(0)
    print('inactive');raise SystemExit(3)
raise SystemExit('private service operation denied')
