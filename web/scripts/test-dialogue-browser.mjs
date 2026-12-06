// Real Chromium DOM/scroll/network prototype. All API data is an isolated fixture.
import assert from 'node:assert/strict'
import fs from 'node:fs/promises'
import http from 'node:http'
import path from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
const require = createRequire(import.meta.url)
const { chromium } = require(require.resolve('playwright-core', { paths: [process.env.PLAYWRIGHT_MODULE_ROOT || process.cwd()] }))
const output = process.argv[2]
if (!output) throw Error('Pass evidence directory')
await fs.mkdir(output, { recursive: true })
const dist = fileURLToPath(new URL('../dist/', import.meta.url))
const requests = [], results = [], errors = [], streams = new Set()
const logoutOnly = process.argv.includes('--logout')
let finishLogout
const logoutGate = new Promise(resolve => { finishLogout = resolve })
let sequence = 100, sseReady = false, unauthorized = false, account = 'viewer-a'
const agents = ['orchestrator', 'quote-service'].map(id => ({ id, organization_id: 'default' }))
const tasks = agents.flatMap(({ id }) => Array.from({ length: 8 }, (_, i) => ({
  id: id + '-' + i, target_agent_id: id, version: 1, status: 'succeeded', intent: 'query',
  summary: `摘要 ${id} ${i}`, content: `完整问题 ${id} ${i}`, result: `完整回复 ${id} ${i}\n\n` + '真实浏览器验证滚动保持。 '.repeat(80),
  created_at: new Date(Date.parse('2026-12-06T00:00:00Z') + i * 1000).toISOString(),
  updated_at: new Date(Date.parse('2026-12-06T00:00:00Z') + i * 1000).toISOString(),
})))
// Force capped overview index initialization without exposing more channel tasks.
const fillers = Array.from({ length: 84 }, (_, i) => ({ ...tasks[0], id: 'other-' + i, target_agent_id: 'other' }))
const summary = t => { const { content, result, ...rest } = t; return rest }
const startSSE = res => { res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache' }); res.write(': ready\n\n') }
const emit = (type, task) => {
  sequence++
  for (const res of streams) if (!res.destroyed && res.headersSent) res.write(`id: ${sequence}\ndata: ${JSON.stringify({ event_type: type, aggregate_type: type === 'worker.heartbeat' ? 'worker_instance' : 'task', task: task ? { ...summary(task), task_id: task.id, agent_id: task.target_agent_id } : undefined })}\n\n`)
}
const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://127.0.0.1'), p = url.pathname
  const json = (body, code = 200) => { if (res.destroyed) return; res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(body)) }
  if (!p.startsWith('/api/')) {
    const file = path.resolve(dist, '.' + (p === '/' ? '/index.html' : p))
    if (!file.startsWith(dist)) return json({}, 404)
    try { const body = await fs.readFile(file); res.setHeader('Content-Type', { '.js': 'text/javascript', '.html': 'text/html', '.css': 'text/css' }[path.extname(file)] || 'application/octet-stream'); res.end(body) } catch { json({}, 404) }
    return
  }
  requests.push({ path: p, query: url.search, method: req.method, time: Date.now() })
  if (p === '/api/auth/v1/logout') {
    if (logoutOnly) { await logoutGate; return json({ error: 'isolated logout failure' }, 503) }
    account = ''; return json({})
  }
  if (p === '/api/auth/v1/login') { account = 'viewer-b'; unauthorized = false }
  if (p.startsWith('/api/auth/')) return account ? json({ principal: { user_id: account, username: account, roles: ['viewer'] }, csrf_token: 'fixture-only' }) : json({}, 401)
  if (unauthorized) return json({}, 401)
  if (p === '/api/observe/v1/overview') return json({ agents, workers: agents.map(a => ({ agent_id: a.id, generation: 1, status: 'online', lease_until: new Date(Date.now() + 60000) })), tasks: [...tasks, ...fillers].map(summary), approvals: [], live_after_sequence: sequence })
  if (p.endsWith('/events/stream')) {
    streams.add(res); req.on('close', () => streams.delete(res))
    if (sseReady) startSSE(res)
    return
  }
  if (p === '/api/observe/v1/tasks') {
    if (url.searchParams.has('status') || url.searchParams.has('delegated_from_agent_id')) return json({ tasks: [] })
    const list = tasks.filter(t => t.target_agent_id === url.searchParams.get('agent_id')).sort((a, b) => b.updated_at.localeCompare(a.updated_at))
    const start = Number(url.searchParams.get('cursor') || 0), end = start + Number(url.searchParams.get('limit') || 100)
    await new Promise(r => setTimeout(r, 60))
    return json({ tasks: list.slice(start, end).map(summary), has_more: end < list.length, next_cursor: end < list.length ? String(end) : '' })
  }
  const t = tasks.find(t => p.endsWith('/tasks/' + t.id))
  if (t) {
    const limit = Number(url.searchParams.get('limit')), before = Number(url.searchParams.get('before_sequence'))
    await new Promise(r => setTimeout(r, t.id.endsWith('-7') ? 750 : 140))
    return json({ task: { ...t, content: t.content + ' ' + account }, messages: [], run_attempts: [],
      events: limit === 0 ? [] : [{ sequence: before ? 1 : sequence, created_at: t.updated_at, event_type: 'task.succeeded' }],
      live_after_sequence: sequence, snapshot_sequence: sequence, has_older_events: !before,
      history_before_sequence: before ? 1 : limit === 0 ? sequence + 1 : sequence, has_more_live_events: false })
  }
  return json({}, 404)
})
await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE })
const check = (name, condition) => { assert.ok(condition, name); results.push(name) }
const detailRequests = () => requests.filter(r => /\/tasks\/[^/]+$/.test(r.path))
const listRequests = () => requests.filter(r => r.path.endsWith('/tasks') && new URLSearchParams(r.query).has('agent_id'))
let context
try {
  context = await browser.newContext({ viewport: { width: 1280, height: 900 }, serviceWorkers: 'block' })
  const page = await context.newPage(); page.setDefaultTimeout(6000)
  page.on('pageerror', error => errors.push(error.message))
  await page.goto('http://127.0.0.1:' + server.address().port)
  if (logoutOnly) {
    await page.locator('.entry.you').filter({ hasText: '完整问题 orchestrator 7' }).waitFor()
    sseReady = true; for (const res of streams) startSSE(res)
    await page.getByText('已连接', { exact: true }).waitFor()
    const pendingDetail = page.waitForRequest(request => request.url().includes('/tasks/quote-service-7?'))
    await page.locator('.channel').filter({ hasText: '行情' }).click()
    await pendingDetail
    await page.getByRole('button', { name: '退出', exact: true }).click()
    await page.getByText('本地已退出，正在结束服务端会话…').waitFor()
    check('logout clears visible dialogue before server response', await page.locator('.entry').count() === 0)
    check('server logout request is still sent', requests.some(request => request.path.endsWith('/logout') && request.method === 'POST'))
    check('login is held until pending remote logout resolves', await page.getByRole('button', { name: '登录', exact: true }).isDisabled())
    const readCount = requests.filter(request => request.path.startsWith('/api/observe/')).length
    await page.waitForTimeout(1000)
    check('late detail replies cannot restore old dialogue', await page.locator('.entry').count() === 0)
    check('pending logout cannot start new observe reads', requests.filter(request => request.path.startsWith('/api/observe/')).length === readCount)
    finishLogout()
    await page.getByRole('alert').filter({ hasText: '服务端退出未获确认' }).waitFor()
    check('failed remote logout keeps local session ended', await page.locator('.entry').count() === 0 && await page.getByLabel('用户名').isVisible())
    check('failure is explicit and permits intentional new login', await page.getByRole('button', { name: '登录', exact: true }).isEnabled())
    await page.screenshot({ path: path.join(output, 'logout-failure.png') })
  } else {
  await page.locator('.entry.you').filter({ hasText: '摘要 orchestrator' }).first().waitFor()
  check('overview summary paints while SSE headers are withheld', !sseReady)
  await page.screenshot({ path: path.join(output, '01-summary-before-sse.png') })
  await page.locator('.entry.you').filter({ hasText: '完整问题 orchestrator 6' }).waitFor()
  check('fast detail paints before slow detail', await page.locator('.entry.you').filter({ hasText: '摘要 orchestrator 7' }).count() === 1)
  await page.locator('.entry.you').filter({ hasText: '完整问题 orchestrator 7' }).waitFor()
  check('read completes before SSE open with list4 and four detail0 requests', listRequests().length === 1 && listRequests()[0].query.includes('limit=4') && detailRequests().length === 4 && detailRequests().every(r => r.query === '?limit=0'))
  sseReady = true; for (const res of streams) startSSE(res)
  await page.getByText('已连接', { exact: true }).waitFor()
  await page.waitForTimeout(250)
  check('SSE open does not repeat full channel fetch', listRequests().length === 1 && detailRequests().length === 4)
  await page.locator('.channel').filter({ hasText: '行情' }).click()
  await page.locator('.entry.you').filter({ hasText: '完整问题 quote-service 7' }).waitFor()
  const detailsBefore = detailRequests().length
  await page.locator('.channel').filter({ hasText: '总指挥' }).click()
  await page.locator('.entry.you').filter({ hasText: '完整问题 orchestrator 7' }).waitFor()
  await page.waitForTimeout(150)
  check('cached return keeps terminal details without new detail reads', detailRequests().length === detailsBefore)
  check('channel switches do not reload global waiting index', requests.filter(r => /status=waiting/.test(r.query)).length === 2)
  const overviewBefore = requests.filter(r => r.path.endsWith('/overview')).length
  for (let i = 0; i < 20; i++) emit('worker.heartbeat')
  emit('runtime.turn.output', tasks.find(t => t.id === 'orchestrator-7'))
  await page.waitForTimeout(800)
  check('ordinary output and heartbeat burst does not fetch overview', requests.filter(r => r.path.endsWith('/overview')).length === overviewBefore)
  await page.locator('.steps > summary').last().click()
  await page.waitForTimeout(900)
  check('explicit steps expansion requests limit60 exactly once', detailRequests().filter(r => r.query === '?limit=60').length === 1)
  await page.screenshot({ path: path.join(output, '02-cached-dialogue.png') })
  // Near-top incremental read must preserve the first visible existing entry.
  const anchor = await page.locator('.conversation').evaluate(box => {
    box.scrollTop = 80
    const item = [...box.querySelectorAll('.entry')].find(el => el.getBoundingClientRect().bottom > box.getBoundingClientRect().top)
    item.dataset.anchor = 'scroll-test'
    return item.getBoundingClientRect().top
  })
  await page.waitForTimeout(1100)
  check('near-top scroll loads older four tasks', listRequests().some(r => r.query.includes('cursor=4')))
  const after = await page.locator('[data-anchor="scroll-test"]').evaluate(el => el.getBoundingClientRect().top)
  check('older progressive paint preserves visible scroll anchor', Math.abs(after - anchor) < 3)
  await page.screenshot({ path: path.join(output, '03-history-anchor.png') })
  unauthorized = true
  await page.locator('.channel').filter({ hasText: '行情' }).click()
  await page.getByLabel('用户名').waitFor()
  check('401 removes all dialogue immediately', await page.locator('.entry').count() === 0)
  await page.getByLabel('用户名').fill('viewer-b'); await page.getByLabel('密码').fill('fixture-only')
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.locator('.entry.you').filter({ hasText: 'viewer-b' }).first().waitFor()
  check('next principal cannot see prior full dialogue', !(await page.locator('.conversation').textContent()).includes('viewer-a'))
  }
  check('no business mutation requests', !requests.some(r => r.path.startsWith('/api/control/')))
  check('no browser exceptions', errors.length === 0)
  await fs.writeFile(path.join(output, 'summary.json'), JSON.stringify({ boundary: 'Chromium with isolated loopback API fixture, not production HTTPS/API verification', results, requests, errors }, null, 2))
  console.log(JSON.stringify({ passed: results.length, results }))
} catch (error) {
  await fs.writeFile(path.join(output, 'failure.json'), JSON.stringify({ message: error.message, results, requests, errors }, null, 2))
  throw error
} finally {
  finishLogout()
  await context?.close(); await browser.close()
  for (const res of streams) res.destroy()
  await new Promise(resolve => server.close(resolve))
}
