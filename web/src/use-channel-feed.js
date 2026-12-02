import { useCallback, useEffect, useRef, useState } from 'react'
import { mergeHistoryTaskDetail, mergeLiveTaskDetail } from './task-observation-state.js'

const terminal = (status) => ['succeeded', 'failed', 'uncertain', 'canceled'].includes(status)
const endpoint = (id) => `/api/observe/v1/tasks/${encodeURIComponent(id)}`

// One reader per channel serializes the initial page, SSE catch-up and history.
// Disposing a reader prevents a late response from reaching another channel.
export function useChannelFeed({ agent, api, online, tick, focusID }) {
  const [state, setState] = useState({ agent: '', details: [], loading: false })
  const reader = useRef(null)
  useEffect(() => {
    const current = {
      agent,
      cache: new Map(),
      summaries: new Map(),
      cursor: '',
      busy: false,
      pending: false,
      disposed: false,
    }
    const publish = (extra = {}) => {
      if (!current.disposed)
        setState({ agent, details: [...current.cache.values()], more: !!current.cursor, ...extra })
    }
    const loadDetail = async (id, summary, force) => {
      const old = current.cache.get(id)
      if (old && terminal(old.task.status) && !force && old.task.updated_at === summary?.updated_at) return
      if (!old) {
        const detail = await api(`${endpoint(id)}?limit=60`)
        if (detail.task.target_agent_id === agent) current.cache.set(id, detail)
        return
      }
      let merged = old
      for (;;) {
        const cursor = merged.live_after_sequence
        let page
        try {
          page = await api(`${endpoint(id)}?after_sequence=${cursor}&limit=499`)
        } catch (err) {
          if (err.status !== 409) throw err
          current.cache.set(id, await api(`${endpoint(id)}?limit=60`))
          return
        }
        if (
          page.live_after_sequence < cursor ||
          (page.has_more_live_events && page.live_after_sequence === cursor)
        )
          throw Error('事件游标无效，请重新加载对话')
        merged = mergeLiveTaskDetail(merged, page)
        if (!page.has_more_live_events || current.disposed) break
      }
      current.cache.set(id, merged)
    }
    current.load = async (mode, id) => {
      if (!agent || !navigator.onLine || current.disposed) return
      if (current.busy) {
        current.pending = true
        if (id) current.pendingID = id
        return
      }
      current.busy = true
      publish({ loading: true })
      try {
        if (mode === 'events') {
          const old = current.cache.get(id)
          if (old?.has_older_events) {
            const page = await api(`${endpoint(id)}?before_sequence=${old.history_before_sequence}&limit=100`)
            current.cache.set(id, mergeHistoryTaskDetail(old, page))
          }
        } else {
          const params = new URLSearchParams({ agent_id: agent, limit: '10' })
          if (mode === 'older' && current.cursor) params.set('cursor', current.cursor)
          const page = await api(`/api/observe/v1/tasks?${params}`)
          if (!current.hasOlderPage || mode === 'older') current.cursor = page.next_cursor
          if (mode === 'older') current.hasOlderPage = true
          for (const s of page.tasks || []) current.summaries.set(s.id, s)
          if (id) await loadDetail(id, null, true)
          const pending = [...current.summaries.values()].filter((s) => s.id !== id)
          for (let i = 0; i < pending.length && !current.disposed; i += 4) {
            await Promise.all(pending.slice(i, i + 4).map((s) => loadDetail(s.id, s, false)))
          }
        }
        publish()
      } catch (error) {
        if (!current.disposed && error.name !== 'AbortError') publish({ error: '对话同步失败，请重试。' })
      } finally {
        current.busy = false
        if (current.pending && !current.disposed) {
          const pendingID = current.pendingID
          current.pending = false
          current.pendingID = ''
          void current.load('refresh', pendingID)
        }
      }
    }
    reader.current = current
    publish({ loading: !!agent })
    return () => {
      current.disposed = true
    }
  }, [agent, api])
  useEffect(() => {
    if (online) void reader.current?.load('refresh', focusID)
  }, [online, tick, agent, focusID])
  const load = useCallback((mode, id) => reader.current?.load(mode, id), [])
  return { ...(state.agent === agent ? state : { details: [], loading: true }), load }
}
