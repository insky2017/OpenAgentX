// Targeted real HTTPS regression for lazy step labels after the independent full run.
import fs from 'node:fs'
import path from 'node:path'
import {createRequire} from 'node:module'
const require=createRequire(import.meta.url)
const {chromium}=require(require.resolve('playwright-core',{paths:[process.env.PLAYWRIGHT_MODULE_ROOT]}))
let raw='';for await(const chunk of process.stdin)raw+=chunk
const cfg=JSON.parse(raw);if(!/^https:\/\/127\.0\.0\.1:\d+$/.test(cfg.url))throw Error('private HTTPS only')
const browser=await chromium.launch({executablePath:process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE,args:['--no-proxy-server']})
const cases=[],requests=[]
const check=(name,ok)=>{cases.push({name,status:ok?'PASS':'FAIL'});if(!ok)throw Error(name)}
try{
 for(const mobile of [false,true]){
  const context=await browser.newContext({ignoreHTTPSErrors:true,viewport:mobile?{width:390,height:844}:{width:1280,height:800},isMobile:mobile,hasTouch:mobile,serviceWorkers:'block'})
  const page=await context.newPage();page.setDefaultTimeout(10000)
  page.on('request',r=>{if(r.url().startsWith(cfg.url+'/api/'))requests.push({method:r.method(),path:r.url().slice(cfg.url.length)})})
  await page.goto(cfg.url)
  const detail=page.waitForResponse(r=>r.url().includes('/tasks/orchestrator-7?limit=0'))
  await page.getByLabel('用户名',{exact:true}).fill('owner');await page.getByLabel('密码',{exact:true}).fill(cfg.passwords.owner);await page.getByRole('button',{name:'登录',exact:true}).click();await detail
  await page.getByText('已连接',{exact:true}).waitFor()
  const summary=page.locator('.steps > summary').last()
  check('unloaded_label_'+mobile,(await summary.textContent()).includes('展开加载')&&!(await summary.textContent()).includes('0步'))
  await page.screenshot({path:path.join(cfg.evidence,(mobile?'mobile':'desktop')+'-steps-unloaded.png')})
  const loaded=page.waitForResponse(r=>r.url().includes('/tasks/orchestrator-7?limit=60'))
  await summary[mobile?'tap':'click']();await loaded
  await page.waitForFunction(()=>[...document.querySelectorAll('.steps > summary')].at(-1)?.textContent.includes('已载入60步'))
  check('partial_loaded_label_'+mobile,(await summary.textContent()).includes('已载入60步'))
  const older=page.waitForResponse(r=>r.url().includes('before_sequence='))
  await page.getByRole('button',{name:'加载更早步骤',exact:true}).last()[mobile?'tap':'click']();await older
  await page.waitForFunction(()=>[...document.querySelectorAll('.steps > summary')].at(-1)?.textContent.includes('130步'))
  check('full_history_label_'+mobile,(await summary.textContent()).includes('130步')&&!(await summary.textContent()).includes('展开加载'))
  await page.screenshot({path:path.join(cfg.evidence,(mobile?'mobile':'desktop')+'-steps-loaded.png')})
  await context.close()
 }
}finally{await browser.close();fs.writeFileSync(path.join(cfg.evidence,'steps-result.json'),JSON.stringify({cases,requests},null,2));console.log(JSON.stringify(cases))}
