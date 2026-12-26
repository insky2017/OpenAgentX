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
const engineering = process.argv.includes('--engineering')
const inquiryPrefix = '本轮为 OpenAgentX 跨域只读询问。只核查事实并作答，必要时读取源码或资料；不要修改文件、配置、服务或派发写任务。只读是提示词软约束，并非 OS 沙箱保证。需要补充信息时直接说明；最终回复给出答案及可核对依据。\n\n问题：\n'
const inquiryQuestion = '请核对行情接口的真实字段与错误边界。\n保留原始请求例子。'
const agents = ['orchestrator', 'quote-service'].map(id => ({ id, organization_id: 'default' }))
const workers = agents.map(({ id }) => ({
  agent_id: id, generation: 1, status: 'online', lease_until: new Date(Date.now() + 3600000),
}))
const tasks = []
function addTask(agent, status, content, intent = 'query') {
  const id = 'fixture-' + (tasks.length + 1)
  const time = new Date(Date.now() + tasks.length * 1000).toISOString()
  const task = { id, version: 2, target_agent_id: agent, status, content, summary: content, intent, created_at: time, updated_at: time }
  if (status === 'succeeded') task.result = '已回复 ' + agent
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
if (engineering) {
  tasks[5].content = inquiryPrefix + inquiryQuestion
  tasks[5].summary = inquiryPrefix.split('\n')[0]
  tasks[5].parent_task_id = tasks[0].id
  tasks[8].content = inquiryPrefix + '确认总指挥审批问题'
  tasks[8].summary = inquiryPrefix.split('\n')[0]
  agents.unshift(...['z-offline', 'b-ready', 'a-ready', 'c-waiting-offline'].map(id => ({ id, organization_id: 'default' })))
  workers.push(...['a-ready', 'b-ready'].map(agent_id => ({ agent_id, generation: 1, status: 'online', lease_until: new Date(Date.now() + 3600000) })))
  addTask('c-waiting-offline', 'waiting_input', 'offline waiting question')
}
const sessions = new Map()
const streams = new Map()
const journal = []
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
  if (p === '/api/auth/v1/logout') { sessions.delete(req.headers.cookie); return json({}) }
  if (p === '/api/auth/v1/session') return json(session)
  if (p === '/api/observe/v1/overview') return json({ agents, workers, tasks, approvals, live_after_sequence: journal.length })
  if (p === '/api/observe/v1/events/stream') {
    res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache' })
    res.write(': connected\n\n')
    streams.set(role, res)
    if (engineering) for (const event of journal) if (event.sequence > Number(url.searchParams.get('after_sequence') || 0)) res.write(event.frame)
    return
  }
  if (p === '/api/observe/v1/network-profiles') return json({ profiles: [] })
  if (p === '/api/observe/v1/execution-options') return json({ backends: [{
    agent_id: 'orchestrator', generation: 1, worker_id: 'fixture-worker', worker_status: 'online',
    backend: { backend_id: 'fixture', descriptor: { network_modes: ['inherit', 'direct'] } },
  }] })
  if (p === '/api/observe/v1/tasks') {
    const agent = url.searchParams.get('agent_id')
    return json({ tasks: tasks.filter(t => !agent || t.target_agent_id === agent).map(t => engineering ? { ...t, content: undefined } : t) })
  }
  const task = tasks.find(t => p === '/api/observe/v1/tasks/' + t.id)
  if (p.startsWith('/api/observe/v1/tasks/') && task) {
    const runs = task.status === 'succeeded' ? [{ run_id: 'run-' + task.id, status: 'succeeded', started_at: task.created_at }] : []
    return json({ task, review: runs.length ? { decision: 'accepted', note: '历史验收备注' } : null, run_attempts: runs, messages: [], events: [], live_after_sequence: 0 })
  }
  if (req.method === 'POST' && p.startsWith('/api/control/')) {
    const idempotent = Boolean(body.meta?.idempotency_key) && req.headers['idempotency-key'] === body.meta.idempotency_key
    const csrf = req.headers['x-csrf-token'] === session.csrf_token
    const { meta, ...fields } = body
    writes.push({ role, path: p, ...fields, version: meta?.expected_version, csrf, idempotent })
    if (!csrf || !idempotent) return json({}, 403)
    const approval = approvals.find(a => p === '/api/control/v1/approvals/' + a.approval_request_id + '/decisions')
    if (approval) {
      const task = tasks.find(t => t.id === approval.task_id)
      if (meta.expected_version !== task.version) {
        res.writeHead(409, { 'Content-Type': 'text/plain' })
        return res.end('task version conflict')
      }
      return json({ decision: { approval_request_id: approval.approval_request_id, decision: body.decision } })
    }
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
  for (const role of engineering ? [] : ['caller', 'owner', 'operator', 'viewer']) {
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
    const completed = page.locator('.entry.expert').filter({ has: page.locator('.task-state.succeeded') }).first()
    await completed.waitFor()
    check(role + ' terminal bubble has no action row or review UI',
      !await completed.locator('.actions, .reviewed, .review-note').count() &&
      !/接受结果|需修改|添加验收备注|继续追问|你已接受结果|历史验收备注/.test(await completed.textContent()))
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
      check('other channel denies compose, supplement, continuation', await compose.isDisabled() && await button('发送').isDisabled() && !(await button('补充信息').count()) && !await page.locator('.markdown-tools button').filter({hasText:'引用此消息'}).count())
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
      check('reference hidden until expanded', !await button('引用此消息').count())
      await activate(completed.locator('.markdown-tools > summary'))
      await activate(button('引用此消息'))
      check('reference context in composer', (await page.locator('.context').innerText()).includes('引用 · orchestrator succeeded'))
      await compose.fill('fixture followup')
      await post('caller continues terminal task', () => activate(button('发送')))
      const [direct, supplement, followup] = writes
      check('exact three allowed requests with correct destinations and CAS', writes.length === 3 &&
        direct.path === '/api/control/v1/tasks' && direct.target_agent_id === 'orchestrator' && !direct.new_session &&
        direct.content === 'fixture retained draft' && direct.intent === 'query' && !direct.parent_task_id &&
        supplement.path === '/api/control/v1/tasks/' + tasks[2].id + '/messages' && supplement.version === tasks[2].version &&
        followup.path === direct.path && followup.parent_task_id === tasks[0].id && followup.target_agent_id === 'orchestrator' && followup.continue_context &&
        writes.every(w => w.csrf && w.idempotent && !w.new_session))
      await activate(page.locator('.mode.query'))
      await compose.fill('fixture mutation')
      await post('caller also sends explicit mutation', () => activate(button('发送')))
      check('caller mutation preserves destination and session boundary', writes.at(-1).intent === 'mutation' && writes.at(-1).target_agent_id === 'orchestrator' && !writes.at(-1).new_session)
    } else {
      await switchTo('行情')
      if (role === 'viewer') {
        check('viewer has no compose or task controls', await compose.count() === 0 && await button(matchedControl).count() === 0 && await page.locator('.mode').count() === 0 && !await page.locator('.markdown-tools button').filter({hasText:'引用此消息'}).count())
      } else {
        check(role + ' retains approval prompt', await page.locator('.task-state.waiting_approval').first().innerText() === '等待你审批')
        check(role + ' can control other-channel tasks', await compose.isEnabled() && await button('批准').isEnabled() &&
          await button('拒绝').isEnabled() && await button('停止此任务').first().isEnabled() && await button('停止').isEnabled())
        await compose.fill(role + ' fixture task')
        await post(role + ' sends to non-orchestrator', () => activate(button('发送')))
        check(role + ' request targets selected channel', writes.at(-1).target_agent_id === 'quote-service')
        const pending = tasks.find(t => t.target_agent_id === 'quote-service' && t.status === 'waiting_approval')
        const oldVersion = pending.version
        pending.version += 5
        const rejected = page.waitForResponse(r => r.url().includes('/decisions') && r.request().method() === 'POST')
        await activate(button('批准'))
        check(role + ' approval sends task version and rejects stale version', (await rejected).status() === 409 && writes.at(-1).version === oldVersion && writes.at(-1).version !== approvals.find(a => a.task_id === pending.id).expected_run_version)
        await page.getByText('审批提交冲突，请核对最新版本后重试。', { exact: true }).waitFor()
        await page.locator('.diagnostics').filter({ hasText: `任务 ${pending.id} · 版本 ${pending.version}` }).first().waitFor({ state: 'attached' })
        check(role + ' conflict unlocks manual retry', await button('批准').isEnabled())
        const accepted = page.waitForResponse(r => r.url().includes('/decisions') && r.request().method() === 'POST')
        await activate(button('批准'))
        check(role + ' retry uses refreshed task CAS with CSRF and idempotency', (await accepted).status() === 200 && writes.at(-1).version === pending.version && writes.at(-1).csrf && writes.at(-1).idempotent)
        await page.getByText('已批准本次执行。', { exact: true }).waitFor()
        if (role === 'operator') {
          let failVersionRead = true
          await page.route('**/api/observe/v1/overview', async route => {
            const response = await route.fetch(), body = await response.json()
            for (const task of body.tasks) if (task.id === pending.id) delete task.version
            await route.fulfill({ response, json: body })
          })
          await page.route('**/api/observe/v1/tasks/' + pending.id + '?*', async route => {
            const fallback = new URL(route.request().url()).searchParams.get('limit') === '1'
            if (fallback && failVersionRead) return route.fulfill({ status: 503, body: 'fixture version read unavailable' })
            const response = await route.fetch(), body = await response.json()
            if (!fallback) delete body.task.version
            await route.fulfill({ response, json: body })
          })
          await page.reload()
          await page.getByText('已连接', { exact: true }).waitFor()
          await page.locator('.entry.expert').first().waitFor()
          const beforeReadFailure = writes.length
          await activate(button('批准'))
          await page.getByText('审批任务版本读取失败，请重试。', { exact: true }).waitFor()
          check('missing task version read failure sends no approval POST', writes.length === beforeReadFailure && await button('批准').isEnabled())
          failVersionRead = false
          const recovered = page.waitForResponse(r => r.url().includes('/decisions') && r.request().method() === 'POST')
          await activate(button('批准'))
          check('missing task version is fetched before approval without guessing', (await recovered).ok() && writes.at(-1).version === pending.version && writes.length === beforeReadFailure + 1)
        }
      }
      await activate(button('网络设置'))
      await page.getByText('实际生效:').waitFor()
      check(role + ' settings permissions preserved', role === 'viewer' ? await button(settingsControl).count() === 0 && await page.getByRole('radio').count() === 0 : await button('保存并应用').isEnabled())
    }
    await ctx.close()
  }
  if (engineering) {
    let sequence = 0
    const emit = (role, task, status, event_type = 'task.settled') => {
      task.status = status
      task.updated_at = new Date().toISOString()
      const frame = `id: ${++sequence}\ndata: ${JSON.stringify({ event_type, aggregate_type: 'task', task: { ...task, task_id: task.id, agent_id: task.target_agent_id } })}\n\n`
      journal.push({ sequence, frame })
      streams.get(role)?.write(frame)
    }
    for (const viewport of [{ width: 390, height: 844 }, { width: 412, height: 915 }, { width: 1280, height: 900 }]) {
      for (const role of ['owner', 'caller', 'viewer']) {
        const mobile = viewport.width < 600, label = role + '-' + viewport.width
        const ctx = await browser.newContext({ viewport, hasTouch: mobile, isMobile: mobile, serviceWorkers: 'block', permissions: ['clipboard-read', 'clipboard-write'] })
        const page = await ctx.newPage()
        page.setDefaultTimeout(8000)
        page.on('pageerror', err => errors.push(err.message))
        const button = name => page.getByRole('button', { name, exact: typeof name === 'string' })
        const activate = locator => mobile ? locator.tap() : locator.click()
        const switchTo = async id => {
          await activate(page.locator('.channel').filter({ hasText: id }))
          await page.waitForFunction(() => !document.querySelector('.empty h3')?.textContent.includes('载入'))
        }
        const login = async (username = role) => {
          await page.goto(origin)
          await page.getByLabel('用户名').fill(username)
          await page.getByLabel('密码').fill(fixturePassword)
          await activate(button('登录'))
          await page.getByText('已连接', { exact: true }).waitFor()
          await page.locator('.entry.expert').first().waitFor()
        }
        await login()
        check(label + ' initial historical terminal tasks create no unread', !await page.locator('.completion-unread').count() && !(await page.title()).includes('完工未读'))
        const sorted = await page.locator('.channel').allTextContents()
        check(label + ' exact sorting', ['总指挥','c-waiting-offline','行情','a-ready','b-ready','z-offline'].every((name, i) => sorted[i].includes(name)))
        await page.locator('.delegated-question').filter({ hasText: '请核对行情接口' }).waitFor()
        check(label + ' delegated child shows expert state and real question', (await page.locator('.delegated-tasks').innerText()).includes('行情') && !(await page.locator('.delegated-tasks').innerText()).includes('本轮为 OpenAgentX'))
        if (role === 'owner') {
          await page.locator('.delegated-tasks').first().scrollIntoViewIfNeeded()
          await page.screenshot({ path: path.join(output, label + '-delegated.png') })
        }
        check(label + ' child row stays within bubble', await page.locator('.delegated-tasks button').evaluateAll(nodes => nodes.every(n => n.getBoundingClientRect().right <= n.closest('.bubble').getBoundingClientRect().right)))
        check(label + ' pinned inquiry shows question only', (await page.locator('.pinned-todo').allTextContents()).some(x => x.includes('确认总指挥审批问题')))
        await activate(button('历史记录'))
        await page.locator('.history-list').getByText(inquiryQuestion, { exact: false }).waitFor()
        check(label + ' history resolves summary-only inquiry', !(await page.locator('.history-list').innerText()).includes('本轮为 OpenAgentX'))
        await activate(button('关闭抽屉'))
        await switchTo('行情')
        const inquiry = page.locator('#turn-' + tasks[5].id)
        await inquiry.getByText('跨仓询问', { exact: true }).waitFor()
        check(label + ' inquiry bubble hides fixed prefix', !(await inquiry.innerText()).includes('本轮为 OpenAgentX') && (await inquiry.innerText()).includes('请核对行情接口'))
        await activate(inquiry.locator('summary').filter({ hasText: '原文与复制' }))
        await activate(inquiry.getByRole('button', { name: '复制原文', exact: true }))
        check(label + ' copied source keeps exact full prefix and question', await page.evaluate(() => navigator.clipboard.readText()) === tasks[5].content)
        await activate(inquiry.getByRole('button', { name: '查看原文', exact: true }))
        check(label + ' source details retain full content', await inquiry.locator('pre').innerText() === tasks[5].content)
        await activate(inquiry.getByRole('button', { name: '返回渲染', exact: true }))
        await page.reload()
        await page.getByText('已连接', { exact: true }).waitFor()
        check(label + ' sorting does not change URL selection', new URL(page.url()).searchParams.get('agent') === 'quote-service' && (await page.locator('.channel[aria-pressed=true]').innerText()).includes('行情'))
        if (role === 'viewer') {
          check(label + ' viewer has no input or write controls', !await page.locator('.compose').count() && !await button(matchedControl).count() && !await button('补充信息').count() && !await page.locator('.markdown-tools button').filter({hasText:'引用此消息'}).count())
          await activate(button('网络设置'))
          await page.getByText('实际生效:').waitFor()
          check(label + ' viewer network read only', !await button(settingsControl).count() && !await page.getByRole('radio').count())
          await activate(button('关闭抽屉'))
        } else if (role === 'caller') {
          check(label + ' caller non-orchestrator read only', await page.getByLabel('消息', { exact: true }).isDisabled() && !await button(matchedControl).count() && !await button('补充信息').count())
          await switchTo('总指挥')
          check(label + ' caller orchestrator can compose with query default', await page.getByLabel('消息', { exact: true }).isEnabled() && await page.locator('.mode.query').count() === 1)
          check(label + ' caller has no forbidden task actions', !await button(matchedControl).count() && !await page.locator('[name=new_session]').count())
        } else {
          const pending = tasks.find(t => t.target_agent_id === 'c-waiting-offline')
          emit(role, pending, 'running', 'task.running')
          await page.waitForFunction(() => document.querySelectorAll('.channel')[1]?.textContent.includes('行情'))
          check(label + ' dynamic sorting preserves selected channel and URL', new URL(page.url()).searchParams.get('agent') === 'quote-service' && (await page.locator('.channel[aria-pressed=true]').innerText()).includes('行情'))
          emit(role, pending, 'waiting_input', 'task.waiting_input')
          await page.waitForFunction(() => document.querySelectorAll('.channel')[1]?.textContent.includes('c-waiting-offline'))
          check(label + ' other agent keeps mutation default', await page.locator('.mode.mutation').count() === 1)
          await activate(page.locator('.mode'))
          await switchTo('总指挥')
          check(label + ' orchestrator defaults query', await page.locator('.mode.query').count() === 1)
          await activate(page.locator('.mode'))
          await switchTo('行情')
          check(label + ' independent channel mode retained', await page.locator('.mode.query').count() === 1)
          await page.reload()
          await page.getByText('已连接', { exact: true }).waitFor()
          check(label + ' intent survives reload', await page.locator('.mode.query').count() === 1)
          await switchTo('总指挥')
          check(label + ' orchestrator mutation preference retained', await page.locator('.mode.mutation').count() === 1)
          await activate(page.locator('.pinned-todo').getByRole('button', { name: '补充信息' }))
          check(label + ' reply intent locked to task', await page.locator('.mode.query').isDisabled())
          await activate(button('取消关联'))
          const subject = tasks[5]
          emit(role, subject, 'succeeded')
          await page.locator('.completion-unread').waitFor()
          check(label + ' completion dot distinct from todo and title count', (await page.title()).includes('1 完工未读') && await page.locator('.channel-count').count() > 0)
          emit(role, subject, 'succeeded', 'run_attempt.finished')
          await page.waitForTimeout(300)
          check(label + ' repeated terminal snapshot not counted twice', (await page.title()).includes('1 完工未读'))
          await switchTo('行情')
          await page.waitForFunction(() => !document.title.includes('完工未读'))
          check(label + ' visiting channel clears completion unread', !await page.locator('.completion-unread').count())
          emit(role, subject, 'running', 'task.running')
          emit(role, subject, 'failed')
          await page.waitForTimeout(300)
          check(label + ' active channel completion never unread', !await page.locator('.completion-unread').count())
          await switchTo('总指挥')
          emit(role, subject, 'running', 'task.running')
          emit(role, subject, 'uncertain')
          await page.locator('.completion-unread').waitFor()
          check(label + ' uncertain completion also notifies', (await page.title()).includes('1 完工未读'))
          await switchTo('行情')
          await page.waitForFunction(() => !document.title.includes('完工未读'))
          emit(role, subject, 'running', 'task.running')
          await page.waitForTimeout(300)
          await switchTo('总指挥')
          await ctx.setOffline(true)
          await page.getByText('当前离线，草稿已保留。恢复后可手动发送。', { exact: true }).waitFor()
          emit(role, subject, 'failed')
          await ctx.setOffline(false)
          await page.getByText('已连接', { exact: true }).waitFor()
          await page.locator('.completion-unread').waitFor()
          check(label + ' offline completion replay adds unread after reconnect', (await page.title()).includes('1 完工未读'))
          await switchTo('行情')
          await page.waitForFunction(() => !document.title.includes('完工未读'))
          subject.status = 'running'
          await activate(button('退出'))
          await button('登录').waitFor()
          await login('caller')
          check(label + ' preferences isolated by principal', await page.locator('.mode.query').count() === 1)
          await activate(button('退出'))
          await button('登录').waitFor()
          await login('owner')
          await switchTo('总指挥')
          check(label + ' intent preference survives logout', await page.locator('.mode.mutation').count() === 1)
        }
        check(label + ' no horizontal viewport overflow', await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
        await page.screenshot({ path: path.join(output, label + '.png') })
        await ctx.close()
      }
    }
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
