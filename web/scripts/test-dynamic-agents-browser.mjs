// Real Chromium UI integration against an isolated HTTP/SSE contract fixture.
// This is NOT proof of backend registration, HTTPS, or Worker execution.
import assert from 'node:assert/strict'
import fs from 'node:fs/promises'
import http from 'node:http'
import path from 'node:path'
import { randomUUID } from 'node:crypto'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
const require = createRequire(import.meta.url)
const { chromium } = require(require.resolve('playwright-core', { paths: [process.env.PLAYWRIGHT_MODULE_ROOT || process.cwd()] }))
const output = process.argv[2]
if (!output) throw Error('Pass an evidence directory')
await fs.mkdir(output, { recursive: true })
const dist = fileURLToPath(new URL('../dist/', import.meta.url))
const password = randomUUID(), sessions = new Map(), streams = new Set(), journal = [], cases = [], errors = [], writes = []
let agents = [], workers = [], sequence = 0, holdNext = false, releaseOverview, overviewHeld
const ready = { ready: true, can_start_now: true }
const snapshot = () => structuredClone({ agents, workers, tasks: [], approvals: [], live_after_sequence: sequence })
const emit = event => {
  const frame = `id: ${++sequence}\ndata: ${JSON.stringify(event)}\n\n`
  journal.push({ sequence, frame })
  for (const stream of streams) stream.write(frame)
}
const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://127.0.0.1'), p = url.pathname
  const json = (body, status = 200) => { res.writeHead(status, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(body)) }
  if (!p.startsWith('/api/')) {
    const file = path.resolve(dist, '.' + (p === '/' ? '/index.html' : p))
    if (!file.startsWith(dist)) return json({}, 404)
    try { res.setHeader('Content-Type', ({ '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css' })[path.extname(file)] || 'application/octet-stream'); res.end(await fs.readFile(file)) }
    catch { json({}, 404) }
    return
  }
  const chunks = []
  for await (const chunk of req) chunks.push(chunk)
  const body = chunks.length ? JSON.parse(Buffer.concat(chunks)) : {}
  if (p === '/api/auth/v1/login') {
    if (!['owner', 'caller', 'viewer'].includes(body.username) || body.password !== password) return json({}, 403)
    const cookie = 'fixture=' + randomUUID(), session = { principal: { user_id: body.username, username: body.username, roles: [body.username] }, csrf_token: randomUUID() }
    sessions.set(cookie, session); res.setHeader('Set-Cookie', cookie + '; HttpOnly; SameSite=Strict; Path=/'); return json(session)
  }
  const session = sessions.get(req.headers.cookie)
  if (!session) return json({}, 401)
  if (p === '/api/auth/v1/session') return json(session)
  if (p === '/api/auth/v1/logout') { sessions.delete(req.headers.cookie); return json({}) }
  if (p === '/api/observe/v1/overview') {
    const value = snapshot()
    if (holdNext) { holdNext = false; overviewHeld(); await new Promise(resolve => { releaseOverview = resolve }) }
    return json(value)
  }
  if (p === '/api/observe/v1/events/stream') {
    res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache' }); res.write(': connected\n\n')
    streams.add(res); req.on('close', () => streams.delete(res))
    for (const event of journal) if (event.sequence > Number(url.searchParams.get('after_sequence') || 0)) res.write(event.frame)
    return
  }
  if (p === '/api/observe/v1/tasks') return json({ tasks: [], has_more: false })
  if (p === '/api/observe/v1/network-profiles') return json({ profiles: [] })
  if (p === '/api/observe/v1/execution-options') return json({ backends: [] })
  if (p === '/api/control/v1/tasks' && req.method === 'POST') {
    const role = session.principal.roles[0]
    if (role === 'viewer' || (role === 'caller' && body.target_agent_id !== 'orchestrator') || req.headers['x-csrf-token'] !== session.csrf_token) return json({}, 403)
    writes.push({ role, target: body.target_agent_id, content: body.content })
    return json({ task_id: 'fixture-created', task_status: 'queued', task_version: 1, sequence: sequence + 1 })
  }
  if (p === '/api/observe/v1/tasks/fixture-created') return json({ task: { id: 'fixture-created', target_agent_id: 'new-domain', status: 'queued', content: 'dynamic task', version: 1 }, messages: [], events: [], run_attempts: [] })
  json({}, 404)
})
await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
const origin = `http://127.0.0.1:${server.address().port}`
const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE })
const check = (label, value) => { assert.ok(value, label); cases.push(label) }
try {
  for (const width of [390, 1280]) for (const role of ['owner', 'caller', 'viewer']) {
    const label = `${role}-${width}`, mobile = width < 600
    agents = [{ id: 'orchestrator', version: 1, readiness: ready }, { id: 'z-existing', version: 1, readiness: ready }]
    workers = agents.map(a => ({ agent_id: a.id, generation: 1, status: 'online', lease_until: new Date(Date.now() + 3600000).toISOString() }))
    const ctx = await browser.newContext({ viewport: { width, height: mobile ? 844 : 900 }, isMobile: mobile, hasTouch: mobile, serviceWorkers: 'block' })
    const page = await ctx.newPage(); page.setDefaultTimeout(7000); page.on('pageerror', e => errors.push(e.message))
    const button = name => page.getByRole('button', { name, exact: true })
    const activate = element => mobile ? element.tap() : element.click()
    const channel = id => page.locator('.channel').filter({ hasText: id })
    const compose = page.getByLabel('消息', { exact: true })
    const login = async username => {
      await page.getByLabel('用户名').fill(username); await page.getByLabel('密码').fill(password); await activate(button('登录'))
      await page.getByText('已连接', { exact: true }).waitFor(); await page.getByText('和总指挥开始对话', { exact: true }).waitFor()
    }
    await page.goto(origin); await login(role)
    if (role !== 'viewer') await compose.fill('existing draft ' + label)
    const selectedURL = page.url()
    const held = new Promise(resolve => { overviewHeld = resolve }); holdNext = true
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')))
    let heldTimeout
    try { await Promise.race([held, new Promise((_, reject) => { heldTimeout = setTimeout(() => reject(Error('overview fixture was not reached')), 7000) })]) }
    finally { clearTimeout(heldTimeout) }
    const agent = { agent_id: 'new-domain', display_name: '新增领域', summary: '负责新领域的接口与数据质量。', workspace_root: '/fixture/workspace', capabilities: ['fixture'], status: 'active', version: 1 }
    agents.push({ ...agent, readiness: { ready: false, can_start_now: false, reason: '尚未启动' } })
    const started = Date.now(); emit({ aggregate_type: 'agent', event_type: 'agent.created', agent })
    await channel('新增领域').waitFor(); check(label + ' SSE adds channel within 1500ms', Date.now() - started < 1500)
    releaseOverview(); releaseOverview = null
    check(label + ' preserves current channel and URL', page.url() === selectedURL && await channel('总指挥').getAttribute('aria-pressed') === 'true')
    if (role !== 'viewer') check(label + ' preserves current draft', await compose.inputValue() === 'existing draft ' + label)
    await activate(channel('新增领域')); await page.locator('.agent-summary').waitFor()
    check(label + ' empty state shows summary', await page.locator('.agent-summary').innerText() === agent.summary)
    check(label + ' no premature readiness', (await channel('新增领域').innerText()).includes('离线'))
    agent.summary = '更新后的职责摘要。'; agent.version = 2; agents.at(-1).summary = agent.summary; agents.at(-1).version = 2
    emit({ aggregate_type: 'agent', event_type: 'agent.updated', agent })
    await page.getByText(agent.summary, { exact: true }).waitFor()
    emit({ aggregate_type: 'agent', event_type: 'agent.updated', agent: { ...agent, summary: '过期摘要', version: 1 } })
    const worker = { agent_id: agent.agent_id, generation: 1, status: 'online', lease_until: new Date(Date.now() + 3600000).toISOString() }
    workers.push(worker)
    emit({ aggregate_type: 'worker_instance', event_type: 'worker.online', worker })
    await channel('新增领域').filter({ hasText: '准备中' }).waitFor()
    check(label + ' metadata updates preserve authoritative unready status', !(await page.getByText('可开始工作', { exact: true }).count()))
    agents.at(-1).readiness = ready
    emit({ aggregate_type: 'agent', event_type: 'agent.updated', agent })
    await page.getByText('可开始工作', { exact: true }).waitFor()
    check(label + ' stale event cannot overwrite summary', await page.locator('.agent-summary').innerText() === agent.summary)
    const sorted = await page.locator('.channel').allTextContents()
    check(label + ' preserves established sorting', sorted[0].includes('总指挥') && sorted[1].includes('新增领域') && sorted[2].includes('z-existing'))
    if (role === 'viewer') check(label + ' viewer has no composer', !await page.locator('.compose').count())
    else if (role === 'caller') {
      check(label + ' caller new domain read only', await compose.isDisabled() && await button('发送').isDisabled())
      check(label + ' caller lacks other write controls', !await page.getByRole('button', { name: /^(停止|批准|拒绝|接受结果|需修改|补充信息|继续追问)$/ }).count())
    } else {
      await compose.fill('dynamic task')
      const response = page.waitForResponse(r => r.url().endsWith('/api/control/v1/tasks') && r.request().method() === 'POST')
      await activate(button('发送')); check(label + ' owner sends to new channel', (await response).ok() && writes.at(-1).target === agent.agent_id)
    }
    await activate(channel('总指挥'))
    if (role !== 'viewer') check(label + ' round trip retains draft', await compose.inputValue() === 'existing draft ' + label)
    await ctx.setOffline(true)
    await page.getByText('当前离线，草稿已保留。恢复后可手动发送。', { exact: true }).waitFor()
    if (role !== 'viewer') check(label + ' offline disables send', await button('发送').isDisabled())
    agent.summary = '断线期间更新的职责。'; agent.version = 3; Object.assign(agents.at(-1), agent)
    emit({ aggregate_type: 'agent', event_type: 'agent.updated', agent })
    const count = writes.length
    await ctx.setOffline(false); await page.getByText('已连接', { exact: true }).waitFor(); await activate(channel('新增领域'))
    if (role !== 'owner') await page.getByText(agent.summary, { exact: true }).waitFor()
    check(label + ' reconnect preserves selection without replay', writes.length === count && new URL(page.url()).searchParams.get('agent') === 'new-domain')
    check(label + ' viewport has no overflow', await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
    await page.screenshot({ path: path.join(output, label + '.png') })
    await activate(button('退出')); await button('登录').waitFor()
    check(label + ' logout clears directory and draft storage', !await page.locator('.channel').count() && await page.evaluate(() => !Object.keys(sessionStorage).some(k => k.includes('draft'))))
    await page.goto(origin); await login(role === 'viewer' ? 'caller' : 'viewer')
    if (role === 'viewer') check(label + ' principal switch does not inherit draft', await compose.inputValue() === '')
    sessions.clear(); emit({ aggregate_type: 'agent', event_type: 'agent.updated', agent })
    await button('登录').waitFor()
    check(label + ' 401 clears directory', !await page.locator('.channel').count())
    await ctx.close()
  }
  check('no renderer exceptions', !errors.length)
  await fs.writeFile(path.join(output, 'browser.json'), JSON.stringify({ evidence: 'UI contract fixture; not backend registration', browser: browser.version(), cases, writes, errors }, null, 2) + '\n')
  console.log(cases.join('\n'))
} finally {
  releaseOverview?.(); await browser.close(); for (const stream of streams) stream.end(); server.closeAllConnections(); server.close()
}
