#!/usr/bin/env python3
"""Run on a private candidate only. Requires Python 3.12, mcp 1.26, Playwright,
pexpect, Chromium, Codex, Node and openssl. Example from the repository root:

python -B scripts/validation/mcp_e2e.py --binary /tmp/candidate/openagentx \
  --web /tmp/candidate/web/dist --codex /path/to/codex --node /path/to/node \
  --chromium /path/to/chrome --evidence /path/to/new-evidence-directory --router
"""
import argparse
import asyncio
from contextlib import asynccontextmanager
from datetime import datetime, timezone
from importlib.metadata import version
import json
import logging
import os
from pathlib import Path
import secrets
import tempfile
import time
import traceback

import httpx
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client
from playwright.async_api import async_playwright

from mcp_browser import authorize_pair, discover, web
from mcp_fixture import Fixture

PROTOCOL = '2025-11-25'
FACT = 'Read fact.txt and reply with only its FACT value.'
ANSWER = 'RESIDENT_INQUIRY_OK'
TOOLS = {'oax_list_maintainers', 'oax_get_maintainer', 'oax_list_tasks', 'oax_get_task', 'oax_wait_task',
         'oax_dispatch', 'oax_reply', 'oax_cancel_task', 'oax_review_task'}


def request(content=FACT, target='pay', intent='query'):
    return dict(content=content, target=target, intent=intent, idempotency_key=secrets.token_hex(16))


def command(task, **params):
    return dict(task_id=task['task_id'], expected_version=task['version'],
                idempotency_key=secrets.token_hex(16), **params)


@asynccontextmanager
async def session(app, f):
    async with httpx.AsyncClient(headers=app.headers(), verify=f.tls.client, trust_env=False, timeout=40) as http:
        async with streamable_http_client(app.resource, http_client=http) as (read, write, _):
            async with ClientSession(read, write) as client:
                intro = await client.initialize()
                assert intro.protocolVersion == PROTOCOL
                tools = {t.name: t for t in (await client.list_tools()).tools}
                assert tools.keys() == TOOLS | ({'oax_route'} if f.router else set())
                assert tools['oax_dispatch'].annotations.readOnlyHint is False
                assert all(t.inputSchema['additionalProperties'] is False for t in tools.values())

                async def call(name, expected=None, **params):
                    f.report['last_tool'] = name
                    reply = await client.call_tool('oax_'+name, params)
                    result = reply.structuredContent
                    assert type(result) is dict and json.loads(reply.content[0].text) == result
                    for private in (str(f.work), str(f.profile), 'MCP_PRIVATE_ROLE', 'fencing_token', 'session_token'):
                        assert private not in reply.content[0].text
                    assert reply.isError == (expected is not None)
                    if expected:
                        assert result['code'] == expected
                    return result
                yield call


async def wire(app, name, **params):
    """Only for transport checks where the HTTP status or missing bytes matter."""
    return await app.http.post('/mcp', headers={**app.headers(), 'MCP-Protocol-Version': PROTOCOL,
                               'Accept': 'application/json, text/event-stream'},
                               json={'jsonrpc': '2.0', 'id': 1, 'method': 'tools/call',
                                     'params': {'name': 'oax_'+name, 'arguments': params}})


async def settled(call, task_id, expected='succeeded'):
    task = await call('wait_task', task_id=task_id, timeout_seconds=30)
    assert not task['timed_out'] and task['status'] == expected
    if expected == 'succeeded':
        assert task['completion_basis'] == 'query_result_delivered'
    return task


def ledger(f, task, result):
    """Compare the MCP view to the ordinary read API plus a read-only Mailbox snapshot."""
    task_id = task['task_id']
    response = f.web.get('/api/observe/v1/tasks/'+task_id)
    f.report['ledger_read_status'] = response.status_code
    assert response.status_code == 200
    detail = response.json()
    row = detail['task']
    assert row['id'] == task_id and row['target_agent_id'] == task['target']
    assert row['version'] == task['version'] and row['status'] == task['status']
    assert row['result'] == task['result'] == result and row['completion_basis'] == task['completion_basis']
    run, = detail['run_attempts']
    assert run['status'] == 'succeeded' and run['run_id'] == task['run_id']
    assert run['version'] == task['run_version'] and run['model'] == 'gpt-6-astra'
    events = [event['event_type'] for event in detail['events']]
    assert {'task.created', 'task.running', 'task.settled', 'task.mcp_command'} <= set(events)
    assert events.count('run_attempt.running') == 1
    assert task['execution']['execution_confirmed'] and task['execution']['last_activity_at']
    assert task['delivery']['final_reply_received'] and not task['delivery']['result_truncated']
    mail = f.rows('SELECT kind,state FROM mailbox_items WHERE task_id=?', task_id)
    assert mail == [{'kind': 'task', 'state': 'accepted'}]
    assert f.rows("SELECT version FROM session_bindings WHERE agent_id=? AND state='active'", task['target'])
    origin = f.rows('SELECT operation, principal_id FROM mcp_commands WHERE task_id=? AND is_creation=1', task_id)
    assert len(origin) == 1 and origin[0]['principal_id']
    return dict(task_id=task_id, version=row['version'], target=task['target'], status=row['status'],
                completion_basis=row['completion_basis'], run_id=run['run_id'], run_status=run['status'],
                result=result, worker=run['worker_instance_id'], generation=run['worker_generation'],
                mail=mail, origin=origin, events=[e for e in events if e.startswith('task.')])


async def direct(f, a, b, check):
    async with session(a, f) as first, session(b, f) as second:
        check('sdk_initialize_and_list', protocol=PROTOCOL, sdk=version('mcp'), clients=2)
        page = await first('list_maintainers', limit=1)
        rest = await first('list_maintainers', cursor=page['next_cursor'])
        assert len(page['maintainers']) == 1
        ids = {row['agent_id'] for row in page['maintainers'] + rest['maintainers']}
        assert ids == {'pay', 'offline', 'orchestrator'}
        pay = await second('get_maintainer', agent_id='pay')
        assert pay['ready'] and pay['can_start_now'] and pay['summary'] == 'E2E pay service'
        assert pay['capabilities'] == ['coding']
        assert not (await second('get_maintainer', agent_id='offline'))['ready']
        await first('dispatch', 'NOT_READY', **request(target='offline'))
        await first('dispatch', 'UNAVAILABLE', **request(target='auto'))
        assert not (await first('list_tasks'))['tasks'] and not f.model.records
        check('directory_no_model_or_task', maintainers=sorted(ids))

        args = request()
        receipt = await first('dispatch', **args)
        assert receipt['target'] == 'pay'
        assert (await first('dispatch', **args)) == receipt
        await first('dispatch', 'IDEMPOTENCY_CONFLICT', **dict(args, content='QUEUE_FINISHED'))
        one = await settled(second, receipt['task_id'])
        check('cross_client_read', **ledger(f, one, ANSWER))
        clone = await second('dispatch', **args)
        assert clone['task_id'] != one['task_id']
        await settled(first, clone['task_id'])
        check('independent_keys', first=one['task_id'], second=clone['task_id'])

        follow = command(one, content='QUEUE_FINISHED')
        await second('reply', 'STALE_VERSION', **dict(follow, expected_version=one['version']-1))
        linked = await second('reply', **follow)
        assert linked['new_task'] and linked['parent_task_id'] == one['task_id'] != linked['task_id']
        assert await second('reply', **follow) == linked
        two = await settled(first, linked['task_id'])
        assert two['parent_task_id'] == one['task_id']
        original = await second('get_task', task_id=one['task_id'])
        assert original['child_task_ids'] == [two['task_id']] and original['version'] == one['version']
        check('terminal_reply_cas_replay', **ledger(f, two, 'QUEUE_FINISHED'))
        by_source = await second('list_tasks', source=a.id, status='succeeded', target='pay')
        assert [r['task_id'] for r in by_source['tasks']] == [one['task_id']]
        first_page = await first('list_tasks', limit=2)
        second_page = await first('list_tasks', cursor=first_page['next_cursor'])
        assert [r['task_id'] for r in first_page['tasks']+second_page['tasks']] == [two['task_id'], clone['task_id'], one['task_id']]
        check('task_page_target_status_source')

        effect = request('MCP_EFFECT', intent='mutation')
        f.tls.drop = effect['idempotency_key']
        try:
            await wire(a, 'dispatch', **effect)
            raise AssertionError('expected dropped response')
        except httpx.TransportError:
            assert f.tls.dropped.is_set()
        finally:
            f.tls.drop = None
        recovered = await first('dispatch', **effect)
        change = await settled(second, recovered['task_id'], 'uncertain')
        assert change['run_status'] == 'succeeded' and not change['completion_basis']
        assert (f.work/'pay/effect.txt').read_bytes() == b'one\n'
        check('lost_response_mutation_once', **ledger(f, change, ANSWER))
        review = command(change, decision='accepted', run_id=change['run_id'],
                         run_version=change['run_version'], note='one line independently observed')
        accepted = await second('review_task', **review)
        assert accepted == await second('review_task', **review)
        reviewed = await first('get_task', task_id=change['task_id'])
        assert reviewed['version'] == change['version']+1 and reviewed['status'] == 'uncertain'
        assert reviewed['review']['decision'] == 'accepted'
        check('cross_client_review_once', **ledger(f, reviewed, ANSWER))
        return effect, recovered


async def measure_progress(f, a, b, check):
    """Hold back only the loopback provider. Observe real Codex turns over TLS."""
    samples = []
    async with session(a, f) as first, session(b, f) as second:
        for i in range(20):
            f.model.waiting.clear()
            f.model.release.clear()
            receipt = await first('dispatch', **request('MCP_HOLD %d' % i))
            task_id = receipt['task_id']
            try:
                assert await asyncio.to_thread(f.model.waiting.wait, 12)
                at = time.monotonic()
                progress = await second('wait_task', task_id=task_id, timeout_seconds=5,
                                        return_on_progress=True, after_activity_sequence=0)
                observed = datetime.now(timezone.utc)
                delay = time.monotonic() - at
                assert progress['wait_reason'] == 'progress' and progress['run_status'] == 'running'
                assert progress['execution']['execution_confirmed'] and not progress['delivery']['has_result']
                run_id = progress['run_id']
                row, = f.rows("SELECT created_at FROM event_journal WHERE aggregate_type='run_attempt' "
                              "AND aggregate_id=? AND event_type='run_attempt.running'", run_id)
                # The server stamps this inside the write transaction, before COMMIT.
                published = datetime.fromisoformat(row['created_at'])
                age = (observed - published).total_seconds()
                assert 0 <= age
                samples.append(dict(task_id=task_id, run_id=run_id, provider_to_read_ms=round(delay*1000, 3),
                                    journal_stamp_to_read_ms=round(age*1000, 3)))
            finally:
                f.model.release.set()
            done = await settled(second, task_id)
            assert done['run_id'] == run_id
            ledger(f, done, 'QUEUE_FINISHED')
    assert len({s['run_id'] for s in samples}) == len(samples)
    p95 = {key: sorted(s[key] for s in samples)[18] for key in ('journal_stamp_to_read_ms', 'provider_to_read_ms')}
    check('progress_latency', samples=samples, p95=p95)
    assert p95['journal_stamp_to_read_ms'] < 2000


async def controls(f, a, b, page, check):
    async with session(a, f) as first, session(b, f) as second:
        busy = await first('dispatch', **request('MCP_HOLD'))
        assert await asyncio.to_thread(f.model.waiting.wait, 12)
        observed_at = time.monotonic()
        progress = await second('wait_task', task_id=busy['task_id'], timeout_seconds=5,
                                return_on_progress=True, after_activity_sequence=0)
        latency = time.monotonic()-observed_at
        assert progress['wait_reason'] == 'progress' and progress['run_status'] == 'running'
        assert progress['execution']['execution_confirmed'] and progress['execution']['last_activity_at']
        assert not progress['delivery']['has_result']
        by_id = await first('get_task', task_id=busy['task_id'])
        item = next(item for item in (await second('list_tasks'))['tasks'] if item['task_id']==busy['task_id'])
        live = f.web.get('/api/observe/v1/tasks/'+busy['task_id']).json()
        run, = live['run_attempts']
        assert run['status'] == by_id['run_status'] == item['run_status'] == 'running'
        assert run['run_id'] == by_id['run_id'] == item['run_id'] == progress['run_id']
        assert sum(e['event_type']=='run_attempt.running' for e in live['events']) == 1
        check('confirmed_running_across_clients', task=busy['task_id'], run=run['run_id'],
              phase=progress['execution']['phase'], model_request_to_progress_ms=round(latency*1000,2))
        timed = await second('wait_task', task_id=busy['task_id'], timeout_seconds=2)
        assert timed['timed_out'] and timed['status'] == 'running' and timed['run_id']==run['run_id']
        target = await second('get_maintainer', agent_id='pay')
        assert target['ready'] and not target['can_start_now']
        queued = await second('dispatch', **request('QUEUE_FINISHED'))
        assert queued['status'] == 'queued'
        supplement = command(queued, content='QUEUE_FINISHED')
        newer = await first('reply', **supplement)
        assert not newer['new_task'] and newer['task_id'] == queued['task_id']
        assert await first('reply', **supplement) == newer
        await first('cancel_task', 'STALE_VERSION', **command(queued))
        cancel = command(newer)
        canceled = await first('cancel_task', **cancel)
        assert canceled['canceled'] and canceled['status'] == 'canceled'
        assert await first('cancel_task', **cancel) == canceled
        await settled(second, queued['task_id'], 'canceled')
        assert not f.rows('SELECT run_id FROM run_attempts WHERE task_id=?', queued['task_id'])
        check('wait_timeout_busy_queue_reply_cancel', task=queued['task_id'])
        await page.goto(f.tls.base+'/oauth/grants')
        revoke = page.locator(f'[data-client-id="{a.id}"] button.revoke')
        await revoke.wait_for()
        f.tls.waiting.clear()
        pending = asyncio.create_task(wire(a, 'wait_task', task_id=busy['task_id'], timeout_seconds=30))
        assert await asyncio.to_thread(f.tls.waiting.wait, 5)
        await asyncio.sleep(.35)
        assert not pending.done()
        await revoke.click()
        revoked = await asyncio.wait_for(pending, timeout=5)
        assert revoked.status_code == 401 and 'result' not in revoked.text
        assert (await wire(a, 'list_tasks')).status_code == 401
        assert (await a.http.post('/oauth/token', data=a.refresh())).status_code == 400
        running = await second('get_task', task_id=busy['task_id'])
        assert running['status'] == 'running'
        check('revocation_during_wait', wait=401, old_access=401, renewal=400, other_app=running['status'])
        decision = await second('cancel_task', **command(running))
        assert not decision['canceled'] and decision['status'] == 'cancel_requested'
        final = await second('wait_task', task_id=busy['task_id'], timeout_seconds=30)
        f.model.release.set()
        assert not final['timed_out'] and final['status'] == 'canceled'
        assert final['termination']['kind'] == 'control_cancel' and final['termination']['actor_known']
        assert not final['delivery']['final_reply_received'] and final['run_id']==run['run_id']
        assert not final['completion_basis']
        observed = f.web.get('/api/observe/v1/tasks/'+busy['task_id']).json()
        assert observed['task']['status'] == final['status']
        assert observed['run_attempts'][0]['status'] == final['run_status']
        check('running_cancel_receipt_and_outcome', requested=decision['status'],
              final=final['status'], run=final['run_status'])


async def legacy(f, browser, http, b, check):
    caller = await web(f, browser, http, check)
    cli = json.loads(f.cli('dispatch', 'pay', FACT, '--intent', 'query'))
    async with session(b, f) as read:
        assert (await settled(read, caller))['result'] == 'QUEUE_FINISHED'
        assert (await settled(read, cli['task_id']))['result'] == ANSWER
        local = await read('list_tasks', source='local')
        assert {t['task_id'] for t in local['tasks']} == {caller, cli['task_id']}
        check('old_web_and_cli_to_mcp', caller=caller, cli=cli['task_id'])


async def exercise(f, check):
    async with async_playwright() as pw, httpx.AsyncClient(base_url=f.tls.base, verify=f.tls.client,
                                                           timeout=40, trust_env=False) as http:
        browser = await pw.chromium.launch(executable_path=str(f.args.chromium),
            env=dict(f.env, TMPDIR=str(f.work)),
            args=['--no-proxy-server', '--ignore-certificate-errors-spki-list='+f.tls.spki])
        try:
            check('browser', chromium=browser.version, playwright=version('playwright'))
            await discover(http, check)
            a, b, page = await authorize_pair(http, browser, f, check)
            if f.args.measure_progress:
                await measure_progress(f, a, b, check)
                return
            if f.args.onboarding:
                import mcp_onboarding
                try:
                    mcp_onboarding.install(f)
                    async with session(a, f) as first, session(b, f) as second:
                        await mcp_onboarding.validate(f, first, second, request, settled, ledger, check)
                finally:
                    mcp_onboarding.cleanup(f)
                check('isolated_worker_cleanup')
                return
            effect, receipt = await direct(f, a, b, check)
            f.restart()
            check('full_restart_preserves_sessions_and_renews_workers')
            for app in (a, b):
                original = app.credentials
                await app.exchange(app.refresh())
                assert original['refresh_token'] != app.credentials['refresh_token']
            async with session(a, f) as first:
                assert await first('dispatch', **effect) == receipt
                assert (f.work/'pay/effect.txt').read_bytes() == b'one\n'
            check('restart_refresh_no_duplicate')
            if f.router:
                from mcp_router import validate_routes
                async with session(a, f) as first, session(b, f) as second:
                    await validate_routes(f, first, second, request, settled, check)
            await controls(f, a, b, page, check)
            await legacy(f, browser, http, b, check)
            workers = f.rows("SELECT agent_id,worker_instance_id,generation,status FROM worker_instances WHERE status='online'")
            assert all(p.poll() is None for p in f.workers.values())
            expected = {'pay', 'orchestrator'} | ({'loyalty'} if f.router else set())
            assert {r['agent_id'] for r in workers} == expected
            check('workers_still_online', workers=workers)
        finally:
            await browser.close()


def describe(error):
    if isinstance(error, BaseExceptionGroup):
        return [describe(inner) for inner in error.exceptions]
    return dict(type=type(error).__name__, stack=[f'{Path(t.filename).name}:{t.lineno}'
                for t in traceback.extract_tb(error.__traceback__) if Path(t.filename).name.startswith('mcp_')])


def main():
    if not __debug__:
        raise RuntimeError('Assertions are required')
    parser = argparse.ArgumentParser(description=__doc__)
    for key in ('binary', 'web', 'codex', 'node', 'chromium', 'evidence'):
        parser.add_argument('--'+key, type=lambda path: Path(path).absolute(), required=True)
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument('--measure-progress', action='store_true', help='Measure twenty independent turns before completion')
    modes.add_argument('--onboarding', action='store_true', help='Exercise dynamic onboarding in two MCP clients')
    modes.add_argument('--router', action='store_true', help='Enable the isolated Router after the restart')
    args = parser.parse_args()
    if not all(binary.is_file() and os.access(binary, os.X_OK)
               for binary in (args.binary, args.codex, args.node, args.chromium)):
        parser.error('All candidate and runtime paths must be executable files')
    os.umask(0o077)
    logging.disable(logging.CRITICAL)
    args.evidence.mkdir(mode=0o700, parents=True, exist_ok=False)
    report = dict(status='RUNNING', started=datetime.now(timezone.utc).isoformat(), checks=[],
                  level='isolated candidate, official Codex and MCP SDK, loopback model and TLS proxy',
                  router=args.router, onboarding=args.onboarding, timeout_seconds=240)
    start = time.monotonic()

    def save():
        (args.evidence/'result.json').write_text(json.dumps(report, indent=2, ensure_ascii=False)+'\n')

    def check(name, **fields):
        report['checks'].append(dict(name=name, elapsed=round(time.monotonic()-start, 2), **fields))
        save()
        print(name, flush=True)

    try:
        with tempfile.TemporaryDirectory(dir=args.evidence.parent, prefix='') as directory:
            with Fixture(args, Path(directory), report) as fixture:
                fixture.setup()
                check('cli_init_and_workers')
                asyncio.run(asyncio.wait_for(exercise(fixture, check), timeout=240))
        assert report['clean']
        report['status'] = 'PASS'
    except BaseException as error:
        report.update(status='FAIL', error=describe(error))
        print(json.dumps(report['error']), flush=True)
    finally:
        report['seconds'] = round(time.monotonic()-start, 2)
        save()
    return 0 if report['status'] == 'PASS' else 1


if __name__ == '__main__':
    raise SystemExit(main())
