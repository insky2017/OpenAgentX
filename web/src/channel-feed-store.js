import { mergeHistoryTaskDetail, mergeLiveTaskDetail, mergeTaskEvents } from './task-observation-state.js'
export const terminalTask = (status) => ['succeeded', 'failed', 'uncertain', 'canceled'].includes(status)
export const initialDetailLimit = (task) => terminalTask(task?.status) ? 0 : 5
const endpoint = (id) => `/api/observe/v1/tasks/${encodeURIComponent(id)}`
export const summaryDetail = (task) => ({ task: { ...task, content: task.content || task.summary || '' }, messages: [], run_attempts: [], events: [], summaryOnly: true })
export const channelSummaries = (tasks, agent) => tasks.filter(t => t.target_agent_id === agent)
  .sort((a, b) => String(b.updated_at).localeCompare(String(a.updated_at))).slice(0, 4)

// App owns this memory-only store. The generation fence also protects against
// transports that deliver a late response after AbortController.abort().
export class ChannelFeedStore {
  constructor(api) {
    this.api = api; this.principal = ''; this.generation = 0
    this.channels = new Map(); this.listeners = new Set(); this.revision = 0
  }
  subscribe = (listener) => { this.listeners.add(listener); return () => this.listeners.delete(listener) }
  snapshot = () => this.revision
  publish() { this.revision++; for (const listener of this.listeners) listener() }
  clear() {
    this.generation++
    for (const entry of this.channels.values()) entry.controller?.abort()
    this.channels.clear(); this.publish()
  }
  identify(principal) {
    if (principal !== this.principal) { this.principal = principal; this.clear() }
  }
  entry(agent) {
    if (!this.channels.has(agent)) this.channels.set(agent, {
      agent, details: new Map(), summaries: new Map(), cursor: '', initialized: false,
      loading: false, dirty: true, error: '', queue: [], steps: new Set(), revision: 0,
    })
    return this.channels.get(agent)
  }
  seed(agent, tasks) {
    if (!this.principal) return
    const entry = this.entry(agent)
    for (const task of channelSummaries(tasks, agent)) {
      const old = entry.summaries.get(task.id)
      if (!old || String(task.updated_at) >= String(old.updated_at)) entry.summaries.set(task.id, task)
    }
  }
  view(agent, tasks = []) {
    if (!this.principal) return { details: [], more: false, loading: false, error: '' }
    const entry = this.channels.get(agent)
    const summaries = entry?.summaries.size ? [...entry.summaries.values()] : channelSummaries(tasks, agent)
    const details = new Map(summaries.map(task => [task.id, summaryDetail(task)]))
    for (const [id, detail] of entry?.details || []) details.set(id, detail)
    return { details: [...details.values()], more: !!entry?.cursor, loading: entry?.loading || false, error: entry?.error || '' }
  }
  observe(event) {
    const task = event.task, agent = task?.agent_id || task?.target_agent_id
    const entry = this.channels.get(agent)
    if (!entry) return
    entry.dirty = true; entry.revision++
    const id = task.task_id || task.id
    // Never overwrite the full detail or its watermark with a thin SSE snapshot.
    if (id && entry.summaries.has(id)) entry.summaries.set(id, { ...entry.summaries.get(id), ...task, id, target_agent_id: agent })
  }
  cancelPrefetch(keepAgent) {
    for (const entry of this.channels.values()) if (entry.prefetch && entry.agent !== keepAgent) entry.controller?.abort()
  }
  async load(agent, mode = 'refresh', id = '', { prefetch = false } = {}) {
    if (!agent || !this.principal) return
    const entry = this.entry(agent)
    if (entry.loading) {
      if (!entry.queue.some(job => job.mode === mode && job.id === id)) entry.queue.push({ mode, id })
      return entry.promise
    }
    if (mode === 'older' && !entry.cursor) return
    if (mode === 'steps' && entry.steps.has(id)) return
    const generation = this.generation, revision = entry.revision
    const controller = new AbortController()
    entry.controller = controller; entry.prefetch = prefetch
    const valid = () => this.generation === generation && !controller.signal.aborted && this.channels.get(agent) === entry
    const read = async (path) => {
      const result = await this.api(path, { signal: controller.signal })
      if (!valid()) throw new DOMException('Stale observation', 'AbortError')
      return result
    }
    const put = (detail) => {
      if (valid() && detail.task.target_agent_id === agent) { entry.details.set(detail.task.id, detail); this.publish() }
    }
    const loadDetail = async (taskID, summary) => {
      const old = entry.details.get(taskID)
      if (old && terminalTask(old.task.status) && old.task.updated_at === summary?.updated_at) return
      if (!old) { put(await read(`${endpoint(taskID)}?limit=${initialDetailLimit(summary)}`)); return }
      let merged = old
      for (;;) {
        const cursor = merged.live_after_sequence
        if (!Number.isSafeInteger(cursor) || cursor < 0) throw Error('Invalid live cursor')
        let page
        try { page = await read(`${endpoint(taskID)}?after_sequence=${cursor}&limit=499`) }
        catch (error) {
          if (error.status !== 409) throw error
          put(await read(`${endpoint(taskID)}?limit=${initialDetailLimit(summary || old.task)}`)); return
        }
        if (!Number.isSafeInteger(page.live_after_sequence) || page.live_after_sequence < cursor ||
            (page.has_more_live_events && page.live_after_sequence === cursor)) throw Error('Invalid live cursor')
        merged = mergeLiveTaskDetail(merged, page); put(merged)
        if (!page.has_more_live_events) return
      }
    }
    entry.loading = true; entry.error = ''; this.publish()
    entry.promise = (async () => {
      try {
        if (mode === 'events' || mode === 'steps') {
          let old = entry.details.get(id)
          if (!old) { await loadDetail(id, entry.summaries.get(id)); old = entry.details.get(id) }
          if (!old) return
          if (mode === 'steps') {
            const page = await read(`${endpoint(id)}?limit=60`)
            const earlier = !old.has_older_events || (old.history_before_sequence && old.history_before_sequence < page.history_before_sequence)
            put({ ...old, events: mergeTaskEvents(old, page),
              history_before_sequence: earlier ? old.history_before_sequence : page.history_before_sequence,
              has_older_events: earlier ? old.has_older_events : page.has_older_events })
            entry.steps.add(id)
          } else if (old.has_older_events) {
            const page = await read(`${endpoint(id)}?before_sequence=${old.history_before_sequence}&limit=100`)
            if (page.has_older_events && (!page.history_before_sequence || page.history_before_sequence >= old.history_before_sequence)) throw Error('Invalid history cursor')
            put(mergeHistoryTaskDetail(old, page))
          }
        } else {
          const params = new URLSearchParams({ agent_id: agent, limit: '4' })
          if (mode === 'older') params.set('cursor', entry.cursor)
          const page = await read(`/api/observe/v1/tasks?${params}`)
          if (page.has_more && (!page.next_cursor || (mode === 'older' && page.next_cursor === entry.cursor))) throw Error('Invalid list cursor')
          if (!entry.initialized || mode === 'older') entry.cursor = page.next_cursor || ''
          entry.initialized = true
          for (const task of page.tasks || []) entry.summaries.set(task.id, task)
          this.publish()
          const jobs = new Map((page.tasks || []).map(task => [task.id, task]))
          if (mode !== 'older') for (const [taskID, detail] of entry.details) {
            const summary = entry.summaries.get(taskID)
            if (!terminalTask(detail.task.status) || (summary && detail.task.updated_at !== summary.updated_at)) jobs.set(taskID, summary)
          }
          if (id) jobs.set(id, entry.summaries.get(id))
          const pending = [...jobs]
          // Publish each completed detail; the slowest member never blocks paint.
          for (let i = 0; i < pending.length && valid(); i += 4) {
            const settled = await Promise.allSettled(pending.slice(i, i + 4).map(([taskID, summary]) => loadDetail(taskID, summary)))
            const failure = settled.find(result => result.status === 'rejected')
            if (failure) throw failure.reason
          }
          if (valid() && entry.revision === revision) entry.dirty = false
        }
      } catch (error) {
        if (valid() && error.name !== 'AbortError') entry.error = '对话同步失败，请重试。'
      } finally {
        if (valid()) {
          entry.loading = false; entry.prefetch = false; this.publish()
          const next = entry.queue.shift()
          if (next) void this.load(agent, next.mode, next.id)
        } else if (this.channels.get(agent) === entry) {
          entry.loading = false; entry.prefetch = false; entry.queue = []; this.publish()
        }
      }
    })()
    return entry.promise
  }
}
