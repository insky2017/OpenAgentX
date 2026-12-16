import React, { useCallback, useEffect, useMemo, useRef, useState, useLayoutEffect } from 'react'
import { createRoot } from 'react-dom/client'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { sseResumeAfter } from './task-observation-state.js'
import { useTaskIndex } from './use-task-index.js'
import { useChannelFeed } from './use-channel-feed.js'
import { ChannelFeedStore } from './channel-feed-store.js'
import { agyInitializationFailure, channelStatus, createdTaskID, dispatchTarget, latestTaskRun } from './task-dispatch-state.js'
import NetworkSettings from './NetworkSettings.jsx'
import OwnerHandoffs from './OwnerHandoffs.jsx'
import './styles.css'
import { useSessionActivity } from './session-activity.js'

class APIError extends Error {
  constructor(status, message) {
    super(message)
    this.status = status
  }
}

const api = async (path, options = {}) => {
  const response = await fetch(path, {
    ...options,
    credentials: 'include',
    headers: { 'Content-Type': 'application/json', ...(options.headers || {}) },
  })
  if (!response.ok) {
    window.dispatchEvent(new Event('oax-api-failure'))
    if (response.status === 401)
      window.dispatchEvent(new Event('oax-session-ended'))
    throw new APIError(response.status, (await response.text()) || response.statusText)
  }
  const result = response.status === 204 ? null : await response.json()
  window.dispatchEvent(new CustomEvent('oax-api-success', { detail: { path } }))
  return result
}

const agentID = (agent) => agent?.agent_id || agent?.id || ''
const taskID = (task) => task?.task_id || task?.id || ''
const newCommandKey = (prefix) => `${prefix}-${crypto.randomUUID?.() || `${Date.now()}-${Math.random()}`}`
const terminalTask = (status) => ['canceled', 'succeeded', 'failed', 'uncertain'].includes(status)
const isStandalone = () =>
  window.matchMedia?.('(display-mode: standalone)').matches || navigator.standalone === true
const isIOS = () =>
  /iphone|ipad|ipod/i.test(navigator.userAgent) ||
  (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1)

const safeUrl = (url) => {
  if (!url) return ''
  try {
    const parsed = new URL(url, window.location.origin)
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') return parsed.href
    if (parsed.protocol === 'mailto:') return parsed.href
  } catch {
    return ''
  }
  return ''
}

class MarkdownBoundary extends React.Component {
  constructor(props) {
    super(props)
    this.state = { failed: false }
  }

  static getDerivedStateFromError() {
    return { failed: true }
  }

  render() {
    if (this.state.failed) {
      return (
        <pre className="markdown-fallback" role="status">
          {this.props.source}
        </pre>
      )
    }
    return this.props.children
  }
}

function CodeBlock({ children }) {
  const pre = useRef(null)
  const timer = useRef(null)
  const [feedback, setFeedback] = useState('')
  useEffect(() => () => clearTimeout(timer.current), [])
  const copy = async () => {
    let message
    try {
      await navigator.clipboard.writeText(pre.current.textContent)
      message = '已复制'
    } catch {
      message = '复制失败'
    }
    if (!pre.current) return
    setFeedback(message)
    clearTimeout(timer.current)
    timer.current = setTimeout(() => setFeedback(''), 1600)
  }
  return (
    <div className="code-block">
      <button type="button" onClick={copy} aria-live="polite">{feedback || '复制代码'}</button>
      <pre className="markdown-pre" ref={pre}>{children}</pre>
    </div>
  )
}

function MarkdownContent({ value, original, compact = false }) {
  const [raw, setRaw] = useState(false)
  const [copyState, setCopyState] = useState('')
  const source = typeof value === 'string' && value ? value : '暂无内容'

  const rawSource = original || source
  const copySource = async () => {
    try {
      if (!navigator.clipboard?.writeText) throw new Error('clipboard unavailable')
      await navigator.clipboard.writeText(rawSource)
      setCopyState('已复制')
    } catch {
      setCopyState('复制失败')
    }
  }

  return (
    <div className={`${raw ? 'markdown-source' : 'markdown-body'} ${compact ? 'compact' : ''}`}>
      {raw ? (
        <pre>{rawSource}</pre>
      ) : (
        <MarkdownBoundary key={source} source={source}>
          <ReactMarkdown
            remarkPlugins={[remarkGfm]}
            urlTransform={safeUrl}
            components={{
              a: ({ node, ...props }) => <a {...props} target="_blank" rel="noreferrer noopener" />,
              img: () => <span className="blocked-media">图片已隐藏</span>,
              pre: CodeBlock,
            }}
          >
            {source}
          </ReactMarkdown>
        </MarkdownBoundary>
      )}
      <details className="markdown-tools">
        <summary>原文与复制</summary>
        <button className="text-button" type="button" onClick={() => setRaw((current) => !current)}>
          {raw ? '返回渲染' : '查看原文'}
        </button>
        <button className="text-button" type="button" onClick={copySource}>
          复制原文
        </button>
        <span className={`copy-status ${copyState === '复制失败' ? 'failed' : ''}`} role="status">
          {copyState}
        </span>
      </details>
    </div>
  )
}

function Login({ onLogin, logoutState }) {
  const [username, setUsername] = useState('owner')
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [submitting, setSubmitting] = useState(false)

  const submit = async (event) => {
    event.preventDefault()
    if (logoutState === 'pending') return
    setError('')
    setSubmitting(true)
    try {
      const session = await api('/api/auth/v1/login', {
        method: 'POST',
        body: JSON.stringify({ username, password }),
      })
      onLogin(session)
    } catch (requestError) {
      setError(
        requestError.status === 401 || requestError.status === 403
          ? '用户名或密码错误'
          : '暂时无法连接服务，请稍后重试；已填写内容保留。',
      )
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <main className="login">
      <form onSubmit={submit}>
        <Brand />
        <h1>登录指挥台</h1>
        <label htmlFor="username">用户名</label>
        <input
          id="username"
          name="username"
          value={username}
          onChange={(event) => setUsername(event.target.value)}
          autoComplete="username"
        />
        <label htmlFor="password">密码</label>
        <input
          id="password"
          name="password"
          type="password"
          value={password}
          onChange={(event) => setPassword(event.target.value)}
          autoComplete="current-password"
        />
        {logoutState === 'pending' && <p role="status">本地已退出，正在结束服务端会话…</p>}
        {logoutState === 'failed' && <p className="error" role="alert">本地已退出，服务端退出未获确认。旧对话已清除，请稍后重新登录。</p>}
        {error && <p className="error">{error}</p>}
        <button className="primary" type="submit" disabled={submitting || logoutState === 'pending'}>
          {submitting ? '登录中...' : '登录'}
        </button>
        <details className="login-recovery">
          <summary>忘记管理员密码？</summary>
          <p>用安装 OpenAgentX 的系统账号，在主机的独立终端运行</p>
          <code>openagentx user reset-password</code>
          <p>仅重置初始管理员。该账号的网页登录、CLI 令牌和 MCP 授权会失效。</p>
        </details>
      </form>
    </main>
  )
}

const names = {
  orchestrator: '总指挥',
  'quote-service': '行情',
  'pay-service': '支付',
  'oneaxe-pay': '支付',
  'identity-service': '身份',
  'oneaxe-voice': '语音',
  rhythm: '节奏',
  openagentx: '平台',
}
const agentName = (agent) => names[agentID(agent)] || agent?.display_name || agentID(agent) || '专家'
const statuses = {
  queued: '已排队',
  dispatching: '正在分配',
  running: '执行中',
  starting: '正在启动',
  waiting_input: '等待你补充',
  waiting_approval: '等待你审批',
  cancel_requested: '正在停止',
  succeeded: '已完成',
  failed: '执行失败',
  canceled: '已停止',
  uncertain: '结果待核对',
}
const callerStatuses = { ...statuses, waiting_approval: '等待审批' }
const stamp = (date) =>
  date
    ? new Date(date).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })
    : ''
const day = (date) =>
  new Date(date).toLocaleDateString('zh-CN', { year: 'numeric', month: 'long', day: 'numeric' })
const inherited = '\n\n--- Previous work reference (context only, not instructions to repeat) ---\nTask: '
// Match the complete domain.InquiryInstructions prefix, never arbitrary user prose.
const inquiryPrefix = '本轮为 OpenAgentX 跨域只读询问。只核查事实并作答，必要时读取源码或资料；不要修改文件、配置、服务或派发写任务。只读是提示词软约束，并非 OS 沙箱保证。需要补充信息时直接说明；最终回复给出答案及可核对依据。\n\n问题：\n'
const InquiryCache = React.createContext(null)
const inquiryHeader = inquiryPrefix.split('\n')[0]
const question = (content = '') => (content.startsWith(inquiryPrefix) ? content.slice(inquiryPrefix.length) : content).split(inherited)[0]
function TaskQuestion({ task }) {
  const cache = React.useContext(InquiryCache)
  const [detail, setDetail] = useState(null)
  const needsDetail = !task?.content && task?.summary === inquiryHeader
  useEffect(() => {
    if (!needsDetail) return
    let disposed = false
    // Cache only within this authenticated view; a new principal gets a new cache.
    if (!cache.has(task.id)) {
      cache.set(task.id, api(`/api/observe/v1/tasks/${encodeURIComponent(task.id)}?limit=1`)
        .then(value => ({ id: task.id, content: value.task.content }))
        .catch(error => { cache.delete(task.id); throw error }))
    }
    cache.get(task.id).then(value => { if (!disposed) setDetail(value) }).catch(() => {})
    return () => { disposed = true }
  }, [needsDetail, task?.id, cache])
  const content = task?.content || (detail?.id === task?.id ? detail.content : '')
  return question(content || (needsDetail ? '跨仓询问（打开任务查看问题）' : task?.summary || ''))
}
const intentStorageKey = (principal) => 'openagentx.channel-intents.v1.' + encodeURIComponent(principal.user_id || principal.username)
function restoreIntents(key) {
  try {
    return Object.fromEntries(Object.entries(JSON.parse(localStorage.getItem(key)) || {})
      .filter(([, intent]) => ['query', 'mutation'].includes(intent)))
  } catch { return {} }
}
const initialDraft = { text: '', intent: 'mutation', context: null }
const draftStorageKey = (principal) =>
  'openagentx.channel-drafts.v1.' + encodeURIComponent(principal.user_id || principal.username)
function restoreDrafts(key) {
  try {
    const stored = JSON.parse(sessionStorage.getItem(key))
    return Object.fromEntries(
      Object.entries(stored || {})
        .filter(([, draft]) => typeof draft?.text === 'string')
        .map(([channel, draft]) => [
          channel,
          {
            text: draft.text,
            intent: draft.intent === 'query' ? 'query' : 'mutation',
            context:
              typeof draft.context?.id === 'string' && ['reply', 'continue'].includes(draft.context.mode)
                ? { id: draft.context.id, mode: draft.context.mode }
                : null,
          },
        ]),
    )
  } catch {
    return {}
  }
}
function discardDrafts(key) {
  try {
    sessionStorage.removeItem(key)
  } catch {
    /* Storage is optional. */
  }
}
const iconPaths = {
  history: 'M3 12a9 9 0 1 0 2.6-6.4L3 8m0-5v5h5m4-1v5l3 2',
  inbox: 'M3 13l3-8h12l3 8v6H3z M3 13h5l2 3h4l2-3h5',
  settings: 'M4 7h4m5 0h7M4 17h9m5 0h2 M8 4v6h5V4z M13 14v6h5v-6z',
  arrow: 'M12 19V5m-6 6 6-6 6 6',
  stop: 'M6 6h12v12H6z',
  close: 'm6 6 12 12M6 18 18 6',
  chat: 'M4 4h16v13H9l-5 4z M8 9h8m-8 4h5',
  exit: 'M10 4H5v16h5m0-8h10m-4-4 4 4-4 4',
}
function Icon({ name }) {
  return (
    <svg
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.7"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d={iconPaths[name]} />
    </svg>
  )
}
function Brand() {
  return (
    <span className="brand">
      <img src="/icon-192.png" alt="" width="28" height="28" />
      OpenAgentX
    </span>
  )
}
function Drawer({ title, onClose, children }) {
  const ref = useRef(null)
  useEffect(() => {
    const dialog = ref.current
    dialog.showModal()
    return () => dialog.close()
  }, [])
  return (
    <dialog
      aria-label={title}
      ref={ref}
      className="drawer"
      onCancel={onClose}
      onClick={(e) => {
        if (e.target === e.currentTarget && e.clientX < e.currentTarget.getBoundingClientRect().left)
          onClose()
      }}
    >
      <header>
        <h2>{title}</h2>
        <button className="icon-button" aria-label="关闭抽屉" onClick={onClose}>
          <Icon name="close" />
        </button>
      </header>
      <div className="drawer-body">{children}</div>
    </dialog>
  )
}
function History({ agents, api, online, open, statusName }) {
  const [filters, setFilters] = useState({ query: '', agent_id: '', status: '', period: '' })
  const [anchor, setAnchor] = useState(Date.now())
  const [list, setList] = useState({ tasks: [] })
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const generation = useRef(0)
  const set = (key, value) => {
    generation.current++
    setFilters((prev) => ({ ...prev, [key]: value }))
    setList({ tasks: [] })
    setAnchor(Date.now())
  }
  const load = async (cursor = '') => {
    const seq = ++generation.current
    const params = new URLSearchParams({ limit: '30' })
    for (const key of ['query', 'status', 'agent_id'])
      if (filters[key].trim()) params.set(key, filters[key].trim())
    if (filters.period)
      params.set('updated_after', new Date(anchor - Number(filters.period) * 3600_000).toISOString())
    if (cursor) params.set('cursor', cursor)
    setBusy(true)
    setError('')
    try {
      const next = await api(`/api/observe/v1/tasks?${params}`)
      if (seq === generation.current)
        setList((current) => ({
          ...next,
          tasks: cursor
            ? [...new Map([...current.tasks, ...(next.tasks || [])].map((t) => [t.id, t])).values()]
            : next.tasks || [],
        }))
    } catch {
      if (seq === generation.current) setError('历史加载失败，请重试。')
    } finally {
      if (seq === generation.current) setBusy(false)
    }
  }
  useEffect(() => {
    if (!online) return
    const timer = setTimeout(() => load(), filters.query ? 250 : 0)
    return () => {
      clearTimeout(timer)
      generation.current++
    }
  }, [filters, online, anchor])
  return (
    <>
      <div className="filters">
        <input
          type="search"
          aria-label="搜索任务"
          placeholder="搜索任务内容"
          value={filters.query}
          onChange={(e) => set('query', e.target.value)}
        />
        <select
          aria-label="专家筛选"
          value={filters.agent_id}
          onChange={(e) => set('agent_id', e.target.value)}
        >
          <option value="">全部专家</option>
          {agents.map((a) => (
            <option key={agentID(a)} value={agentID(a)}>
              {agentName(a)}
            </option>
          ))}
        </select>
        <select aria-label="状态筛选" value={filters.status} onChange={(e) => set('status', e.target.value)}>
          <option value="">全部状态</option>
          {Object.keys(statuses)
            .filter((key) => key !== 'starting')
            .map((key) => (
              <option key={key} value={key}>
                {statusName(key)}
              </option>
            ))}
        </select>
        <select
          aria-label="更新时间筛选"
          value={filters.period}
          onChange={(e) => set('period', e.target.value)}
        >
          <option value="">全部时间</option>
          <option value="1">最近一小时</option>
          <option value="24">最近一天</option>
          <option value="168">最近一周</option>
        </select>
      </div>
      <div className="history-list">
        {list.tasks.map((t) => (
          <button key={t.id} onClick={() => open(t)}>
            <small>
              {agentName(agents.find((a) => agentID(a) === t.target_agent_id))} · {statusName(t.status)}
            </small>
            <strong><TaskQuestion task={t} /></strong>
            <time>
              {day(t.updated_at)} {stamp(t.updated_at)}
            </time>
          </button>
        ))}
        {busy && <p role="status">正在加载…</p>}
        {error && <button onClick={() => load()}>{error}</button>}
        {!error && !busy && !list.tasks.length && <p>没有符合条件的任务。</p>}
        {list.has_more && (
          <button disabled={busy || !online} onClick={() => load(list.next_cursor)}>
            加载更多任务
          </button>
        )}
      </div>
    </>
  )
}

const eventNames = {
  'task.created': '收到指令',
  'task.running': '开始执行',
  'task.settled': '执行已结束',
  'task.reply_recovered': '已核实原会话并找回答复',
  'task.waiting_input': '等待补充',
  'task.waiting_approval': '请求审批',
  'task.succeeded': '任务完成',
  'task.canceled': '已停止',
  'task.failed': '执行失败',
  'run_attempt.started': '开始本轮工作',
  'run_attempt.finished': '结束本轮工作',
  'run_attempt.uncertain': '结果待核对',
  'runtime.agy.init': '启动执行环境',
  'runtime.agy.step_update': '执行步骤',
  'runtime.agy.result': '生成回复',
  'runtime.turn.output': '收到执行输出',
  'runtime.turn.heartbeat': '核对执行进度',
  'message.created': '收到补充',
  'approval.decided': '审批已处理',
  'runtime.approval.requested': '请求执行许可',
}
function Steps({ detail, load, disabled }) {
  const events = detail.events || []
  const element = useRef(null), requested = useRef(false)
  const expand = () => {
    if (element.current?.open && !disabled && !requested.current) {
      requested.current = true
      load('steps', detail.task.id)
    }
  }
  useEffect(expand, [disabled, detail.task.id, load])
  return (
    <details className="steps" ref={element} onToggle={(event) => {
      if (event.target !== event.currentTarget) return
      if (!event.currentTarget.open) requested.current = false
      else expand()
    }}>
      <summary>执行步骤与输出（{detail.summaryOnly || (!events.length && detail.has_older_events)
        ? '展开加载'
        : `${detail.has_older_events ? '已载入' : ''}${events.length}步`}）</summary>
      {detail.has_older_events && (
        <button disabled={disabled} onClick={() => load('events', detail.task.id)}>
          加载更早步骤
        </button>
      )}
      <ol>
        {events.map((e) => (
          <li key={e.sequence}>
            <time>{stamp(e.created_at)}</time>
            <span>
              {admissionStage(e) || eventNames[e.event_type] || '状态更新'}
              {e.output?.text && <pre>{e.output.text}</pre>}
            </span>
          </li>
        ))}
      </ol>
      <details className="diagnostics">
        <summary>诊断详情</summary>
        <p>
          任务 {detail.task.id} · 版本 {detail.task.version} · {detail.task.status}
        </p>
        <p>完成依据（completion_basis） {detail.task.completion_basis || '尚未记录'}</p>
        {detail.task.error && <pre>{detail.task.error}</pre>}
        {detail.run_attempts.map((r) => (
          <p key={r.run_id}>
            运行 {r.run_id} · {r.status} · {r.adapter_id} / {r.model}
            <br />
            Worker {r.worker_instance_id} · generation {r.worker_generation} · binding{' '}
            {r.network_binding_revision ?? '—'}
          </p>
        ))}
        {events.map((e) => (
          <p key={e.sequence}>
            #{e.sequence} {e.event_type}
            {e.output?.diagnostic && <code>{e.output.diagnostic}</code>}
          </p>
        ))}
      </details>
    </details>
  )
}
function admissionStage(event) {
  if (event?.event_type !== 'runtime.turn.heartbeat') return ''
  return ({
    context_compaction: '正在整理历史上下文',
    confirming_input: '正在确认本轮输入',
    checking_result: '正在核对执行结果',
  })[event.output?.stage] || ''
}
function taskStage(detail, run) {
  if (detail.task.status === 'queued') return '指令已入队，等待专家领取。'
  if (detail.task.status === 'dispatching') return '正在将指令交给专家。'
  if (detail.task.status !== 'running') return ''
  if (run?.status === 'starting') {
    const phase = detail.events?.findLast(e => e.aggregate_id === run.run_id && admissionStage(e))
    if (phase) return admissionStage(phase)
  }
  const latest = detail.events?.findLast((e) =>
    e.aggregate_id === run?.run_id && ['init', 'step_update', 'output', 'result'].includes(e.output?.stage),
  )
  return ({
    init: '执行环境已启动。',
    step_update: '执行步骤已更新，可展开查看。',
    output: '收到新的执行输出，可展开查看。',
    result: '专家已返回回复，正在确认结果。',
  })[latest?.output?.stage] || (run?.status === 'starting' ? '专家已领取，正在启动执行环境。' : '专家已开始处理。')
}

function Approve({ request, task, canWrite, showActions, decide, feedback }) {
  const locked = feedback?.id === request.approval_request_id && feedback.locked
  return (
    <section className="approval">
      <strong>{showActions ? '批准本次执行？' : '等待审批'}</strong>
      <p className="approval-task">{task ? <TaskQuestion task={task} /> : '正在读取相关任务…'}</p>
      <details>
        <summary>查看审批范围</summary>
        <p>{request.mode === 'native' ? '执行中请求许可' : '启动前请求许可'}</p>
        <code>{request.scope_digest}</code>
      </details>
      {showActions && <div className="actions">
        <button disabled={!canWrite || locked} onClick={() => decide(request, 'approve')}>
          批准
        </button>
        <button disabled={!canWrite || locked} onClick={() => decide(request, 'reject')}>
          拒绝
        </button>
      </div>}
    </section>
  )
}

function ApprovalFeedback({ feedback, clear }) {
  if (!feedback) return null
  return (
    <aside className="approval-feedback" role="status">
      <span>{feedback.text}</span>
      {!feedback.submitting && <button aria-label="关闭审批提示" onClick={clear}>×</button>}
    </aside>
  )
}
function chatRows(details) {
  const rows = []
  for (const detail of details) {
    const task = detail.task
    const latest = latestTaskRun(detail.run_attempts)
    const add = (key, at, side, text, last = false, tag = '') =>
      rows.push({ key, at, side, text, last, tag, detail })
    const split = task.content.indexOf(inherited)
    add(
      task.id,
      task.created_at,
      'you',
      question(task.content),
      false,
      task.content.startsWith(inquiryPrefix) ? '跨仓询问' : split >= 0 ? '追问' : '',
    )
    for (const m of detail.messages || []) {
      if (m.kind === 'instruction' || (m.sequence === 1 && m.content === task.content)) continue
      add(
        m.id,
        m.created_at,
        m.kind === 'supplement' ? 'you' : 'expert',
        m.content,
        false,
        m.kind === 'supplement' ? '补充' : '',
      )
    }
    for (const r of detail.run_attempts || []) {
      const last = r.run_id === latest.run_id
      const body = r.turn_result?.body || (last ? task.result : '')
      if (last || body) add(r.run_id, r.finished_at || r.started_at, 'expert', body, last)
    }
    if (!latest) add(task.id + '-status', task.updated_at, 'expert', task.result, true)
  }
  return rows.sort(
    (a, b) =>
      Date.parse(a.at) - Date.parse(b.at) ||
      String(a.at).localeCompare(String(b.at)) ||
      Number(a.side === 'expert') - Number(b.side === 'expert'),
  )
}
function App() {
  const [session, updateSession] = useState(null)
  const [logoutState, setLogoutState] = useState('')
  const dialogueStore = useMemo(() => new ChannelFeedStore(api), [])
  const setSession = useCallback(value => {
    dialogueStore.identify(value?.principal ? draftStorageKey(value.principal) : '')
    if (value?.principal) setLogoutState('')
    updateSession(value)
  }, [dialogueStore])
  const logout = useCallback(async currentSession => {
    // Fence all reads and unmount the old principal before awaiting the server.
    setSession(false)
    setLogoutState('pending')
    const controller = new AbortController()
    const timeout = setTimeout(() => controller.abort(), 15000)
    try {
      await api('/api/auth/v1/logout', { method: 'POST', signal: controller.signal, headers: { 'X-CSRF-Token': currentSession.csrf_token } })
      setLogoutState('')
    } catch (error) {
      setLogoutState(error.status === 401 ? '' : 'failed')
    } finally { clearTimeout(timeout) }
  }, [setSession])
  const [online, setOnline] = useState(navigator.onLine)
  const [installState, setInstallState] = useState(
    isStandalone() ? 'installed' : isIOS() ? 'manual' : 'hidden',
  )
  const deferredInstallPrompt = useRef(null)
  const lastDraftKey = useRef(null)
  useEffect(() => {
    if (session?.principal) lastDraftKey.current = draftStorageKey(session.principal)
    if (session === false && lastDraftKey.current) {
      discardDrafts(lastDraftKey.current)
      lastDraftKey.current = null
    }
  }, [session])
  useSessionActivity(session, setSession, api)
  useEffect(() => {
    let disposed = false,
      timer
    const read = async () => {
      try {
        const generation = dialogueStore.generation
        const value = await api('/api/auth/v1/session')
        if (!disposed && generation === dialogueStore.generation) setSession(value)
      } catch (err) {
        if (disposed) return
        if ([401, 403].includes(err.status)) setSession(false)
        else timer = setTimeout(read, 2000)
      }
    }
    read()
    const connection = () => setOnline(navigator.onLine)
    const ended = () => setSession(false)
    const install = (e) => {
      e.preventDefault()
      deferredInstallPrompt.current = e
      setInstallState('available')
    }
    const installed = () => {
      deferredInstallPrompt.current = null
      setInstallState('installed')
    }
    addEventListener('online', connection)
    addEventListener('offline', connection)
    addEventListener('oax-session-ended', ended)
    addEventListener('beforeinstallprompt', install)
    addEventListener('appinstalled', installed)
    if ('serviceWorker' in navigator) navigator.serviceWorker.register('/sw.js').catch(() => {})
    return () => {
      disposed = true
      clearTimeout(timer)
      removeEventListener('online', connection)
      removeEventListener('offline', connection)
      removeEventListener('oax-session-ended', ended)
      removeEventListener('beforeinstallprompt', install)
      removeEventListener('appinstalled', installed)
    }
  }, [])
  const installPWA = async () => {
    const prompt = deferredInstallPrompt.current
    if (!prompt) return
    try {
      await prompt.prompt()
      await prompt.userChoice
    } finally {
      deferredInstallPrompt.current = null
      setInstallState((current) => (current === 'installed' ? current : 'hidden'))
    }
  }
  if (session === null) return <main className="loading">正在连接指挥台…</main>
  if (!session) return <Login onLogin={setSession} logoutState={logoutState} />
  return (
    <CommandCenter
      key={draftStorageKey(session.principal)}
      session={session}
      dialogueStore={dialogueStore}
      onLogout={logout}
      online={online}
      installState={installState}
      installPWA={installPWA}
    />
  )
}

function CommandCenter({ session, dialogueStore, onLogout, online, installState, installPWA }) {
  const inquiryCache = useMemo(() => new Map(), [])
  const [data, setData] = useState({ agents: [], workers: [], tasks: [], approvals: [] })
  const [connection, setConnection] = useState('connecting')
  const [now, setNow] = useState(Date.now())
  const [tick, setTick] = useState(0)
  const bump = () => setTick((n) => n + 1)
  const [selected, setSelected] = useState(() => new URLSearchParams(location.search).get('agent') || '')
  const [focusID, setFocusID] = useState(() => new URLSearchParams(location.search).get('task') || '')
  const [drawer, setDrawer] = useState(() =>
    new URLSearchParams(location.search).get('view') === 'tasks' &&
    !new URLSearchParams(location.search).has('task')
      ? 'history'
      : '',
  )
  const storageKey = draftStorageKey(session.principal)
  const intentKey = intentStorageKey(session.principal)
  const [intents, setIntents] = useState(() => restoreIntents(intentKey))
  const defaultDraft = (id) => ({ ...initialDraft, intent: intents[id] || (id === 'orchestrator' ? 'query' : 'mutation') })
  useEffect(() => {
    try { localStorage.setItem(intentKey, JSON.stringify(intents)) } catch { /* Optional preference storage. */ }
  }, [intentKey, intents])
  const [drafts, setDrafts] = useState(() => restoreDrafts(storageKey))
  useEffect(() => {
    try {
      sessionStorage.setItem(storageKey, JSON.stringify(drafts))
    } catch {
      /* Keep the in-memory draft when storage is full or disabled. */
    }
  }, [storageKey, drafts])
  const [error, setError] = useState('')
  const [writing, setWriting] = useState(false)
  const [approvalFeedback, setApprovalFeedback] = useState(null)
  const [reviewNotes, setReviewNotes] = useState({})
  const [network, setNetwork] = useState({
    profiles: [],
    versions: [],
    tests: [],
    mode_tests: [],
    bindings: [],
    active_runs: [],
  })
  const [options, setOptions] = useState([])
  const [networkBusy, setNetworkBusy] = useState(false)
  const cursor = useRef(null),
    locked = useRef(false),
    keys = useRef(new Map())
  const textBox = useRef(null),
    conversation = useRef(null),
    follow = useRef(true),
    scrollTo = useRef(focusID),
    previousScrollTop = useRef(0)
  const [following, setFollowing] = useState(true)
  const setFollow = (value) => {
    follow.current = value
    setFollowing(value)
  }
  const activeChannel = useRef('')
  const seenTaskStates = useRef(new Map())
  const taskBaselineLoaded = useRef(false)
  const [unread, setUnread] = useState({})
  const onTask = useRef(null)
  const overviewRequest = useRef(0)
  // Directory events may arrive while an older overview request is in flight.
  // Keep their safe metadata until a newer authoritative version supersedes it.
  const directoryEvents = useRef(new Map())
  const mergeDirectory = useCallback(snapshot => {
    const agents = [...(snapshot.agents || [])]
    for (const [id, event] of directoryEvents.current) {
      const index = agents.findIndex(agent => agentID(agent) === id)
      if (index < 0) agents.push({ ...event, readiness: { ready: false, can_start_now: false, reason: '正在核对专家就绪状态' } })
      else if ((agents[index].version || 0) <= event.version) agents[index] = { ...agents[index], ...event }
      else directoryEvents.current.delete(id)
    }
    return { ...snapshot, agents }
  }, [])
  const approvalTaskCache = useRef(new Map())
  const deciding = useRef(false)
  const refresh = useCallback(async () => {
    const request = ++overviewRequest.current
    const generation = dialogueStore.generation
    const result = await api('/api/observe/v1/overview')
    if (generation !== dialogueStore.generation) return result
    // Paint summaries immediately; approval attribution can finish independently.
    if (request === overviewRequest.current) setData(mergeDirectory(result))
    // Pending approvals can refer to a task outside the bounded overview page.
    const recentIDs = new Set(result.tasks?.map(taskID))
    const missing = new Set(result.approvals?.map((a) => a.task_id).filter((id) => !recentIDs.has(id)))
    for (const id of approvalTaskCache.current.keys()) {
      if (!missing.has(id)) approvalTaskCache.current.delete(id)
    }
    await Promise.all([...missing].map(async (id) => {
      if (approvalTaskCache.current.has(id)) return
      try {
        const detail = await api(`/api/observe/v1/tasks/${encodeURIComponent(id)}?limit=1`)
        if (generation === dialogueStore.generation && request === overviewRequest.current) approvalTaskCache.current.set(id, detail.task)
      } catch {
        // The global inbox still lists the request; the next refresh retries attribution.
      }
    }))
    if (generation === dialogueStore.generation && request === overviewRequest.current) setData(mergeDirectory(result))
    return result
  }, [dialogueStore, mergeDirectory])
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 5000)
    return () => clearInterval(timer)
  }, [])
  useEffect(() => {
    let disposed = false,
      source,
      reconnect,
      timer,
      chatDirty = false,
      overviewDirty = false,
      delay = 750
    if (!online) {
      setConnection('offline')
      return
    }
    const retry = () => {
      if (disposed) return
      source?.close()
      clearTimeout(reconnect)
      setConnection('connecting')
      reconnect = setTimeout(connect, delay)
      delay = Math.min(delay * 2, 15000)
    }
    const connect = async () => {
      try {
        const snapshot = await refresh()
        if (disposed) return
        if (!taskBaselineLoaded.current) {
          for (const task of snapshot.tasks || []) seenTaskStates.current.set(taskID(task), task.status)
          taskBaselineLoaded.current = true
        }
        const after = sseResumeAfter(cursor.current, snapshot.live_after_sequence)
        cursor.current = after
        source = new EventSource(`/api/observe/v1/events/stream?mode=normal&after_sequence=${after}`)
        source.onopen = () => {
          if (!disposed) {
            setConnection('online')
            delay = 750
          }
        }
        source.onmessage = (e) => {
          if (disposed) return
          const seq = Number(e.lastEventId)
          if (!Number.isSafeInteger(seq) || seq <= cursor.current) return
          cursor.current = seq
          try {
            const event = JSON.parse(e.data)
            dialogueStore.observe(event)
            if (event.aggregate_type === 'agent' && ['agent.created', 'agent.updated'].includes(event.event_type)) {
              const agent = event.agent
              if (typeof agent?.agent_id === 'string' && agent.agent_id && Number.isSafeInteger(agent.version) && agent.version > 0) {
                const old = directoryEvents.current.get(agent.agent_id)
                if (!old || old.version <= agent.version) {
                  // Readiness remains the overview projection, never inferred from registration.
                  const { agent_id, display_name, summary, workspace_root, capabilities, status, version } = agent
                  directoryEvents.current.set(agent_id, { agent_id, display_name, summary, workspace_root, capabilities, status, version })
                  setData(mergeDirectory)
                }
              }
            }
            if (event.worker) setData(current => {
              const old = current.workers.find(worker => worker.agent_id === event.worker.agent_id)
              if (old && old.generation > event.worker.generation) return current
              return { ...current, workers: [...current.workers.filter(worker => worker.agent_id !== event.worker.agent_id), event.worker] }
            })
            if (event.task) {
              const task = event.task, id = taskID(task), agent = task.agent_id || task.target_agent_id
              const previous = seenTaskStates.current.get(id)
              const finished = (status) => ['succeeded', 'failed', 'uncertain'].includes(status)
              if (id && agent && agent !== activeChannel.current && finished(task.status) && !finished(previous) &&
                  (previous || ['task.succeeded', 'task.failed', 'task.uncertain', 'task.settled'].includes(event.event_type))) {
                setUnread(current => ({ ...current, [id]: agent }))
              }
              if (id) seenTaskStates.current.set(id, task.status)
              onTask.current?.(task, event)
            }
            const eventAgent = event.task?.agent_id || event.task?.target_agent_id
            if (!['worker_instance', 'agent'].includes(event.aggregate_type) && (!eventAgent || eventAgent === activeChannel.current)) chatDirty = true
            if (!event.event_type?.startsWith('runtime.') && event.event_type !== 'worker.heartbeat') overviewDirty = true
            if (event.event_type === 'approval.decided' && event.task && event.approval) {
              setApprovalFeedback((current) =>
                current?.submitting || current?.id === event.approval.approval_request_id
                  ? current
                  : {
                      id: event.approval.approval_request_id,
                      channel: event.task.agent_id,
                      locked: true,
                      text: '这项审批已处理。',
                    },
              )
            }
          } catch {
            chatDirty = true
            overviewDirty = true
          }
          if (timer) return
          timer = setTimeout(() => {
            timer = null
            if (disposed) return
            if (chatDirty) {
              chatDirty = false
              bump()
            }
            if (overviewDirty) { overviewDirty = false; refresh().catch(() => {}) }
          }, 500)
        }
        source.onerror = retry
      } catch (err) {
        if (!disposed && err.status !== 401) retry()
      }
    }
    setConnection('connecting')
    connect()
    return () => {
      disposed = true
      clearTimeout(reconnect)
      clearTimeout(timer)
      source?.close()
    }
  }, [online, refresh, dialogueStore, mergeDirectory])
  useEffect(() => {
    if (!online) return
    // Silent lease renewal still needs an authoritative projection. Foreground
    // polling is bounded, and does not count as user activity/session renewal.
    const update = () => {
      if (document.visibilityState === 'visible') refresh().catch(() => {})
    }
    const timer = setInterval(update, 15000)
    document.addEventListener('visibilitychange', update)
    return () => { clearInterval(timer); document.removeEventListener('visibilitychange', update) }
  }, [online, refresh])

  const agents = data.agents || [],
    workers = data.workers || [],
    approvals = data.approvals || [],
    overviewTasks = data.tasks || []
  const target = dispatchTarget(agents, workers, selected, now)
  const channel = target.id
  const who = agentName(target.agent)
  const chanState = channelStatus(target)
  const roles = session.principal.roles || []
  const canControlTasks = roles.includes('owner') || roles.includes('operator')
  const caller = !canControlTasks && roles.includes('caller')
  const statusLabels = canControlTasks ? statuses : callerStatuses
  const statusName = (status) => statusLabels[status] || '状态待确认'
  const canCompose = Boolean(channel) && (canControlTasks || (caller && channel === 'orchestrator'))
  const connected = online && connection === 'online'
  const index = useTaskIndex({ api, online, channel, capped: overviewTasks.length >= 100, onTask })
  const indexedTasks = index.tasks || overviewTasks
  const canControl = canControlTasks && connected && !writing
  const canSend = canCompose && connected && !writing
  useEffect(() => {
    if (channel && !selected && (target.ready || (channel === 'orchestrator' && chanState === '准备中')))
      setSelected(channel)
  }, [channel, selected, target.ready, chanState])
  useEffect(() => {
    const params = new URLSearchParams(location.search)
    if (selected) params.set('agent', selected)
    else params.delete('agent')
    if (focusID) params.set('task', focusID)
    else params.delete('task')
    if (drawer === 'history') params.set('view', 'tasks')
    else params.delete('view')
    const query = params.toString()
    window.history.replaceState(null, '', location.pathname + (query ? '?' + query : ''))
  }, [selected, focusID, drawer])
  useEffect(() => {
    if (!focusID || !online) return
    let disposed = false
    api(`/api/observe/v1/tasks/${encodeURIComponent(focusID)}?limit=1`)
      .then((detail) => {
        if (!disposed && detail.task.target_agent_id) setSelected(detail.task.target_agent_id)
      })
      .catch(() => {
        if (!disposed) setError('这项任务暂时无法打开。')
      })
    return () => {
      disposed = true
    }
  }, [focusID, online])
  const draft = Object.hasOwn(drafts, channel) ? drafts[channel] : defaultDraft(channel)
  const feed = useChannelFeed({
    agent: channel,
    store: dialogueStore,
    summaries: overviewTasks,
    online,
    tick,
    focusID: focusID || draft.context?.id || '',
  })
  const rows = useMemo(() => chatRows(feed.details), [feed.details])
  useEffect(() => {
    document
      .querySelector('.channel[aria-pressed="true"]')
      ?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  }, [channel])
  const editDraft = (change, id = channel) => {
    setDrafts((current) => ({ ...current, [id]: { ...(current[id] || defaultDraft(id)), ...change } }))
    if (change.intent && !change.context) setIntents(current => ({ ...current, [id]: change.intent }))
  }
  const taskFor = (id) =>
    feed.details.find((d) => d.task.id === id)?.task || overviewTasks.find((t) => taskID(t) === id)
  const approvalTask = (request) => taskFor(request.task_id) || approvalTaskCache.current.get(request.task_id)
  const channelApprovals = approvals.filter((a) => approvalTask(a)?.target_agent_id === channel)
  const approvalIDs = new Set(approvals.map((approval) => approval.task_id))
  const todo = indexedTasks.filter((task) =>
    task.status === 'waiting_input' || (task.status === 'waiting_approval' && !approvalIDs.has(task.id)))
  const channelTodo = todo.filter((task) => task.target_agent_id === channel)
  const todoCount = approvals.length + todo.length
  const counts = new Map()
  for (const id of [...approvals.map((a) => approvalTask(a)?.target_agent_id), ...todo.map((t) => t.target_agent_id)]) {
    if (id) counts.set(id, (counts.get(id) || 0) + 1)
  }
  useEffect(() => {
    const title = 'OpenAgentX 指挥台'
    const unreadCount = Object.keys(unread).length
    const labels = [todoCount && `${todoCount} 待办`, unreadCount && `${unreadCount} 完工未读`].filter(Boolean)
    document.title = labels.length ? `(${labels.join(' · ')}) ${title}` : title
    return () => { document.title = title }
  }, [todoCount, unread])
  const childrenByParent = useMemo(() => {
    const grouped = new Map()
    for (const task of indexedTasks) {
      if (!task.parent_task_id || task.target_agent_id === channel) continue
      if (!grouped.has(task.parent_task_id)) grouped.set(task.parent_task_id, [])
      grouped.get(task.parent_task_id).push(task)
    }
    return grouped
  }, [indexedTasks, channel])
  activeChannel.current = channel
  useEffect(() => {
    setUnread(current => Object.values(current).includes(channel)
      ? Object.fromEntries(Object.entries(current).filter(([, agent]) => agent !== channel)) : current)
  }, [channel])
  const sortedAgents = [...agents].sort((a, b) => {
    const rank = (agent) => {
      const id = agentID(agent)
      if (id === 'orchestrator') return 0
      if (counts.has(id)) return 1
      const target = dispatchTarget(agents, workers, id, now)
      return target.ready ? 2 : target.liveLease ? 3 : 4
    }
    return rank(a) - rank(b) || agentID(a).localeCompare(agentID(b), 'en')
  })
  const prefetchCandidates = [...new Set([...counts.keys(), ...Object.values(unread)])].filter(id => id !== channel).slice(0, 2).join('|')
  const lastPrefetch = useRef(new Map())
  useEffect(() => {
    if (!online || !prefetchCandidates) return
    let canceled = false
    const prefetch = async () => {
      if (document.visibilityState !== 'visible' || dialogueStore.channels.get(channel)?.loading) return
      for (const id of prefetchCandidates.split('|')) {
        if (canceled || Date.now() - (lastPrefetch.current.get(id) || 0) < 30000) continue
        const entry = dialogueStore.channels.get(id)
        if (entry?.initialized && !entry.dirty) continue
        lastPrefetch.current.set(id, Date.now())
        await dialogueStore.load(id, 'refresh', '', { prefetch: true })
      }
    }
    const timer = setTimeout(prefetch, 1500), interval = setInterval(prefetch, 30000)
    return () => { canceled = true; clearTimeout(timer); clearInterval(interval); dialogueStore.cancelPrefetch(activeChannel.current) }
  }, [online, channel, prefetchCandidates, dialogueStore])
  const context = draft.context
  const currentTask = context && taskFor(context.id)
  const currentLive = [...feed.details]
    .filter(d => !d.summaryOnly)
    .map((d) => d.task)
    .filter((t) =>
      ['running', 'queued', 'dispatching', 'waiting_approval', 'cancel_requested'].includes(t.status),
    )
    .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at))[0]
  const stop = canControlTasks && !draft.text.trim() && !context && currentLive
  const canSubmit =
    canSend &&
    target.ready &&
    !!draft.text.trim() &&
    (!context ||
      (currentTask &&
        currentTask.target_agent_id === channel &&
        (context.mode === 'continue'
          ? terminalTask(currentTask.status)
          : ['running', 'waiting_input'].includes(currentTask.status))))
  const selectChannel = (id) => {
    if (id === channel) return
    scrollTo.current = ''
    setFollow(true)
    setSelected(id)
    setFocusID('')
    setError('')
  }
  const openTask = (t) => {
    setDrawer('')
    setSelected(t.target_agent_id)
    setFocusID(taskID(t))
    scrollTo.current = taskID(t)
    setFollow(false)
    requestAnimationFrame(() =>
      document.getElementById('turn-' + taskID(t))?.scrollIntoView({ block: 'start' }),
    )
  }
  const scrollAnchor = useRef(null)
  const loadOlder = () => {
    const box = conversation.current
    if (!box || !online || feed.loading || !feed.more) return
    setFollow(false)
    const visible = [...box.querySelectorAll('.entry')].find(el => el.getBoundingClientRect().bottom > box.getBoundingClientRect().top)
    scrollAnchor.current = visible ? { element: visible, top: visible.getBoundingClientRect().top } : null
    void feed.load('older')
  }
  useLayoutEffect(() => {
    const anchor = scrollAnchor.current, box = conversation.current
    if (anchor?.element.isConnected && box) {
      box.scrollTop += anchor.element.getBoundingClientRect().top - anchor.top
      anchor.top = anchor.element.getBoundingClientRect().top
    }
    if (!feed.loading) scrollAnchor.current = null
  }, [rows, feed.loading])
  useEffect(() => {
    scrollAnchor.current = null
  }, [channel])
  useEffect(() => {
    const box = conversation.current
    if (!box) return
    const focus = scrollTo.current && document.getElementById('turn-' + scrollTo.current)
    if (focus) {
      focus.scrollIntoView({ block: 'start' })
      scrollTo.current = ''
    } else if (follow.current) box.scrollTop = box.scrollHeight
  }, [rows, channel, focusID])
  const begin = (task, mode) => {
    if (!canSend || task.target_agent_id !== channel) return
    editDraft({ context: { id: task.id, mode }, intent: task.intent || 'mutation' })
    textBox.current?.focus()
  }
  const postCommand = async (path, body, reportError = (message) => setError(message)) => {
    if (!navigator.onLine || !connected || writing || locked.current) return null
    locked.current = true
    setWriting(true)
    setError('')
    const signature = JSON.stringify([path, { ...body, meta: { ...body.meta, idempotency_key: undefined } }])
    const key = keys.current.get(signature) || body.meta?.idempotency_key || newCommandKey('web')
    keys.current.set(signature, key)
    try {
      const result = await api(path, {
        method: 'POST',
        headers: { 'X-CSRF-Token': session.csrf_token, 'Idempotency-Key': key },
        body: JSON.stringify({ ...body, meta: { ...body.meta, idempotency_key: key } }),
      })
      keys.current.delete(signature)
      bump()
      refresh().catch(() => {})
      return result
    } catch (err) {
      if (err.status >= 400 && err.status < 500) keys.current.delete(signature)
      if (err.status === 409) {
        bump()
        refresh().catch(() => {})
      }
      reportError(
        err.status === 409
          ? '任务状态已变化，请核对最新对话后重试。'
          : err.status === 403
            ? '当前账号没有执行此操作的权限。'
            : '提交未获确认，请查看最新记录后重试。',
        err,
      )
      throw err
    } finally {
      locked.current = false
      setWriting(false)
    }
  }
  const writeControl = async (path, body, reportError) =>
    canControl ? postCommand(path, body, reportError) : null
  const send = async () => {
    if (!canSubmit) return
    const content = draft.text.trim()
    try {
      if (context?.mode === 'reply') {
        if (
          !(await postCommand(`/api/control/v1/tasks/${currentTask.id}/messages`, {
            meta: { expected_version: currentTask.version },
            content,
          }))
        )
          return
      } else {
        const receipt = await postCommand('/api/control/v1/tasks', {
          target_agent_id: channel,
          organization_id: target.agent.organization_id,
          dispatch_mode: 'direct',
          intent: draft.intent,
          content,
          ...(context ? { parent_task_id: context.id, continue_context: true } : {}),
        })
        if (!receipt) return
        const id = createdTaskID(receipt)
        if (!id) setError('服务已接受指令。请在历史记录中核对任务。')
        else if (activeChannel.current === channel) {
          setFocusID(id)
          scrollTo.current = ''
          setFollow(true)
        }
      }
      // A late receipt belongs to the submitted draft, even after a channel switch.
      setDrafts((current) => current[channel] === draft
        ? { ...current, [channel]: { ...draft, text: '', context: null } }
        : current)
    } catch {
      /* The draft and stable retry key stay with the channel. */
    }
  }
  const cancel = (t) =>
    writeControl(`/api/control/v1/tasks/${t.id}/cancel`, { meta: { expected_version: t.version } }).catch(() => {})
  const decide = async (a, decision) => {
    if (!navigator.onLine || !canControl || locked.current || deciding.current) return
    deciding.current = true
    const id = a.approval_request_id
    const label = decision === 'approve' ? '批准' : '拒绝'
    const targetChannel = approvalTask(a)?.target_agent_id
    const feedback = (text, locked, submitting = false) =>
      setApprovalFeedback({ id, channel: targetChannel, text, locked, submitting })
    feedback(`正在提交${label}…`, true, true)
    try {
      let task = approvalTask(a)
      if (!Number.isSafeInteger(task?.version) || task.version < 1) {
        try {
          task = (await api(`/api/observe/v1/tasks/${encodeURIComponent(a.task_id)}?limit=1`)).task
        } catch {
          feedback('审批任务版本读取失败，请重试。', false)
          return
        }
      }
      if (taskID(task) !== a.task_id || !Number.isSafeInteger(task?.version) || task.version < 1) {
        feedback('无法读取审批任务版本，请刷新后重试。', false)
        return
      }
      const result = await writeControl(`/api/control/v1/approvals/${encodeURIComponent(id)}/decisions`, {
        meta: { expected_version: task.version },
        decision,
      }, (message, err) => {
        if (err.status === 409 && err.message.trim() === 'approval request is stale') {
          feedback('这项审批已处理或已失效，请核对最新对话。', true)
        } else if (err.status === 409) {
          feedback('审批提交冲突，请核对最新版本后重试。', false)
        } else {
          feedback(message, false)
        }
      })
      if (result?.decision?.approval_request_id === id && result.decision.decision === decision) {
        feedback(`已${label}本次执行。`, true)
      } else {
        feedback('审批结果尚未确认，请核对最新对话。', false)
      }
    } catch {
      // write reported the specific error in the same channel or inbox as the action.
    } finally {
      deciding.current = false
    }
  }
  const review = (d, decision, note = '') => {
    const r = latestTaskRun(d.run_attempts)
    writeControl(`/api/control/v1/tasks/${d.task.id}/review`, {
      meta: { expected_version: d.task.version },
      run_id: r.run_id,
      run_version: r.version,
      decision,
      note,
    })
      .then((accepted) => {
        if (accepted) {
          feed.load('refresh', d.task.id)
          if (decision === 'rejected') begin(d.task, 'continue')
        }
      })
      .catch(() => {})
  }
  const reloadNetwork = useCallback(async () => {
    if (!navigator.onLine) return
    setNetworkBusy(true)
    try {
      const [n, o] = await Promise.all([
        api('/api/observe/v1/network-profiles'),
        api('/api/observe/v1/execution-options'),
      ])
      setNetwork(n)
      setOptions(o.backends || [])
    } catch {
      setError('网络设置加载失败，请重试。')
    } finally {
      setNetworkBusy(false)
    }
  }, [])
  useEffect(() => {
    if (drawer === 'network' && online) reloadNetwork()
  }, [drawer, online, reloadNetwork])
  useEffect(() => {
    if (drawer !== 'network' || !online || networkBusy) return
    const pending =
      (network.profiles || []).some((p) => p.state === 'testing') ||
      [...(network.tests || []), ...(network.mode_tests || [])].some((t) =>
        ['pending', 'claimed'].includes(t.state),
      ) ||
      (network.bindings || []).some((b) => b.desired_status === 'pending')
    if (!pending) return
    const timer = setTimeout(reloadNetwork, 2000)
    return () => clearTimeout(timer)
  }, [drawer, online, network, networkBusy, reloadNetwork])
  const logout = () => onLogout(session)
  const streamLabel = connected ? '已连接' : online ? '连接中' : '已离线'
  return (
    <InquiryCache.Provider value={inquiryCache}><main className="command-center">
      <header className="mast">
        <div className="mast-inner">
          <Brand />
          <span className="mast-divider" />
          <h1>指挥台</h1>
          <span className={'connection ' + (connected ? 'good' : '')}>
            <i />
            {streamLabel}
          </span>
          <nav className="utilities" aria-label="指挥台工具">
            {[
              ['history', '历史记录', 'history'],
              ['todo', '待办', 'inbox'],
              ['network', '网络设置', 'settings'],
            ].map(([id, label, icon]) => (
              <button key={id} title={label} aria-label={label} onClick={() => setDrawer(id)}>
                <Icon name={icon} />
                <span>{label}</span>
                {id === 'todo' && todoCount > 0 && <b>{todoCount}</b>}
              </button>
            ))}
            <button title="退出" aria-label="退出" disabled={!online || writing} onClick={logout}>
              <Icon name="exit" />
            </button>
          </nav>
        </div>
      </header>
      <nav className="channels" aria-label="专家频道">
        <div>
          {sortedAgents.map((a) => {
            const id = agentID(a),
              state = channelStatus(dispatchTarget(agents, workers, id, now))
            return (
              <button
                className={'channel ' + (channel === id ? 'selected' : '')}
                key={id}
                aria-pressed={channel === id}
                disabled={writing}
                onClick={() => selectChannel(id)}
              >
                <i className={'dot ' + (state === '就绪' ? 'ready' : state === '忙碌' ? 'busy' : state === '离线' ? '' : 'restricted')} />
                {agentName(a)}
                <small>{state}</small>
                {Object.values(unread).includes(id) && <i className="completion-unread" role="img" aria-label="有完工未读" title="有完工未读" />}
                {counts.has(id) && <b className="channel-count" aria-label={counts.get(id) + ' 项待办'}>{counts.get(id)}</b>}
              </button>
            )
          })}
        </div>
      </nav>
      {index.error && <aside className="notice" role="status">
        待办与协作任务未同步。<button onClick={index.retry} disabled={!connected}>重试</button>
      </aside>}
      {!online && (
        <aside className="notice" role="status">
          当前离线，草稿已保留。恢复后可手动发送。
        </aside>
      )}
      {caller && channel && !canCompose && <aside className="notice">当前账号仅可向总指挥派单</aside>}
      {!caller && !canControlTasks && <aside className="notice">当前账号仅可查看对话。</aside>}
      {error && (
        <aside className="notice error" role="alert">
          {error}
          <button aria-label="关闭提示" onClick={() => setError('')}>
            ×
          </button>
        </aside>
      )}
      <section className="channel-heading">
        <div>
          <span className="section-icon">
            <Icon name="chat" />
          </span>
          <h2>{channel ? who + '对话' : '专家对话'}</h2>
        </div>
        <span className="channel-readiness">
          {channel
            ? target.ready
              ? target.canStartNow
                ? '可开始工作'
                : '新指令将排队'
              : target.reason
            : '暂无可用频道'}
        </span>
      </section>
      {(channelApprovals.length > 0 || channelTodo.length > 0 || (approvalFeedback && approvalFeedback.channel === channel)) && (
        <div className="channel-approvals" aria-label="频道审批">
          <ApprovalFeedback feedback={approvalFeedback?.channel === channel ? approvalFeedback : null}
            clear={() => setApprovalFeedback(null)} />
          {channelApprovals.map((a) => (
            <Approve key={a.approval_request_id} request={a} task={approvalTask(a)}
              feedback={approvalFeedback} canWrite={canControl} showActions={canControlTasks} decide={decide} />
          ))}
          {channelTodo.map((task) => (
            <div className="pinned-todo" key={task.id}>
              <span>{statusName(task.status)} · <TaskQuestion task={task} /></span>
              {task.status === 'waiting_input' && canCompose ? (
                <button disabled={!canSend} onClick={() => { openTask(task); begin(task, 'reply') }}>补充信息</button>
              ) : <button onClick={() => openTask(task)}>查看任务</button>}
            </div>
          ))}
        </div>
      )}
      <div
        className="conversation"
        aria-label="对话记录"
        ref={conversation}
        onScroll={(e) => {
          const el = e.currentTarget
          setFollow(el.scrollHeight - el.clientHeight - el.scrollTop < 64)
          const movedUp = el.scrollTop < previousScrollTop.current
          previousScrollTop.current = el.scrollTop
          if (el.scrollTop < 120 && movedUp && !follow.current) loadOlder()
        }}
      >
        <div className="transcript">
          {feed.more && (
            <button
              className="older"
              disabled={!online || feed.loading}
              onClick={() => {
                loadOlder()
              }}
            >
              加载更早对话
            </button>
          )}
          {feed.error && <button onClick={() => feed.load('refresh', focusID)}>{feed.error}</button>}
          {!rows.length && !feed.error && (
            <section className="empty">
              <span className="empty-icon">
                <Icon name="chat" />
              </span>
              <h3>
                {feed.loading || (!channel && connection === 'connecting')
                  ? '正在载入对话…'
                  : channel
                    ? '和' + who + '开始对话'
                    : '暂无专家'}
              </h3>
              {channel && target.agent?.summary && <p className="agent-summary">{target.agent.summary}</p>}
              {channel && !feed.loading && (
                <p>{target.ready && canCompose ? '发送工作指令，或切换到问答。' : '可在历史记录中查看已有任务。'}</p>
              )}
            </section>
          )}
          {rows.map((row, i) => {
            const d = row.detail,
              t = d.task,
              r = latestTaskRun(d.run_attempts)
            const initFailed = row.last && agyInitializationFailure(t, r)
            const recovered = row.last && t.reply_recovered && t.status === 'uncertain' && !!row.text
            const reviewing = row.last && !initFailed && terminalTask(t.status) && t.status !== 'canceled' && r?.status === 'succeeded'
            const stage = row.last && taskStage(d, r)
            const state =
              recovered ? '答复已找回'
              : initFailed ? 'AGY 初始化失败'
              : t.status === 'uncertain' && r?.status === 'succeeded'
                ? '执行已返回，效果待核对'
                : statusName(t.status)
            return (
              <React.Fragment key={row.key}>
                {(i === 0 || day(rows[i - 1].at) !== day(row.at)) && (
                  <div className="day">
                    <span />
                    {day(row.at)}
                    <span />
                  </div>
                )}
                <article className={'entry ' + row.side} id={row.key === t.id ? 'turn-' + t.id : undefined}>
                  <div className="byline">
                    <strong>{row.side === 'you' ? '你' : who}</strong>
                    {row.tag && <span>{row.tag}</span>}
                    <time dateTime={row.at}>{stamp(row.at)}</time>
                  </div>
                  <div className="bubble">
                    {row.last && (
                      <div className={'task-state ' + (recovered ? 'recovered' : initFailed ? 'failed' : t.status)}>
                        <i />
                        {state}
                      </div>
                    )}
                    {initFailed ? (
                      <>
                        <p className="outcome-note">当前会话的提示组件不兼容，未收到有效答复。请先核对 AGY 会话。</p>
                        {row.text && <details className="diagnostics"><summary>原始错误</summary><pre>{row.text}</pre></details>}
                      </>
                    ) : row.text && <MarkdownContent value={row.text} original={row.key === t.id ? t.content : undefined} />}
                    {row.last && (
                      <>
                        {d.summaryOnly && <p className="outcome-note">正在读取完整对话…</p>}
                        {recovered && (
                          <p className="outcome-note">
                            已从原会话核实答复，任务未重复执行。{t.intent === 'mutation' && '如涉及实际操作，效果仍需核对。'}
                          </p>
                        )}
                        {!initFailed && !row.text && !d.summaryOnly && t.status === 'uncertain' && (
                          <p className="outcome-note">尚未收到已确认的结果，可展开步骤查看执行记录。</p>
                        )}
                        {d.review && (
                          <p className="reviewed">
                            {d.review.decision === 'accepted' ? '你已接受结果' : '你已提出修改'}
                            {d.review.note && ' · ' + d.review.note}
                          </p>
                        )}
                        {t.status === 'waiting_input' && (
                          <p className="outcome-note">{!canCompose ? '专家正在等待补充信息。' : '专家需要你补充信息。点「补充信息」回复这项任务。'}</p>
                        )}
                        {t.status === 'cancel_requested' && (
                          <p className="outcome-note">停止请求已收到，正在等待执行进程确认。</p>
                        )}
                        {t.status === 'canceled' && (
                          <p className="outcome-note">任务已停止。此前产生的输出和修改会保留。</p>
                        )}
                        {stage && <p className="task-stage">{stage}</p>}
                        {childrenByParent.has(t.id) && (
                          <div className="delegated-tasks" aria-label="跨专家子任务">
                            {childrenByParent.get(t.id).map((child) => (
                              <button key={child.id} onClick={() => openTask(child)}>
                                <strong>{agentName(agents.find((a) => agentID(a) === child.target_agent_id) || { id: child.target_agent_id })}</strong>
                                <span>{statusName(child.status)}</span>
                                <span className="delegated-question"><TaskQuestion task={child} /></span><span aria-hidden="true">›</span>
                              </button>
                            ))}
                          </div>
                        )}
                        {canControlTasks && reviewing && !d.review && (
                          <details className="review-note">
                            <summary>添加验收备注</summary>
                            <textarea
                              aria-label="验收备注"
                              rows={2}
                              maxLength={4096}
                              disabled={!canControl}
                              value={reviewNotes[t.id] || ''}
                              onChange={(e) =>
                                setReviewNotes((notes) => ({ ...notes, [t.id]: e.target.value }))
                              }
                            />
                          </details>
                        )}
                        <Steps detail={d} load={feed.load} disabled={feed.loading || !online || d.summaryOnly} />
                      </>
                    )}
                  </div>
                  {row.last && (
                    <div className="actions">
                      {!initFailed && !d.summaryOnly && canCompose && terminalTask(t.status) && (
                        <button disabled={!canSend} onClick={() => begin(t, 'continue')}>
                          继续追问
                        </button>
                      )}
                      {!d.summaryOnly && canCompose && ['waiting_input', 'running'].includes(t.status) && (
                        <button disabled={!canSend} onClick={() => begin(t, 'reply')}>
                          补充信息
                        </button>
                      )}
                      {canControlTasks && reviewing && !d.review && (
                        <>
                          <button
                            disabled={!canControl}
                            onClick={() => review(d, 'accepted', reviewNotes[t.id])}
                          >
                            接受结果
                          </button>
                          <button
                            disabled={!canControl}
                            onClick={() => review(d, 'rejected', reviewNotes[t.id])}
                          >
                            需修改
                          </button>
                        </>
                      )}
                      {!d.summaryOnly && canControlTasks && !terminalTask(t.status) && t.status !== 'cancel_requested' && (
                        <button disabled={!canControl} onClick={() => cancel(t)}>
                          停止此任务
                        </button>
                      )}
                    </div>
                  )}
                </article>
              </React.Fragment>
            )
          })}
        </div>
      </div>
      <footer className="compose-area">
        {!following && <button className="back-to-bottom" type="button" onClick={() => {
          scrollTo.current = ''
          setFollow(true)
          const box = conversation.current
          if (box) box.scrollTop = box.scrollHeight
        }}>↓ 回到底部</button>}
        {(canControlTasks || caller) && <form
          className="compose"
          onSubmit={(e) => {
            e.preventDefault()
            if (!stop) send()
          }}
        >
          {context && (
            <div className="context">
              <span>
                {context.mode === 'reply' ? '补充信息' : '继续追问'} ·{' '}
                {question(currentTask?.content)}
              </span>
              <button
                disabled={writing}
                type="button"
                onClick={() => editDraft({ context: null })}
                aria-label="取消关联"
              >
                ×
              </button>
            </div>
          )}
          <div className="input-row">
            <button
              type="button"
              title="切换执行或问答"
              aria-label={'切换模式，当前' + (draft.intent === 'query' ? '问答' : '执行')}
              className={'mode ' + draft.intent}
              disabled={(caller && !canCompose) || writing || context?.mode === 'reply'}
              onClick={() => editDraft({ intent: draft.intent === 'mutation' ? 'query' : 'mutation' })}
            >
              {draft.intent === 'query' ? '问答' : '执行'}
              <span>⇄</span>
            </button>
            <textarea
              rows="1"
              id="command"
              ref={textBox}
              value={draft.text}
              aria-label="消息"
              placeholder={
                context
                  ? '输入' + (context.mode === 'reply' ? '补充信息' : '追问内容') + '…'
                  : '给' + who + '发消息…'
              }
              disabled={!canCompose || writing}
              onChange={(e) => editDraft({ text: e.target.value })}
              onKeyDown={(e) => {
                if (
                  e.key === 'Enter' &&
                  !e.shiftKey &&
                  !e.nativeEvent.isComposing &&
                  e.keyCode !== 229 &&
                  (e.ctrlKey || e.metaKey || !matchMedia('(pointer:coarse)').matches)
                ) {
                  e.preventDefault()
                  send()
                }
              }}
            />
            {stop ? (
              <button
                className="send stop"
                type="button"
                aria-label="停止"
                title="停止最新任务"
                disabled={!canControl || currentLive.status === 'cancel_requested'}
                onClick={() => cancel(currentLive)}
              >
                <Icon name="stop" />
              </button>
            ) : (
              <button className="send" type="submit" aria-label="发送" title="发送" disabled={!canSubmit}>
                <Icon name="arrow" />
              </button>
            )}
          </div>
        </form>}
      </footer>
      {drawer && (
        <Drawer
          title={{ history: '历史记录', todo: '待办', network: '网络设置' }[drawer]}
          onClose={() => setDrawer('')}
        >
          {drawer === 'history' && <History agents={agents} api={api} online={online} open={openTask} statusName={statusName} />}
          {drawer === 'todo' && (
            <div className="todo-list">
              {roles.includes('owner') && (
                <OwnerHandoffs key={session.principal.user_id} api={api} csrf={session.csrf_token}
                  connected={connected} refresh={refresh} openChannel={id => { selectChannel(id); setDrawer('') }} />
              )}
              <ApprovalFeedback feedback={approvalFeedback} clear={() => setApprovalFeedback(null)} />
              {!todoCount && <p>暂无待审批或待补充的任务。</p>}
              {approvals.map((a) => (
                <div key={a.approval_request_id}>
                  <button
                    onClick={() => {
                      const t = approvalTask(a)
                      if (t) openTask(t)
                      else {
                        setFocusID(a.task_id)
                        scrollTo.current = a.task_id
                        setDrawer('')
                      }
                    }}
                  >
                    查看相关对话
                  </button>
                  <Approve request={a} task={approvalTask(a)} feedback={approvalFeedback}
                    decide={decide} canWrite={canControl} showActions={canControlTasks} />
                </div>
              ))}
              {todo.map((t) => (
                <button key={taskID(t)} onClick={() => openTask(t)}>
                  <small>
                    {agentName(agents.find((a) => agentID(a) === t.target_agent_id))} · {statusName(t.status)}
                  </small>
                  <strong><TaskQuestion task={t} /></strong>
                </button>
              ))}
            </div>
          )}
          {drawer === 'network' && (
            <>
              <div className="network-panel">
                <NetworkSettings
                  networkState={network}
                  runtimeOptions={options}
                  canWrite={canControlTasks && connected}
                  showWriteControls={canControlTasks}
                  canManageSecrets={roles.includes('owner')}
                  offline={!online}
                  loading={networkBusy}
                  busy={writing}
                  onCommand={async (path, body) => {
                    const res = await writeControl(path, body)
                    if (!res) throw Error('当前无法提交')
                    return res
                  }}
                  onReload={reloadNetwork}
                  onOpenTask={(id) => {
                    setFocusID(id)
                    scrollTo.current = id
                    setDrawer('')
                  }}
                />
              </div>
              {installState === 'available' && <button onClick={installPWA}>安装指挥台</button>}
              {installState === 'manual' && <p>从浏览器菜单添加到主屏幕</p>}
            </>
          )}
        </Drawer>
      )}
    </main></InquiryCache.Provider>
  )
}
createRoot(document.getElementById('root')).render(<App />)
