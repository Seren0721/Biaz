import { useEffect, useMemo, useRef, useState } from 'react'
import { api } from './api'
import { phaseNames, preview, timeValue, type RuntimeEvent } from './executionHistory'
import { beijingTime } from './time'
import type { Task, UnpackLog, UnpackState } from './types'
import './unpack.css'

export type UnpackMutate = <T>(key: string, path: string, body: unknown, message: string) => Promise<T | undefined>

type LocalEmulator = { name: string; running?: boolean; serial?: string; state?: string; launching?: boolean; error?: string }
type LocalEmulators = { available: boolean; error?: string; emulators: LocalEmulator[] }

type LogRow = {
  key: string
  time: string
  order: number
  source: 'host' | 'agent'
  level: 'info' | 'active' | 'success' | 'warn' | 'error'
  title: string
  detail?: string
}

const activeStates = ['queued', 'provisioning', 'running', 'verifying']
const statusNames: Record<string, string> = { queued: '等待开始', provisioning: '准备模拟器', running: '脱壳执行中', verifying: '校验产物', completed: '脱壳完成', failed: '脱壳失败', cancelled: '已取消' }
const methodNames: Record<string, string> = { zero_injection: '零注入内存 Dump', frida_dexdump: 'frida-dexdump 回退', not_required: '无需脱壳（业务不在 dex）', unknown: '未知' }
const toolLabels: Record<string, string> = {
  shell: '执行命令',
  workspace_read: '读取文件',
  workspace_write: '写入文件',
  workspace_edit: '修改文件',
  workspace_list: '列出目录',
  workspace_search: '搜索代码',
  skill_read: '读取技能',
  decompile: '反编译样本',
}

const asRecord = (value: unknown): Record<string, unknown> =>
  value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {}

const asText = (value: unknown) => typeof value === 'string' ? value : ''

function friendlyToolName(name: string) {
  return toolLabels[name] || (name ? `调用 ${name}` : '执行工具')
}

function summarizeToolArgs(args: unknown): string {
  const obj = asRecord(args)
  for (const key of ['command', 'cmd', 'path', 'pattern', 'query', 'target', 'id']) {
    const val = asText(obj[key]).trim()
    if (val) return preview(val, 160)
  }
  const keys = Object.keys(obj)
  if (!keys.length) return ''
  try {
    return preview(JSON.stringify(obj), 120)
  } catch {
    return ''
  }
}

function formatDurationSeconds(seconds: number) {
  if (seconds < 60) return `${seconds} 秒`
  const mins = Math.floor(seconds / 60)
  const secs = seconds % 60
  if (mins < 60) return `${mins} 分 ${secs} 秒`
  return `${Math.floor(mins / 60)} 小时 ${mins % 60} 分`
}

function normalizeLevel(level?: string): LogRow['level'] {
  if (level === 'active' || level === 'success' || level === 'warn' || level === 'error') return level
  return 'info'
}

function formatSessionEvents(events: RuntimeEvent[]): LogRow[] {
  const finishedTools = new Set(events.filter(e => e.kind === 'tool.completed').map(e => asText(asRecord(asRecord(e.data).call).id)))
  const finishedModels = new Set(events.filter(e => e.kind === 'model.finished').map(e => asText(asRecord(e.data).request_id)))
  const rows: LogRow[] = []

  for (const event of events) {
    const d = asRecord(event.data)
    switch (event.kind) {
      case 'model.started': {
        if (finishedModels.has(asText(d.request_id))) continue
        const model = asText(d.model)
        rows.push({
          key: `ev-${event.id}`,
          time: event.at,
          order: event.id,
          source: 'agent',
          level: 'active',
          title: '模型思考中',
          detail: model ? `等待 ${model} 返回下一步动作…` : '等待模型返回下一步动作…',
        })
        break
      }
      case 'model.finished': {
        const status = asText(d.status)
        const duration = typeof d.duration_ms === 'number' ? `${(d.duration_ms / 1000).toFixed(1)} 秒` : ''
        const usage = asRecord(d.usage)
        const total = typeof usage.total_tokens === 'number' ? `${usage.total_tokens.toLocaleString()} tokens` : ''
        const cached = typeof usage.cached_input_tokens === 'number' && usage.cached_input_tokens > 0 ? `缓存命中 ${usage.cached_input_tokens.toLocaleString()}` : ''
        const errText = asText(d.error)
        const ok = status === 'completed'
        rows.push({
          key: `ev-${event.id}`,
          time: event.at,
          order: event.id,
          source: 'agent',
          level: ok ? 'info' : 'warn',
          title: ok ? '模型响应完成' : status === 'interrupted' ? '模型请求已中断' : '模型请求异常',
          detail: errText || [duration, total, cached].filter(Boolean).join(' · ') || undefined,
        })
        break
      }
      case 'model.response': {
        const body = (asText(d.Text) || asText(d.text)).trim()
        if (!body) continue
        const trimmed = body.replace(/^```(?:json)?\s*/i, '').trim()
        if (trimmed.startsWith('{')) continue
        rows.push({
          key: `ev-${event.id}`,
          time: event.at,
          order: event.id,
          source: 'agent',
          level: 'info',
          title: '脱壳 Agent 说明',
          detail: preview(body, 180),
        })
        break
      }
      case 'tool.started': {
        const callId = asText(d.id)
        if (callId && finishedTools.has(callId)) continue
        const name = asText(d.name)
        rows.push({
          key: `ev-${event.id}`,
          time: event.at,
          order: event.id,
          source: 'agent',
          level: 'active',
          title: `正在${friendlyToolName(name)}`,
          detail: summarizeToolArgs(d.arguments) || undefined,
        })
        break
      }
      case 'tool.completed': {
        const call = asRecord(d.call)
        const result = asRecord(d.result)
        const name = asText(call.name)
        const failed = Boolean(result.Error ?? result.error)
        const argSummary = summarizeToolArgs(call.arguments)
        const output = preview(asText(result.Text) || asText(result.text), 140)
        const detail = [argSummary, output && argSummary ? `输出：${output}` : output].filter(Boolean).join(' · ')
        rows.push({
          key: `ev-${event.id}`,
          time: event.at,
          order: event.id,
          source: 'agent',
          level: failed ? 'warn' : 'success',
          title: `${friendlyToolName(name)}${failed ? '失败' : '完成'}`,
          detail: detail || undefined,
        })
        break
      }
      case 'context.compacted':
        rows.push({
          key: `ev-${event.id}`,
          time: event.at,
          order: event.id,
          source: 'agent',
          level: 'info',
          title: '压缩较早上下文',
          detail: '保留关键进度并控制后续 Token 消耗',
        })
        break
      case 'turn.stopped': {
        const phase = asText(d.phase)
        const errText = asText(d.error)
        rows.push({
          key: `ev-${event.id}`,
          time: event.at,
          order: event.id,
          source: 'agent',
          level: errText || phase === 'failed' ? 'warn' : 'info',
          title: `脱壳 Agent ${phaseNames[phase] || '已结束'}`,
          detail: errText || undefined,
        })
        break
      }
    }
  }

  const deltas = events.filter(e => e.kind === 'message.delta')
  const latestDelta = deltas.at(-1)
  if (latestDelta && !finishedModels.has(asText(asRecord(latestDelta.data).request_id))) {
    const messageId = asText(asRecord(latestDelta.data).message_id)
    const partial = deltas
      .filter(e => asText(asRecord(e.data).message_id) === messageId)
      .map(e => asText(asRecord(e.data).text))
      .join('')
      .trim()
    if (partial) {
      rows.push({
        key: `ev-delta-${latestDelta.id}`,
        time: latestDelta.at,
        order: latestDelta.id + 0.5,
        source: 'agent',
        level: 'active',
        title: '正在输出分析',
        detail: preview(partial.slice(-220), 180),
      })
    }
  }

  return rows
}

function buildUnpackLogRows(unpack: UnpackState | undefined, sessionEvents: RuntimeEvent[]): LogRow[] {
  const persisted: UnpackLog[] = Array.isArray(unpack?.logs) ? unpack.logs : []
  const sessionRows = formatSessionEvents(sessionEvents)
  const useLiveAgent = sessionRows.length > 0
  const baseRows: LogRow[] = persisted
    .filter(item => !useLiveAgent || item.source !== 'agent')
    .map((item, idx) => ({
      key: `log-${item.id || idx}-${item.time}`,
      time: item.time,
      order: idx,
      source: item.source === 'agent' ? 'agent' : 'host',
      level: normalizeLevel(item.level),
      title: item.title,
      detail: item.detail,
    }))
  const combined = [...baseRows, ...sessionRows]
  combined.sort((a, b) => {
    const diff = timeValue(a.time) - timeValue(b.time)
    if (diff !== 0) return diff
    if (a.source !== b.source) return a.source === 'host' ? -1 : 1
    return a.order - b.order
  })
  return combined.slice(-150)
}

function UnpackLogDrawer({
  open,
  active,
  rows,
  loadingHistory,
  streamError,
}: {
  open: boolean
  active: boolean
  rows: LogRow[]
  loadingHistory: boolean
  streamError: string
}) {
  const listRef = useRef<HTMLOListElement>(null)
  const stickBottomRef = useRef(true)

  useEffect(() => {
    if (!open || !listRef.current || !stickBottomRef.current) return
    listRef.current.scrollTop = listRef.current.scrollHeight
  }, [open, rows.length, rows.at(-1)?.detail, rows.at(-1)?.title])

  if (!open) return null

  const onScroll = () => {
    const el = listRef.current
    if (!el) return
    stickBottomRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 36
  }

  return (
    <div className="unpack-log-box">
      <div className="unpack-log-header">
        <span className="unpack-log-caption">
          {active && <span className="unpack-live-dot" aria-hidden="true" />}
          {active ? '实时脱壳日志（宿主步骤 + 脱壳 Agent 执行流）' : '脱壳执行日志'}
        </span>
        <span className="unpack-log-count">{rows.length} 条记录</span>
      </div>
      {streamError && <p className="unpack-log-notice">{streamError}</p>}
      {loadingHistory && !rows.length ? (
        <p className="unpack-log-empty">正在加载脱壳会话日志…</p>
      ) : rows.length ? (
        <ol ref={listRef} className="unpack-log-list" role="log" aria-live={active ? 'polite' : 'off'} aria-label="脱壳日志" onScroll={onScroll}>
          {rows.map(row => (
            <li key={row.key} className={`unpack-log-item tone-${row.level}`}>
              <time className="unpack-log-time" dateTime={row.time}>{row.time ? beijingTime(row.time, 'time') : '--:--:--'}</time>
              <span className={`unpack-log-source source-${row.source}`}>{row.source === 'agent' ? 'Agent' : '宿主'}</span>
              <div className="unpack-log-body">
                <strong>{row.title}</strong>
                {row.detail && <span className="unpack-log-detail">{row.detail}</span>}
              </div>
            </li>
          ))}
        </ol>
      ) : (
        <p className="unpack-log-empty">{active ? '等待后台输出脱壳日志…' : '暂无可展示的脱壳过程日志。'}</p>
      )}
    </div>
  )
}

export default function UnpackPanel({ task, busy, mutate, onReviewOriginal }: { task: Task; busy: string; mutate: UnpackMutate; onReviewOriginal: () => void }) {
  const unpack = task.unpack
  const active = !!unpack && activeStates.includes(unpack.status)
  const [emulators, setEmulators] = useState<LocalEmulators>()
  const [emulatorError, setEmulatorError] = useState('')
  const [logsOpen, setLogsOpen] = useState(active)
  const [sessionEvents, setSessionEvents] = useState<RuntimeEvent[]>([])
  const [loadingHistory, setLoadingHistory] = useState(false)
  const [streamError, setStreamError] = useState('')
  const [nowTick, setNowTick] = useState(() => Date.now())
  const loadedHistorySession = useRef('')

  useEffect(() => {
    setLogsOpen(active)
  }, [unpack?.id, active])

  useEffect(() => {
    setSessionEvents([])
    setStreamError('')
    setLoadingHistory(false)
    loadedHistorySession.current = ''
  }, [unpack?.id, unpack?.session_id])

  useEffect(() => {
    if (!active || !unpack?.started_at) return
    setNowTick(Date.now())
    const timer = window.setInterval(() => setNowTick(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [active, unpack?.started_at])

  useEffect(() => {
    if (active || unpack?.status === 'completed') return
    let live = true
    setEmulators(undefined)
    api<LocalEmulators>(`/api/devices/local-emulators?task_id=${encodeURIComponent(task.id)}`)
      .then(value => { if (live) setEmulators(value) })
      .catch((error: unknown) => { if (live) setEmulatorError(error instanceof Error ? error.message : '本机模拟器检查失败') })
    return () => { live = false }
  }, [task.id, active, unpack?.status])

  // Subscribe to real-time SSE events from the unpack agent session while running.
  useEffect(() => {
    const sid = unpack?.session_id
    if (!active || !sid || typeof EventSource === 'undefined') return
    let alive = true
    let source: EventSource | null = null
    let retryTimer: number | undefined

    const connect = () => {
      if (!alive) return
      source = new EventSource(`/api/agent/sessions/${encodeURIComponent(sid)}/events?stream=1`)
      source.addEventListener('runtime', event => {
        if (!alive) return
        try {
          const value = JSON.parse((event as MessageEvent).data) as RuntimeEvent
          if (typeof value.id !== 'number' || typeof value.kind !== 'string') return
          setStreamError('')
          setSessionEvents(old => old.some(item => item.id === value.id) ? old : [...old, value].slice(-200))
        } catch {
          // Ignore malformed event chunks without breaking the stream.
        }
      })
      source.onerror = () => {
        if (!alive) return
        source?.close()
        source = null
        retryTimer = window.setTimeout(connect, 1500)
      }
    }

    connect()
    return () => {
      alive = false
      if (retryTimer !== undefined) window.clearTimeout(retryTimer)
      source?.close()
    }
  }, [active, unpack?.session_id])

  // Load historical agent session events on demand when the user expands logs after completion/failure.
  useEffect(() => {
    const sid = unpack?.session_id
    if (active || !logsOpen || !sid || loadedHistorySession.current === sid) return
    let alive = true
    loadedHistorySession.current = sid
    setLoadingHistory(true)
    setStreamError('')
    api<RuntimeEvent[]>(`/api/agent/sessions/${encodeURIComponent(sid)}/events`)
      .then(rows => {
        if (!alive) return
        if (Array.isArray(rows)) setSessionEvents(rows.slice(-200))
      })
      .catch(() => {
        if (alive) setStreamError('完整会话事件暂不可读取，已展示宿主记录的关键日志。')
      })
      .finally(() => {
        if (alive) setLoadingHistory(false)
      })
    return () => { alive = false }
  }, [active, logsOpen, unpack?.session_id])

  const logRows = useMemo(() => buildUnpackLogRows(unpack, sessionEvents), [unpack, sessionEvents])
  const hasLogs = active || logRows.length > 0 || !!unpack?.session_id
  const elapsedLabel = useMemo(() => {
    if (!active || !unpack?.started_at) return ''
    const start = timeValue(unpack.started_at)
    if (!start) return ''
    const secs = Math.max(0, Math.floor((nowTick - start) / 1000))
    return formatDurationSeconds(secs)
  }, [active, unpack?.started_at, nowTick])

  const toggleButton = (expandLabel: string, collapseLabel: string) => (
    <button
      type="button"
      className="button unpack-log-toggle"
      aria-expanded={logsOpen}
      onClick={() => setLogsOpen(open => !open)}
    >
      {logsOpen ? collapseLabel : expandLabel}
      {logRows.length > 0 && <span className="unpack-log-badge">{logRows.length}</span>}
    </button>
  )

  if (active) {
    return <section className="task-paused-note unpack-panel">
      <div className="unpack-heading">
        <strong>
          <span className="unpack-live-dot" aria-hidden="true" />
          正在脱壳 · {statusNames[unpack.status] || unpack.status}，任务保持暂停
        </strong>
        {elapsedLabel && <span className="unpack-elapsed">已耗时 {elapsedLabel}</span>}
      </div>
      <p>{unpack.stage || '后台正在准备脱壳环境'}。脱壳完成后自动恢复主任务；中途取消会保留原包与已产出文件，可重试。</p>
      <p className="field-hint">
        {unpack.emulator_serial ? `模拟器 ${unpack.emulator_serial}` : unpack.emulator ? `AVD ${unpack.emulator}` : '模拟器准备中'}
        {unpack.sdk_job_id && ` · SDK 作业 ${unpack.sdk_job_id}`}
        {!!unpack.dex_files?.length && ` · 已产出 ${unpack.dex_files.length} 个 DEX${unpack.class_count ? `（${unpack.class_count.toLocaleString()} 个类）` : ''}`}
      </p>
      <div className="unpack-actions">
        {toggleButton('展开脱壳日志', '收起脱壳日志')}
        <button className="button" disabled={!!busy} onClick={() => void mutate(`unpack-cancel-${task.id}`, `/api/tasks/${task.id}/unpack/cancel`, {}, '已请求取消脱壳作业')}>取消脱壳</button>
      </div>
      <UnpackLogDrawer open={logsOpen} active rows={logRows} loadingHistory={loadingHistory} streamError={streamError} />
    </section>
  }

  if (unpack?.status === 'completed') {
    return <section className="task-paused-note unpack-panel">
      <div className="unpack-heading">
        <strong>脱壳完成 · {methodNames[unpack.method || 'unknown']}</strong>
        {hasLogs && toggleButton('展开脱壳日志', '收起脱壳日志')}
      </div>
      {unpack.artifact_sample_id
        ? <p>客户端静态逆向将使用脱壳样本 <code>sample:{unpack.artifact_sample_id}</code>（{unpack.dex_files?.length || 0} 个 DEX，{unpack.class_count || 0} 个类）。覆盖率以事实文件为准，VMP/抽取壳未恢复的方法体不视为已恢复。</p>
        : <p>该样本业务载体不在 dex，无需脱壳；已保留原包继续分析。</p>}
      <p className="field-hint">脱壳包未签名，仅用于静态分析，不会安装到设备；动态安装与流量验证仍使用原包。{unpack.error && ` ${unpack.error}`}</p>
      <UnpackLogDrawer open={logsOpen} active={false} rows={logRows} loadingHistory={loadingHistory} streamError={streamError} />
    </section>
  }

  const previous = unpack && (unpack.status === 'failed' || unpack.status === 'cancelled') ? unpack : undefined
  const checking = emulators === undefined && !emulatorError
  const noEmulator = !!emulators && (!emulators.available || emulators.emulators.length === 0)
  const hint = emulatorError || emulators?.error || (noEmulator
    ? '本机未发现可用 AVD，请改用新建模拟器。'
    : emulators?.available
      ? `本机已发现 ${emulators.emulators.length} 个 AVD，将自动启动并注册。`
      : '新建模拟器将下载系统镜像并创建 AVD，耗时较长；脱壳完成后自动恢复任务。')
  return <section className="task-paused-note unpack-panel">
    <strong>发现疑似加固标记，任务尚未入队</strong>
    <p>{task.packing_review}。文件名是线索，不代表已确认壳类型。可以脱壳后继续静态逆向，或保持暂停、按原包审查。</p>
    {previous && <p className="field-hint">上次脱壳{previous.status === 'cancelled' ? '已取消' : '失败'}：{previous.error || '未提供原因'}。可重试，或改为按原包继续。</p>}
    <div className="unpack-actions" role="group" aria-label="脱壳选择">
      <button className="button" disabled={!!busy} onClick={onReviewOriginal}>不脱壳，继续审查原包</button>
      <button className="button primary" aria-label="用本机模拟器脱壳" disabled={!!busy || checking || noEmulator} onClick={() => void mutate(`unpack-${task.id}`, `/api/tasks/${task.id}/unpack`, { strategy: 'existing' }, '已请求使用本机模拟器脱壳')}>{checking ? '正在检查本机模拟器…' : '用本机模拟器脱壳'}</button>
      <button className="button" disabled={!!busy} onClick={() => void mutate(`unpack-${task.id}`, `/api/tasks/${task.id}/unpack`, { strategy: 'new' }, '已请求新建模拟器脱壳，后台将下载镜像并创建 AVD')}>新建模拟器并脱壳</button>
      {previous && hasLogs && toggleButton('展开上次脱壳日志', '收起上次脱壳日志')}
    </div>
    <p className="field-hint">{hint}</p>
    {previous && <UnpackLogDrawer open={logsOpen} active={false} rows={logRows} loadingHistory={loadingHistory} streamError={streamError} />}
  </section>
}
