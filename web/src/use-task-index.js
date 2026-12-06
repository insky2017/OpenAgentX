import { useEffect, useRef, useState } from 'react'
const waiting = (status) => status === 'waiting_approval' || status === 'waiting_input'
async function listMatching(api, filter, signal) {
  const tasks = [], params = new URLSearchParams({ ...filter, limit: '100' }), cursors = new Set()
  for (;;) {
    const page = await api('/api/observe/v1/tasks?' + params, { signal })
    tasks.push(...page.tasks)
    if (!page.has_more) return tasks
    if (!page.next_cursor || cursors.has(page.next_cursor)) throw Error('无效的任务列表游标')
    cursors.add(page.next_cursor); params.set('cursor', page.next_cursor)
  }
}
// Global waiting tasks have their own lifetime; channel switches only query the
// delegated index. Task snapshots received during either query win over its page.
export function useTaskIndex({ api, online, channel, capped, onTask }) {
  const [global, setGlobal] = useState(null), [delegated, setDelegated] = useState(null)
  const [retry, setRetry] = useState(0)
  const listeners = useRef(new Set())
  const [delegatedRevision, setDelegatedRevision] = useState(0)
  useEffect(() => {
    onTask.current = (snapshot, event) => {
      const task = { ...snapshot, id: snapshot.task_id || snapshot.id, target_agent_id: snapshot.agent_id || snapshot.target_agent_id }
      for (const listener of listeners.current) listener(task, event)
    }
    return () => { onTask.current = null }
  }, [onTask])
  useEffect(() => {
    if (!capped || !online) return
    const controller = new AbortController(), changes = new Map()
    let index = null
    const apply = task => { if (waiting(task.status)) index.set(task.id, task); else index.delete(task.id) }
    const update = task => {
      if (!index) changes.set(task.id, task)
      else if (waiting(task.status) || index.has(task.id)) { apply(task); setGlobal({ tasks: [...index.values()] }) }
    }
    listeners.current.add(update)
    Promise.all(['waiting_input', 'waiting_approval'].map(status => listMatching(api, { status }, controller.signal)))
      .then(pages => {
        if (controller.signal.aborted) return
        index = new Map(pages.flat().map(task => [task.id, task]))
        for (const task of changes.values()) apply(task)
        changes.clear(); setGlobal({ tasks: [...index.values()] })
      }).catch(() => { if (!controller.signal.aborted) setGlobal({ error: true }) })
    return () => { controller.abort(); listeners.current.delete(update) }
  }, [api, online, capped, retry])
  useEffect(() => {
    if (!capped || !online || !channel) return
    const controller = new AbortController(), changes = new Map()
    let index = null
    let refreshTimer
    // SSE has no delegated-from agent field: only update children already
    // attributed by the authoritative filtered list, never infer ownership.
    const update = (task, event) => {
      if (task.parent_task_id && event?.event_type === 'task.created' && !refreshTimer)
        refreshTimer = setTimeout(() => setDelegatedRevision(n => n + 1), 500)
      if (!index) changes.set(task.id, task)
      if (index?.has(task.id)) { index.set(task.id, task); setDelegated({ channel, tasks: [...index.values()] }) }
    }
    listeners.current.add(update)
    listMatching(api, { delegated_from_agent_id: channel }, controller.signal).then(tasks => {
      if (controller.signal.aborted) return
      index = new Map(tasks.map(task => [task.id, changes.get(task.id) || task]))
      changes.clear(); setDelegated({ channel, tasks: [...index.values()] })
    }).catch(() => { if (!controller.signal.aborted) setDelegated({ channel, error: true }) })
    return () => { controller.abort(); clearTimeout(refreshTimer); listeners.current.delete(update) }
  }, [api, online, channel, capped, retry, delegatedRevision])
  const current = delegated?.channel === channel ? delegated : null
  return { tasks: capped && global?.tasks && current?.tasks ? [...new Map([...global.tasks, ...current.tasks].map(t => [t.id, t])).values()] : undefined,
    error: capped && (global?.error || current?.error), retry: () => setRetry(n => n + 1) }
}
