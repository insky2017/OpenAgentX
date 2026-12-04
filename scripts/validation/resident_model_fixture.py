"""Loopback Responses fixture for resident_ask_e2e; never used by product code.

Only the model is deterministic. The official Codex app-server executes real
shell tools, keeps its real thread, and emits the normal Runtime event stream.
No host auth is loaded. Unexpected questions fail instead of inventing a pass.
"""
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import re
import threading
import uuid


class ModelFixture:
    def __init__(self, evidence):
        self.evidence = evidence
        self.lock = threading.Lock()
        self.records = []
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b'{"data":[]}')

            def do_POST(self):
                body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                try:
                    item, record = fixture.respond(body)
                except Exception as error:
                    with fixture.lock:
                        fixture.records.append({'error': str(error), 'model': body.get('model'),
                                                'input_types': [x.get('type') for x in body.get('input', [])]})
                    self.send_error(400, 'unexpected fixture request')
                    return
                with fixture.lock:
                    fixture.records.append(record)
                response = {'id': 'resp_' + uuid.uuid4().hex, 'object': 'response',
                            'status': 'in_progress', 'output': []}
                self.send_response(200)
                self.send_header('Content-Type', 'text/event-stream')
                self.send_header('Connection', 'close')
                self.end_headers()
                sequence = 0

                def event(kind, **fields):
                    nonlocal sequence
                    sequence += 1
                    data = dict(type=kind, sequence_number=sequence, **fields)
                    self.wfile.write(('event: ' + kind + '\ndata: ' + json.dumps(data) + '\n\n').encode())
                    self.wfile.flush()

                try:
                    event('response.created', response=response)
                    event('response.output_item.added', output_index=0, item=item)
                    if item['type'] == 'message':
                        part = item['content'][0]
                        event('response.content_part.added', output_index=0, item_id=item['id'], content_index=0, part=dict(part, text=''))
                        event('response.output_text.delta', output_index=0, item_id=item['id'], content_index=0, delta=part['text'])
                        event('response.output_text.done', output_index=0, item_id=item['id'], content_index=0, text=part['text'])
                        event('response.content_part.done', output_index=0, item_id=item['id'], content_index=0, part=part)
                    elif item['type'] == 'custom_tool_call':
                        event('response.custom_tool_call_input.done', output_index=0, item_id=item['id'], input=item['input'])
                    else:
                        event('response.function_call_arguments.done', output_index=0, item_id=item['id'], arguments=item['arguments'])
                    event('response.output_item.done', output_index=0, item=item)
                    event('response.completed', response=dict(response, status='completed', output=[item], usage={'input_tokens': 1, 'output_tokens': 1, 'total_tokens': 2}))
                except (BrokenPipeError, ConnectionResetError):
                    pass

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    @property
    def base_url(self):
        return f'http://127.0.0.1:{self.server.server_port}/v1'

    def close(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=5)
        self.evidence.write_text(json.dumps(self.records, ensure_ascii=False, indent=2) + '\n')

    def respond(self, body):
        inputs = body.get('input', [])
        users = [(i, x) for i, x in enumerate(inputs) if x.get('role') == 'user']
        if not users:
            raise ValueError('no user message')
        index, user = users[-1]
        content = user.get('content', [])
        prompt = content if isinstance(content, str) else '\n'.join(x.get('text', '') for x in content)
        outputs = [x for x in inputs[index + 1:] if x.get('type') in ('function_call_output', 'custom_tool_call_output')]
        command = None
        if prompt.startswith('Generate a concise, single-line task title'):
            answer = 'Verify isolated inquiry'
        elif 'Remember the exact continuity marker' in prompt:
            answer = 'OAX_RESIDENT_MEMORY'
        elif 'Use a shell tool to run this command:' in prompt:
            command = prompt.split('Use a shell tool to run this command:\n', 1)[1].split('\nDo not set --from', 1)[0]
            answer = 'RESIDENT_INQUIRY_OK'
        elif 'sleep for 15 seconds' in prompt:
            command, answer = 'sleep 15', 'BUSY_FINISHED'
        elif 'sleep for 8 seconds' in prompt:
            command, answer = 'sleep 8', 'RUNNING_FINISHED'
        elif 'QUEUE_FINISHED' in prompt:
            answer = 'QUEUE_FINISHED'
        elif 'Read fact.txt' in prompt:
            command, answer = 'cat fact.txt', 'RESIDENT_INQUIRY_OK'
            if 'continuity marker' in prompt:
                if 'OAX_RESIDENT_MEMORY' not in json.dumps(inputs[:index]):
                    raise ValueError('resident history missing continuity marker')
                answer += ' OAX_RESIDENT_MEMORY'
        else:
            raise ValueError('unrecognized question: ' + prompt[-160:])
        record = {'task_id': (re.findall(r'OpenAgentX Task ID: (\S+)', prompt) or [None])[-1],
                  'command': command, 'answer': answer, 'tool_completed': bool(outputs),
                  'model': body.get('model'), 'reasoning': body.get('reasoning')}
        if command and not outputs:
            all_tools = list(body.get('tools', []))
            for x in inputs:
                if x.get('type') == 'additional_tools':
                    all_tools.extend(x.get('tools', []))
            if any(x.get('type') == 'namespace' and x.get('name') == 'functions' and any(t.get('name') == 'exec' for t in x.get('tools', [])) for x in all_tools):
                arguments = {'cmd': command, 'yield_time_ms': 20000, 'max_output_tokens': 2000}
                return {'type': 'custom_tool_call', 'id': 'ct_' + uuid.uuid4().hex,
                        'call_id': 'call_' + uuid.uuid4().hex, 'namespace': 'functions',
                        'name': 'exec', 'input': 'text(await tools.exec_command(' + json.dumps(arguments) + '));',
                        'status': 'completed'}, record
            tools = [x for x in all_tools if x.get('name') in ('exec_command', 'shell_command', 'shell')]
            if not tools:
                raise ValueError('no shell tool: ' + str([x.get('name') for x in body.get('tools', [])]))
            tool = tools[0]
            if tool['name'] == 'exec_command':
                arguments = {'cmd': command, 'yield_time_ms': 20000, 'max_output_tokens': 2000}
            elif tool['name'] == 'shell_command':
                arguments = {'command': command, 'timeout_ms': 30000}
            else:
                arguments = {'command': ['sh', '-c', command], 'timeout_ms': 30000}
            return {'type': 'function_call', 'id': 'fc_' + uuid.uuid4().hex,
                    'call_id': 'call_' + uuid.uuid4().hex, 'name': tool['name'],
                    'arguments': json.dumps(arguments), 'status': 'completed'}, record
        if outputs:
            actual = str(outputs[-1].get('output', ''))
            if command == 'cat fact.txt' and 'FACT=RESIDENT_INQUIRY_OK' not in actual:
                raise ValueError('real file read did not return fact')
            if command and ' ask inquiry-b ' in command and 'RESIDENT_INQUIRY_OK' not in actual:
                raise ValueError('real nested CLI did not return answer')
            if 'Process exited with code 0' not in actual and not re.search(r'(?:exit_code|exit code)\W+0', actual):
                raise ValueError('tool not successfully finished: ' + actual[-250:])
        return {'type': 'message', 'id': 'msg_' + uuid.uuid4().hex, 'role': 'assistant',
                'status': 'completed', 'phase': 'final_answer',
                'content': [{'type': 'output_text', 'text': answer, 'annotations': []}]}, record
