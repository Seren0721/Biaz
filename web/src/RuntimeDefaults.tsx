import { useState, type FormEvent } from 'react'
import { api } from './api'
import './tool-directory.css'
import { Icon } from './Icon'
import { ActionButton as Button, IntegrationPanel } from './IntegrationUI'
import type { DefaultsStatus } from './RuntimeSettings'
import type { DefaultsProgress } from './defaultsProgress'
import { beijingTime } from './time'

const groups = [['agents', 'Agent 角色', 'route'], ['skills', 'Skill 技能', 'book'], ['mcp', 'MCP 工具', 'link']] as const
function stateLabel(item: DefaultsStatus['items'][number]) { return !item.installed ? '未安装' : !item.enabled ? '已停用' : item.customized ? '已自定义' : '已安装' }

type AddPathResponse = { target: string; added?: string[]; already_present?: string[]; message?: string }
type ToolPathsResponse = { settings: { directories: string[] }; status?: DefaultsStatus }

export default function RuntimeDefaults({
  status,
  busy,
  onDetect,
  onEdit,
  onStatusChange,
  progress = [],
}: {
  status?: DefaultsStatus
  busy: boolean
  onDetect: () => void
  onEdit: (kind: 'agents' | 'skills' | 'mcp', id: string) => void
  onStatusChange?: (status: DefaultsStatus) => void
  progress?: DefaultsProgress[]
}) {
  const [expanded, setExpanded] = useState<Record<string, boolean>>({ agents: false, skills: false, mcp: false })
  const [directoryBusy, setDirectoryBusy] = useState(false)
  const [pathWriteBusy, setPathWriteBusy] = useState(false)
  const [directoryError, setDirectoryError] = useState('')
  const [directoryNotice, setDirectoryNotice] = useState('')
  const [newPath, setNewPath] = useState('')
  const [pathsBusy, setPathsBusy] = useState(false)
  const [pathsError, setPathsError] = useState('')
  const [pathsNotice, setPathsNotice] = useState('')

  const customPaths = status?.custom_tool_paths || []
  const showCustomPaths = status?.tools_directory !== undefined || status?.custom_tool_paths !== undefined

  async function openTools() {
    setDirectoryBusy(true); setDirectoryError(''); setDirectoryNotice('')
    try {
      await api('/api/runtime/tools-directory/open', {})
      setDirectoryNotice('已打开工具目录')
    } catch (e) {
      setDirectoryError((e as Error).message)
    } finally {
      setDirectoryBusy(false)
    }
  }

  async function copyTools() {
    if (!status?.tools_directory) return
    setDirectoryError('')
    try {
      await navigator.clipboard.writeText(status.tools_directory)
      setDirectoryNotice('路径已复制')
    } catch {
      setDirectoryError('未能复制，请选择目录路径后复制。')
    }
  }

  async function addToSystemPath() {
    setPathWriteBusy(true); setDirectoryError(''); setDirectoryNotice('')
    try {
      const res = await api<AddPathResponse>('/api/runtime/tools-directory/add-to-path', {})
      setDirectoryNotice(res.message || `已写入 ${res.target}`)
    } catch (e) {
      setDirectoryError((e as Error).message)
    } finally {
      setPathWriteBusy(false)
    }
  }

  async function saveCustomPaths(nextDirs: string[], successMessage: string) {
    setPathsBusy(true); setPathsError(''); setPathsNotice('')
    try {
      const res = await api<ToolPathsResponse>('/api/runtime/tool-paths', { directories: nextDirs }, 'PUT')
      if (res.status) onStatusChange?.(res.status)
      setPathsNotice(successMessage)
      return true
    } catch (e) {
      setPathsError((e as Error).message)
      return false
    } finally {
      setPathsBusy(false)
    }
  }

  async function addCustomPath(event: FormEvent) {
    event.preventDefault()
    const trimmed = newPath.trim()
    if (!trimmed) return
    const ok = await saveCustomPaths([...customPaths, trimmed], '已保存目录并自动重新检测工具链。')
    if (ok) setNewPath('')
  }

  async function removeCustomPath(dir: string) {
    await saveCustomPaths(customPaths.filter(item => item !== dir), '已移除目录并刷新工具链状态。')
  }

  const items = status?.items || [], installed = items.filter(i => i.installed).length
  const current = progress.at(-1), checked = [...progress].reverse().find(item => item.missing !== undefined)
  const missing = checked?.missing || items.filter(item => !item.installed)
  const missingTools = current?.missing_tools || checked?.missing_tools || status?.toolchain?.tools?.filter(tool => !tool.available) || []
  const toolStates: Record<string, string> = {}
  for (const row of progress) if (row.tool_id && row.tool_state) toolStates[row.tool_id] = row.tool_state

  return <IntegrationPanel title="内置默认项" subtitle={status?.items ? `版本 v${status.version} · ${installed}/${items.length} 已安装` : '启动时自动安装，不覆盖已有修改'} action={<Button icon="refresh" disabled={busy} onClick={onDetect}>{busy ? '检测安装中…' : '一键检测并安装'}</Button>}>
    {status?.tools_directory && <section className="runtime-tools-directory" aria-label="工具安装目录">
      <div className="runtime-tools-directory-info">
        <span><Icon name="folder" size={16} /><strong>工具安装目录</strong></span>
        <code>{status.tools_directory}</code>
        <p>由当前 Baiz 数据目录决定；一键安装的工具会自动加入 Baiz 运行 PATH。如需在外部终端直接使用，可点击右侧「加入系统 PATH」。</p>
        {!status.tools_directory_available && <p>{status.tools_directory_error || '首次安装工具后自动创建。'}</p>}
      </div>
      <div className="runtime-tools-directory-actions">
        <Button icon="copy" onClick={() => void copyTools()}>复制路径</Button>
        <Button icon="folder" disabled={directoryBusy || !status.tools_directory_available} onClick={() => void openTools()}>{directoryBusy ? '打开中…' : '打开目录'}</Button>
        <Button icon="plus" disabled={pathWriteBusy || busy} onClick={() => void addToSystemPath()}>{pathWriteBusy ? '写入中…' : '加入系统 PATH'}</Button>
      </div>
      {directoryError && <p className="field-error" role="alert">{directoryError}</p>}
      {directoryNotice && <p className="runtime-tools-directory-notice" role="status">{directoryNotice}</p>}
    </section>}
    {showCustomPaths && <section className="runtime-custom-paths" aria-label="自定义工具搜索目录">
      <div className="runtime-custom-paths-head">
        <span><Icon name="search" size={15} /><strong>本机已有工具目录（自动扫描并加入运行 PATH）</strong></span>
        <p>填写已有工具的根目录（如 <code>/opt/tools</code> 或 <code>D:\Tools</code>），Baiz 会自动向下扫描子目录中的 jadx、apktool、Android SDK、JDK 等并自动加入运行 PATH，无需手动改系统环境变量。</p>
      </div>
      <form className="runtime-custom-paths-form" onSubmit={e => void addCustomPath(e)}>
        <input
          type="text"
          aria-label="新增工具搜索目录"
          placeholder="输入本地工具目录绝对路径，例如 /opt/tools 或 D:\Tools"
          value={newPath}
          disabled={pathsBusy || busy}
          onChange={e => setNewPath(e.target.value)}
        />
        <Button type="submit" icon="plus" disabled={pathsBusy || busy || !newPath.trim()}>{pathsBusy ? '检测中…' : '添加并重新检测'}</Button>
      </form>
      {customPaths.length > 0 && <ul className="runtime-custom-paths-list" aria-label="已添加的工具目录">
        {customPaths.map(dir => <li key={dir} className="runtime-custom-path-chip">
          <code>{dir}</code>
          <button type="button" className="runtime-custom-path-remove" aria-label={`移除目录 ${dir}`} disabled={pathsBusy || busy} onClick={() => void removeCustomPath(dir)}>移除</button>
        </li>)}
      </ul>}
      {pathsError && <p className="field-error" role="alert">{pathsError}</p>}
      {pathsNotice && <p className="runtime-tools-directory-notice" role="status">{pathsNotice}</p>}
    </section>}
    {current && <section className="defaults-progress" aria-label="默认项检测安装过程"><p role="status" aria-live="polite"><strong>{current.message}</strong></p>{current.total > 0 && <><progress aria-label="默认项处理进度" max={current.total} value={current.completed} /><span>{current.completed} / {current.total}{current.phase === 'installing' ? ' 项已核对，等待事务提交' : ''}</span></>}<details className="ui-log-disclosure" open={busy || current.phase === 'failed'}><summary>检测过程<Icon name="chevron" size={13} /></summary><ol>{progress.slice(-8).map((item, index) => <li key={`${item.key || item.phase}-${index}`}><span>{item.at ? beijingTime(item.at, 'time') : ''}</span> {item.message}</li>)}</ol></details></section>}
    {(missing.length > 0 || missingTools.length > 0) && <section className="defaults-missing" aria-label="缺失项清单"><h3>缺失项清单</h3>{missing.length > 0 && <><p>本次发现 {missing.length} 个内置缺项：</p><ul>{missing.map(item => <li key={`${item.kind}/${item.id}`}><strong>{item.name}</strong> <code>{item.id}</code> · {items.some(saved => saved.id === item.id && saved.kind === item.kind && saved.installed) ? '已补齐' : '待补齐'}</li>)}</ul></>}{missingTools.length > 0 && <><p>宿主工具缺项（按任务需要配置）：</p><ul>{missingTools.map(tool => { const state = toolStates[tool.id]; const label = state === 'installed' ? '已安装' : state === 'installing' ? '安装中…' : state === 'failed' ? '安装失败' : state === 'skipped' ? '已跳过' : ''; return <li key={tool.id}><strong>{tool.name}</strong> · {label ? <span className={state === 'installed' ? 'live-tag' : 'type-tag'}>{label}</span> : tool.id === 'emulator' ? <>Android SDK 平台工具与模拟器尚未安装，将由一键安装自动补齐</> : <>未检测到可执行程序，可点击「一键检测并安装」自动补齐，或在上方添加本机已有工具目录自动扫描{tool.id === 'java' ? '（并配置有效 JDK / JAVA_HOME）' : ''}</>}{tool.diagnostic && <details className="ui-log-disclosure"><summary>查看失败原因</summary><pre>{tool.diagnostic}</pre></details>}</li> })}</ul><small>此按钮会自动补齐内置角色与 Skills，并下载安装 Frida（含独立 Python 环境）、jadx、apktool、sqlmap、nuclei 及 Android build-tools / apkanalyzer / ADB / Emulator；无法自动安装的项会保留原因。</small></>}</section>}
    <div className="runtime-capability-stats">{[{ label: '总览 Agent', value: items.filter(i => i.kind === 'agents' && i.role === 'orchestrator').length, icon: 'route' }, { label: '专家 Agent', value: items.filter(i => i.kind === 'agents' && i.role !== 'orchestrator').length, icon: 'shield' }, { label: 'Skill 技能', value: items.filter(i => i.kind === 'skills').length, icon: 'book' }, { label: 'MCP 工具', value: items.filter(i => i.kind === 'mcp').length, icon: 'link' }].map(s => <div key={s.label}><Icon name={s.icon} size={17} /><span>{s.label}</span><strong>{s.value}</strong></div>)}</div>
    <div className="runtime-environment-summary"><span className={`square-icon ${status?.jadx_cli_ready ? 'teal' : 'amber'}`}><Icon name="code" size={20} /></span><div><strong>{status?.jadx_cli_ready ? 'JADX CLI 已就绪' : 'JADX CLI 待配置'}</strong><p>直接反编译到任务目录，再由 AI 检索源码与调用。</p></div><span className={status?.jadx_cli_ready ? 'live-tag' : 'type-tag'}>{status?.jadx_cli_ready ? '可用' : '待配置'}</span></div>

    <details className="runtime-environment-details"><summary><span><Icon name="settings" size={15} />工具链详情</span><Icon name="chevron" size={14} /></summary><div className="runtime-tool-grid">{status?.toolchain?.tools?.map(tool => <div key={tool.id}><span className={`status-dot ${tool.available ? 'dot-completed' : ''}`} /><strong>{tool.name}</strong><span className={tool.available ? 'live-tag' : 'type-tag'}>{tool.available ? '已检测' : '未找到'}</span>{tool.path && <code>{tool.path}</code>}</div>)}</div>{status?.toolchain?.java_home && <p className="runtime-env-path">JAVA_HOME <code>{status.toolchain.java_home}</code></p>}</details>
    {!!status?.warnings?.length && <div className="runtime-warnings">{status.warnings.map(w => <p key={w}><Icon name="info" size={14} /><span>{w}</span></p>)}</div>}
    <div className="defaults-groups">{groups.map(([kind, label, icon]) => { const group = items.filter(i => i.kind === kind); return <section key={kind} className="defaults-group" aria-label={label}><button className="defaults-group-toggle" type="button" aria-expanded={!!expanded[kind]} aria-controls={`defaults-${kind}`} onClick={() => setExpanded({ ...expanded, [kind]: !expanded[kind] })}><Icon name={icon} size={18} /><strong>{label}</strong><span>{group.filter(i => i.installed).length}/{group.length} 已安装</span><Icon name="chevron" size={15} /></button><div id={`defaults-${kind}`} hidden={!expanded[kind]} className={`defaults-group-items defaults-${kind}`}>{group.map(item => <article className={`defaults-item ${item.installed ? '' : 'missing'}`} key={item.id}><div className="defaults-item-main"><span className={`square-icon ${item.role === 'orchestrator' ? 'blue' : 'teal'}`}><Icon name={item.role === 'orchestrator' ? 'route' : icon} size={17} /></span><div><strong>{item.name}</strong><code>{item.id}</code></div><span className={`default-state ${!item.installed ? 'state-missing' : !item.enabled ? 'state-disabled' : 'state-installed'}`}>{stateLabel(item)}</span></div><div className="defaults-item-meta">{kind === 'agents' && <span className="type-tag">{item.role === 'orchestrator' ? '总览' : '专家'}</span>}{item.optional && <span className="type-tag">可选</span>}<Button type="button" disabled={!item.installed || busy} onClick={() => onEdit(kind, item.id)}>配置</Button></div>{kind === 'agents' && <p className="field-hint">{item.id === 'guard-auditor' ? '任务内隔离只读审计，无目标操作权限' : item.subagent_only ? '任务过程中的研究子 Agent，由主 Agent 按需调度' : 'AI 按需选择子 Agent、Skill 与 MCP'}</p>}{item.note && <p className="field-hint">{item.note}</p>}</article>)}{!group.length && <p className="quiet-empty">暂无默认项。</p>}</div></section> })}</div>
  </IntegrationPanel>
}
