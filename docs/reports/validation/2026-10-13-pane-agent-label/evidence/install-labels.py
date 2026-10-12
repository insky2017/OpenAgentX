#!/usr/bin/env python3
"""Scoped CLI install and exact-window display update; never starts a task/service."""
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess

ROOT = Path('/home/sky/work/touzi/OneAxe/steadyflow/OpenAgentX')
OUT = Path(__file__).resolve().parent
OLD = '4c448f6e7cdf94ccc4ad1c0c6e5de61ee4a4c3f86d70affa12dda009d5166f39'
NEW = 'b21551dde2d8b1f68e570392c6baff552cff8ab4b6fbba15bf7bbe85fcdc58da'
TARGETS = {'openagentx': ('@8', '%11'), 'oneaxe-voice': ('@11', '%17'),
           'rhythm': ('@28', '%55'), 'pay-service': ('@27', '%54'),
           'quote-service': ('@3', '%3'), 'identity-service': ('@30', '%60')}
os.umask(0o077)

def run(*args):
    return subprocess.check_output(args, text=True, timeout=20).strip()

def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()

def save(name, data):
    with (OUT / name).open('x') as f:
        json.dump(data, f, ensure_ascii=False, indent=2)
        f.write('\n')

def identity(agent, window, pane):
    actual = run('tmux', 'display-message', '-p', '-t', pane,
                 '#{session_name}|#{window_id}|#{pane_id}|#{pane_index}|#{window_name}|#{@openagentx_managed}|#{@openagentx_agent_id}')
    assert actual == f'OAX|{window}|{pane}|0|{agent}|1|{agent}', actual

def all_windows():
    rows = run('tmux', 'list-panes', '-a', '-F', '#{window_id}|#{pane_id}|#{pane_pid}').splitlines()
    windows = sorted({row.split('|')[0] for row in rows})
    result = {'panes': sorted(rows), 'options': {}}
    targets = {pair[0] for pair in TARGETS.values()}
    for window in windows:
        options = run('tmux', 'show-options', '-w', '-t', window).splitlines()
        # Runtime may legitimately change activity while this display-only update runs.
        ignored = {'@oax_state', 'pane-border-format'} if window in targets else set()
        stable = '\n'.join(line for line in options if line.split(' ', 1)[0] not in ignored)
        result['options'][window] = hashlib.sha256(stable.encode()).hexdigest()
    result['global_options_sha256'] = hashlib.sha256(run('tmux', 'show-options', '-gw').encode()).hexdigest()
    return result

installed = Path('/home/sky/.local/bin/openagentx')
candidate = OUT / 'candidate/openagentx'
assert installed.is_file() and not installed.is_symlink()
assert sha(installed) == OLD and sha(candidate) == NEW
before = json.loads((OUT / 'before.json').read_text())
old_labels = {}
for agent, (window, pane) in TARGETS.items():
    identity(agent, window, pane)
    old_labels[window] = run('tmux', 'show-options', '-wqv', '-t', window, 'pane-border-format')
    assert old_labels[window] == 'Codex 受管原生终端 · 后台 Worker 独立运行'
    assert run('tmux', 'show-options', '-wqv', '-t', window, 'pane-border-status') == 'top'
all_before = all_windows()
save('all-windows-before.json', all_before)
backup = OUT / 'previous-openagentx'
assert not backup.exists()
shutil.copy2(installed, backup)
stage = installed.with_name('.openagentx-pane-label-stage')
assert not stage.exists()
shutil.copyfile(candidate, stage)
stage.chmod(0o755)
assert sha(stage) == NEW
changed = []
try:
    os.replace(stage, installed)
    for agent, (window, pane) in TARGETS.items():
        identity(agent, window, pane)
        run('tmux', 'set-option', '-w', '-t', window, 'pane-border-format', f'OAX · {agent} · Codex 原生终端')
        changed.append((agent, window, pane))
except Exception:
    for agent, window, pane in reversed(changed):
        identity(agent, window, pane)
        run('tmux', 'set-option', '-w', '-t', window, 'pane-border-format', old_labels[window])
    shutil.copyfile(backup, stage)
    stage.chmod(0o755)
    os.replace(stage, installed)
    raise

labels = {}
for agent, (window, pane) in TARGETS.items():
    identity(agent, window, pane)
    labels[agent] = run('tmux', 'display-message', '-p', '-t', pane, '#{E:pane-border-format}')
    assert labels[agent] == f'OAX · {agent} · Codex 原生终端'
all_after = all_windows()
save('all-windows-after.json', all_after)
spec = importlib.util.spec_from_file_location('snapshot', ROOT / 'scripts/validation/terminal_overview_snapshot.py')
snapshot = importlib.util.module_from_spec(spec)
spec.loader.exec_module(snapshot)
after = snapshot.capture(Path('/home/sky/.openagentx'), '/home/sky/tools/go/bin/go')
continuity = snapshot.compare(before, after)
save('after.json', after)
result = {'installed_binary_sha256': sha(installed), 'labels': labels,
          'all_window_panes_and_other_options_unchanged': all_before == all_after,
          'continuity': continuity, 'restarted_services': [], 'model_tasks_dispatched': 0}
result['pass'] = result['installed_binary_sha256'] == NEW and all_before == all_after and continuity['pass']
save('installation-result.json', result)
print(json.dumps(result, ensure_ascii=False))
raise SystemExit(0 if result['pass'] else 1)
