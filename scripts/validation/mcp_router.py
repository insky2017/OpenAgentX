"""Loopback deterministic Chat Completions endpoint for the isolated Router."""
import asyncio
import http.server
import json
import threading


class Router(http.server.ThreadingHTTPServer):
    def __init__(self, directory):
        super().__init__(('127.0.0.1', 0), Completion)
        self.calls = []
        self.unavailable = threading.Event()
        self.failures = 0
        self.path = directory/'router.json'
        self.path.write_text(json.dumps(dict(model='fixture-router', timeout_seconds=10,
            endpoint=f'http://127.0.0.1:{self.server_port}/v1/chat/completions')))
        self.path.chmod(0o600)
        self.thread = threading.Thread(target=self.serve_forever, daemon=True)
        self.thread.start()

    def close(self):
        self.shutdown()
        self.server_close()
        self.thread.join(timeout=5)

    def handle_error(self, *unused):
        pass


class Completion(http.server.BaseHTTPRequestHandler):
    def log_message(self, *unused):
        pass

    def do_POST(self):
        assert self.path == '/v1/chat/completions'
        body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        assert body['model'] == 'fixture-router'
        assert body['response_format']['json_schema']['strict']
        assert 'Authorization' not in self.headers and 'Cookie' not in self.headers
        system, user = body['messages']
        assert system['role'] == 'system' and user['role'] == 'user'
        request = json.loads(user['content'])
        assert 'MCP_PRIVATE_ROLE' not in user['content'] and 'workspace_root' not in user['content']
        directory = {item['agent_id']: item['can_start_now'] for item in request['directory']}
        assert 'router' not in directory and 'orchestrator' not in directory
        self.server.calls.append(directory)
        if self.server.unavailable.is_set():
            self.server.failures += 1
            self.send_error(503)
            return
        content = request['content']
        result = dict(candidates=[], clarification='')
        if content == 'ambiguous':
            result['clarification'] = '请明确所需领域'
        else:
            for line in content.splitlines():
                target = 'loyalty' if 'loyalty' in line else 'pay'
                result['candidates'].append(dict(target=target, reason='E2E '+target, assignment=line))
        choice = dict(index=0, finish_reason='stop', message=dict(role='assistant', content=json.dumps(result)))
        data = json.dumps(dict(choices=[choice])).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)


async def validate_routes(f, first, second, request, settled, check):
    """Assert job-level behavior through the SDK, observing only isolated effects."""

    def count():
        return f.rows('SELECT COUNT(*) AS n FROM tasks')[0]['n']

    direct = await first('dispatch', **request('QUEUE_FINISHED'))
    await settled(second, direct['task_id'])
    before = count()
    assert not f.router.calls
    query = 'Read fact.txt for pay'
    suggestion = await first('route', content=query)
    item, = suggestion['candidates']
    assert item['target'] == 'pay' and item['assignment'] == query and item['reason']
    assert count() == before and len(f.router.calls) == 1 and 'loyalty' not in f.router.calls[0]
    check('explicit_dispatch_skips_router_and_consultation_creates_no_task')

    async def auto(content, intent='query'):
        args = request(content, target='auto', intent=intent)
        receipt = await first('dispatch', **args)
        assert receipt['status'] == 'routing' and receipt['target'] == 'auto'
        assert receipt == await first('dispatch', **args)
        return receipt['task_id']

    unclear = await auto('ambiguous')
    clarification = await second('wait_task', task_id=unclear, timeout_seconds=10)
    assert clarification['status'] == 'clarification_required' and clarification['clarification']
    assert count() == before and len(f.router.calls) == 2
    check('auto_clarification_no_task', route=unclear)

    await asyncio.to_thread(f.add, 'loyalty')
    task = await auto('sleep for 15 seconds')
    progress = await second('wait_task', task_id=task, timeout_seconds=2)
    assert progress['children'][0]['status'] == 'running'
    quick = await auto('QUEUE_FINISHED loyalty')
    done = await first('wait_task', task_id=quick, timeout_seconds=10)
    assert done['status'] == 'succeeded' and done['children'][0]['target'] == 'loyalty'
    ongoing = await second('get_task', task_id=task)
    assert ongoing['children'][0]['status'] == 'running'
    assert f.router.calls[-1]['loyalty'] and not f.router.calls[-1]['pay']
    check('independent_routing_during_running_task', long_route=task, short_route=quick)
    finish = await second('wait_task', task_id=task, timeout_seconds=30)
    assert finish['status'] == 'succeeded' and count() == before+2

    multi = await auto(query+'\nRead fact.txt for loyalty')
    completed = await second('wait_task', task_id=multi, timeout_seconds=30)
    assert completed['status'] == 'succeeded'
    children = completed['children']
    assert sorted(t['target'] for t in children) == ['loyalty', 'pay']
    assert count() == before+4 and len(f.router.calls) == 5
    for child in children:
        read = await settled(first, child['task_id'])
        assert read['route_id'] == multi and read['result'] == 'RESIDENT_INQUIRY_OK'
        assert read['content'] == child['assignment'] == 'Read fact.txt for '+child['target']
    check('two_domains_one_delivery_each', route=multi, children=[t['task_id'] for t in children])

    # Two distinct target labels must not authorize duplicate effects.
    duplicate = await auto('pay: MCP_EFFECT\nloyalty: MCP_EFFECT', intent='mutation')
    blocked = await second('wait_task', task_id=duplicate, timeout_seconds=10)
    assert blocked['status'] == 'clarification_required' and not blocked['children']
    assert count() == before+4 and len(f.router.calls) == 6
    assert (f.work/'pay/effect.txt').read_bytes() == b'one\n' and not (f.work/'loyalty/effect.txt').exists()
    check('duplicate_mutation_requires_clarification', route=duplicate, new_tasks=0)

    f.router.unavailable.set()
    try:
        await first('route', 'UNAVAILABLE', content=query)
        unavailable = await auto(query)
        failed = await second('wait_task', task_id=unavailable, timeout_seconds=10)
        assert failed['status'] == 'failed' and failed['error'] and not failed['children']
        assert count() == before+4 and f.router.failures == 2
        direct = await second('dispatch', **request(query))
        outcome = await settled(first, direct['task_id'])
        assert outcome['result'] == 'RESIDENT_INQUIRY_OK' and outcome['target'] == 'pay'
        assert count() == before+5 and f.router.failures == 2
        check('router_503_does_not_block_explicit_dispatch', route=unavailable,
              upstream_status=503, consult='UNAVAILABLE', auto=failed['status'], task=direct['task_id'])
    finally:
        f.router.unavailable.clear()
