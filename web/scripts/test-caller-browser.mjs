// Exercise the built UI against an isolated loopback API fixture.
import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import fs from 'node:fs/promises'
import http from 'node:http'
import { createRequire } from 'node:module'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const require = createRequire(import.meta.url)
const { chromium } = require(require.resolve('playwright-core', {
  paths: [process.env.PLAYWRIGHT_MODULE_ROOT || process.cwd()],
}))
const output = process.argv[2]
if (!output) throw Error('Pass a directory for browser evidence')
await fs.mkdir(output, { recursive: true })
const dist = fileURLToPath(new URL('../dist/', import.meta.url))
const agents = ['orchestrator', 'quote-service'].map(id => ({ id, organization_id: 'default' }))
const workers = agents.map(({ id }) => ({
  agent_id: id, generation: 1, status: 'online', lease_until: new Date(Date.now() + 3600000),
}))
const tasks = []
function addTask(agent, status, content, intent = 'query') {
  const id = 'fixture-' + (tasks.length + 1)
  const time = new Date(Date.now() + tasks.length * 1000).toISOString()
  const task = { id, version: 2, target_agent_id: agent, status, content, summary: content, intent, created_at: time, updated_at: time }
  tasks.push(task)
  return task
}
for (const { id } of agents) {
  for (const status of ['succeeded', 'running', 'waiting_input', 'waiting_approval']) {
    addTask(id, status, id + ' ' + status)
  }
}
const approvals = tasks.filter(t => t.status === 'waiting_approval').map(t => ({
  approval_request_id: 'approval-' + t.id, task_id: t.id, scope_digest: 'fixture', expected_run_version: 1,
}))
// A pending task can appear in the inbox before its approval request is available.
for (const { id } of agents) addTask(id, 'waiting_approval', id + ' pending review')
const sessions = new Map()
const streams = new Map()
const writes = []
const cases = []
const errors = []
const fixturePassword = randomUUID()
const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://127.0.0.1')
  const p = url.pathname
  const json = (value, status = 200) => { res.writeHead(status, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(value)) }
  if (!p.startsWith('/api/')) {
    const file = path.resolve(dist, '.' + (p === '/' ? '/index.html' : p))
    if (!file.startsWith(dist)) return json({}, 404)
    try {
      const data = await fs.readFile(file)
      const type = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.png': 'image/png' }
      res.setHeader('Content-Type', type[path.extname(file)] || 'application/octet-stream')
      res.end(data)
    } catch { json({}, 404) }
    return
  }
  const chunks = []
  for await (const chunk of req) chunks.push(chunk)
  const body = chunks.length ? JSON.parse(Buffer.concat(chunks)) : {}
  const session = sessions.get(req.headers.cookie)
  if (p === '/api/auth/v1/login') {
    const role = body.username
    if (!['caller', 'owner', 'operator', 'viewer'].includes(role) || body.password !== fixturePassword) return json({}, 403)
    const cookie = 'fixture=' + randomUUID()
    const value = { principal: { username: role, user_id: role, roles: [role] }, csrf_token: randomUUID() }
    sessions.set(cookie, value)
    res.setHeader('Set-Cookie', cookie + '; HttpOnly; SameSite=Strict; Path=/')
    return json(value)
  }
  if (!session) return json({}, 401)
  const role = session.principal.roles[0]
  if (p === '/api/auth/v1/session') return json(session)
  if (p === '/api/observe/v1/overview') return json({ agents, workers, tasks, approvals, live_after_sequence: 0 })
  if (p === '/api/observe/v1/events/stream') {
    res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache' })
    res.write(': connected\n\n')
    streams.set(role, res)
    return
  }
  if (p === '/api/observe/v1/network-profiles') return json({ profiles: [] })
  if (p === '/api/observe/v1/execution-options') return json({ backends: [{
    agent_id: 'orchestrator', generation: 1, worker_id: 'fixture-worker', worker_status: 'online',
    backend: { backend_id: 'fixture', descriptor: { network_modes: ['inherit', 'direct'] } },
  }] })
  if (p === '/api/observe/v1/tasks') {
    const agent = url.searchParams.get('agent_id')
    return json({ tasks: tasks.filter(t => !agent || t.target_agent_id === agent) })
  }
  const task = tasks.find(t => p === '/api/observe/v1/tasks/' + t.id)
  if (p.startsWith('/api/observe/v1/tasks/') && task) {
    const runs = task.status === 'succeeded' ? [{ run_id: 'run-' + task.id, status: 'succeeded', started_at: task.created_at }] : []
    return json({ task, run_attempts: runs, messages: [], events: [], live_after_sequence: 0 })
  }
  if (req.method === 'POST' && p.startsWith('/api/control/')) {
    const idempotent = Boolean(body.meta?.idempotency_key) && req.headers['idempotency-key'] === body.meta.idempotency_key
    const csrf = req.headers['x-csrf-token'] === session.csrf_token
    const { meta, ...fields } = body
    writes.push({ role, path: p, ...fields, version: meta?.expected_version, csrf, idempotent })
    if (!csrf || !idempotent) return json({}, 403)
    if (p === '/api/control/v1/tasks') {
      const created = addTask(body.target_agent_id, 'queued', body.content, body.intent)
      return json({ task_id: created.id, task_status: created.status, task_version: 1, sequence: tasks.length })
    }
    return json({ accepted: true })
  }
  json({}, 404)
})
await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
const origin = 'http://127.0.0.1:' + server.address().port
const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE })
const check = (label, value) => { assert.ok(value, label); cases.push(label) }
const matchedControl = /^(批准|拒绝|停止|停止此任务|接受结果|需修改)$/
const settingsControl = /添加新代理|测试连接|保存并应用/

try {
  for (const role of ['caller', 'owner', 'operator', 'viewer']) {
    const mobile = role === 'caller'
    const ctx = await browser.newContext({
      viewport: mobile ? { width: 412, height: 915 } : { width: 1280, height: 900 },
      hasTouch: mobile, isMobile: mobile, serviceWorkers: 'block',
    })
    const page = await ctx.newPage()
    page.setDefaultTimeout(7000)
    page.on('pageerror', err => errors.push(err.message))
    const button = name => page.getByRole('button', { name, exact: typeof name === 'string' })
    const compose = page.getByRole('textbox', { name: '消息', exact: true })
    const activate = locator => mobile ? locator.tap() : locator.click()
    const switchTo = async label => {
      await activate(page.locator('.channel').filter({ hasText: label }))
      await page.getByRole('heading', { name: label + '对话' }).waitFor()
      await page.locator('.entry.expert').first().waitFor()
    }
    const post = async (label, action) => {
      const response = page.waitForResponse(r => r.url().startsWith(origin + '/api/control/') && r.request().method() === 'POST')
      await action()
      check(label, (await response).ok())
      await page.waitForFunction(() => document.querySelector('#command').value === '')
    }
    await page.goto(origin)
    await page.getByLabel('用户名').fill(role)
    await page.getByLabel('密码').fill(fixturePassword)
    await activate(button('登录'))
    await page.getByText('已连接', { exact: true }).waitFor()
    await page.locator('.entry.expert').first().waitFor()
    if (role === 'caller') {
      check('caller authenticated in orchestrator channel', await compose.isEnabled())
      check('caller has send with active tasks', await button('发送').isVisible() && await button('停止').count() === 0)
      for (const channel of ['总指挥', '行情']) {
        await switchTo(channel)
        check(channel + ' caller review and task controls hidden', !(await button(matchedControl).count()) && !(await page.getByText('添加验收备注', { exact: true }).count()))
        check(channel + ' caller pending bubble and pinned task use neutral wording',
          await page.locator('.task-state.waiting_approval').first().innerText() === '等待审批' &&
          (await page.locator('.pinned-todo').allTextContents()).some(text => text.includes('等待审批 ·')) &&
          !(await page.locator('body').textContent()).includes('等待你审批'))
        await activate(button('待办'))
        check(channel + ' caller inbox uses neutral wording',
          (await page.locator('.todo-list').innerText()).includes(' · 等待审批') &&
          !(await page.locator('.todo-list').textContent()).includes('等待你审批'))
        check(channel + ' caller inbox preserves read access', await button('查看相关对话').first().isVisible() && !(await button(matchedControl).count()))
        await activate(button('关闭抽屉'))
        await activate(button('网络设置'))
        await page.getByText('实际生效:').waitFor()
        check(channel + ' caller settings read-only', !(await button(settingsControl).count()) && !(await page.getByRole('radio').count()))
        await activate(button('关闭抽屉'))
      }
      check('other channel denies compose, supplement, continuation', await compose.isDisabled() && await button('发送').isDisabled() && !(await button('补充信息').count()) && !(await button('继续追问').count()))
      await page.getByText('当前账号仅可向总指挥派单', { exact: true }).waitFor()
      await page.screenshot({ path: path.join(output, 'caller-other-mobile.png') })
      await activate(button('历史记录'))
      await page.locator('.history-list button').first().waitFor()
      check('caller history list and filter use neutral approval wording',
        (await page.locator('.history-list').innerText()).includes(' · 等待审批') &&
        await page.locator('[aria-label="状态筛选"] option[value="waiting_approval"]').textContent() === '等待审批' &&
        !(await page.locator('dialog').textContent()).includes('等待你审批'))
      await activate(button('关闭抽屉'))
      await switchTo('总指挥')
      await compose.fill('fixture retained draft')
      await switchTo('行情')
      check('other channel has isolated draft', await compose.inputValue() === '')
      await switchTo('总指挥')
      check('draft survives round trip', await compose.inputValue() === 'fixture retained draft')
      await page.reload()
      await page.getByText('已连接', { exact: true }).waitFor()
      check('draft survives reload', await compose.inputValue() === 'fixture retained draft')
      await ctx.setOffline(true)
      await page.getByText('当前离线，草稿已保留。恢复后可手动发送。', { exact: true }).waitFor()
      check('offline blocks submit', await button('发送').isDisabled())
      const firstStream = streams.get(role)
      await ctx.setOffline(false)
      await page.getByText('已连接', { exact: true }).waitFor()
      check('SSE reconnected without replaying draft', streams.get(role) !== firstStream && !writes.length && await button('发送').isEnabled())
      await page.screenshot({ path: path.join(output, 'caller-orchestrator-mobile.png') })
      await post('caller sends direct task', () => activate(button('发送')))
      await activate(page.locator('.pinned-todo').getByRole('button', { name: '补充信息' }))
      await compose.fill('fixture supplement')
      await post('caller sends task supplement', () => activate(button('发送')))
      await activate(button('继续追问'))
      await compose.fill('fixture followup')
      await post('caller continues terminal task', () => activate(button('发送')))
      const [direct, supplement, followup] = writes
      check('exact three allowed requests with correct destinations and CAS', writes.length === 3 &&
        direct.path === '/api/control/v1/tasks' && direct.target_agent_id === 'orchestrator' && !direct.new_session &&
        direct.content === 'fixture retained draft' && !direct.parent_task_id &&
        supplement.path === '/api/control/v1/tasks/' + tasks[2].id + '/messages' && supplement.version === tasks[2].version &&
        followup.path === direct.path && followup.parent_task_id === tasks[0].id && followup.target_agent_id === 'orchestrator' && followup.continue_context &&
        writes.every(w => w.csrf && w.idempotent))
    } else {
      await switchTo('行情')
      if (role === 'viewer') {
        check('viewer has read-only compose and controls', await compose.isDisabled() && await button('批准').isDisabled() && await button('停止').isDisabled() && await button('接受结果').isDisabled())
      } else {
        check(role + ' retains approval prompt', await page.locator('.task-state.waiting_approval').first().innerText() === '等待你审批')
        check(role + ' can control other-channel tasks', await compose.isEnabled() && await button('批准').isEnabled() &&
          await button('接受结果').isEnabled() && await button('停止').isEnabled())
        await compose.fill(role + ' fixture task')
        await post(role + ' sends to non-orchestrator', () => activate(button('发送')))
        check(role + ' request targets selected channel', writes.at(-1).target_agent_id === 'quote-service')
      }
      await activate(button('网络设置'))
      await page.getByText('实际生效:').waitFor()
      check(role + ' settings permissions preserved', (await button('保存并应用').isEnabled()) === (role !== 'viewer'))
    }
    await ctx.close()
  }
  check('no renderer exceptions', !errors.length)
  await fs.writeFile(path.join(output, 'browser.json'), JSON.stringify({ browser: browser.version(), cases, writes, errors }, null, 2) + '\n')
  console.log(cases.join('\n'))
} finally {
  await browser.close()
  for (const stream of streams.values()) stream.end()
  server.closeAllConnections()
  server.close()
}
