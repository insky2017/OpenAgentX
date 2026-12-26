import assert from 'node:assert/strict'
import test from 'node:test'
import { agyInitializationFailure, channelStatus, createdTaskID, dispatchTarget, taskProgress, latestTaskRun, replyBadge } from './task-dispatch-state.js'

const now = Date.parse('2026-09-22T12:00:00Z')
const agents = [
  { id: 'orchestrator', organization_id: 'default' },
  { id: 'quote-service', organization_id: 'default' },
]
const quote = { agent_id: 'quote-service', generation: 52, status: 'online', lease_until: '2026-09-22T12:00:30Z' }
const offline = { agent_id: 'orchestrator', generation: 34, status: 'offline' }

test('leased degraded Workers show their cause without allowing dispatch or hiding lease loss', () => {
  for (const [code, text] of [
    ['NETWORK_OWNER_CONFIRMATION_REQUIRED', '网络待核验'], ['NETWORK_GENERATION_MISMATCH', '网络待核验'],
    ['NETWORK_BINDING_MISSING', '网络待核验'], ['NETWORK_REVALIDATING', '网络核验中'],
    ['RUNTIME_UNRESOLVED', '待核对'], ['RUNTIME_UNAVAILABLE', '运行受限'],
  ]) {
    const list = [{ ...agents[1], readiness: { reason_code: code, ready: false, reason: '需检查' } }]
    const worker = { ...quote, status: 'degraded' }
    const target = dispatchTarget(list, [worker], worker.agent_id, now)
    assert.equal(channelStatus(target), text)
    assert.equal(target.ready, false)
    assert.equal(target.canStartNow, false)
    const stale = dispatchTarget(list, [worker], worker.agent_id, Date.parse(worker.lease_until))
    assert.equal(channelStatus(stale), '离线')
    assert.match(stale.reason, /过期/)
  }
  const busy = { ...agents[1], readiness: { ready: true, can_start_now: false, reason: '排队' } }
  assert.equal(channelStatus(dispatchTarget([busy], [quote], quote.agent_id, now)), '忙碌')
  assert.equal(channelStatus(dispatchTarget(agents, [quote], quote.agent_id, now)), '就绪')
})

test('AGY executor failure is distinct from a reply containing a quoted error', () => {
  const body = '⚠ failed to construct executor: failed to resolve components: unknown component: prompt section "IdentitySection"\nunknown component: prompt section "UserInformationSection"\nunknown component: prompt section "UserRulesSection"'
  const historic = { status: 'uncertain', result: body }
  const run = { adapter_id: 'agy-acp', status: 'succeeded' }
  assert.ok(agyInitializationFailure(historic, run))
  assert.ok(agyInitializationFailure({ status: 'failed', error: 'AGY 无法初始化执行器，当前会话的提示组件不兼容，未自动重试' }, { ...run, status: 'failed' }))
  assert.equal(agyInitializationFailure(historic, { ...run, adapter_id: 'codex-app-server' }), false)
  assert.equal(agyInitializationFailure(historic, { ...run, turn_result: {body: body + '\n这是报错示例。'} }), false)
  assert.equal(agyInitializationFailure({ status: 'uncertain', error: 'AGY 执行器报错，已调用工具，执行效果待核对，未自动重试' }, { ...run, status: 'uncertain' }), false)
})

test('direct entry chooses the sole online Worker, never the offline first Agent', () => {
  const target = dispatchTarget(agents, [offline, quote], '', now)
  assert.equal(target.id, 'quote-service')
  assert.equal(target.ready, true)
  assert.equal(dispatchTarget([...agents].reverse(), [quote, offline], '', now).id, target.id)
})

test('explicit and restored URL targets are authoritative and never silently replaced', () => {
  assert.equal(dispatchTarget(agents, [quote], 'quote-service', now).ready, true)
  assert.equal(dispatchTarget(agents, [offline, quote], 'orchestrator', now).ready, false)
  assert.equal(dispatchTarget(agents, [offline, quote], 'missing', now).id, '')
})

test('no Worker, draining and expired leases block sending', () => {
  const cases = [
    [[], ''],
    [[{ ...quote, status: 'draining' }], 'quote-service'],
    [[{ ...quote, status: 'bootstrapping' }], 'quote-service'],
    [[{ ...quote, lease_until: '2026-09-22T12:00:00Z' }], 'quote-service'],
  ]
  for (const [workers, selected] of cases) assert.equal(dispatchTarget(agents, workers, selected, now).ready, false)
})

test('an offline replacement never falls back to an older online generation', () => {
  for (const workers of [[quote, { ...quote, generation: 53, status: 'offline' }],
    [{ ...quote, generation: 53, status: 'offline' }, quote]]) {
    const target = dispatchTarget(agents, workers, 'quote-service', now)
    assert.equal(target.ready, false)
    assert.equal(target.worker.generation, 53)
  }
})

test('only the official create receipt can open the accepted Task', () => {
  const receipt = { task_id: 'task-new', task_version: 1, task_status: 'queued', sequence: 70 }
  assert.equal(createdTaskID(receipt), 'task-new')
  for (const response of [null, {}, { task: { id: 'task-new' } }, { ...receipt, task_id: '' },
    { ...receipt, task_version: 0 }, { ...receipt, sequence: 0 }, { ...receipt, task_status: 'unknown' }]) {
    assert.equal(createdTaskID(response), '')
  }
})

test('progress distinguishes not started, actual Runtime reply and unverified business outcome', () => {
  assert.match(taskProgress({ status: 'queued' }, null, null), /尚未开始执行/)
  assert.match(taskProgress({ status: 'queued' }, null, quote), /等待 Worker 领取/)
  assert.match(taskProgress({ status: 'running' }, { status: 'starting' }, quote), /正在启动 Runtime/)
  assert.match(taskProgress({ status: 'uncertain' }, { status: 'succeeded' }, quote), /业务核验尚未完成/)
})

test('query delivery comes only from authoritative Task completion evidence', () => {
  const delivered = { status: 'succeeded', intent: 'query', completion_basis: 'query_result_delivered' }
  assert.match(taskProgress(delivered, null, quote), /查询回复已完整交付/)
  assert.match(taskProgress(delivered, null, quote), /不代表答案真实性或副作用已核验/)
  for (const task of [{ ...delivered, status: 'uncertain' }, { ...delivered, completion_basis: '' },
    { ...delivered, intent: 'mutation' }]) {
    assert.doesNotMatch(taskProgress(task, { status: 'succeeded' }, quote), /查询回复已完整交付/)
  }
  assert.match(taskProgress({ status: 'uncertain', intent: 'query', error: 'query_result_unverified' }, null, quote), /证据不完整/)
})


test('backend readiness blocks dispatch even with an online Worker, busy allows queueing', () => {
  const target = { ...agents[1], readiness: { ready: false, reason: '网络尚未就绪', next_action: 'openagentx agent resume quote-service' } }
  assert.equal(dispatchTarget([target], [quote], 'quote-service', now).ready, false)
  assert.equal(dispatchTarget([target], [quote], 'quote-service', now).canStartNow, false)
  assert.equal(dispatchTarget([target], [quote], 'quote-service', now).nextAction, target.readiness.next_action)
  assert.equal(dispatchTarget([target], [quote], 'quote-service', now).reason, '网络尚未就绪')
  const busy = dispatchTarget([{ ...target, readiness: {ready: true, can_start_now: false, reason: '正在工作，新任务将排队'} }], [quote], 'quote-service', now)
  assert.equal(busy.ready, true)
  assert.equal(busy.canStartNow, false)
  assert.equal(dispatchTarget(agents, [quote], 'quote-service', now).canStartNow, true)
})

test('latest result belongs to the latest execution in either API ordering', () => {
  const oldRun = {run_id:'run-old', started_at:'2026-09-22T11:00:00Z'}
  const newRun = {run_id:'run-new', started_at:'2026-09-22T12:00:00Z'}
  assert.equal(latestTaskRun([newRun, oldRun]), newRun)
  assert.equal(latestTaskRun([oldRun, newRun]), newRun)
  assert.equal(latestTaskRun([]), undefined)
})


test('cancel feedback distinguishes requested, confirmed and unknown stopping', () => {
  assert.match(taskProgress({status:'cancel_requested'}, {status:'running'}, quote), /等待.*确认停止/)
  assert.match(taskProgress({status:'canceled'}, {status:'canceled'}, quote), /不会自动撤销/)
  assert.match(taskProgress({status:'uncertain'}, {status:'uncertain'}, quote), /尚未确认/)
})

test('online orchestrator opens first and otherwise the first ready expert opens', () => {
  const both = [quote, { ...quote, agent_id: 'orchestrator' }]
  assert.equal(dispatchTarget([...agents].reverse(), both, '', now).id, 'orchestrator')
  assert.equal(dispatchTarget(agents, [quote, offline], '', now).id, 'quote-service')
  assert.match(taskProgress({status: 'waiting_input'}, {status:'succeeded'}, quote), /等待你的补充/)
})

test('reply badge separates returned text from verified effects and preserves exceptional outcomes', () => {
  const task = Object.freeze({ status: 'uncertain', intent: 'mutation', error: 'business_effect_unverified' })
  const run = { status: 'succeeded' }
  assert.equal(replyBadge(task, run, true), 'replied')
  assert.equal(replyBadge(task, run, false), 'uncertain')
  assert.equal(replyBadge(task, null, true), 'uncertain')
  assert.equal(replyBadge(task, { status: 'uncertain' }, true), 'uncertain')
  assert.equal(replyBadge({ ...task, reply_recovered: true }, run, true), 'recovered')
  assert.equal(replyBadge({ ...task, result: '⚠ failed to construct executor: failed to resolve components: unknown component: prompt section "IdentitySection"' },
    { ...run, adapter_id: 'agy-acp' }, true), 'initFailed')
  for (const status of ['failed', 'canceled', 'succeeded', 'waiting_input', 'running']) {
    assert.equal(replyBadge({ status }, run, true), status)
  }
})
