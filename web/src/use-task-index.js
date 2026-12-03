import { useEffect, useState } from 'react'

const waiting = (status) => status === 'waiting_approval' || status === 'waiting_input'

async function listMatching(api, filter, signal) {
  const tasks = []
  const params = new URLSearchParams({ ...filter, limit: '100' })
  const cursors = new Set()
  for (;;) {
    const page = await api('/api/observe/v1/tasks?' + params, { signal })
    tasks.push(...page.tasks)
    if (!page.has_more) return tasks
    if (!page.next_cursor || cursors.has(page.next_cursor)) throw Error('无效的任务列表游标')
    cursors.add(page.next_cursor)
    params.set('cursor', page.next_cursor)
  }
}

// Only a full overview page can omit waiting tasks or delegated children. Bootstrap
// those filtered lists on entry/reconnect, then maintain them from task SSE snapshots.
export function useTaskIndex({ api, connected, channel, capped, onTask }) {
  const [state, setState] = useState(null)
  const [retry, setRetry] = useState(0)
  useEffect(() => {
    if (!capped || !connected || !channel) return
    const controller = new AbortController()
    const changes = new Map()
    let index = null
    const apply = (task) => {
      if (waiting(task.status) || (task.parent_task_id && task.target_agent_id !== channel)) {
        index.set(task.id, task)
      } else {
        index.delete(task.id)
      }
    }
    const publish = () => setState({ channel, tasks: [...index.values()] })
    onTask.current = (snapshot) => {
      const task = { ...snapshot, id: snapshot.task_id, target_agent_id: snapshot.agent_id }
      if (!index) changes.set(task.id, task)
      else if (waiting(task.status) || task.parent_task_id || index.has(task.id)) {
        apply(task)
        publish()
      }
    }
    const filters = [{ status: 'waiting_input' }, { status: 'waiting_approval' }, { delegated_from_agent_id: channel }]
    Promise.all(filters.map((filter) => listMatching(api, filter, controller.signal)))
      .then((pages) => {
        if (controller.signal.aborted) return
        index = new Map(pages.flat().map((task) => [task.id, task]))
        for (const task of changes.values()) apply(task)
        changes.clear()
        publish()
      }).catch(() => {
        if (!controller.signal.aborted) {
          onTask.current = null
          setState({ channel, error: true })
        }
      })
    return () => {
      controller.abort()
      onTask.current = null
    }
  }, [api, connected, channel, capped, retry, onTask])
  const current = capped && state?.channel === channel ? state : null
  return { tasks: current?.tasks, error: current?.error, retry: () => setRetry((n) => n + 1) }
}
