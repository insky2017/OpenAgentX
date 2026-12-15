// Launch with the isolated owner_handoff_e2e.py only. Never log request bodies.
import fs from 'node:fs'
import path from 'node:path'
import { createRequire } from 'node:module'

const require = createRequire(import.meta.url)
const { chromium } = require(require.resolve('playwright-core', { paths: [process.env.PLAYWRIGHT_MODULE_ROOT] }))
let input = ''
for await (const chunk of process.stdin) input += chunk
const cfg = JSON.parse(input)
if (!/^https:\/\/127\.0\.0\.1:\d+$/.test(cfg.url)) throw Error('private HTTPS required')
const file = name => path.join(cfg.output, name)
let step = 'start'
const record = { checks: [], status: 'unconfirmed' }
function checked(name, success) {
  step = name
  if (!success) throw Error()
  record.checks.push(name)
}
const browser = await chromium.launch({ executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE, args: ['--no-proxy-server'] })
record.browser = browser.version()
const button = (page, name) => page.getByRole('button', { name, exact: true })
const drawer = page => page.locator('.handoffs')

async function login(mobile, user) {
  const context = await browser.newContext({
    viewport: mobile ? { width: 390, height: 844 } : { width: 1280, height: 800 },
    isMobile: mobile, hasTouch: mobile, ignoreHTTPSErrors: true, serviceWorkers: 'block',
  })
  const page = await context.newPage()
  page.setDefaultTimeout(20000)
  let documents = 0
  const writes = []
  page.on('request', r => { if (r.resourceType() === 'document') documents++ })
  page.on('response', r => {
    if (r.url().endsWith('/confirm') && r.request().method() === 'POST') writes.push(r.status())
  })
  page.on('pageerror', () => { record.pageError = true })
  step = 'login-' + user
  await page.goto(cfg.url)
  if (user === 'owner' && mobile) {
    await page.locator('.login-recovery summary').tap()
    checked('local-recovery-guidance', await page.locator('.login-recovery code').innerText() === 'openagentx user reset-password')
    await page.screenshot({ path: file('recovery.png') })
  }
  await page.locator('#username').fill(user)
  await page.locator('#password').fill(user === 'owner' ? cfg.ownerPassword : cfg.userPassword)
  await button(page, '登录').click()
  await page.getByText('已连接', { exact: true }).waitFor()
  const click = name => button(page, name)[mobile ? 'tap' : 'click']()
  await click('待办')
  await page.getByRole('dialog', { name: '待办' }).waitFor()
  if (user !== 'owner') {
    checked('no-handoffs-' + user, await drawer(page).count() === 0)
    await context.close()
    return
  }
  await drawer(page).getByText(cfg.name, { exact: true }).waitFor()
  return { context, page, click, writes, documents: () => documents }
}

async function preview(p, label = '检查交接条件') {
  await p.click(label)
  await button(p.page, '确认交接并启动').waitFor()
  checked('summary-and-layout', (await drawer(p.page).innerText()).includes(cfg.summary) &&
    await p.page.locator('.drawer-body').evaluate(n => n.scrollWidth <= n.clientWidth + 1))
}

try {
  await login(true, 'reader')
  await login(true, 'caller')
  const desktop = await login(false, 'owner')
  const mobile = await login(true, 'owner')
  step = 'desktop-conflict'
  await desktop.click('检查交接条件')
  await drawer(desktop.page).getByText(/原会话已关联其他负责人/).waitFor()
  checked('conflict-blocks-confirmation', await button(desktop.page, '确认交接并启动').count() === 0 &&
    !(await drawer(desktop.page).innerText()).includes('retired-payment'))
  await desktop.page.screenshot({ path: file('thread-conflict.png') })
  if (!/^\/tmp\/oax-own-[^/]+\/.+\/workers\/codex\/retired-payment\/state\.json$/.test(fs.realpathSync(cfg.peerFile))) {
    throw Error('expected isolated handoff fixture')
  }
  fs.writeFileSync(cfg.peerFile, cfg.unrelated)
  step = 'desktop-preview'
  await preview(desktop, '重新预检')
  await desktop.page.screenshot({ path: file('desktop-preview.png') })
  step = 'mobile-preview'
  await preview(mobile)
  await mobile.page.screenshot({ path: file('mobile-preview.png') })
  step = 'offline'
  await mobile.context.setOffline(true)
  await drawer(mobile.page).getByText(/等待重新连接/).waitFor()
  checked('offline-no-confirm', await button(mobile.page, '确认交接并启动').count() === 0)
  await mobile.context.setOffline(false)
  await mobile.page.getByText('已连接', { exact: true }).waitFor()
  await button(mobile.page, '检查交接条件').waitFor()
  checked('reconnected-no-auto-submit', mobile.writes.length === 0)
  step = 'desktop-partial'
  await desktop.click('确认交接并启动')
  await drawer(desktop.page).getByText(/已登记，待核验/).waitFor()
  checked('first-start-failure-never-ready', desktop.writes.join() === '200' && await button(desktop.page, '进入频道').count() === 0)
  await desktop.page.screenshot({ path: file('partial.png') })
  if (cfg.age) {
    step = 'age'
    fs.writeFileSync(file('age-start.json'), JSON.stringify({ at: new Date() }))
    await new Promise(resolve => setTimeout(resolve, 301000))
  }
  step = 'mobile-recheck'
  await mobile.click('刷新列表')
  await drawer(mobile.page).getByText(/已登记，待接管/).waitFor()
  await preview(mobile)
  if (cfg.age) {
    step = 'reauthenticate'
    const password = mobile.page.locator('input[name=currentPassword]')
    await password.waitFor()
    await mobile.page.screenshot({ path: file('reauthenticate.png') })
    await password.fill(cfg.ownerPassword)
  }
  step = 'mobile-confirm'
  await mobile.click('确认交接并启动')
  await drawer(mobile.page).getByText(/可开始工作/).waitFor({ timeout: 70000 })
  checked(cfg.age ? 'aged-login-reauthenticated' : 'recent-login-confirmed', mobile.writes.join() === '200')
  await mobile.page.screenshot({ path: file('mobile-ready.png') })
  step = 'open-channel'
  await mobile.click('进入频道')
  await mobile.page.locator('.channel[aria-pressed=true]').filter({ hasText: cfg.name }).waitFor()
  await desktop.page.locator('.channel').filter({ hasText: cfg.name }).waitFor()
  checked('same-documents-channel-visible', mobile.documents() === 1 && desktop.documents() === 1)
  await mobile.page.screenshot({ path: file('channel.png') })
  for (const p of [mobile, desktop]) {
    checked('no-persisted-confirmation', await p.page.evaluate(password => {
      const stored = JSON.stringify([sessionStorage, localStorage])
      return !stored.includes('revision') && !stored.includes('currentPassword') && !stored.includes(password)
    }, cfg.ownerPassword))
  }
  checked('no-page-errors', !record.pageError)
  record.status = 'passed'
} catch (error) {
  record.failure = { step, type: error.name }
  process.exitCode = 1
} finally {
  fs.writeFileSync(file('browser.json'), JSON.stringify(record, null, 2))
  await browser.close()
}
