// Run against TestWebSessionBrowserHarness; never accepts a production URL.
import fs from 'node:fs'
import path from 'node:path'
import { createRequire } from 'node:module'
const require = createRequire(import.meta.url)
const moduleOptions = process.env.PLAYWRIGHT_MODULE_ROOT ? { paths: [process.env.PLAYWRIGHT_MODULE_ROOT] } : undefined
const { chromium } = require(require.resolve('playwright-core', moduleOptions))
const dir = process.argv[2]
const { url } = JSON.parse(fs.readFileSync(path.join(dir, 'server.json')))
if (!/^https:\/\/127\.0\.0\.1:\d+$/.test(url)) throw Error('isolated loopback HTTPS required')
const browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE })
const context = await browser.newContext({ignoreHTTPSErrors: true, viewport: {width: 412, height: 915}})
const page = await context.newPage()
const cases = {}
const requests = []
page.on('request', request => { if(request.url().startsWith(url)) requests.push({method:request.method(),path:new URL(request.url()).pathname}) })
const assert = (name, value) => { if (!value) throw Error(name); cases[name] = true }
try {
 await page.goto(url)
 await page.getByLabel('密码', {exact:true}).fill('sliding-test-password')
 const loginResponse = page.waitForResponse(response => response.url() === url+'/api/auth/v1/login' && response.request().method()==='POST')
 const renewedResponse = page.waitForResponse(response => response.url() === url+'/api/auth/v1/session' && response.request().method()==='POST')
 await page.getByRole('button',{name:'登录',exact:true}).click()
 const initial = await (await loginResponse).json()
 const renewed = await (await renewedResponse).json()
 assert('foreground_open_adopts_valid_legacy_session', Date.parse(renewed.absolute_expires_at)>Date.parse(initial.absolute_expires_at))
 assert('renewal_does_not_rotate_csrf', renewed.csrf_token===initial.csrf_token)
 const before = (await context.cookies()).find(cookie=>cookie.name==='openagentx_session')
 assert('secure_cookie_flags_and_336h', before.secure && before.httpOnly && before.sameSite==='Strict' && Math.abs(before.expires-Date.parse(renewed.absolute_expires_at)/1000)<2)
 await page.getByRole('button',{name:'查看任务',exact:false}).click()
 await page.getByRole('heading',{name:'任务',exact:true}).waitFor({timeout:5000}).catch(()=>{})
 const count = requests.filter(r=>r.method==='POST'&&r.path==='/api/auth/v1/session').length
 await page.waitForTimeout(1800)
 assert('foreground_commands_above_threshold_do_not_renew',requests.filter(r=>r.method==='POST'&&r.path==='/api/auth/v1/session').length===count)
 await page.screenshot({path:path.join(dir,'mobile.png'),fullPage:true})
 await page.reload()
 await page.getByRole('button',{name:'退出',exact:true}).waitFor()
 const after = (await context.cookies()).find(cookie=>cookie.name==='openagentx_session')
 assert('reload_retains_cookie_identity_and_expiry',before.value===after.value&&before.expires===after.expires)
 const probe = await page.evaluate(async () => {
  const session=await (await fetch('/api/auth/v1/session')).json()
  const bad=await fetch('/api/auth/v1/session',{method:'POST',headers:{'X-CSRF-Token':'wrong'}})
  const read=await fetch('/api/observe/v1/overview')
  const unchanged=await (await fetch('/api/auth/v1/session')).json()
  return {bad:bad.status,read:read.status,unchanged:session.absolute_expires_at===unchanged.absolute_expires_at}
 })
 assert('wrong_csrf_rejected_and_read_only_observation',probe.bad===403&&probe.read===200&&probe.unchanged)
 const forcedResponse=page.waitForResponse(response=>response.url()===url+'/api/auth/v1/session'&&response.request().method()==='POST')
 await page.evaluate(async()=>{const session=await(await fetch('/api/auth/v1/session')).json();await fetch('/api/auth/v1/session',{method:'POST',headers:{'X-CSRF-Token':session.csrf_token}})})
 assert('forced_throttled_renewal_has_no_set_cookie',!(await forcedResponse).headers()['set-cookie'])
 const backgroundCount=requests.filter(r=>r.method==='POST'&&r.path==='/api/auth/v1/session').length
 await page.waitForTimeout(2000)
 assert('sse_and_reconnect_do_not_renew',requests.filter(r=>r.method==='POST'&&r.path==='/api/auth/v1/session').length===backgroundCount)
 fs.writeFileSync(path.join(dir,'revoke'),'apply',{mode:0o600})
 await page.getByRole('button',{name:'登录',exact:true}).waitFor({timeout:10000})
 assert('revocation_closes_sse_and_returns_to_login',true)
 fs.writeFileSync(path.join(dir,'browser-result.json'),JSON.stringify({cases,requests,scope:'Real Chromium, real HTTPS, real SQLite and PWA; legacy finite fixture; no production activity.'},null,2),{mode:0o600})
 console.log(JSON.stringify(cases))
} finally { await browser.close() }
