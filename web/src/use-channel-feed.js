import { useCallback, useEffect, useMemo, useSyncExternalStore } from 'react'
export function useChannelFeed({ agent, store, summaries, online, tick, focusID }) {
  const revision = useSyncExternalStore(store.subscribe, store.snapshot)
  // Synchronous selection avoids a blank frame before the SWR effect starts.
  const state = useMemo(() => store.view(agent, summaries), [store, agent, summaries, revision])
  useEffect(() => { store.seed(agent, summaries) }, [store, agent, summaries])
  useEffect(() => {
    if (online) void store.load(agent, 'refresh', focusID)
  }, [store, online, tick, agent, focusID])
  const load = useCallback((mode, id) => {
    if (online) return store.load(agent, mode, id)
  }, [store, online, agent])
  return { ...state, load }
}
