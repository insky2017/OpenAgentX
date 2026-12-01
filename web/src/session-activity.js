import { useEffect, useRef } from 'react'

const threshold = 12 * 24 * 60 * 60 * 1000

// Only an initial foreground opening or a successful request following a real
// foreground gesture is activity. SSE, timers, reconnects and focus are not.
export function useSessionActivity(session, setSession, api) {
  const current = useRef(session)
  current.current = session
  const initialized = useRef(false)
  useEffect(() => {
    let gestureAt = 0
    let inFlight = false
    let retryAfter = 0
    let disposed = false
    const renew = async () => {
      const original = current.current
      if (disposed || !original || document.visibilityState !== 'visible' || !navigator.onLine || inFlight || Date.now() < retryAfter) return
      const expiry = Math.min(Date.parse(original.idle_expires_at), Date.parse(original.absolute_expires_at))
      if (!Number.isFinite(expiry) || expiry - Date.now() >= threshold) return
      inFlight = true
      retryAfter = Date.now() + 60_000
      try {
        const value = await api('/api/auth/v1/session', {method: 'POST', headers: {'X-CSRF-Token': original.csrf_token}})
        if (!disposed && current.current === original) setSession(value)
      } catch (error) {
        // Renewal never retries a business request or logs the user in.
        if (!disposed && current.current === original && error.status === 401) setSession(false)
      } finally { inFlight = false }
    }
    const gesture = (event) => {
      if (event.isTrusted && document.visibilityState === 'visible') gestureAt = Date.now()
    }
    const succeeded = (event) => {
      const path = event.detail?.path || ''
      if (path.startsWith('/api/auth/') || path.includes('/health') || path.includes('/events/stream')) return
      if (gestureAt && Date.now() - gestureAt < 5000) { gestureAt = 0; void renew() }
    }
    addEventListener('pointerdown', gesture, true)
    addEventListener('keydown', gesture, true)
    addEventListener('oax-api-success', succeeded)
    const failed = () => { gestureAt = 0 }
    addEventListener('oax-api-failure', failed)
    if (session && !initialized.current) { initialized.current = true; void renew() }
    return () => {
      disposed = true
      removeEventListener('pointerdown', gesture, true)
      removeEventListener('keydown', gesture, true)
      removeEventListener('oax-api-success', succeeded)
      removeEventListener('oax-api-failure', failed)
    }
  }, [Boolean(session), setSession, api])
}
