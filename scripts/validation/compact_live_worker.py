#!/usr/bin/env python3
"""Compact a fresh private DB with a real online Codex Worker and offline domain.

Reuses the real daemon/identity/Codex setup; only the model upstream and host
service manager are deterministic private fixtures. No production path is used.
"""
import argparse
from contextlib import closing
import hashlib
import json
from pathlib import Path
import shutil
import sqlite3
import subprocess
import sys
import time

import dynamic_agents_e2e
import rollout_real_process
from rollout_real_process import digest


def execute(a, s, daemon, worker, api, wait, settle, save, require):
    root = s.root
    profile = Path(s.env['OPENAGENTX_HOME'])
    installed = Path(s.env['HOME']) / '.local/bin'
    package, web = a.rollout_package, root / 'installed-web'
    supervisor = root / 'supervisor'
    supervisor.mkdir(mode=0o700)
    (supervisor / 'control').mkdir(mode=0o700)
    adapter = root / 'private-systemctl'
    subprocess.run([sys.executable, str(a.repo / 'tests/operations/test_oax_rollout.py'),
                    '--materialize-adapter', str(adapter), str(supervisor)], check=True, timeout=15)
    verifier = profile / 'operations/verify_agent_readiness.py'
    verifier.parent.mkdir(mode=0o700, exist_ok=True)
    shutil.copyfile(package / 'verify_agent_readiness.py', verifier)
    verifier.chmod(0o700)
    shutil.copyfile(package / 'oax-rollout', installed / 'oax-rollout')
    (installed / 'oax-rollout').chmod(0o700)
    units = {
        'openagentx.service': {'argv': [str(installed / 'openagentx'), 'serve', '--db', str(profile / 'data/openagentx.db'), '--socket', str(s.socket), '--http-addr', f'127.0.0.1:{s.port}', '--web-dir', str(web)], 'ready_socket': str(s.socket)},
        'openagentx-worker@orchestrator.service': {'argv': [str(installed / 'openagentx'), 'worker', 'run', '--config', str(profile / 'workers/orchestrator.yaml')]},
    }
    for name, spec in units.items():
        spec.update(cwd=str(root), env=s.env, log_file=str(root / (name + '.log')))
    config = supervisor / 'control.json'
    config.write_text(json.dumps({'process_commands': units}))
    config.chmod(0o600)
    for name, process in zip(units, (daemon, worker)):
        ticks = int(Path(f'/proc/{process.pid}/stat').read_text().rsplit(')', 1)[1].split()[19])
        state = supervisor / 'control' / (name + '.json')
        state.write_text(json.dumps({'active': True, 'pid': process.pid, 'start_ticks': ticks, 'generation': 1, 'started': time.monotonic_ns()}))
        state.chmod(0o600)
    deny = root / 'deny-systemd-run'
    deny.write_text('#!/bin/sh\nexit 97\n')
    deny.chmod(0o700)
    managed_operator_thread = json.loads((profile / 'workers/codex/orchestrator/state.json').read_text())['thread_id']
    base = [sys.executable, str(package / 'oax-rollout'), '--home', str(profile), '--bin-dir', str(installed), '--socket', str(s.socket), '--database', str(profile / 'data/openagentx.db'), '--web-dir', str(web), '--http-url', f'http://127.0.0.1:{s.port}', '--state-dir', str(root / 'receipts'), '--backup-dir', str(root / 'backups'), '--verifier', str(verifier), '--systemctl', str(adapter), '--systemd-run', str(deny), '--operator-thread', managed_operator_thread, '--drain-timeout', '0s', '--readiness-timeout', '90s', '--service-timeout', '30s', '--compact-timeout', '5m', '--detached-child', '--json', '--compact-journal']
    database = profile / 'data/openagentx.db'
    runtime = profile / 'workers/codex/orchestrator/state.json'

    def tasks():
        result = {}
        with closing(sqlite3.connect(database.as_uri() + '?mode=ro', uri=True)) as db:
            for table in ('tasks', 'run_attempts'):
                rows = db.execute('SELECT * FROM ' + table + ' ORDER BY rowid').fetchall()
                result[table] = {'rows': len(rows), 'sha256': hashlib.sha256(json.dumps(rows, separators=(',', ':'), default=str).encode()).hexdigest()}
        return result

    def states():
        return {name: json.loads((supervisor / 'control' / (name + '.json')).read_text()) for name in units}

    before = {'attach': api('/api/console/v1/attach?agent_id=orchestrator'), 'thread_id': json.loads(runtime.read_text())['thread_id'], 'tasks': tasks(), 'pids': {name: proc['pid'] for name, proc in states().items()}}
    try:
        child = subprocess.run(base, env=s.env, cwd=root, capture_output=True, text=True, timeout=360)
        receipt = json.loads(child.stdout)
        save('compact-live-command.json', {'argv': base, 'exit_code': child.returncode, 'receipt': receipt, 'stderr': child.stderr})
        after = api('/api/console/v1/attach?agent_id=orchestrator')
        save('compact-live-after-attach.json', {key: after.get(key) for key in ('worker_status', 'worker_instance_id', 'generation', 'backend_health', 'readiness')})
        require(child.returncode == 0 and receipt['status'] == 'succeeded', 'compact-live-success')
        require(receipt['original_online_agents'] == ['orchestrator'], 'compact-live-original-online-set')
        require(tasks() == before['tasks'], 'compact-live-no-task-or-run-replay')
        require(json.loads(runtime.read_text())['thread_id'] == before['thread_id'], 'compact-live-original-thread')
        require(after['worker_status'] == 'online' and after['readiness']['ready'] and after['readiness']['can_start_now'], 'compact-live-worker-ready')
        require(after['generation'] == before['attach']['generation'] + 1 and after['worker_instance_id'] != before['attach']['worker_instance_id'], 'compact-live-next-worker-generation')
        current = states()
        require(all(current[name]['pid'] != before['pids'][name] for name in units), 'compact-live-real-process-restarts')
        require(all(digest(Path('/proc') / str(value['pid']) / 'exe') == digest(package / 'openagentx') for value in current.values()), 'compact-live-running-candidate-artifacts')
        require(not (supervisor / 'control/openagentx-worker@offline-domain.service.json').exists(), 'compact-live-offline-domain-not-started')
        overview = api('/api/observe/v1/network-profiles')
        binding = next(b for b in overview['bindings'] if b['agent_id'] == 'orchestrator' and b['backend_id'] == 'codex')
        require(binding['desired_status'] == 'applied' and binding['applied_worker_id'] == after['worker_instance_id'] and binding['applied_generation'] == after['generation'] and binding['applied_binding_revision'] == binding['version'], 'compact-live-current-network-proof')
        with closing(sqlite3.connect(database.as_uri() + '?mode=ro', uri=True)) as db:
            released = db.execute("SELECT count(*) FROM event_journal WHERE aggregate_id=? AND event_type='worker.released'", (before['attach']['worker_instance_id'],)).fetchone()[0]
        require(released == 1, 'compact-live-formal-worker-release')
        task_id = api('/api/control/v1/tasks', {'target_agent_id': 'orchestrator', 'organization_id': 'default', 'dispatch_mode': 'coordinated', 'intent': 'query', 'content': 'Read fact.txt and reply with only its FACT value.'})['task_id']
        outcome = settle('orchestrator', task_id)
        require(outcome['task'].get('result', '').strip() == 'RESIDENT_INQUIRY_OK', 'compact-live-subsequent-real-task')
        require(json.loads(runtime.read_text())['thread_id'] == before['thread_id'], 'compact-live-subsequent-task-same-thread')
        save('compact-live-suite.json', {'status': 'PASS', 'candidate_sha256': digest(package / 'openagentx'), 'operator_thread': managed_operator_thread, 'before_tasks': before['tasks'], 'before_thread': before['thread_id'], 'before_generation': before['attach']['generation'], 'after_generation': after['generation'], 'before_pids': before['pids'], 'after_pids': {name: value['pid'] for name, value in current.items()}, 'network': {key: binding.get(key) for key in ('mode', 'version', 'policy_version', 'test_id', 'applied_worker_id', 'applied_generation', 'applied_binding_revision')}, 'subsequent_task_id': task_id})
    finally:
        cleanup = []
        for name in reversed(list(units)):
            stopped = subprocess.run([str(adapter), '--user', 'stop', name], env=s.env, capture_output=True, text=True, timeout=40)
            cleanup.append({'unit': name, 'exit_code': stopped.returncode})
        save('compact-live-cleanup.json', cleanup)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    for key in ('package', 'repo', 'root'):
        parser.add_argument('--' + key, type=Path, required=True)
    args = parser.parse_args()
    args.package = args.package.resolve()
    args.binary, args.web = args.package / 'openagentx', args.package / 'web'
    args.rollout_package, args.native_only = args.package, False
    args.codex = Path('/home/sky/.local/bin/codex')
    rollout_real_process.execute = execute
    dynamic_agents_e2e.main(args)
