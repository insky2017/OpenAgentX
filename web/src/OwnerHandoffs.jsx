import React, { useEffect, useRef, useState } from 'react'

const base = '/api/control/v1/handoffs'

// This drawer is deliberately independent of chat drafts and command retries.
// Only the current preview can authorize one foreground confirmation.
export default function OwnerHandoffs({ api, csrf, connected, refresh, openChannel }) {
  const [items, setItems] = useState([])
  const [preview, setPreview] = useState(null)
  const [receipt, setReceipt] = useState(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState('')
  const [reload, setReload] = useState(0)
  const [unconfirmed, setUnconfirmed] = useState('')
  const submitting = useRef('')
  const version = useRef(0)

  useEffect(() => {
    const controller = new AbortController()
    const current = ++version.current
    setPreview(null)
    setError('')
    setBusy('')
    if (submitting.current) setUnconfirmed(submitting.current)
    if (!connected) setReceipt(null)
    if (connected) {
      setBusy('list')
      api(base, { signal: controller.signal, cache: 'no-store' })
        .then(value => {
          if (current !== version.current) return
          setItems(value.handoffs)
          setBusy('')
        })
        .catch(err => {
          if (current !== version.current) return
          setItems([])
          setBusy('')
          setError(err.status === 403 ? '仅初始管理员可以办理交接。' : '接入列表尚未同步，请刷新。')
        })
    }
    return () => {
      version.current++
      controller.abort()
    }
  }, [api, connected, csrf, reload])

  async function inspect(id) {
    if (!connected || busy || submitting.current) return
    const current = version.current
    setPreview(null)
    setReceipt(null)
    setUnconfirmed('')
    setBusy('inspect-' + id)
    setError('')
    try {
      const value = await api(`${base}/${encodeURIComponent(id)}`, {
        cache: 'no-store', headers: { 'X-CSRF-Token': csrf },
      })
      if (current === version.current && value.agent_id === id) setPreview(value)
    } catch {
      if (current === version.current) setError('预检未完成。请刷新列表后核对本机接入回执。')
    } finally {
      if (current === version.current) setBusy('')
    }
  }

  async function confirm(event) {
    event.preventDefault()
    if (!connected || !navigator.onLine || submitting.current || busy || !preview?.can_handoff) return
    const form = event.currentTarget
    const id = preview.agent_id
    const input = form.elements.namedItem('currentPassword')
    const body = JSON.stringify({ revision: preview.revision, password: input?.value })
    if (input) input.value = ''
    const current = version.current
    submitting.current = id
    setBusy('confirm')
    setError('')
    try {
      const result = await api(`${base}/${encodeURIComponent(id)}/confirm`, {
        method: 'POST', cache: 'no-store', headers: { 'X-CSRF-Token': csrf }, body,
      })
      if (current !== version.current) return
      if (result.agent_id !== id || result.registered !== true || typeof result.ready !== 'boolean' ||
          (result.ready && (!(result.generation > 0) || typeof result.can_start_now !== 'boolean'))) throw Error()
      setReceipt(result)
      setItems(list => result.ready ? list.filter(x => x.agent_id !== id) :
        list.map(x => x.agent_id === id ? { ...x, registered: true } : x))
      refresh().catch(() => {})
    } catch (err) {
      if (current === version.current) {
        setError([403, 409, 429].includes(err.status) ? err.message :
          '没有收到确认结果。请刷新列表并查看负责人状态，系统不会自动重试。')
      }
    } finally {
      submitting.current = ''
      if (current === version.current) {
        setPreview(null)
        setBusy('')
      }
    }
  }

  return (
    <section className="handoffs" aria-label="负责人接入">
      <header>
        <h3>负责人接入</h3>
        <button type="button" disabled={!!busy || !connected}
          onClick={() => { setReceipt(null); setUnconfirmed(''); setReload(v => v + 1) }}>刷新列表</button>
      </header>
      {!connected ? <p role="status">等待重新连接。恢复后请重新预检。</p> :
        busy === 'list' ? <p role="status">正在核对本机回执…</p> :
        !items.length && !receipt && !error && !unconfirmed && <p>暂无待交接的本机会话。</p>}
      {unconfirmed && <p className="handoff-notice" role="alert">{unconfirmed} 的交接结果尚未确认。请刷新列表并查看负责人状态，系统不会自动重试。</p>}
      {error && <p className="error" role="alert">{error}</p>}
      {receipt && (
        <div className={receipt.ready ? 'handoff-done' : 'handoff-notice'} role="status">
          <strong>{receipt.agent_id} · {receipt.ready ? (receipt.can_start_now ? '可开始工作' : '已接管，当前忙碌') : '已登记，待核验'}</strong>
          {receipt.ready ? <button type="button" onClick={() => openChannel(receipt.agent_id)}>进入频道</button> :
            <p>{receipt.reason}</p>}
        </div>
      )}
      {items.map(item => {
        const id = item.agent_id
        const check = preview?.agent_id === id ? preview : null
        return (
          <article key={id} className="handoff-item">
            <strong>{item.display_name}</strong>
            <p>{id} · {item.registered ? '已登记，待接管' : '本机已准备，待交接'}</p>
            {item.summary && <p>{item.summary}</p>}
            {check && (
              <>
                <dl>
                  <dt>工作区</dt><dd>{check.workspace_name}</dd>
                  <dt>原会话</dt><dd>尾号 {check.thread_suffix}</dd>
                  <dt>草案</dt><dd>{check.draft}</dd>
                </dl>
                {!check.can_handoff ? <div className="handoff-notice">
                  <p>{check.reason}</p>
                  <code>openagentx agent handoff {id} --check</code>
                </div> : (
                  <form onSubmit={confirm}>
                    <p>{check.worker_target === 'shared_daemon' ?
                      '将由同一 Codex 后台接管原会话，保留历史与原窗口。' :
                      '已核实原会话写入权已释放。将由独立后台接管，保留历史。'}
                      请确认原任务已结束。只启动该负责人，不派发任务。</p>
                    {check.requires_password && <label>管理员密码
                      <input name="currentPassword" type="password" autoComplete="current-password" required
                        disabled={!connected || !!busy} />
                    </label>}
                    <button className="handoff-confirm" disabled={!connected || !!busy} type="submit">
                      {busy === 'confirm' ? '正在核验后台和原会话…' : '确认交接并启动'}
                    </button>
                  </form>
                )}
              </>
            )}
            <button type="button" disabled={!!busy || !connected} onClick={() => inspect(id)}>
              {busy === 'inspect-' + id ? '正在检查…' : check ? '重新预检' : '检查交接条件'}
            </button>
          </article>
        )
      })}
    </section>
  )
}
