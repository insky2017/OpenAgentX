import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import {createRequire} from 'node:module'
const [url, privateRoot, evidence]=process.argv.slice(2)
assert.match(url,/^http:\/\/127\.0\.0\.1:\d+$/)
const require=createRequire(process.env.AGENT_BROWSER_PACKAGE || '/home/sky/.nvm/versions/node/v20.19.4/lib/node_modules/agent-browser/package.json')
const {chromium}=require('playwright-core')
const browser=await chromium.launch({executablePath:'/usr/bin/google-chrome',headless:true})
const result={browser:browser.version(),at:new Date().toISOString(),cases:{}}
const keyPrefix='openagentx.channel-drafts.v1.'
const xs=async(blockStorage)=>{
 const ctx=await browser.newContext({isMobile:true,hasTouch:true,locale:'zh-CN',viewport:{width:390,height:844}})
 if(blockStorage)await ctx.addInitScript(()=>{for(const m of ['setItem','getItem','removeItem'])Storage.prototype[m]=()=>{throw new DOMException('Storage blocked','SecurityError')}})
 const page=await ctx.newPage(),posts=[],errors=[]
 page.on('request',r=>{if(r.method()==='POST')posts.push(new URL(r.url()).pathname)})
 page.on('pageerror',e=>errors.push(e.message))
 const login=async()=>{await page.getByLabel('密码',{exact:true}).fill(fs.readFileSync(path.join(privateRoot,'password'),'utf8'));await page.getByRole('button',{name:'登录',exact:true}).tap();await page.locator('.connection.good').waitFor()}
 const channel=async n=>{await page.locator('.channel').filter({hasText:n}).tap();await page.getByRole('heading',{name:n+'对话',exact:true}).waitFor()}
 const text=page.getByLabel('消息',{exact:true})
 try{
   await page.goto(url);await login()
   await channel('身份');await text.fill('身份频道草稿');await page.getByRole('button',{name:'切换模式，当前执行',exact:true}).tap()
   await channel('行情');await text.fill('行情频道草稿')
   await channel('身份');assert.equal(await text.inputValue(),'身份频道草稿');assert.ok(await page.getByRole('button',{name:'切换模式，当前问答',exact:true}).isVisible())
   if(blockStorage){assert.ok(!errors.length);result.cases.blocked_storage_memory_fallback={errors,task_posts:posts.filter(p=>p.startsWith('/api/control/')).length};return}
   await page.evaluate(prefix=>sessionStorage.setItem(prefix+'other-user','test-marker'),keyPrefix)
   const before=posts.length
   await page.reload();await page.locator('.connection.good').waitFor()
   assert.equal(await text.inputValue(),'身份频道草稿');assert.ok(await page.getByRole('button',{name:'切换模式，当前问答',exact:true}).isVisible())
   await channel('行情');assert.equal(await text.inputValue(),'行情频道草稿')
   assert.deepEqual(posts.slice(before),[])
   result.cases.channel_and_tab_reload={channels:2,restored_intent:'query',new_posts:posts.slice(before)}
   await channel('身份')
   await page.locator('.entry').first().waitFor()
   assert.ok(!((await page.locator('.transcript').innerText()).includes('completion_basis')))
   const field=page.locator('.diagnostics p').filter({hasText:'query_result_delivered'}).first()
   const details=field.locator('xpath=ancestor::details[@class="steps"]')
   await details.locator('>summary').tap();await details.getByText('诊断详情',{exact:true}).tap();await field.waitFor()
   result.cases.completion_basis={visible_only_in_diagnostics:true,value:await field.innerText()}
   await page.screenshot({path:path.join(evidence,'mobile-completion-basis.png')})
   await page.getByRole('button',{name:'退出',exact:true}).tap();await page.getByRole('button',{name:'登录',exact:true}).waitFor()
   const remaining=await page.evaluate(prefix=>Object.keys(sessionStorage).filter(k=>k.startsWith(prefix)),keyPrefix)
   assert.deepEqual(remaining,[keyPrefix+'other-user'])
   await login();await channel('身份');assert.equal(await text.inputValue(),'');await channel('行情');assert.equal(await text.inputValue(),'')
   result.cases.logout_clears_only_own_key={other_user_key_retained:true,drafts_after_relogin:0}
   assert.equal(posts.filter(p=>p.startsWith('/api/control/')).length,0)
   result.control_posts=0;assert.deepEqual(errors,[]);result.browser_errors=errors
 }finally{await ctx.close()}
}
try{await xs(false);await xs(true)}catch(e){result.failure=String(e);process.exitCode=1}
finally{fs.writeFileSync(path.join(evidence,'draft-reload.json'),JSON.stringify(result,null,2)+'\n');await browser.close()}
