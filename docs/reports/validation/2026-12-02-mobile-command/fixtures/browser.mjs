import { createRequire } from 'node:module'
import fs from 'node:fs'
import path from 'node:path'
import assert from 'node:assert/strict'
const require = createRequire(
  process.env.AGENT_BROWSER_PACKAGE ||
    '/home/sky/.nvm/versions/node/v20.19.4/lib/node_modules/agent-browser/package.json',
)
const { chromium } = require('playwright-core')
const root = process.argv[2] || '.validation-private/fixture'
const ev = process.argv[3] || 'docs/reports/validation/2026-12-02-mobile-command/evidence'
const mode = process.argv[4] || 'desktop'
const { url } = JSON.parse(fs.readFileSync(root + '/handoff.json'))
assert.match(url, /^http:\/\/127\.0\.0\.1:\d+$/)
const browser = await chromium.launch({
  executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE || '/usr/bin/google-chrome',
  headless: true,
})
const mobile = ['mobile', 'extra', 'fallback'].includes(mode)
const context = await browser.newContext({
  viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
  hasTouch: mobile,
  isMobile: mobile,
  locale: 'zh-CN',
  timezoneId: 'Asia/Shanghai',
})
const page = await context.newPage()
let loginExpiry
page.on('response', async (r) => {
  if (r.url().endsWith('/api/auth/v1/login') && r.ok()) loginExpiry = (await r.json()).absolute_expires_at
})
const failures = [],
  streams = [],
  posts = [],
  snapshots = [],
  checks = {}
const events = []
const cdp = await context.newCDPSession(page)
await cdp.send('Network.enable')
cdp.on('Network.eventSourceMessageReceived', (e) => {
  const data = JSON.parse(e.data)
  events.push({ sequence: Number(e.eventId), type: data.event_type })
})
page.on('pageerror', (e) => failures.push(e.message))
page.on('request', (r) => {
  const u = new URL(r.url())
  if (u.pathname.endsWith('/events/stream')) streams.push(Number(u.searchParams.get('after_sequence')))
  if (r.method() === 'POST') {
    const data = r.postDataJSON?.() || {}
    const headers = r.headers()
    posts.push({
      path: u.pathname,
      method: r.method(),
      csrf_present: !!headers['x-csrf-token'],
      idempotency_matches:
        !!data.meta?.idempotency_key && data.meta?.idempotency_key === headers['idempotency-key'],
      intent: data.intent,
      parent: data.parent_task_id,
      continue_context: data.continue_context,
      run_id: data.run_id,
      run_version: data.run_version,
      expected_version: data.meta?.expected_version,
      decision: data.decision,
    })
  }
})
const note = (key, value = true) => {
  assert.ok(value, key)
  checks[key] = true
}
const button = (name) => page.getByRole('button', { name, exact: true })
const shot = async (name) => page.screenshot({ path: path.join(ev, name + '.png') })
const touch = async (locator) => (mobile ? locator.tap() : locator.click())
const ready = () => page.locator('.connection.good').waitFor({ timeout: 20000 })
const auth = async () => {
  await page.goto(url)
  await page.getByLabel('密码', { exact: true }).fill(fs.readFileSync(root + '/password', 'utf8'))
  await touch(button('登录'))
  await ready()
}
const channel = async (name) => {
  await touch(page.locator('.channel').filter({ hasText: name }))
  await page.getByRole('heading', { name: name + '对话', exact: true }).waitFor()
}
const text = page.getByLabel('消息', { exact: true })
const create = async (prompt) => {
  await text.fill(prompt)
  const result = page.waitForResponse(
    (r) => new URL(r.url()).pathname === '/api/control/v1/tasks' && r.request().method() === 'POST',
  )
  await touch(button('发送'))
  const response = await result
  assert.ok(response.ok(), await response.text())
  return (await response.json()).task_id
}
const terminal = async (id) => {
  const deadline = Date.now() + 195000
  while (Date.now() < deadline) {
    const d = await page.evaluate(async (id) => await (await fetch('/api/observe/v1/tasks/' + id)).json(), id)
    if (['succeeded', 'uncertain', 'failed', 'canceled'].includes(d.task.status)) return d
    await page.waitForTimeout(1600)
  }
  throw Error('Task did not settle before deadline: ' + id)
}
const safe = (d) => ({
  id: d.task.id,
  status: d.task.status,
  completion_basis: d.task.completion_basis,
  result: d.task.result,
  error: d.task.error?.split('\n')[0]?.slice(0, 140),
  messages: (d.messages || []).map((m) => ({ kind: m.kind, at: m.created_at })),
  runs: d.run_attempts.map((r) => ({
    id: r.run_id,
    status: r.status,
    version: r.version,
    model: r.model,
    adapter: r.adapter_id,
    worker: r.worker_instance_id,
    generation: r.worker_generation,
    start: r.started_at,
    end: r.finished_at,
    body: r.turn_result?.body,
    runtime: r.turn_result?.runtime_status,
  })),
  review: d.review ? { decision: d.review.decision, run_id: d.review.run_id } : null,
  events: d.events.map((e) => ({ seq: e.sequence, type: e.event_type })),
})
const info = (id) => page.evaluate(async (id) => (await fetch('/api/observe/v1/tasks/' + id)).json(), id)
const draw = () =>
  page.evaluate(() => ({
    title: document.querySelector('.channel-heading')?.innerText,
    channels: document.querySelector('.channels')?.innerText,
    entries: [...document.querySelectorAll('.entry')].map((e) => e.innerText),
    viewport: [innerWidth, innerHeight],
    touch: navigator.maxTouchPoints,
    scrollWidth: document.documentElement.scrollWidth,
    composer: document.querySelector('.compose-area').getBoundingClientRect().height,
    conversation: document.querySelector('.conversation').getBoundingClientRect().height,
  }))
try {
  if (mode === 'mobile')
    await page.route('**/api/observe/v1/overview', async (route) => {
      await route.fulfill({ status: 503, body: 'one-shot outage' })
      await page.unroute('**/api/observe/v1/overview')
    })
  await auth()
  await page.getByRole('heading', { name: '总指挥对话', exact: true }).waitFor()
  note(
    'orchestrator_selected',
    await page
      .locator('.channel[aria-pressed=true]')
      .innerText()
      .then((s) => s.includes('总指挥')),
  )
  if (mode === 'extra') {
    const hours = (Date.parse(loginExpiry) - Date.now()) / 3600000
    note('new_v6_session_336h', hours > 335.98 && hours <= 336.01)
    await channel('身份')
    await page.locator('.expert .markdown-body').first().waitFor()
    await shot('after-mobile')
    snapshots.push(await draw())
    const id = await create('请用两句话说明怎样在报告里保留失败记录。不要调用工具。')
    await touch(button('停止'))
    const stopped = await terminal(id)
    snapshots.push(safe(stopped))
    note(
      'stop_endpoint_and_state',
      posts.some((p) => p.path.endsWith('/' + id + '/cancel')) &&
        ['canceled', 'uncertain'].includes(stopped.task.status),
    )
    await channel('行情')
    const md =
      '核对展示格式：**只读记录**、[参考链接](https://example.org/)。\n\n![附件](/private-image-test.png)\n\n<span data-oax-inert="literal">标记</span>'
    const imageRequests = []
    page.on('request', (r) => {
      if (r.url().endsWith('/private-image-test.png')) imageRequests.push(true)
    })
    const mdid = await create(md)
    const entry = page.locator('[id="turn-' + mdid + '"]')
    await entry.getByText('图片已隐藏', { exact: true }).waitFor()
    note(
      'safe_markdown',
      (await entry.locator('strong').filter({ hasText: '只读记录' }).count()) === 1 &&
        !(await entry.locator('span[data-oax-inert]').count()) &&
        !imageRequests.length &&
        (await entry.getByRole('link').getAttribute('rel')).includes('noopener'),
    )
    const out = await terminal(mdid)
    snapshots.push(safe(out))
    const diagnostics = page.locator('.steps').last()
    await touch(diagnostics.locator('>summary'))
    await touch(diagnostics.getByText('诊断详情', { exact: true }))
    note('technical_details_on_demand', (await diagnostics.innerText()).includes(out.run_attempts[0].run_id))
    await touch(button('历史记录'))
    await page.getByLabel('专家筛选').selectOption('identity-service')
    await page.locator('.history-list strong').first().waitFor()
    await shot('mobile-history')
  } else if (mode === 'desktop') {
    await channel('身份')
    note('default_mutation', await button('切换模式，当前执行').isVisible())
    const a =
      process.env.RESUME_FIRST_TASK ||
      (await create('用一句中文回答：排查发布问题时，为什么要核对实际运行版本？不要调用工具。'))
    const first = await terminal(a)
    snapshots.push(safe(first))
    note(
      'real_runtime_reply',
      first.run_attempts[0]?.turn_result?.runtime_status === 'succeeded' && !!first.task.result,
    )
    await page
      .locator('.expert .markdown-body')
      .filter({ hasText: first.task.result.slice(0, 8) })
      .first()
      .waitFor()
    await touch(button('接受结果').last())
    await page.getByText('你已接受结果', { exact: true }).last().waitFor()
    await touch(button('继续追问').last())
    await touch(button('切换模式，当前执行'))
    const b = await create('请用一句中文补充：如何核对实际运行版本？不调用工具。')
    const second = await terminal(b)
    snapshots.push(safe(second))
    note(
      'real_continuation_result',
      second.run_attempts[0]?.turn_result?.runtime_status === 'succeeded' &&
        !!second.task.result &&
        second.task.content.includes(a),
    )
    await page
      .locator('.expert .markdown-body')
      .filter({ hasText: second.task.result.slice(0, 8) })
      .first()
      .waitFor()
    note(
      'mixed_intents_and_link',
      posts.some((p) => p.parent === a && p.continue_context && p.intent === 'query'),
    )
    const initial = await draw()
    note(
      'hidden_technical_ids',
      initial.entries.every((v) => !v.includes(a) && !v.includes(b) && !v.includes('generation')),
    )
    await shot('after-desktop')
    snapshots.push(initial)
    await touch(button('需修改').last())
    await page.getByText('你已提出修改', { exact: true }).last().waitFor()
    note(
      'revision_requests_context',
      await page
        .locator('.context')
        .innerText()
        .then((s) => s.includes('继续追问')),
    )
    snapshots.push(safe(await info(a)), safe(await info(b)))
    await touch(button('网络设置'))
    await page.getByRole('dialog', { name: '网络设置' }).waitFor()
    await page.locator('.target-dropdown option').last().waitFor({ state: 'attached' })
    note('network_drawer', (await page.locator('.target-dropdown option').count()) > 1)
    await touch(button('关闭抽屉'))
  } else if (mode === 'mobile') {
    note('initial_overview_retry_and_sse_open', streams.length > 0)
    await text.fill('总指挥草稿')
    await channel('行情')
    await text.fill('行情草稿')
    await channel('总指挥')
    note('isolated_drafts', (await text.inputValue()) === '总指挥草稿')
    await channel('行情')
    note('restore_channel_draft', (await text.inputValue()) === '行情草稿')
    const a = await create('请按日期汇总这次核对记录。')
    await page.getByText('等待你补充', { exact: true }).last().waitFor({ timeout: 30000 })
    await touch(button('待办'))
    await page.getByRole('dialog').getByRole('button').filter({ hasText: '请按日期' }).click()
    await touch(button('补充信息').last())
    await text.fill('以今天为准。')
    const msg = page.waitForResponse((r) => r.url().endsWith('/messages') && r.request().method() === 'POST')
    await touch(button('发送'))
    note('real_message', (await msg).ok())
    const result = await terminal(a)
    snapshots.push(safe(result))
    note('two_runs', result.run_attempts.length === 2)
    await button('接受结果').last().waitFor()
    await touch(button('接受结果').last())
    await page.getByText('你已接受结果', { exact: true }).last().waitFor()
    const reviewed = await info(a)
    snapshots.push(safe(reviewed))
    note('review_latest_run', reviewed.review.run_id === reviewed.run_attempts[0].run_id)
    await touch(button('历史记录'))
    await page.getByLabel('搜索任务').fill('按日期')
    await page.getByLabel('状态筛选').selectOption('succeeded')
    await page.locator('.history-list button').filter({ hasText: '请按日期' }).click()
    note('history_exact_task', new URL(page.url()).searchParams.get('task') === a)
    await touch(page.getByText(/执行步骤与输出/).last())
    await shot('mobile-steps')
    await touch(page.getByText(/执行步骤与输出/).last())
    await channel('总指挥')
    await page.locator('.expert .markdown-body').first().waitFor()
    await text.fill('离线草稿保持不变')
    const writes = posts.length
    await context.setOffline(true)
    await page.getByText(/当前离线，草稿/).waitFor()
    note('offline_write_disabled', await button('发送').isDisabled())
    await page.locator('#command').press('Control+Enter')
    await shot('mobile-offline')
    const before = events.at(-1)?.sequence || 0
    await context.setOffline(false)
    await ready()
    await page.waitForTimeout(1800)
    note('no_replay', posts.length === writes)
    note('draft_survives_reconnect', (await text.inputValue()) === '离线草稿保持不变')
    note('sse_confirmed_cursor', streams.length >= 2 && before > 0 && streams.at(-1) === before)
    await text.fill('')
    await shot('after-mobile')
    const dom = await draw()
    snapshots.push(dom)
    note('mobile_no_overflow', dom.scrollWidth === 390 && dom.touch > 0 && dom.composer < 95)
    const sw = await page.evaluate(async () => {
      const keys = await caches.keys()
      const paths = []
      for (const k of keys)
        for (const r of await (await caches.open(k)).keys()) paths.push(new URL(r.url).pathname)
      return {
        shell: paths.includes('/assets/app.js'),
        api: paths.filter((p) => p.startsWith('/api')).length,
        registered: !!(await navigator.serviceWorker.ready),
      }
    })
    note('pwa_shell_excludes_api', sw.registered && sw.shell && sw.api === 0)
  } else {
    await channel('支付')
    for (const decision of ['批准', '拒绝']) {
      const id = await create('审核隔离检查请求。')
      const prompt = page.locator('.entry .approval').last()
      await prompt.waitFor({ timeout: 30000 })
      await shot('inline-approval')
      await touch(prompt.getByRole('button', { name: decision, exact: true }))
      const result = await terminal(id)
      snapshots.push(safe(result))
      note(
        'inline_' + decision,
        result.events.some((e) => e.event_type === 'approval.decided') ||
          posts.some((p) => p.decision === (decision === '批准' ? 'approve' : 'reject')),
      )
    }
  }
  note('no_browser_errors', !failures.length)
  note(
    'all_control_requests_protected',
    posts
      .filter((p) => p.path.startsWith('/api/control'))
      .every((p) => p.csrf_present && p.idempotency_matches),
  )
} catch (err) {
  failures.push(String(err).slice(0, 500))
  console.error(String(err).slice(0, 500))
  await shot(mode + '-failure')
  process.exitCode = 1
} finally {
  fs.writeFileSync(
    path.join(ev, mode + '-journey.json'),
    JSON.stringify(
      {
        mode,
        browser: browser.version(),
        time: new Date().toISOString(),
        checks,
        posts,
        streams,
        events,
        snapshots,
        failures,
      },
      null,
      2,
    ) + '\n',
  )
  await browser.close()
}
