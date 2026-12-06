// Independent browser consumer of the real isolated daemon; no mocked API data.
import fs from 'node:fs'
import path from 'node:path'
import {createRequire} from 'node:module'
const require=createRequire(import.meta.url)
const {chromium}=require(require.resolve('playwright-core',{paths:[process.env.PLAYWRIGHT_MODULE_ROOT]}))
let input='';for await(const chunk of process.stdin)input+=chunk
const cfg=JSON.parse(input),out=cfg.evidence
if(!/^https:\/\/127\.0\.0\.1:\d+$/.test(cfg.url))throw Error('private HTTPS only')
const results=[],requests=[],errors=[],pages=[],contexts=[]
const check=(name,ok,data={})=>{results.push({name,status:ok?'PASS':'FAIL',...data});if(!ok)throw Error(name)}
const browser=await chromium.launch({executablePath:process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE,args:['--no-proxy-server']})
try{
 for(const mobile of [false,true]){
  const context=await browser.newContext({ignoreHTTPSErrors:true,viewport:mobile?{width:390,height:844}:{width:1280,height:800},hasTouch:mobile,isMobile:mobile,serviceWorkers:'block'})
  contexts.push(context)
  const page=await context.newPage();const observed={page,mobile,context,documents:0};pages.push(observed);page.setDefaultTimeout(30000)
  page.on('pageerror',e=>errors.push(e.message))
  page.on('request',r=>{if(r.resourceType()==='document')observed.documents++;if(r.url().startsWith(cfg.url+'/api/'))requests.push({mobile,path:r.url().slice(cfg.url.length),method:r.method()})})
  await page.goto(cfg.url)
  await page.getByLabel('用户名',{exact:true}).fill('owner')
  await page.getByLabel('密码',{exact:true}).fill(cfg.password)
  await page.getByRole('button',{name:'登录',exact:true}).click()
  await page.getByText('已连接',{exact:true}).waitFor()
  check('new_agent_absent_before_register_'+mobile,await page.locator('.channel').filter({hasText:cfg.display_name}).count()===0)
  await page.evaluate(()=>{window.__vNoReload=crypto.randomUUID()})
  pages[pages.length-1].sentinel=await page.evaluate(()=>window.__vNoReload)
  pages[pages.length-1].selected=await page.locator('.channel[aria-pressed="true"]').textContent()
  await page.screenshot({path:path.join(out,(mobile?'mobile':'desktop')+'-before.png')})
 }
 fs.writeFileSync(path.join(out,'browser-ready.json'),JSON.stringify({ready:true}))
 for(const observed of pages){
  const {page,mobile,context,sentinel,selected}=observed
  const channel=page.locator('.channel').filter({hasText:cfg.display_name})
  await channel.waitFor({timeout:180000})
  check('page_not_reloaded_'+mobile,await page.evaluate(()=>window.__vNoReload)===sentinel)
  check('selected_channel_preserved_'+mobile,await page.locator('.channel[aria-pressed="true"]').textContent()===selected)
  await channel[mobile?'tap':'click']()
  await page.locator('.empty .agent-summary').filter({hasText:cfg.summary}).waitFor()
  check('new_channel_summary_'+mobile,true)
  check('new_channel_selected_'+mobile,await channel.getAttribute('aria-pressed')==='true')
  const width=await page.evaluate(()=>({scroll:document.documentElement.scrollWidth,viewport:innerWidth}))
  check('no_horizontal_overflow_'+mobile,width.scroll<=width.viewport+1,width)
  await page.screenshot({path:path.join(out,(mobile?'mobile':'desktop')+'-dynamic.png')})
  const deadline=Date.now()+180000
  while(!fs.existsSync(path.join(out,'creation-complete.json'))){if(Date.now()>deadline)throw Error('CLI creation checkpoint timeout');await page.waitForTimeout(100)}
  await channel.getByText('就绪',{exact:true}).waitFor()
  check('created_worker_becomes_ready_without_reload_'+mobile,true)
  check('single_document_navigation_'+mobile,observed.documents===1,{documentNavigations:observed.documents})
  check('ready_page_same_document_'+mobile,await page.evaluate(()=>window.__vNoReload)===sentinel)
  await page.screenshot({path:path.join(out,(mobile?'mobile':'desktop')+'-ready.png')})
  await context.setOffline(true)
  await page.getByText('已离线',{exact:true}).waitFor()
  const send=page.getByRole('button',{name:'发送',exact:true})
  if(await send.count())check('offline_write_disabled_'+mobile,await send.isDisabled())
  await context.setOffline(false)
  await page.getByText('已连接',{exact:true}).waitFor()
  check('reconnect_keeps_dynamic_channel_'+mobile,await channel.count()===1)
 }
 check('no_browser_errors',errors.length===0,{errors})
}finally{
 for(const {page,mobile}of pages)if(!page.isClosed())await page.screenshot({path:path.join(out,(mobile?'mobile':'desktop')+'-last.png')}).catch(()=>{})
 await browser.close()
 fs.writeFileSync(path.join(out,'browser-result.json'),JSON.stringify({results,requests,errors,scope:'real HTTPS daemon and SSE; no API fixture'},null,2))
}
