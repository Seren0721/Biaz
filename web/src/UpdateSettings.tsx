import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from './api'
import { Icon } from './Icon'
import { ActionButton, IntegrationError, IntegrationPanel } from './IntegrationUI'
import { beijingTime } from './time'
import './update.css'

export type UpdateJob = {
  phase: 'idle' | 'checking' | 'verifying' | 'downloading' | 'extracting' | 'installing' | 'restarting' | 'failed' | string
  message?: string
  target_version?: string
  downloaded_bytes?: number
  total_bytes?: number
  error?: string
  started_at?: string
  updated_at?: string
}

export type UpdateStatus = {
  current_version: string
  is_dev?: boolean
  latest_version?: string
  update_available: boolean
  release_url?: string
  release_notes?: string
  published_at?: string
  asset_name?: string
  asset_size?: number
  install_mode: 'release' | 'source' | 'unknown' | string
  can_apply: boolean
  cannot_apply_reason?: string
  running_tasks: number
  checked_at?: string
  check_error?: string
  job: UpdateJob
}

const activePhases = new Set(['checking', 'verifying', 'downloading', 'extracting', 'installing'])

function formatBytes(bytes?: number) {
  if (!bytes || bytes <= 0) return ''
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(0)} KB`
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`
}

export default function UpdateSettings({ onStatusChange }: { onStatusChange?: (status: UpdateStatus) => void }) {
  const [status, setStatus] = useState<UpdateStatus>()
  const [checking, setChecking] = useState(false)
  const [applying, setApplying] = useState(false)
  const [confirmRunning, setConfirmRunning] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const sawOfflineRef = useRef(false)
  const onStatusRef = useRef(onStatusChange)
  onStatusRef.current = onStatusChange

  const applyUpdateState = useCallback((next: UpdateStatus) => {
    setStatus(next)
    onStatusRef.current?.(next)
  }, [])

  useEffect(() => {
    let alive = true
    void api<UpdateStatus>('/api/system/update').then(value => {
      if (alive && value && typeof value.current_version === 'string') {
        applyUpdateState(value)
      }
    }).catch(() => {})
    return () => { alive = false }
  }, [applyUpdateState])

  // Poll job progress while downloading/verifying/extracting/installing.
  const jobPhase = status?.job?.phase || 'idle'
  useEffect(() => {
    if (!activePhases.has(jobPhase)) return
    let alive = true
    const timer = window.setInterval(() => {
      void api<UpdateStatus>('/api/system/update').then(value => {
        if (!alive) return
        applyUpdateState(value)
        if (value.job.phase === 'failed') {
          setApplying(false)
          setError(value.job.error || value.job.message || '更新失败')
        }
      }).catch(() => {})
    }, 600)
    return () => { alive = false; window.clearInterval(timer) }
  }, [jobPhase, applyUpdateState])

  // Wait for the restarted process to come back online and reload cleanly.
  const restartingTarget = jobPhase === 'restarting' ? (status?.job?.target_version || status?.latest_version || '') : ''
  useEffect(() => {
    if (jobPhase !== 'restarting') return
    let alive = true
    sawOfflineRef.current = false
    setNotice(`已安装 ${restartingTarget || '新版本'}，正在重启并自动刷新…`)
    const poll = window.setInterval(() => {
      fetch('/healthz', { cache: 'no-store' })
        .then(res => res.ok ? res.json() : Promise.reject(new Error('offline')))
        .then((body: { status?: string; version?: string }) => {
          if (!alive) return
          if (body.status === 'ok' && ((restartingTarget && body.version === restartingTarget) || sawOfflineRef.current)) {
            window.clearInterval(poll)
            setNotice(`已成功更新至 ${body.version || restartingTarget}，正在刷新页面…`)
            window.setTimeout(() => { window.location.reload() }, 400)
          }
        })
        .catch(() => { sawOfflineRef.current = true })
    }, 1000)
    return () => { alive = false; window.clearInterval(poll) }
  }, [jobPhase, restartingTarget])

  async function checkNow() {
    setChecking(true); setError(''); setNotice('')
    try {
      const next = await api<UpdateStatus>('/api/system/update/check', {})
      applyUpdateState(next)
      if (!next.update_available && next.latest_version) {
        setNotice(next.is_dev
          ? `当前为开发构建（${next.current_version}），最新发布版本为 ${next.latest_version}。`
          : `当前已是最新版本（${next.current_version}）。`)
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : '检查更新失败')
    } finally {
      setChecking(false)
    }
  }

  async function startApply(allowRunning: boolean) {
    if (!status) return
    if (status.running_tasks > 0 && !allowRunning) {
      setConfirmRunning(true)
      return
    }
    setConfirmRunning(false)
    setApplying(true); setError(''); setNotice('')
    try {
      const next = await api<UpdateStatus>('/api/system/update/apply', { allow_with_running_tasks: allowRunning })
      applyUpdateState(next)
    } catch (e) {
      setApplying(false)
      setError(e instanceof Error ? e.message : '启动更新失败')
    }
  }

  const busy = checking || applying || activePhases.has(jobPhase) || jobPhase === 'restarting'
  const downloadTotal = status?.job?.total_bytes || status?.asset_size || 0
  const downloadDone = status?.job?.downloaded_bytes || 0
  const percent = downloadTotal > 0 ? Math.min(100, Math.round((downloadDone / downloadTotal) * 100)) : 0
  const modeLabel = status?.install_mode === 'source' ? '源码仓库' : status?.install_mode === 'release' ? '发布包' : '未知'

  return (
    <IntegrationPanel
      title="版本与在线更新"
      subtitle="自动校验 SHA-256，仅替换程序与前端文件，完整保留 work/ 数据目录"
      action={
        <ActionButton icon="refresh" disabled={busy} onClick={() => void checkNow()}>
          {checking ? '检查中…' : '检查更新'}
        </ActionButton>
      }
    >
      <div className="update-panel">
        <div className="update-current-row">
          <div className="update-meta">
            <span>当前版本 <code>{status?.current_version || '读取中…'}</code></span>
            <span className="type-tag">{modeLabel}</span>
            {status?.checked_at && <span className="tiny muted">上次检查 {beijingTime(status.checked_at, 'short')}</span>}
          </div>
          {status && !status.update_available && status.latest_version && !status.is_dev && (
            <span className="live-tag">已是最新</span>
          )}
        </div>

        {status?.update_available && (
          <div className="update-available-card" role="region" aria-label="发现新版本">
            <div className="update-available-head">
              <div>
                <strong>发现新版本 <code>{status.latest_version}</code></strong>
                <p>
                  {status.asset_name ? `${status.asset_name}${status.asset_size ? ` · ${formatBytes(status.asset_size)}` : ''}` : '更新内容已发布'}
                  {status.published_at ? ` · ${beijingTime(status.published_at, 'short')}` : ''}
                </p>
              </div>
              <div className="update-actions">
                {status.release_url && (
                  <a className="button" href={status.release_url} target="_blank" rel="noreferrer">查看公告</a>
                )}
                {status.can_apply && (
                  <ActionButton className="primary" icon="refresh" disabled={busy} onClick={() => void startApply(false)}>
                    {jobPhase === 'restarting' ? '正在重启…' : activePhases.has(jobPhase) || applying ? '更新中…' : '一键更新并重启'}
                  </ActionButton>
                )}
              </div>
            </div>

            {status.cannot_apply_reason && (
              <p className="field-hint">{status.cannot_apply_reason}</p>
            )}

            {status.release_notes && (
              <details className="ui-log-disclosure">
                <summary>查看更新说明<Icon name="chevron" size={13} /></summary>
                <pre className="update-notes-pre">{status.release_notes}</pre>
              </details>
            )}

            {confirmRunning && (
              <div className="update-confirm-running" role="alert">
                <span>当前有 <strong>{status.running_tasks}</strong> 个任务正在运行或排队，重启会中断当前执行回合（已产出证据会保留）。</span>
                <div className="update-actions">
                  <ActionButton onClick={() => setConfirmRunning(false)}>取消</ActionButton>
                  <ActionButton className="primary" onClick={() => void startApply(true)}>仍要更新并重启</ActionButton>
                </div>
              </div>
            )}
          </div>
        )}

        {(activePhases.has(jobPhase) || jobPhase === 'restarting') && (
          <div className="update-progress" role="status" aria-live="polite">
            <div className="update-progress-head">
              <strong>{status?.job?.message || '正在处理更新…'}</strong>
              {jobPhase === 'downloading' && downloadTotal > 0 && (
                <span>{formatBytes(downloadDone)} / {formatBytes(downloadTotal)}（{percent}%）</span>
              )}
            </div>
            <progress
              aria-label="更新进度"
              max={100}
              value={jobPhase === 'downloading' && downloadTotal > 0 ? percent : undefined}
            />
          </div>
        )}

        {error && <IntegrationError>{error}</IntegrationError>}
        {!error && status?.check_error && !checking && (
          <p className="field-hint">上次检查未完成：{status.check_error}</p>
        )}
        {notice && <p className="update-notice" role="status">{notice}</p>}
      </div>
    </IntegrationPanel>
  )
}
