import {createRequire} from 'node:module'
import fs from 'node:fs'
import path from 'node:path'
import os from 'node:os'
import assert from 'node:assert/strict'

const {chromium}=createRequire(process.env.AGENT_BROWSER_PACKAGE || '/home/sky/.nvm/versions/node/v20.19.4/lib/node_modules/agent-browser/package.json')('playwright-core')
const [mode, output]=process.argv.slice(2)
assert.ok(['login','dispatch','readback'].includes(mode) && output)
if(mode==='dispatch' && fs.existsSync(path.join(output,'browser-dispatch.json'))) throw new Error('已有派发记录，请按原 task_id 核实')
const base='http://127.0.0.1:18100'
const browser=await chromium.launch({executablePath:'/usr/bin/google-chrome',headless:true})
const scope={at:new Date().toISOString(),origin:base,mobile:{width:390,height:844},mode}
const save=()=>fs.writeFileSync(path.join(output, 'browser-'+mode+'.json'),JSON.stringify(scope,null,2)+'\n')
try {
  const c=await browser.newContext({viewport:scope.mobile,isMobile:true,hasTouch:true})
  const page=await c.newPage()
  await page.goto(base)
  const privateConfig=fs.readFileSync(process.env.OAX_STEP3_PASSWORD_FILE || path.join(os.homedir(),'.config/openagentx/openagentx.env'),'utf8')
  const password=process.env.OAX_STEP3_PASSWORD_FILE ? privateConfig.trimEnd() : privateConfig.match(/^OPENAGENTX_ADMIN_PASSWORD=(.*)$/m)?.[1]?.trim().replace(/^(['"])(.*)\1$/,'$2')
  assert.ok(password)
  await page.getByLabel('密码',{exact:true}).fill(password)
  const login=page.waitForResponse(r=>new URL(r.url()).pathname==='/api/auth/v1/login' && r.request().method()==='POST')
  await page.getByRole('button',{name:'登录',exact:true}).tap()
  scope.login_status=(await login).status()
  assert.equal(scope.login_status,200)
  const active=page.locator('.channel[aria-pressed="true"]')
  await active.waitFor({timeout:30000})
  scope.default_channel=(await active.textContent()).trim()
  if(mode!=='login'){
    assert.match(scope.default_channel,/总指挥/)
    if(mode==='dispatch'){
      await page.getByRole('button',{name:'切换模式，当前执行'}).tap()
      const prompt='请核查同一笔支付从 Pay 到 Rhythm 的职责边界。分别以 orchestrator 为来源，实际调用 openagentx ask pay-service 和 openagentx ask rhythm，仅问各自源码：Pay 在什么事件中提供唯一标识，Rhythm 的接收端用什么标识去重？各给出一个文件路径和字段，再说明两边是否匹配。返回两次 ask 的 request_id。只读问答，不修改代码、配置或业务数据，不发行动 Task。'
      await page.getByLabel('消息',{exact:true}).fill(prompt)
      await page.screenshot({path:path.join(output,'mobile-default.png')})
      fs.writeFileSync(path.join(output,'browser-dispatch.json'),JSON.stringify({...scope,dispatch_pending:true}),{flag:'wx'})
      const received=page.waitForResponse(r=>new URL(r.url()).pathname==='/api/control/v1/tasks'&&r.request().method()==='POST')
      await page.getByRole('button',{name:'发送',exact:true}).tap()
      const response=await received
      scope.dispatch_status=response.status()
      assert.ok(response.ok())
      const receipt=await response.json()
      scope.task_id=receipt.task_id
      assert.ok(scope.task_id)
    } else {
      const dispatch=JSON.parse(fs.readFileSync(path.join(output,'browser-dispatch.json')))
      const response=await page.evaluate(async id=>{
        const res=await fetch('/api/observe/v1/tasks/'+encodeURIComponent(id),{credentials:'same-origin'})
        const body=res.ok?await res.json():null
        return {status:res.status,detail:body}
      },dispatch.task_id)
      scope.task_id=dispatch.task_id;scope.detail_http=response.status
      assert.equal(response.status,200,'browser Task detail HTTP '+response.status)
      const detail=response.detail
      scope.status=detail.task.status
      assert.equal(scope.status,'succeeded')
      // Assert the actual response is rendered in the channel, including a concrete ask request ID.
      const matched=detail.task.result?.match(/[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}/i)
      assert.ok(matched)
      await page.getByText(matched[0],{exact:false}).first().waitFor()
      scope.visible_source_request_id=matched[0]
      await page.screenshot({path:path.join(output,'mobile-answer.png')})
    }
  }
} catch(error) {scope.failure=error.name+': '+error.message.split('\n')[0];process.exitCode=1}
finally{save();await browser.close();console.log(JSON.stringify(scope))}
