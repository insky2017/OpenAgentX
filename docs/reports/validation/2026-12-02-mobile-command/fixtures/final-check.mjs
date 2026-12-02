import fs from 'node:fs'
import {createRequire} from 'node:module'
import assert from 'node:assert/strict'
const {chromium}=createRequire(process.env.AGENT_BROWSER_PACKAGE || '/home/sky/.nvm/versions/node/v20.19.4/lib/node_modules/agent-browser/package.json')('playwright-core')
const root=process.argv[2],ev=process.argv[3]
const {url}=JSON.parse(fs.readFileSync(root+'/handoff.json'))
assert.match(url,/^http:\/\/127\.0\.0\.1:\d+$/)
const b=await chromium.launch({executablePath:'/usr/bin/google-chrome',headless:true})
const result={time:new Date().toISOString(),browser:b.version(),checks:{}}
try {
 const ctx=await b.newContext({viewport:{width:390,height:844},hasTouch:true,isMobile:true,locale:'zh-CN'})
 const p=await ctx.newPage();const errors=[]
 p.on('pageerror',e=>errors.push(String(e)))
 await p.goto(url);await p.getByLabel('密码',{exact:true}).fill(fs.readFileSync(root+'/password','utf8'));await p.getByRole('button',{name:'登录',exact:true}).tap()
 await p.locator('.connection.good').waitFor()
 const {agents,workers}=await p.evaluate(async()=>(await fetch('/api/observe/v1/overview')).json())
 const current=workers.filter(w=>w.agent_id==='orchestrator').sort((a,b)=>b.generation-a.generation)[0]
 assert.ok(current?.status!=='online')
 const first=agents.find(a=>a.readiness?.ready)
 assert.equal(new URL(p.url()).searchParams.get('agent'),first.agent_id)
 result.checks.default_first_ready={selected:first.agent_id,orchestrator:current?.status}
 await p.locator('.channel').filter({hasText:'行情'}).tap()
 const prompt='核对浏览器重复提交保护 '+Date.now()
 const rawKeys=[],receipts=[]
 await p.route('**/api/control/v1/tasks',async route=>{
  const req=route.request()
  if(req.method()!=='POST')return route.continue()
  const response=await route.fetch();assert.ok(response.ok(),await response.text())
  rawKeys.push(req.headers()['idempotency-key']);receipts.push((await response.json()).task_id)
  if(rawKeys.length===1)await route.abort('connectionclosed');else await route.fulfill({response})
 })
 await p.getByLabel('消息',{exact:true}).fill(prompt);await p.getByRole('button',{name:'发送',exact:true}).tap()
 await p.getByText(/提交未获确认/).waitFor();assert.equal(await p.getByLabel('消息',{exact:true}).inputValue(),prompt)
 await p.getByRole('button',{name:'发送',exact:true}).tap();await p.waitForFunction(()=>document.querySelector('#command')?.value==='')
 const tasks=await p.evaluate(async q=>(await(await fetch('/api/observe/v1/tasks?query='+encodeURIComponent(q))).json()).tasks,prompt)
 assert.equal(rawKeys.length,2);assert.ok(rawKeys[0] && rawKeys[0]===rawKeys[1]);assert.equal(receipts[0],receipts[1]);assert.equal(tasks.length,1)
 result.checks.manual_retry={same_key:true,receipts,matching_tasks:tasks.length}
 await p.locator('.channel').filter({hasText:'身份'}).tap()
 await p.locator('.entry.expert').first().waitFor()
 const bounds=await p.evaluate(()=>({header_right:document.querySelector('.utilities').getBoundingClientRect().right,width:innerWidth,composer:document.querySelector('.compose-area').getBoundingClientRect().height,document_width:document.documentElement.scrollWidth,buttons:[...document.querySelectorAll('.utilities button')].map(n=>n.getBoundingClientRect().width)}))
 assert.ok(bounds.header_right<=bounds.width && bounds.buttons.every(w=>w>=44) && bounds.composer<95);result.checks.mobile_bounds=bounds
 result.errors=errors;assert.equal(errors.length,0)
 await p.screenshot({path:ev+'/final-mobile.png'})
} catch(e){result.failure=String(e);process.exitCode=1}
finally{fs.writeFileSync(ev+'/final-checks.json',JSON.stringify(result,null,2)+'\n');await b.close()}
