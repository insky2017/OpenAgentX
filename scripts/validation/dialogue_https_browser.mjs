// Independent Chromium acceptance against an owned real daemon through streaming TLS.
import fs from 'node:fs'
import path from 'node:path'
import {createRequire} from 'node:module'
const require=createRequire(import.meta.url)
const {chromium}=require(require.resolve('playwright-core',{paths:[process.env.PLAYWRIGHT_MODULE_ROOT]}))
let input=''; for await(const chunk of process.stdin) input+=chunk
const cfg=JSON.parse(input), out=cfg.evidence, variant=cfg.variant, base=cfg.url
if(!/^https:\/\/127\.0\.0\.1:\d+$/.test(base)) throw Error('loopback HTTPS only')
const browser=await chromium.launch({executablePath:process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE,args:['--no-proxy-server']})
const results=[],requests=[],errors=[],metrics=[]
const check=(name,ok,data={})=>{results.push({name,status:ok?'PASS':'FAIL',...data});if(!ok)throw Error(name)}
let context,page
const detailCount=()=>requests.filter(r=>/\/tasks\/[^/?]+\?/.test(r.path)).length
const login=async role=>{await page.getByLabel('用户名',{exact:true}).fill(role);await page.getByLabel('密码',{exact:true}).fill(cfg.passwords[role]);await page.getByRole('button',{name:'登录',exact:true}).click()}
const track=p=>{p.on('request',r=>{if(r.url().startsWith(base+'/api/'))requests.push({path:r.url().slice(base.length),method:r.method(),at:Date.now()})});p.on('pageerror',e=>errors.push(e.message))}
try{
 for(const mobile of [false,true]){
  context=await browser.newContext({ignoreHTTPSErrors:true,viewport:mobile?{width:390,height:844}:{width:1280,height:800},hasTouch:mobile,isMobile:mobile,serviceWorkers:'block'})
  page=await context.newPage();page.setDefaultTimeout(15000);track(page)
  await page.goto(base);const start=Date.now(),requestStart=requests.length
  const fastDetail=variant==='candidate'?page.waitForResponse(r=>r.url().includes('/tasks/orchestrator-6?')):null
  await login('owner');await page.locator('.entry.you').first().waitFor()
  const summaryMS=Date.now()-start,summaryRequests=requests.length-requestStart
  const connectedAtSummary=await page.getByText('已连接',{exact:true}).count()
  if(variant==='candidate')check('summary_before_SSE_'+mobile,connectedAtSummary===0)
  let firstCompleteMS=summaryMS
  if(variant==='candidate'){
   await fastDetail
   await page.locator('.entry.expert').filter({hasText:'完整回复 orchestrator-6'}).waitFor()
   await page.locator('.entry.expert').filter({hasText:'完整回复 orchestrator-6'}).getByText('正在读取完整对话…',{exact:true}).waitFor({state:'detached'})
   firstCompleteMS=Date.now()-start
   check('progressive_fast_detail_before_slowest_'+mobile,await page.getByText('正在读取完整对话…',{exact:true}).count()>=1)
  }
  await page.locator('.entry.expert').filter({hasText:'完整回复 orchestrator-7'}).waitFor()
  await page.locator('.entry.expert').filter({hasText:'完整回复 orchestrator-7'}).getByText('正在读取完整对话…',{exact:true}).waitFor({state:'detached'})
  const fullMS=Date.now()-start, fullRequests=requests.length-requestStart
  await page.getByText('已连接',{exact:true}).waitFor();await page.waitForTimeout(250)
  const firstDetails=requests.slice(requestStart).filter(r=>/\/tasks\/[^/?]+\?/.test(r.path))
  if(variant==='candidate')check('four_details_limit0_'+mobile,firstDetails.length===4&&firstDetails.every(r=>r.path.endsWith('?limit=0')),{count:firstDetails.length})
  await page.screenshot({path:path.join(out,(mobile?'mobile':'desktop')+'-first.png'),fullPage:false})
  const waitingBefore=requests.filter(r=>/status=waiting/.test(r.path)).length
  const switchStart=Date.now();await page.locator('.channel').filter({hasText:'行情'})[mobile?'tap':'click']()
  await page.locator('.entry.expert').filter({hasText:'完整回复 quote-service-7'}).waitFor()
  await page.locator('.entry.expert').filter({hasText:'完整回复 quote-service-7'}).getByText('正在读取完整对话…',{exact:true}).waitFor({state:'detached'})
  const switchMS=Date.now()-switchStart,before=detailCount()
  const frame=await page.locator('.channel').filter({hasText:'总指挥'}).evaluate(async el=>{el.click();await new Promise(requestAnimationFrame);return {text:document.querySelector('.conversation')?.textContent||'',loading:document.querySelector('.conversation')?.textContent.includes('载入')}})
  await page.locator('.entry.expert').filter({hasText:'完整回复 orchestrator-7'}).waitFor();await page.waitForTimeout(350)
  if(variant==='candidate'){
   check('cached_first_animation_frame_'+mobile,frame.text.includes('完整回复 orchestrator-7')&&!frame.loading)
   check('unchanged_terminal_no_detail_'+mobile,detailCount()===before)
   check('channel_switch_no_global_waiting_'+mobile,requests.filter(r=>/status=waiting/.test(r.path)).length===waitingBefore)
  }
  metrics.push({mobile,summaryMS,firstCompleteMS,fullMS,summaryRequests,fullRequests,switchMS,returnDetailRequests:detailCount()-before,firstDetails,connectedAtSummary})
  if(!mobile&&variant==='candidate'){
   const count=detailCount(),stepsResponse=page.waitForResponse(r=>r.url().includes('/tasks/orchestrator-7?limit=60'));await page.locator('.steps > summary').last().click()
   await stepsResponse;await page.waitForTimeout(150)
   check('steps_first_expand_limit60',detailCount()===count+1)
   const earlierResponse=page.waitForResponse(r=>r.url().includes('before_sequence='));await page.getByRole('button',{name:'加载更早步骤',exact:true}).last().click()
   await earlierResponse;await page.waitForTimeout(200)
   check('steps_before_sequence_pagination',requests.some(r=>/before_sequence=/.test(r.path)))
   const anchor=await page.locator('.conversation').evaluate(box=>{box.scrollTop=80;const item=[...box.querySelectorAll('.entry')].find(el=>el.getBoundingClientRect().bottom>box.getBoundingClientRect().top);item.dataset.vAnchor='1';return item.getBoundingClientRect().top})
   await page.waitForTimeout(1400)
   const after=await page.locator('[data-v-anchor="1"]').evaluate(el=>el.getBoundingClientRect().top)
   check('top_history_cursor',requests.some(r=>r.path.includes('/tasks?')&&r.path.includes('cursor=')))
   check('top_history_scroll_anchor',Math.abs(after-anchor)<3,{before:anchor,after})
  }
  if(variant==='candidate'&&mobile){
   const anchor=await page.locator('.conversation').evaluate(box=>{const el=[...box.querySelectorAll('.entry')].find(el=>el.getBoundingClientRect().bottom>box.getBoundingClientRect().top);el.dataset.buttonAnchor='1';return el.getBoundingClientRect().top})
   await page.getByRole('button',{name:'加载更早对话',exact:true}).evaluate(el=>el.click());await page.waitForTimeout(1400)
   const after=await page.locator('[data-button-anchor="1"]').evaluate(el=>el.getBoundingClientRect().top)
   check('button_history_scroll_anchor',Math.abs(after-anchor)<3,{before:anchor,after})
  }
  if(variant==='candidate'){
   await context.setOffline(true);await page.getByText('已离线',{exact:true}).waitFor()
   check('offline_logout_disabled_'+mobile,await page.getByRole('button',{name:'退出',exact:true}).isDisabled())
   const send=page.getByRole('button',{name:'发送',exact:true});if(await send.count())check('offline_send_disabled_'+mobile,await send.isDisabled())
   await context.setOffline(false);await page.getByText('已连接',{exact:true}).waitFor()
  }
  await context.close()
 }
 if(variant==='candidate'){
  for(const role of ['caller','viewer']){
   context=await browser.newContext({ignoreHTTPSErrors:true,viewport:{width:390,height:844},hasTouch:true,serviceWorkers:'block'});page=await context.newPage();track(page);await page.goto(base);await login(role);await page.locator('.entry.you').first().waitFor();await page.getByText('已连接',{exact:true}).waitFor()
   if(role==='viewer')check('viewer_read_only_banner',await page.getByText('当前账号仅可查看对话。',{exact:true}).count()===1)
   else {await page.locator('.channel').filter({hasText:'行情'}).click();check('caller_target_restriction',await page.getByText('当前账号仅可向总指挥派单',{exact:true}).count()===1)}
   const denied=await page.evaluate(async()=>{const session=await(await fetch('/api/auth/v1/session')).json();const key='v-denied-'+Date.now();const r=await fetch('/api/control/v1/tasks',{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':session.csrf_token,'Idempotency-Key':key},body:JSON.stringify({meta:{idempotency_key:key},target_agent_id:'quote-service',organization_id:'default',dispatch_mode:'direct',intent:'query',content:'Must reject'})});return r.status});check(role+'_real_API_permission_denied',denied===403,{http_status:denied})
   await page.screenshot({path:path.join(out,role+'.png')});await context.close()
  }
  context=await browser.newContext({ignoreHTTPSErrors:true,viewport:{width:1280,height:800},serviceWorkers:'block'});page=await context.newPage();track(page);await page.goto(base);await login('owner');await page.locator('.entry.expert').first().waitFor();await page.getByText('已连接',{exact:true}).waitFor()
  await page.locator('.channel').filter({hasText:'行情'}).click()
   // Real Control API emits a journal event to the real SSE reader.
   const newTask=await page.evaluate(async()=>{const s=await(await fetch('/api/auth/v1/session')).json();const key='v-browser-new-'+Date.now();const r=await fetch('/api/control/v1/tasks',{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':s.csrf_token,'Idempotency-Key':key},body:JSON.stringify({meta:{idempotency_key:key},target_agent_id:'orchestrator',organization_id:'default',dispatch_mode:'direct',intent:'query',content:'独立 V SSE 新任务'})});return{status:r.status,body:await r.json()}})
   check('real_control_task_created',newTask.status===200,newTask.status===200?{}:{status:newTask.status,error:newTask.body})
   await page.waitForTimeout(700)
   await page.locator('.channel').filter({hasText:'总指挥'}).click()
   await page.locator('.entry.you').filter({hasText:'独立 V SSE 新任务'}).waitFor()
   check('real_sse_cross_channel_new_task_appears',true)
  // Controlled delayed real response is a transport fault, not substituted task data.
  let release;const held=new Promise(r=>release=r)
  await page.route('**/api/auth/v1/logout',async route=>{await held;await route.fulfill({status:503,contentType:'application/json',body:'{"error":"isolated transport fault"}'})})
  await page.locator('.channel').filter({hasText:'行情'}).click();await page.waitForTimeout(40)
  await page.getByRole('button',{name:'退出',exact:true}).click();await page.getByText('本地已退出，正在结束服务端会话…').waitFor()
  check('logout_pending_no_dialogue',await page.locator('.entry').count()===0)
  check('logout_pending_login_disabled',await page.getByRole('button',{name:'登录',exact:true}).isDisabled())
  await page.waitForTimeout(1200);check('logout_late_reads_not_restored',await page.locator('.entry').count()===0)
  release();await page.getByRole('alert').filter({hasText:'服务端退出未获确认'}).waitFor();check('logout_failure_stays_empty',await page.locator('.entry').count()===0)
  await page.unroute('**/api/auth/v1/logout');await login('viewer');await page.locator('.entry.you').first().waitFor();check('new_account_viewer_identity',await page.getByText('当前账号仅可查看对话。',{exact:true}).count()===1)
  await page.route('**/api/observe/v1/tasks?*',r=>r.fulfill({status:401,contentType:'application/json',body:'{}'}))
  await page.locator('.channel[aria-pressed="false"]').first().click();await page.getByLabel('用户名').waitFor();check('arbitrary_401_clears_dialogue',await page.locator('.entry').count()===0)
  await context.close()
 }
 check('no_uncaught_browser_errors',errors.length===0,{errors})
}finally{
 if(page&&!page.isClosed())await page.screenshot({path:path.join(out,'last-state.png')}).catch(()=>{});await browser.close();fs.writeFileSync(path.join(out,'browser-result.json'),JSON.stringify({variant,results,metrics,requests,errors,scope:'Real isolated HTTPS daemon; artificial 120ms API/800ms one detail/1500ms SSE delay equal for baseline and candidate; not public latency'},null,2));console.log(JSON.stringify({variant,passed:results.filter(r=>r.status==='PASS').length,failed:results.filter(r=>r.status==='FAIL')}))
}
