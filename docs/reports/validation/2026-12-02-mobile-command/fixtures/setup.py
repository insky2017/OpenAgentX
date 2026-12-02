from pathlib import Path
import sys,os,types,json
p=Path.cwd();sys.path.insert(0,str(p/'scripts/e2e'))
from agy_live import Live,pty_command
root=p/'.validation-private'
os.umask(0o077)
a=types.SimpleNamespace(profile=str(root/'fixture'),evidence=str(root/'setup-trace'),proxy='http://127.0.0.1:7897',web=str(p/'web/dist'),commit='installed-v6',binary=str(Path.home()/'.local/bin/openagentx'),model='gemini-4-carbon-low',no_capture=True)
l=Live(a);l.aid='orchestrator';l.setup()
for agent in ('quote-service','pay-service','identity-service','openagentx','oneaxe-voice','rhythm'):
 workspace=l.root/agent;workspace.mkdir();(workspace/'ROLE.md').write_text('Isolated test worker')
 identity=workspace/'agent.yaml';identity.write_text(f'version: 1\nagent_id: {agent}\nprincipal_id: agent-{agent}\norganization_id: default\ndisplay_name: {agent}\nprofile:\n  instructions_path: {workspace}/ROLE.md\n  workspace_root: {workspace}\n  capabilities: [control-plane-testing]\n')
 r=pty_command([a.binary,'agent','apply','--file',str(identity)],l.password,l.env);assert r['exit_code']==0, r['output'][-250:]
 if agent!='quote-service': continue
 cfg=workspace/'worker.yaml';cfg.write_text(f'''version: 1
agent_id: {agent}
transport: unix
unix_socket: {l.socket}
heartbeat_interval: 5s
mailbox_wait: 5s
control_wait: 5s
network_materialization_dir: {workspace}/network
runtime_backends:
  - backend_id: primary
    adapter_id: fake
    options:
      model: fake-model
      result: "已收到补充，记录已更新。"
      result_status_sequence: [waiting_input, succeeded, succeeded, succeeded, succeeded, succeeded]
      provider_session_id: isolated-quote-session
      output_sequence: ["请补充统计日期。", "补充日期已收到。", "记录已更新。", "校验通过。", "已完成。", "已完成。"]
''');l.start('quote-worker',[a.binary,'worker','run','--config',str(cfg)])
 w=l.wait(lambda:next((w for w in l.api('/api/observe/v1/overview').get('workers',[]) if w['agent_id']==agent),None))
 meta={'worker_instance_id':w['worker_instance_id'],'generation':w['generation']}
 test=l.api('/api/control/v1/network-bindings/mode/tests',dict(meta,agent_id=agent,backend_id='primary',mode='inherit'))['receipt']['test_id']
 l.wait(lambda:any(t['test_id']==test and t['state']=='succeeded' for t in l.api('/api/observe/v1/network-profiles').get('mode_tests',[])))
 l.api('/api/control/v1/network-bindings/mode/publish',dict(meta,test_id=test))
print('fixture ready',l.url)
