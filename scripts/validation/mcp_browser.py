"""OAuth authorization code + PKCE in Chromium, with a real loopback HTTP callback."""
import asyncio
import base64
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import secrets
import threading
from urllib.parse import parse_qs, urlencode, urlsplit


class Callback(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        self.send_response(200)
        self.send_header('Content-Type', 'text/html')
        self.send_header('Cache-Control', 'no-store')
        self.send_header('Referrer-Policy', 'no-referrer')
        self.end_headers()
        self.wfile.write(b'<!doctype html><title>Local OAuth callback</title>done')


class Client:
    def __init__(self, http, title, port):
        self.http = http
        self.base = str(http.base_url).rstrip('/')
        self.resource = self.base+'/mcp'
        self.name = title
        self.redirect = f'http://127.0.0.1:{port}/callback/'+title
        self.credentials = {}

    async def register(self):
        resp = await self.http.post('/oauth/register', json={
            'client_name': self.name, 'redirect_uris': [self.redirect], 'token_endpoint_auth_method': 'none',
            'grant_types': ['authorization_code', 'refresh_token'], 'response_types': ['code'], 'scope': 'oax.full'})
        assert resp.status_code == 201
        self.id = resp.json()['client_id']

    async def authorize(self, page, password=None, deny=False, mobile=False):
        verifier, state = secrets.token_urlsafe(48), secrets.token_urlsafe(24)
        challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b'=').decode()
        params = dict(client_id=self.id, response_type='code', redirect_uri=self.redirect, scope='oax.full',
                      code_challenge_method='S256', code_challenge=challenge, resource=self.resource, state=state)
        target = self.base+'/oauth/authorize?'+urlencode(params)
        if password:
            await page.goto(target)
            await page.locator('input[name=username]').fill('owner')
            await page.locator('input[name=password]').fill(password)
            await page.locator('#login').click()
        else:
            # Return from the third-party origin with the original Strict Web cookie.
            await page.evaluate('(url) => location.assign(url)', target)
        await page.locator('#allow').wait_for()
        text = await page.locator('body').inner_text()
        assert all(marker in text for marker in (self.name, 'default', 'oax.full', '其他入口', '真实业务变更'))
        assert await page.evaluate('document.documentElement.scrollWidth <= innerWidth+1')
        button = page.locator('#deny' if deny else '#allow')
        async with page.expect_request(self.redirect+'?*') as callback:
            await (button.tap() if mobile else button.click())
        await page.wait_for_url(self.redirect+'?*')
        location = urlsplit((await callback.value).url)
        assert not location.fragment
        query = parse_qs(location.query)
        assert query['state'] == [state]
        if deny:
            assert query.get('error') == ['access_denied'] and 'code' not in query
            return
        assert 'error' not in query and len(query['code']) == 1
        return dict(client_id=self.id, grant_type='authorization_code', code=query['code'][0],
                    code_verifier=verifier, redirect_uri=self.redirect, resource=self.resource)

    async def exchange(self, request):
        response = await self.http.post('/oauth/token', data=request)
        assert response.status_code == 200
        credentials = response.json()
        assert credentials['token_type'].lower() == 'bearer' and 0 < credentials['expires_in']
        assert credentials['access_token'] and credentials['refresh_token']
        assert credentials.get('scope', 'oax.full') == 'oax.full'
        self.credentials = credentials

    def refresh(self):
        return dict(client_id=self.id, grant_type='refresh_token', resource=self.resource,
                    refresh_token=self.credentials['refresh_token'])

    def headers(self):
        return {'Authorization': 'Bearer '+self.credentials['access_token']}


async def discover(http, check):
    base = str(http.base_url).rstrip('/')
    path = '/.well-known/oauth-protected-resource'
    resp = await http.post('/mcp', json={})
    assert resp.status_code == 401 and base+path+'/mcp' in resp.headers['www-authenticate']
    for url in (path+'/mcp', path):
        meta = (await http.get(url)).json()
        assert meta['resource'] == base+'/mcp' and meta['authorization_servers'] == [base]
    meta = (await http.get('/.well-known/oauth-authorization-server')).json()
    assert meta['issuer'] == base and 'S256' in meta['code_challenge_methods_supported']
    for k, suffix in [('authorization', 'authorize'), ('registration', 'register'),
                      ('token', 'token'), ('revocation', 'revoke')]:
        assert meta[k+'_endpoint'] == base+'/oauth/'+suffix
    check('discovery', challenge=resp.status_code)


async def authorize_pair(http, browser, fixture, check):
    with ThreadingHTTPServer(('127.0.0.1', 0), Callback) as callback:
        thread = threading.Thread(target=callback.serve_forever, daemon=True)
        thread.start()
        try:
            return await pair(http, browser, fixture, check, callback.server_port)
        finally:
            callback.shutdown()
            thread.join(timeout=5)


async def pair(http, browser, fixture, check, port):
    a, b, race = [Client(http, name, port) for name in ('Desktop', 'Mobile', 'Rotation')]
    for app in (a, b, race):
        await app.register()
    assert len({a.id, b.id, race.id}) == 3
    check('dynamic_registration', clients=3)
    desktop = await browser.new_context(viewport=dict(width=1280, height=800))
    mobile = await browser.new_context(viewport=dict(width=390, height=844), is_mobile=True, has_touch=True)
    page = await desktop.new_page()
    phone = await mobile.new_page()
    await a.authorize(page, fixture.password, deny=True)
    check('login_then_deny')
    form = await a.authorize(page)
    await a.exchange(form)
    check('reuse_login_then_allow')
    await b.exchange(await b.authorize(phone, fixture.password, mobile=True))
    check('independent_mobile_touch_grant', viewport=phone.viewport_size)
    await race.exchange(await race.authorize(page))
    rotated = await asyncio.gather(*[http.post('/oauth/token', data=race.refresh()) for _ in range(2)])
    assert sorted(r.status_code for r in rotated) == [200, 400]
    check('single_winner_concurrent_refresh')
    return a, b, page


async def web(fixture, browser, http, check):
    context = await browser.new_context(service_workers='block')
    page = await context.new_page()
    await page.goto(fixture.tls.base)
    await page.get_by_label('用户名', exact=True).fill('owner')
    await page.get_by_label('密码', exact=True).fill(fixture.password)
    await page.get_by_role('button', name='登录', exact=True).click()
    connected = page.get_by_text('已连接', exact=True)
    await connected.wait_for()
    await context.set_offline(True)
    await page.get_by_text('已离线', exact=True).wait_for()
    send = page.get_by_role('button', name='发送', exact=True)
    await send.wait_for()
    assert await send.is_disabled()
    await context.set_offline(False)
    await connected.wait_for()
    check('existing_web_login_sse_offline_reconnect')
    await context.close()
    login = await http.post('/api/auth/v1/login', json={'username': 'caller', 'password': fixture.password})
    assert login.status_code == 200
    for target, expected in (('pay', 403), ('orchestrator', 200)):
        key = secrets.token_hex()
        resp = await http.post('/api/control/v1/tasks', headers={
            'X-CSRF-Token': login.json()['csrf_token'], 'Idempotency-Key': key, 'Origin': fixture.tls.base},
            json={'meta': {'idempotency_key': key}, 'target_agent_id': target, 'organization_id': 'default',
                  'dispatch_mode': 'coordinated', 'intent': 'query', 'content': 'QUEUE_FINISHED'})
        assert resp.status_code == expected
    http.cookies.clear()
    check('caller_target_control', pay=403, orchestrator=200)
    return resp.json()['task_id']
