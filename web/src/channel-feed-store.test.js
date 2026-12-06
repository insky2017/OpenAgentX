import test from 'node:test'
import assert from 'node:assert/strict'
import { ChannelFeedStore } from './channel-feed-store.js'
const task = (id, status = 'succeeded', agent = 'a', updated = '2026-12-06T12:00:00Z') => ({ id, target_agent_id: agent, status, summary: 'summary-' + id, updated_at: updated, created_at: updated })
const detail = (t, cursor = 100) => ({ task: { ...t, content: 'full-' + t.id }, events: [], messages: [], run_attempts: [], live_after_sequence: cursor, snapshot_sequence: cursor, history_before_sequence: cursor + 1, has_older_events: true })
const deferred = () => { let resolve; const promise = new Promise(r => { resolve = r }); return { promise, resolve } }
const next = () => new Promise(resolve => setImmediate(resolve))
function fixture(handler) {
  const calls = []
  const store = new ChannelFeedStore(async (path, options) => { const url = new URL(path, 'http://fixture'); calls.push(url); return handler(url, options) })
  store.identify('owner')
  return { store, calls }
}

test('summary paint, exactly four concurrent initial details, terminal=0 active=5, progressive publish', async () => {
  const tasks = [task('1'), task('2', 'running'), task('3'), task('4')]
  const gates = tasks.map(deferred)
  const { store, calls } = fixture(url => url.pathname.endsWith('/tasks') ? { tasks } : gates[Number(url.pathname.split('/').at(-1)) - 1].promise)
  store.seed('a', tasks)
  assert.equal(store.view('a').details[0].summaryOnly, true)
  const loading = store.load('a')
  await next()
  assert.equal(calls.length, 5)
  assert.equal(calls[0].searchParams.get('limit'), '4')
  assert.deepEqual(calls.slice(1).map(u => u.searchParams.get('limit')), ['0', '5', '0', '0'])
  gates[0].resolve(detail(tasks[0])); await next()
  assert.equal(store.view('a').details.filter(d => !d.summaryOnly).length, 1)
  assert.equal(store.view('a').loading, true)
  for (let i = 1; i < 4; i++) gates[i].resolve(detail(tasks[i]))
  await loading
  assert.equal(store.view('a').loading, false)
})

test('cached channel switch is synchronous and unchanged terminal tasks issue zero detail requests', async () => {
  const tasks = [task('a1'), task('b1', 'succeeded', 'b')]
  const { store, calls } = fixture(url => url.pathname.endsWith('/tasks') ? { tasks: tasks.filter(t => t.target_agent_id === url.searchParams.get('agent_id')) } : detail(tasks.find(t => url.pathname.endsWith(t.id))))
  await store.load('a'); await store.load('b')
  assert.equal(store.view('a').details[0].task.content, 'full-a1')
  calls.length = 0
  await store.load('a')
  assert.equal(calls.length, 1)
})

test('logout / account generation fences reject late responses even when transport ignores abort', async () => {
  const gate = deferred()
  const { store } = fixture(() => gate.promise)
  const loading = store.load('a')
  store.identify('another-user')
  gate.resolve({ tasks: [task('private')] })
  await loading
  assert.equal(store.channels.size, 0)
  assert.deepEqual(store.view('a').details, [])
})

test('clearing during detail response prevents old data from repopulating same channel', async () => {
  const gate = deferred()
  const { store } = fixture(url => url.pathname.endsWith('/tasks') ? { tasks: [task('secret')] } : gate.promise)
  const loading = store.load('a'); await next()
  store.clear(); store.entry('a')
  gate.resolve(detail(task('secret'))); await loading
  assert.equal(store.view('a').details.length, 0)
})

test('cross-channel SSE invalidates terminal detail and exhausts after_sequence without skipping pages', async () => {
  const t = task('1'), pages = []
  const { store, calls } = fixture(url => {
    if (url.pathname.endsWith('/tasks')) return { tasks: [t] }
    if (url.searchParams.has('after_sequence')) return pages.shift()
    return detail(t)
  })
  await store.load('a')
  t.updated_at = '2026-12-06T12:01:00Z'
  store.observe({ task: { ...t, task_id: t.id, agent_id: 'a' } })
  assert.equal(store.channels.get('a').dirty, true)
  pages.push({ ...detail(t, 102), events: [{ sequence: 101 }], has_more_live_events: true }, { ...detail(t, 105), events: [{ sequence: 104 }], has_more_live_events: false })
  await store.load('a')
  assert.deepEqual(calls.filter(u => u.searchParams.has('after_sequence')).map(u => u.searchParams.get('after_sequence')), ['100', '102'])
  assert.deepEqual(store.view('a').details[0].events.map(e => e.sequence), [101, 104])
  assert.equal(store.view('a').details[0].history_before_sequence, 101)
})

test('first steps expansion reads 60 once, history preserves the live watermark, queued history survives refresh', async () => {
  const t = task('1'), gate = deferred()
  let hold = false
  const { store, calls } = fixture(url => {
    if (url.pathname.endsWith('/tasks')) return hold ? gate.promise : { tasks: [t] }
    if (url.searchParams.has('before_sequence')) return { ...detail(t, 200), history_before_sequence: 1, has_older_events: false, events: [{ sequence: 1 }] }
    if (url.searchParams.get('limit') === '60') return { ...detail(t, 110), history_before_sequence: 40, events: [{ sequence: 40 }, { sequence: 100 }] }
    return detail(t)
  })
  await store.load('a'); await store.load('a', 'steps', '1'); await store.load('a', 'steps', '1')
  assert.equal(calls.filter(u => u.searchParams.get('limit') === '60').length, 1)
  assert.equal(store.view('a').details[0].live_after_sequence, 100)
  hold = true
  const loading = store.load('a'); void store.load('a', 'events', '1')
  gate.resolve({ tasks: [t] }); await loading; await next()
  assert.equal(calls.at(-1).searchParams.get('before_sequence'), '40')
  assert.equal(store.view('a').details[0].live_after_sequence, 100)
  assert.deepEqual(store.view('a').details[0].events.map(e => e.sequence), [1, 40, 100])
})

test('nonadvancing live cursor fails closed and keeps original watermark', async () => {
  const t = task('1', 'running')
  const { store } = fixture(url => url.pathname.endsWith('/tasks') ? { tasks: [t] } : { ...detail(t), has_more_live_events: true })
  await store.load('a'); await store.load('a')
  assert.match(store.view('a').error, /同步失败/)
  assert.equal(store.view('a').details[0].live_after_sequence, 100)
})


test('local logout rejects reseeding and new reads while remote logout is pending or failed', async () => {
  const t = task('private')
  const { store, calls } = fixture(url => url.pathname.endsWith('/tasks') ? { tasks: [t] } : detail(t))
  await store.load('a')
  store.identify('')
  const before = calls.length
  store.seed('a', [t])
  await store.load('a')
  assert.equal(store.channels.size, 0)
  assert.equal(calls.length, before)
  assert.deepEqual(store.view('a', [t]).details, [])
  store.identify('next-user')
  assert.deepEqual(store.view('a').details, [])
})
