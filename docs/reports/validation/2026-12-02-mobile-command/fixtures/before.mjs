import { createRequire } from 'node:module'
import fs from 'node:fs'
const require=createRequire(process.env.AGENT_BROWSER_PACKAGE || '/home/sky/.nvm/versions/node/v20.19.4/lib/node_modules/agent-browser/package.json')
const {chromium}=require('playwright-core')
const root='.validation-private/fixture'
const ev='docs/reports/validation/2026-12-02-mobile-command/evidence'
const {url}=JSON.parse(fs.readFileSync(root+'/handoff.json'))
const b=await chromium.launch({executablePath:'/usr/bin/google-chrome',headless:true})
try {
  for (const mobile of [false,true]) {
    const c=await b.newContext({viewport:mobile?{width:390,height:844}:{width:1440,height:900},hasTouch:mobile,isMobile:mobile})
    const page=await c.newPage()
    await page.goto(url);await page.getByLabel('密码',{exact:true}).fill(fs.readFileSync(root+'/password','utf8'));await page.getByRole('button',{name:'登录',exact:true}).click()
    await page.getByRole('button',{name:/查看任务/}).waitFor()
    await page.screenshot({path:ev+'/before-'+(mobile?'mobile':'desktop')+'.png'})
    await page.getByRole('button',{name:/查看任务/}).click()
    await page.getByLabel('执行 Agent',{exact:true}).selectOption('orchestrator')
    await page.screenshot({path:ev+'/before-workbench-'+(mobile?'mobile':'desktop')+'.png'})
    if(!mobile){
      await page.locator('#command').fill('请简短说明上线前应核对哪两项记录。只在对话中回答，不调用工具。')
      const receipt=page.waitForResponse(r=>new URL(r.url()).pathname==='/api/control/v1/tasks'&&r.request().method()==='POST')
      await page.getByRole('button',{name:'发送',exact:true}).click()
      const r=await (await receipt).json();fs.writeFileSync(root+'/baseline-task',r.task_id)
    }
    await c.close()
  }
} finally {await b.close()}
