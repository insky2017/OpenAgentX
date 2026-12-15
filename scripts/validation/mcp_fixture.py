"""Isolated loopback TLS, official CLI, Worker and deterministic Responses model."""
import base64
import contextlib
from concurrent.futures import ThreadPoolExecutor
import hashlib
import http.client
import http.server
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import sqlite3
import ssl
import subprocess
import threading
import tempfile
import time

import httpx
import pexpect
from resident_model_fixture import ModelFixture


def digest(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


class Model(ModelFixture):
    """The fixture can only select fixed operations in the temporary workspace."""
    def respond(self, body):
        inputs = body.get('input', [])
        user = next(item for item in reversed(inputs) if item.get('role') == 'user')
        content = user['content']
        prompt = content if isinstance(content, str) else '\n'.join(part.get('text', '') for part in content)
        if 'MCP_HOLD' in prompt:
            # Keep an actual Codex turn running before any shell tool starts.
            self.waiting.set()
            self.release.wait(timeout=30)
            user['content'] = 'QUEUE_FINISHED'
        if 'MCP_EFFECT' in prompt:
            user['content'] = "Use a shell tool to run this command:\nprintf 'one\\n' >> effect.txt\nDo not set --from"
        if 'MCP_ONBOARD_RESEARCH' in prompt and getattr(self, 'onboarding_command', None):
            user['content'] = "Use a shell tool to run this command:\n" + self.onboarding_command + "\nDo not set --from"
        try:
            return super().respond(body)
        except Exception:
            raise ValueError('unexpected isolated model operation') from None


class TLS(http.server.ThreadingHTTPServer):
    def __init__(self, path, port):
        cert = path/'server.crt'
        key = path/'server.key'

        def openssl(*args, stdin=None):
            return subprocess.run(['openssl', *args], input=stdin, capture_output=True, cwd=path,
                                  check=True, timeout=20).stdout

        openssl('req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                '-keyout', key, '-out', cert, '-subj', '/CN=127.0.0.1',
                '-addext', 'subjectAltName=IP:127.0.0.1')
        public = openssl('x509', '-pubkey', '-noout', '-in', cert)
        der = openssl('pkey', '-pubin', '-outform', 'DER', stdin=public)
        self.spki = base64.b64encode(hashlib.sha256(der).digest()).decode()
        self.client = ssl.create_default_context(cafile=str(cert))
        self.port = port
        self.drop = None
        self.dropped = threading.Event()
        self.waiting = threading.Event()
        super().__init__(('127.0.0.1', 0), Proxy)
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(cert, key)
        self.socket = ctx.wrap_socket(self.socket, server_side=True)
        self.base = f'https://127.0.0.1:{self.server_port}'
        self.thread = threading.Thread(target=self.serve_forever, daemon=True)
        self.thread.start()

    def handle_error(self, *args):
        # Never forward request lines, callback addresses or headers to stderr.
        pass

    def close(self):
        self.shutdown()
        self.server_close()
        self.thread.join(timeout=5)


class Proxy(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def forward(self):
        data = self.rfile.read(int(self.headers.get('Content-Length', '0')))
        headers = {k: v for k, v in self.headers.items() if k.lower() not in ('connection', 'x-forwarded-proto')}
        headers['X-Forwarded-Proto'] = 'https'
        with contextlib.closing(http.client.HTTPConnection('127.0.0.1', self.server.port, timeout=45)) as conn:
            conn.request(self.command, self.path, body=data, headers=headers)
            if self.path == '/mcp' and b'oax_wait_task' in data:
                self.server.waiting.set()
            response = conn.getresponse()
            # Drop a fully processed write before any response reaches the client.
            if self.server.drop and self.server.drop.encode() in data:
                response.read()
                if response.status == 200:
                    self.server.dropped.set()
                return
            self.send_response(response.status)
            for k, v in response.getheaders():
                if k.lower() not in ('connection', 'transfer-encoding'):
                    self.send_header(k, v)
            self.end_headers()
            while chunk := response.read1(16384):
                self.wfile.write(chunk)
                self.wfile.flush()

    do_GET = do_POST = do_DELETE = do_OPTIONS = forward


class Fixture:
    def __init__(self, args, directory, report):
        self.args, self.path, self.report = args, directory, report
        self.children = []
        self.router = None
        self.password = secrets.token_urlsafe(32)
        self.home = self.path/'home'
        self.profile = self.home/'.openagentx'
        self.socket = self.path/'s'
        self.db = self.profile/'data/openagentx.db'
        self.bin = args.binary
        self.env = dict(HOME=str(self.home), OPENAGENTX_HOME=str(self.profile),
                        OPENAGENTX_SOCKET_PATH=str(self.socket), TERM='xterm-256color', LANG='C.UTF-8',
                        PATH=f'{self.bin.parent}:{args.node.parent}:/usr/bin:/bin',
                        DBUS_SESSION_BUS_ADDRESS=f'unix:path={directory}/no-bus')
        for key in ('XDG_CONFIG_HOME', 'XDG_STATE_HOME', 'XDG_RUNTIME_DIR', 'CODEX_HOME', 'TMPDIR', 'TMUX_TMPDIR'):
            (directory/key).mkdir()
            self.env[key] = str(directory/key)
        self.home.mkdir()
        self.report.update(cli=[], processes=[], binary_sha256=digest(args.binary),
                           runtime={'model': 'gpt-6-astra', 'effort': 'high', 'approval': 'never',
                                    'sandbox': 'danger-full-access', 'api': 'loopback Responses',
                                    'adapter': 'codex-app-server', 'auth': 'empty private CODEX_HOME'},
                           web_sha256=digest(args.web/'assets/app.js'), codex_sha256=digest(args.codex))

    def __enter__(self):
        with socket.socket() as sock:
            sock.bind(('127.0.0.1', 0))
            self.port = sock.getsockname()[1]
        self.scratch = tempfile.TemporaryDirectory(prefix="oax-mcp-", dir="/tmp")
        self.work = Path(self.scratch.name)
        self.tls = TLS(self.path, self.port)
        self.model = Model(self.path/'model.json')
        self.model.waiting = threading.Event()
        self.model.release = threading.Event()
        self.env['OPENAI_BASE_URL'] = self.model.base_url
        (self.path/'CODEX_HOME/config.toml').write_text(f"""
model = "gpt-6-astra"
model_reasoning_effort = "high"
approval_policy = "never"
sandbox_mode = "danger-full-access"
model_provider = "fixture"
[model_providers.fixture]
name = "isolated deterministic model"
base_url = "{self.model.base_url}"
wire_api = "responses"
requires_openai_auth = false
supports_websockets = false
""")
        self.web = httpx.Client(base_url=self.tls.base, trust_env=False, timeout=10, verify=self.tls.client)
        self.control = httpx.Client(base_url='http://localhost', trust_env=False, timeout=10,
                                    transport=httpx.HTTPTransport(uds=str(self.socket)))
        return self

    def cli(self, *args, prompt=False, binary=None):
        argv = list(map(str, [binary or self.bin, *args]))
        record = dict(argv=argv, timeout=60, stdin='interactive' if prompt else 'empty')
        self.report['cli'].append(record)
        if prompt:
            child = pexpect.spawn(argv[0], argv[1:], cwd=str(self.path), env=self.env,
                                  encoding='utf-8', timeout=60, echo=False)
            try:
                while True:
                    choice = child.expect([r'(?i)password[^:\r\n]*:', r'密码[^：\r\n]*：',
                                           r'(?i)username:', pexpect.EOF])
                    if choice == 3:
                        break
                    child.sendline('owner' if choice == 2 else self.password)
            finally:
                child.close(force=True)
            record['exit'] = child.exitstatus
            output = b''
        else:
            proc = subprocess.run(argv, cwd=self.path, env=self.env, timeout=60,
                                  stdin=subprocess.DEVNULL, capture_output=True)
            output = proc.stdout
            record.update(exit=proc.returncode, stdout_bytes=len(output), stderr_bytes=len(proc.stderr))
            if '--help' in argv or '--version' in argv:
                record['stdout'] = output.decode()
                record['stderr'] = proc.stderr.decode()
        if record['exit'] != 0:
            raise AssertionError('cli ' + ' '.join(argv[1:3]))
        return output

    def start(self, *args):
        argv = list(map(str, [self.bin, *args]))
        proc = subprocess.Popen(argv, env=self.env, cwd=self.path, start_new_session=True,
                                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.children.append(proc)
        self.report['processes'].append(dict(argv=argv, pid=proc.pid, streams='discarded'))
        return proc

    def stop(self, proc):
        record = self.report['processes'][self.children.index(proc)]
        if 'exit' in record:
            return
        record['cleanup_signal_sent'] = proc.poll() is None
        if record['cleanup_signal_sent']:
            os.killpg(proc.pid, signal.SIGTERM)
            try:
                proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                os.killpg(proc.pid, signal.SIGKILL)
                proc.wait(timeout=5)
        record['exit'] = proc.returncode

    def rows(self, sql, *params):
        with contextlib.closing(sqlite3.connect(self.db.as_uri()+'?mode=ro', uri=True)) as db:
            db.row_factory = sqlite3.Row
            return [dict(r) for r in db.execute(sql, params)]

    def wait(self, child, condition, seconds=30):
        deadline = time.monotonic()+seconds
        while time.monotonic() < deadline:
            if child.poll() is not None:
                raise AssertionError('process exited ' + child.args[1])
            try:
                if condition():
                    return
            except httpx.TransportError:
                pass
            time.sleep(.25)
        raise TimeoutError(child.args[1])

    def serve(self, with_router=False):
        self.env['OPENAGENTX_MCP_ISSUER'] = self.tls.base
        flags = []
        if with_router:
            from mcp_router import Router
            self.router = self.router or Router(self.path)
            flags += ['--router-config', self.router.path]
        self.daemon = self.start('serve', '--http-addr', f'127.0.0.1:{self.port}', '--web-dir', self.args.web, *flags)
        self.wait(self.daemon, lambda: self.control.get('/api/observe/v1/overview').status_code == 200)

    def add(self, name, online=True, pool=None):
        root = self.work/name
        root.mkdir()
        (root/'fact.txt').write_text('FACT=RESIDENT_INQUIRY_OK\n')
        self.cli('agent', 'create', '--id', name, '--name', 'E2E '+name, '--workspace', root,
                 '--role', 'MCP_PRIVATE_ROLE. Use only the isolated directory.',
                 '--summary', 'E2E '+name+' service', '--model', 'gpt-6-astra',
                 '--runtime-binary', self.args.codex, '--capabilities', 'coding', '--json')
        if online:
            return self.start_worker(name, pool)

    def start_worker(self, name, pool=None):
        worker = self.start('worker', 'run', '--config', self.profile/'workers'/f'{name}.yaml')
        self.workers[name] = worker

        def resume():
            self.wait(worker, lambda: self.attach(name).get('worker_status') == 'online')
            self.cli('agent', 'resume', name, '--no-open', '--wait', '45s')
        return pool.submit(resume) if pool else resume()

    def attach(self, name):
        return self.control.get('/api/console/v1/attach?agent_id='+name).raise_for_status().json()

    def restart(self):
        # Exercise persistence across a full shutdown with new Worker leases.
        before = {name: self.attach(name) for name in self.workers}
        sessions = self.rows("SELECT agent_id,version,provider_session_id FROM session_bindings WHERE state='active' ORDER BY agent_id")
        for name, proc in self.workers.items():
            self.cli('agent', 'pause', name)
            assert proc.wait(timeout=30) == 0
            assert self.attach(name)['worker_status'] == 'offline'
            self.stop(proc)
        self.stop(self.daemon)
        self.serve(with_router=self.args.router)
        for name, original in before.items():
            self.start_worker(name)
            current = self.attach(name)
            assert current['generation'] == original['generation'] + 1
            assert current['worker_instance_id'] != original['worker_instance_id']
            assert current['readiness']['can_start_now']
        assert self.attach('offline')['worker_status'] == 'offline'
        assert sessions and sessions == self.rows("SELECT agent_id,version,provider_session_id FROM session_bindings WHERE state='active' ORDER BY agent_id")

    def setup(self):
        self.workers = {}
        for args in (('--version',), ('--help',), ('app-server', '--help')):
            self.cli(*args, binary=self.args.codex)
        self.cli('serve', '--help')
        self.cli('init', prompt=True)
        self.cli('user', 'create', '--username', 'caller', '--role', 'caller', prompt=True)
        self.serve()
        assert self.web.post('/api/auth/v1/login', json=dict(username='owner', password=self.password)).status_code == 200
        self.add('offline', False)
        with ThreadPoolExecutor(max_workers=2) as pool:
            starts = [self.add(name, pool=pool) for name in ('pay', 'orchestrator')]
            for start in starts:
                start.result()

    def __exit__(self, *unused):
        self.web.close()
        self.control.close()
        for child in reversed(self.children):
            self.stop(child)
        if self.router:
            self.router.close()
            self.report['router_directories'] = self.router.calls
        self.tls.close()
        self.model.release.set()
        self.model.close()
        self.scratch.cleanup()
        self.report['clean'] = all(proc.poll() is not None for proc in self.children)
        self.report['model'] = [{key: item[key] for key in ('model', 'reasoning', 'tool_completed') if key in item}
                                for item in self.model.records]
