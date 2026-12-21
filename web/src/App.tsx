import {beijingTime} from './time'
import {UIDisclosure} from './UIDisclosure'
import TaskSideQuestions from './TaskSideQuestions'
import TaskPreflightGate, {type PreflightReport} from './TaskPreflightGate'
import TaskModelCalls from './TaskModelCalls'
import TaskFindingRetests from './TaskFindingRetests'
import TaskTimeline, {TimelineSummary} from './TaskTimeline'
import TaskReverseJobs from './TaskReverseJobs'
import './task-detail.css'
import {taskDisplayStatus} from './taskStatus'
import CapabilityTrace from './CapabilityTrace'
import ExecutionRoute from './ExecutionRoute'
import SampleLibrary from './SampleLibrary'
import TaskDeleteButton from './TaskDeleteButton'
import TokenUsageSummary from './TokenUsageSummary'
import TaskExecutionDetails from './TaskExecutionDetails'
import WorkbenchHeader, { navigation, type Page } from './WorkbenchHeader'
import QuickNavigation from './QuickNavigation'
import KnowledgePage from './KnowledgePage'
import { lazy, Suspense, useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import Markdown from 'react-markdown'
import { api } from './api'
import { Icon } from './Icon'
import DevicesPage from './DevicesPage'
import ProjectManager from './ProjectManager'
import QueuePage from './QueuePage'
import TaskAudit from './TaskAudit'
import OverviewPage, {ValidationBadge} from './OverviewPage'
import StorePage from './StorePage'
import RuntimeRuns from './RuntimeRuns'
import IntelligencePage from './IntelligencePage'
import RuntimeSettings, {TaskRuntimeFields, type ExecutionSelection} from './RuntimeSettings'
import TaskGuardControl from './TaskGuardControl'
import TaskGoalField from './TaskGoalField'
import TaskCapturePicker from './TaskCapturePicker'
import TaskLoginPreparation from './TaskLoginPreparation'
import UnpackPanel from './UnpackPanel'
import TaskBlackboard from './TaskBlackboard'
import ValidationWaitingUser from './ValidationWaitingUser'
import TaskReportDelivery from './TaskReportDelivery'
import SampleEntryPicker, { isAndroidAPK } from './SampleEntryPicker'
import DevicePicker from './DevicePicker'
import { defaultTaskGoals } from './taskGoals'
import GuardPage from './GuardPage'
import OperationAuditPage from './OperationAuditPage'
import WorkDirectorySettings from './WorkDirectorySettings'
import DownloadSourceSettings from './DownloadSourceSettings'
import UpdateSettings from './UpdateSettings'
import {findingValidationView,taskValidationOverview} from './taskOutcome'
import { emptyState, type State, type Task, type Project, type Intelligence, type TaskRuntime, type Sample } from './types'

const TrafficPage = lazy(() => import('./TrafficPage'))
const AssetsPage = lazy(() => import('./AssetsPage'))

type ModalKind = 'project' | 'task' | 'intelligence' | null
type TaskPrefill = { entry: string; name?: string }
const statusNames: Record<string, string> = { unrecorded: '无执行记录', deleting: '删除未完成', draft: '待启动', queued: '排队中', running: '执行中', paused: '已暂停', waiting_user: '等待人工条件', needs_evidence: '等待补证', waiting_device:'等待设备准备', cancelled: '已取消', completed: '已完成', failed: '执行失败', pending: '等待执行', blocked: '执行结束 · 验证存在阻塞', candidate: '待发布', published: '已发布', verified_simulation: '模拟验证通过', verified_dynamic: '动态验证确认', unverified: '未验证', not_reproduced: '未复现', in_scope: '范围内', out_of_scope: '范围外', unknown: '待确认', unassessed: '待评估' }
const typeNames: Record<string, string> = {app_permission:'App 权限',filter_rule:'黑白名单 / 过滤规则',jsapi:'JSAPI / 桥能力',deeplink:'深链入口',exported_component:'导出组件',storage_rule:'存储规则',transport_rule:'网络规则',crypto_material:'加解密素材', ip: 'IP 地址', domain: '域名', url: 'URL / 接口', credential: '账号凭证', aksk: 'AK / SK', token: 'Token', secret: '敏感信息', sample: '样本引用' }
const severityNames: Record<string, string> = { critical: '严重', high: '高危', medium: '中危', low: '低危', info: '信息' }
const moduleName = (module: string) => module === 'both' ? '服务端与客户端联合测试' : module === 'backend' ? 'App 服务端分析' : '客户端本地与凭证分析'
const sourceName = (module?: string) => module === 'validation' ? '专属动态验证' : module === 'backend' ? '服务端' : module === 'reverse' ? '客户端' : module === 'both' ? '两端汇总' : ''
const queuePosition = (task: Task) => (task.queue_position || 0) > 0 ? `第 ${task.queue_position} 位` : '等待调度'
const date = (value: string) => beijingTime(value,'short')
const statusClass = (status: string) => ['completed', 'published', 'verified_simulation', 'verified_dynamic', 'in_scope'].includes(status) ? 'success' : ['running'].includes(status) ? 'active' : ['failed', 'blocked', 'out_of_scope'].includes(status) ? 'danger' : ['candidate', 'paused', 'unverified', 'queued'].includes(status) ? 'warning' : 'neutral'
export function Badge({ value, label }: { value: string; label?: string }) { return <span className={`badge ${statusClass(value)}`}><span className="badge-dot"/>{label || statusNames[value] || value}</span> }
function Button({ children, icon, className = '', ...props }: React.ButtonHTMLAttributes<HTMLButtonElement> & { icon?: string }) { return <button className={`button ${className}`} {...props}>{icon && <Icon name={icon} size={17}/>} {children}</button> }
function Empty({ icon = 'box', title, children, action }: { icon?: string; title: string; children: ReactNode; action?: ReactNode }) { return <div className="empty"><div className="empty-icon"><Icon name={icon} size={27}/></div><h3>{title}</h3><p>{children}</p>{action}</div> }
function Panel({ title, subtitle, action, children, className = '' }: { title: string; subtitle?: ReactNode; action?: ReactNode; children: ReactNode; className?: string }) { return <section className={`panel ${className}`}><div className="panel-heading"><div><h2>{title}</h2>{subtitle && <p>{subtitle}</p>}</div>{action&&<div className="panel-actions" role="group" aria-label={`${title}操作`}>{action}</div>}</div>{children}</section> }
function PageHeading({ eyebrow, title, description, action }: { eyebrow: string; title: string; description: string; action?: ReactNode }) { return <div className="page-heading"><div><div className="eyebrow">{eyebrow}</div><h1>{title}</h1><p>{description}</p></div>{action&&<div className="page-actions">{action}</div>}</div> }
function Search({ value, onChange, placeholder = '搜索名称、内容或来源' }: { value: string; onChange: (value: string) => void; placeholder?: string }) { return <div className="search-input"><Icon name="search" size={18}/><input aria-label={placeholder} placeholder={placeholder} value={value} onChange={event => onChange(event.target.value)}/></div> }
function MarkdownText({ children }: { children: string }) { return <div className="markdown"><Markdown>{children}</Markdown></div> }

function readRoute(): { page: Page; taskId: string } {
  const [raw, taskId = ''] = window.location.hash.slice(1).split('/')
  return { page: navigation.some(item => item.id === raw) ? raw as Page : 'overview', taskId }
}

export default function App() {
  const [route, setRoute] = useState(readRoute)
  const [snapshot, setState] = useState<State>(emptyState)
  const [projectId, setProjectId] = useState(() => new URLSearchParams(location.search).get('project') || '')
  const [taskFilter, setTaskFilter] = useState(() => new URLSearchParams(location.search).get('task') || '')
  const globalPage=!['tasks','intelligence','traffic','assets'].includes(route.page)
  const requestProjectId=globalPage?'':projectId
  const effectiveTaskId = globalPage ? '' : route.page === 'tasks' ? route.taskId : taskFilter
  const contextKey = `${requestProjectId}/${effectiveTaskId}`
  const currentContext = useRef(contextKey); currentContext.current = contextKey
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState('')
  const [toast, setToast] = useState('')
  const [modal, setModal] = useState<ModalKind>(null)
  const [initialProjectId, setInitialProjectId] = useState('')
  const [taskPrefill, setTaskPrefill] = useState<TaskPrefill | null>(null)
  const [mobileOpen, setMobileOpen] = useState(false)
  useEffect(() => {
    if (!mobileOpen) return
    const previousOverflow = document.body.style.overflow
    const trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null
    document.body.style.overflow = 'hidden'
    const sidebar = document.getElementById('workspace-navigation')
    const activeLink = sidebar?.querySelector<HTMLElement>('[aria-current="page"]')
    activeLink?.focus({ preventScroll: true })
    const nav = sidebar?.querySelector('nav')
    if (nav && activeLink) {
      const visible = nav.getBoundingClientRect(), active = activeLink.getBoundingClientRect()
      if (active.bottom > visible.bottom) nav.scrollTop += active.bottom - visible.bottom + 8
      else if (active.top < visible.top) nav.scrollTop -= visible.top - active.top + 8
    }
    const handleDrawerKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') { event.preventDefault(); setMobileOpen(false) }
      if (event.key !== 'Tab' || !sidebar) return
      const targets = sidebar.querySelectorAll<HTMLElement>('a[href], button:not([disabled]), [tabindex="0"]')
      const first = targets[0], last = targets[targets.length - 1]
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
      else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
    }
    const closeOnDesktop = () => { if (window.innerWidth >= 1024) setMobileOpen(false) }
    document.addEventListener('keydown', handleDrawerKey)
    window.addEventListener('resize', closeOnDesktop)
    return () => {
      document.body.style.overflow = previousOverflow
      document.removeEventListener('keydown', handleDrawerKey)
      window.removeEventListener('resize', closeOnDesktop)
      trigger?.focus({ preventScroll: true })
    }
  }, [mobileOpen])
  const [quickOpen,setQuickOpen]=useState(false)
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState('all')
  const [dark, setDark] = useState(() => { try { return window.localStorage.getItem('baiz-theme') === 'dark' } catch { return false } })
  const [availableUpdate, setAvailableUpdate] = useState('')
  useEffect(() => {
    let alive = true
    const timer = window.setTimeout(() => {
      void api<{ update_available?: boolean; latest_version?: string }>('/api/system/update/check', {})
        .then(res => {
          if (alive && res?.update_available && res.latest_version) setAvailableUpdate(res.latest_version)
        })
        .catch(() => {})
    }, 2000)
    return () => { alive = false; window.clearTimeout(timer) }
  }, [])
  useEffect(()=>{const key=(event:KeyboardEvent)=>{if((event.metaKey||event.ctrlKey)&&event.key.toLowerCase()==='k'){if(document.querySelector('[role=dialog]:not(#workspace-navigation)')&&!quickOpen)return;event.preventDefault();setMobileOpen(false);setQuickOpen(value=>!value)}};document.addEventListener('keydown',key);return()=>document.removeEventListener('keydown',key)},[quickOpen])
  const lastAuditNavigation = useRef('')
  const lastAuditTheme = useRef(dark)
  useEffect(() => {
    const key = `${route.page}/${requestProjectId}/${effectiveTaskId}`
    if (lastAuditNavigation.current === key) return
    lastAuditNavigation.current = key
    void api('/api/audit/client', { action: 'navigate', page: route.page, project_id: requestProjectId, task_id: effectiveTaskId }).catch(() => {})
  }, [route.page, requestProjectId, effectiveTaskId])
  useEffect(() => {
    if (lastAuditTheme.current === dark) return
    lastAuditTheme.current = dark
    void api('/api/audit/client', { action: 'theme', page: route.page, theme: dark ? 'dark' : 'light' }).catch(() => {})
  }, [dark, route.page])
  const pollInFlight = useRef(new Set<string>())
  const refresh = useCallback(async () => {
    if (pollInFlight.current.has(contextKey)) return
    pollInFlight.current.add(contextKey)
    const params = new URLSearchParams()
    if (requestProjectId) params.set('project_id',requestProjectId)
    if (effectiveTaskId) params.set('task_id',effectiveTaskId)
    try { const value=await api<State>(`/api/state${params.size ? `?${params}` : ''}`); if(currentContext.current===contextKey){setState(value);setError('')} }
    catch (err) { if(currentContext.current===contextKey){setError(err instanceof Error ? err.message : '暂时无法连接服务');if((err as {status?:number}).status===404){if(effectiveTaskId){setTaskFilter('');window.location.hash='tasks'}else setProjectId('');const url=new URL(location.href);url.searchParams.delete('task');if(!effectiveTaskId)url.searchParams.delete('project');history.replaceState(null,'',url)}} }
    finally { pollInFlight.current.delete(contextKey);if(currentContext.current===contextKey)setLoading(false) }
  }, [requestProjectId,effectiveTaskId,contextKey])
  useEffect(() => { let active=true;void api<{projects:Project[]}>('/api/projects').then(value=>{if(active&&Array.isArray(value.projects))setState(previous=>({...previous,projects:value.projects}))}).catch(()=>{});return()=>{active=false} },[])
  useEffect(() => { void refresh(); const interval = window.setInterval(() => void refresh(), 1800); return () => clearInterval(interval) }, [refresh])
  useEffect(() => { const changed = () => { setRoute(readRoute()); setQuery(''); setFilter('all'); setMobileOpen(false) }; window.addEventListener('hashchange', changed); return () => window.removeEventListener('hashchange', changed) }, [])
  useEffect(() => { document.documentElement.dataset.theme = dark ? 'dark' : 'light'; try { window.localStorage.setItem('baiz-theme', dark ? 'dark' : 'light') } catch { /* Theme still works when browser storage is unavailable. */ } }, [dark])
  useEffect(() => { if (!toast) return; const timer = window.setTimeout(() => setToast(''), 4500); return () => clearTimeout(timer) }, [toast])
  const catalog = (snapshot.task_catalog || snapshot.tasks).filter(task => !projectId || task.project_id === projectId)
  const selectedProject = snapshot.projects.find(project => project.id === projectId)
  const scopedTasks = snapshot.tasks.filter(task => (!requestProjectId || task.project_id === requestProjectId) && (!effectiveTaskId || task.id === effectiveTaskId))
  const visibleTaskIds = new Set(scopedTasks.map(task => task.id))
  const state: State = { ...snapshot, tasks: scopedTasks,
    intelligence: snapshot.intelligence.filter(item => (!projectId || item.project_id === projectId) && (!effectiveTaskId || item.task_id === effectiveTaskId)),
    knowledge:snapshot.knowledge, samples:snapshot.samples,
    activity: snapshot.activity.filter(item => visibleTaskIds.has(item.task_id)) }
  const navigate = (page: Page, taskId = '') => { if(page==='tasks'){setTaskFilter(taskId);const url=new URL(location.href);if(taskId)url.searchParams.set('task',taskId);else url.searchParams.delete('task');history.replaceState(null,'',url)}window.location.hash = `${page}${taskId ? `/${taskId}` : ''}` }
  function selectProject(id: string) {
    setProjectId(id);setTaskFilter('');setInitialProjectId(id)
    const url=new URL(location.href);if(id)url.searchParams.set('project',id);else url.searchParams.delete('project');url.searchParams.delete('task');history.replaceState(null,'',url)
    if(route.page==='tasks'&&route.taskId)navigate('tasks')
  }
  function selectTask(id:string){setTaskFilter(id);const url=new URL(location.href);if(id)url.searchParams.set('task',id);else url.searchParams.delete('task');history.replaceState(null,'',url);if(route.page==='tasks')navigate('tasks',id)}
  useEffect(()=>{if(route.page==='tasks'){setTaskFilter(route.taskId);const url=new URL(location.href);if(route.taskId)url.searchParams.set('task',route.taskId);else url.searchParams.delete('task');history.replaceState(null,'',url)}},[route.page,route.taskId])
  useEffect(() => { if(globalPage || projectId || !snapshot.projects.length)return;const owner=effectiveTaskId ? snapshot.tasks.find(task=>task.id===effectiveTaskId)?.project_id : undefined;if(effectiveTaskId&&!owner)return;const first=owner || snapshot.projects[0]?.id;if(first){setProjectId(first);setInitialProjectId(first);const url=new URL(location.href);url.searchParams.set('project',first);history.replaceState(null,'',url)} },[globalPage,projectId,snapshot.projects,snapshot.tasks,effectiveTaskId])
  useEffect(()=>{const url=new URL(location.href);if(globalPage){url.searchParams.delete('project');url.searchParams.delete('task')}else{if(projectId)url.searchParams.set('project',projectId);if(effectiveTaskId)url.searchParams.set('task',effectiveTaskId);else url.searchParams.delete('task')};history.replaceState(null,'',url)},[globalPage,route.page,projectId,effectiveTaskId])
  async function mutate<T>(key: string, path: string, body: unknown, message: string): Promise<T | undefined> {
    setBusy(key)
    try { const result = await api<T>(path, body); await refresh(); setToast(message); return result }
    catch (err) { setToast(`操作未完成：${err instanceof Error ? err.message : '请求失败'}`); return undefined }
    finally { setBusy('') }
  }
  const selectedTask = state.tasks.find(task => task.id === route.taskId)
  const projectName = (id: string) => state.projects.find(project => project.id === id)?.name || '未关联项目'
  const matches = (...values: string[]) => values.join(' ').toLowerCase().includes(query.toLowerCase())
  function createTaskFromSample(sampleId: string, sampleName?: string) {
    setTaskPrefill({ entry: `sample:${sampleId}`, name: sampleName ? `${sampleName} 客户端分析`.slice(0, 50) : '客户端样本分析' })
    setInitialProjectId(snapshot.projects[0]?.id||'')
    setModal(snapshot.projects.length ? 'task' : 'project')
  }
  async function submitCreate(path: string, body: unknown) {
    const result = await api<Project | Task | Intelligence>(path, body)
    await refresh()
    if (modal === 'project') {
      const project = result as Project
      selectProject(project.id)
      setState(previous => ({ ...previous, projects: [...previous.projects.filter(item => item.id !== project.id), project] }))
      if (taskPrefill) { setInitialProjectId(project.id); setModal('task'); setToast('项目已创建，已保留商店样本，请确认任务目标'); return }
    }
    setToast(modal === 'project' ? '项目已创建，授权范围已保存' : modal === 'task' ? '任务已创建，可在详情页启动或加入模块队列' : '情报已登记')
    setModal(null); setInitialProjectId(''); setTaskPrefill(null)
    if (modal === 'task') {selectProject((result as Task).project_id);navigate('tasks', result.id)}
  }
  function taskDeleted(id:string){
    setState(previous=>({...previous,tasks:previous.tasks.filter(task=>task.id!==id),task_catalog:previous.task_catalog?.filter(task=>task.id!==id),intelligence:previous.intelligence.filter(item=>item.task_id!==id),activity:previous.activity.filter(item=>item.task_id!==id)}))
    setToast('任务及本地任务文件已删除')
    if(route.taskId===id||taskFilter===id){setTaskFilter('');setRoute({page:'tasks',taskId:''});navigate('tasks')}else void refresh()
  }
  const taskAction = <Button className="primary" icon="plus" onClick={() => {const chosen=globalPage?snapshot.projects[0]?.id:projectId;setInitialProjectId(chosen||'');setModal(chosen ? 'task' : 'project')}}>创建任务</Button>
  const taskList = (tasks: Task[]) => tasks.length ? <div className="task-list">{tasks.map(task => <article className="task-list-item" key={task.id}><button className="task-row" onClick={() => {selectProject(task.project_id);navigate('tasks', task.id)}}><div className={`square-icon ${task.module === 'both' ? 'blue' : task.module === 'backend' ? 'teal' : 'violet'}`}><Icon name={task.module === 'both' ? 'route' : task.module === 'backend' ? 'shield' : 'code'}/></div><div className="task-row-body"><strong>{task.name}</strong><span>{projectName(task.project_id)}<span className="dot-separator">·</span>{moduleName(task.module)}</span></div><div className="task-row-end"><Badge value={taskDisplayStatus(task)}/><span className="muted tiny">{task.status === 'queued' ? `队列 ${queuePosition(task)}` : date(task.updated_at)}</span></div><Icon name="chevron" size={16}/></button><div className="task-list-action">{task.status === 'queued' && <Button icon="close" disabled={!!busy} aria-label={`取消排队任务：${task.name}`} onClick={() => void mutate(`cancel-${task.id}`, `/api/tasks/${task.id}/cancel`, {}, '排队任务已取消，队列将继续调度')}>取消排队</Button>}<TaskDeleteButton task={task} onDeleted={taskDeleted} disabled={!!busy}/></div></article>)}</div> : <Empty icon="route" title="暂无任务记录">创建任务后，可在此查看进度、证据和报告。{state.projects.length ? '' : '先创建项目并填写授权范围。'}</Empty>

  return <div className="app-shell">
    <a className="skip-link" href="#main-content" onClick={event => { event.preventDefault(); document.getElementById('main-content')?.focus() }}>跳到主要内容</a>
    <WorkbenchHeader page={route.page} workspaceLabel={globalPage ? '全局工作空间' : selectedProject?.name || '选择项目空间'}
      running={(snapshot.task_catalog || snapshot.tasks).filter(task => task.status === 'running').length}
      online={error ? 'offline' : loading ? 'loading' : 'online'}
      dark={dark} onTheme={() => setDark(!dark)} onSearch={() => setQuickOpen(true)}
      availableUpdate={availableUpdate || undefined}
      drawerOpen={mobileOpen} onDrawer={setMobileOpen}/>
    <div className="main-shell">
      <main id="main-content" data-page={route.page} tabIndex={-1}>
        {!globalPage && !projectId && <h1 className="desk-context-heading">{navigation.find(item => item.id === route.page)?.title}</h1>}
        {!globalPage&&<div className="workspace-context-bar"><label>当前项目<select aria-label="当前项目" value={projectId} onChange={event=>selectProject(event.target.value)}><option value="">选择项目工作空间</option>{snapshot.projects.map(project=><option key={project.id} value={project.id}>{project.name}</option>)}</select></label><label>材料范围<select aria-label="当前任务" value={effectiveTaskId} disabled={!projectId || route.page==='queue'} onChange={event=>selectTask(event.target.value)}><option value="">项目全部任务与材料</option>{catalog.map(task=><option key={task.id} value={task.id}>{task.name}</option>)}</select></label>{selectedProject&&<span className="context-scope-label">{selectedProject.scope.length?`${selectedProject.scope.length} 项目标范围`:'全部授权 · 项目内不额外限制目标'}</span>}</div>}
        {!projectId && !globalPage && <Empty icon="folder" title="先选择项目工作空间" action={<Button onClick={()=>setModal('project')}>创建项目</Button>}>任务与情报按项目组织；样本、知识及设备在全局共享。可以在上方选择项目。</Empty>}

        {error && <div className="error-banner" role="alert"><Icon name="info"/><div><strong>服务连接异常</strong><span>{error}。请确认 Baiz 后端已启动，现有数据会保留在页面中。</span></div><Button icon="refresh" onClick={() => void refresh()}>重试</Button></div>}
        {loading ? <div className="loading-screen" role="status"><div className="loader"/><h2>正在打开工作空间</h2><p>同步项目、任务与证据记录…</p></div> : <>
          {route.page==='overview'&&<OverviewPage action={taskAction} onOpenTask={(id,pid)=>{selectProject(pid);navigate('tasks',id)}} onQueue={()=>navigate('queue')} onProject={()=>setModal('project')}/>}
          {route.page === 'projects' && <ProjectManager projects={snapshot.projects} currentProjectId={projectId} onSelect={id=>{selectProject(id);navigate('tasks')}} onCreate={()=>setModal('project')} onCreateTask={id=>{selectProject(id);setInitialProjectId(id);setModal('task')}} onChanged={refresh} onDeleted={id=>{setState(previous=>({...previous,projects:previous.projects.filter(project=>project.id!==id)}));if(projectId===id)selectProject('')}}/>}
          {route.page === 'queue' && <QueuePage onOpenTask={entry=>{selectProject(entry.project_id);navigate('tasks',entry.task_id)}}/>}
          {route.page === 'audit' && <OperationAuditPage key={projectId} initialProject={projectId} projects={snapshot.projects} onOpenTask={(pid,tid)=>{selectProject(pid);navigate('tasks',tid)}}/>}
          {route.page === 'guard' && <GuardPage projects={snapshot.projects} onOpenTask={(pid,tid)=>{selectProject(pid);navigate('tasks',tid)}}/>}
          {projectId && route.page === 'tasks' && !route.taskId && <>
            <PageHeading eyebrow="TASKS" title="任务工作台" description="查看当前项目的任务、执行状态与审查结果。" action={taskAction}/>
            <div className="list-toolbar"><Search value={query} onChange={setQuery} placeholder="搜索任务名称或目标"/><div className="segmented" aria-label="模块筛选">{[['all', '全部'], ['backend', '服务端'], ['reverse', '客户端']].map(([value, label]) => <button key={value} aria-pressed={filter === value} className={filter === value ? 'selected' : ''} onClick={() => setFilter(value)}>{label}</button>)}</div></div>
            <Panel title="全部任务" subtitle={`${state.tasks.length} 个任务 · 每 1.8 秒同步`}>{taskList(state.tasks.filter(task => (filter === 'all' || filter === task.module || task.module === 'both') && matches(task.name, task.goal)))}</Panel>
          </>}
          {projectId && route.page === 'tasks' && route.taskId && (selectedTask ? <TaskDetail key={selectedTask.id} task={selectedTask} project={state.projects.find(project => project.id === selectedTask.project_id)} busy={busy} back={() => navigate('tasks')} mutate={mutate} samples={state.samples} onDeleted={taskDeleted} knowledgeCreated={state.knowledge.some(item => item.task_id === selectedTask.id)} /> : <Empty title="未找到这个任务" icon="route" action={<Button onClick={() => navigate('tasks')}>返回任务列表</Button>}>任务可能不存在，或服务还未完成同步。</Empty>)}
          {projectId&&route.page==='traffic'&&<Suspense fallback={<p role="status">正在打开流量审计…</p>}><TrafficPage key={`${projectId}/${effectiveTaskId}`} projectId={projectId} taskId={effectiveTaskId} tasks={state.tasks}/></Suspense>}
          {projectId&&route.page==='assets'&&<Suspense fallback={<p role="status">正在打开端点资产…</p>}><AssetsPage key={`${projectId}/${effectiveTaskId}`} projectId={projectId} taskId={effectiveTaskId||undefined}/></Suspense>}
          {projectId&&route.page==='intelligence'&&selectedProject&&<IntelligencePage key={`${projectId}/${effectiveTaskId}`} items={state.intelligence} project={selectedProject} taskId={effectiveTaskId||undefined} tasks={snapshot.task_catalog||snapshot.tasks} onChanged={refresh}/>}
          {route.page === 'samples' && <>
            <PageHeading eyebrow="SAMPLE LIBRARY" title="样本库" description="上传和查阅安装包、固件及其他测试材料。"/>
            <SampleUpload busy={busy} upload={async file => { const body = new FormData(); body.append('file', file); return !!await mutate('upload', '/api/samples', body, '样本已入库，SHA-256 已计算') }}/>
            <Panel title="全部样本" subtitle={`${state.samples.length} 份材料 · 不限制文件大小`}>{state.samples.length ? <SampleLibrary items={state.samples} onChanged={refresh} onCreateTask={createTaskFromSample}/> : <Empty title="暂无样本" icon="box">上传文件后可查看 SHA-256、来源和版本。</Empty>}</Panel>
          </>}
          {route.page === 'knowledge' && <KnowledgePage items={state.knowledge} onChanged={refresh} hasSource={item=>!!snapshot.projects.some(p=>p.id===item.project_id)&&!!(snapshot.task_catalog||snapshot.tasks).some(t=>t.id===item.task_id&&t.project_id===item.project_id)} onOpenSource={item=>{selectProject(item.project_id);navigate('tasks',item.task_id)}}/>}
          {route.page === 'devices' && <DevicesPage tasks={snapshot.task_catalog||snapshot.tasks} projects={snapshot.projects}/>}
          {route.page === 'store' && <StorePage  onCreateTask={createTaskFromSample} onSamplesChanged={() => void refresh()}/>}
          {route.page === 'settings' && <>
            <PageHeading eyebrow="SETTINGS" title="工作空间设置" description="管理本机工作目录、外观和运行环境。"/>
            <UpdateSettings onStatusChange={next => setAvailableUpdate(next.update_available && next.latest_version ? next.latest_version : '')}/>
            <Panel title="界面偏好"><div className="setting-row"><div><strong>深色主题</strong><p>切换工作台外观，偏好保存在此浏览器中。</p></div><button role="switch" aria-checked={dark} aria-label="深色主题" className={`theme-switch ${dark ? 'on' : ''}`} onClick={() => setDark(!dark)}><span/></button></div></Panel>
            <WorkDirectorySettings/>
            <DownloadSourceSettings/>
            <RuntimeSettings/>
          </>}
        </>}
      </main><footer className="app-footer"><span>Baiz · 移动应用安全平台</span><span>北京时间 UTC+8</span></footer>
    </div>
    {toast && <div className={`toast ${toast.startsWith('操作未完成') ? 'toast-error' : ''}`} role="status"><Icon name={toast.startsWith('操作未完成') ? 'info' : 'check'} size={19}/><span>{toast}</span><button className="icon-button" aria-label="关闭提示" onClick={() => setToast('')}><Icon name="close" size={16}/></button></div>}
    {quickOpen&&<QuickNavigation pages={navigation} projects={snapshot.projects} tasks={snapshot.task_catalog||snapshot.tasks} onPage={id=>navigate(id as Page)} onProject={id=>{selectProject(id);navigate('tasks')}} onTask={(pid,id)=>{selectProject(pid);navigate('tasks',id)}} onClose={()=>setQuickOpen(false)}/>}
    {modal && <CreateModal key={`${modal}-${taskPrefill?.entry || ''}`} kind={modal} state={state} contextTaskId={effectiveTaskId} initialProjectId={initialProjectId} initialTask={modal === 'task' ? taskPrefill || undefined : undefined} onClose={() => { setModal(null); setInitialProjectId(''); setTaskPrefill(null) }} onSubmit={submitCreate}/>}

  </div>
}

function DirectionAgent({ label, icon, runtime }: { label: string; icon: string; runtime?: TaskRuntime }) { const agent = runtime?.agent; const count = runtime?.subagents?.filter(sub=>runtime.selection.guard_enabled!==false||sub.id!=='guard-auditor').length ?? agent?.subagent_ids?.length ?? 0; const orchestrator = agent?.role === 'orchestrator'; return <span><Icon name={icon} size={15}/>{label}<strong>{agent?.name || '默认审计角色'}</strong><span className="type-tag">{runtime?.capability_mode === 'auto' ? `AI 自主 · ${count} 可选角色` : orchestrator ? `总览 · ${count} 子 Agent` : '专家'}</span></span> }

type Mutate = <T>(key: string, path: string, body: unknown, message: string) => Promise<T | undefined>
function TaskDetail({ task, project, busy, back, mutate, knowledgeCreated, samples, onDeleted }: { onDeleted:(id:string)=>void;samples:Sample[]; task: Task; project?: Project; busy: string; back: () => void; mutate: Mutate; knowledgeCreated: boolean }) {
  const [tab, setTab] = useState('graph')
  const [verticalIndex, setVerticalIndex] = useState(() => window.matchMedia?.('(min-width: 1400px)').matches ?? false)
  const dossier = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const query = window.matchMedia?.('(min-width: 1400px)')
    if (!query) return
    const sync = () => setVerticalIndex(query.matches)
    sync()
    query.addEventListener('change', sync)
    return () => query.removeEventListener('change', sync)
  }, [])
  const [agentFeatures,setAgentFeatures]=useState<Record<string,boolean>|null>(null)
  const [sideQuestionCount,setSideQuestionCount]=useState<number|null>(null)
  useEffect(()=>{let alive=true;setAgentFeatures(null);setSideQuestionCount(null);void api<Record<string,boolean>>('/api/runtime/status').then(v=>{if(!alive)return;setAgentFeatures(v||{});if(task.mode==='native'&&v?.side_questions){void api<unknown[]>(`/api/tasks/${encodeURIComponent(task.id)}/side-questions`).then(rows=>{if(alive&&Array.isArray(rows))setSideQuestionCount(rows.length)}).catch(()=>{})}}).catch(()=>{if(alive)setAgentFeatures({})});return()=>{alive=false}},[task.id,task.mode])
  const sampleRef=task.module==='reverse'?task.entry:task.client_entry||''
  const inputSampleId=task.sample_id||(sampleRef.startsWith('sample:')?sampleRef.slice(7):'')
  const inputSample=samples.find(item=>item.id===inputSampleId)
  const [message, setMessage] = useState('')
  const [guardChoice, setGuardChoice] = useState<boolean | null>(null)
  const [deviceChoice,setDeviceChoice]=useState<string|null>(null)
  const [preflightReport,setPreflightReport]=useState<PreflightReport|null>(null)
  const [preflightConfirm,setPreflightConfirm]=useState(false)
  useEffect(()=>{setPreflightReport(null);setPreflightConfirm(false)},[task.id,task.status])
  const nodes = task.nodes || []
  const done = nodes.filter(node => node.status === 'completed').length
  const savedEvents=task.events||[]
  const commands=task.command_observations||[]
  const events=[...(commands.length?savedEvents.filter(e=>e.kind!=='agent_command'&&e.message!=='BaizAgent 已完成 commandExecution'):savedEvents),...commands.map(c=>({id:`command-event-${c.id}`,task_id:task.id,kind:'agent_command',message:c.command,created_at:c.created_at})),...(task.capability_uses||[]).filter(item=>item.source==='execution_history').map(item=>({id:`role-history-${item.id}`,task_id:task.id,kind:'capability',message:`Agent · ${item.name||item.capability_id} · ${item.status}`,created_at:item.created_at}))].sort((a,b)=>new Date(a.created_at).getTime()-new Date(b.created_at).getTime())
  const evidence = task.evidence || []
  const findings = task.findings || []
  const sections: {value: string; label: string; count?: number}[] = [
    {value: 'graph', label: '自主任务图', count: nodes.length},
    ...(task.mode === 'native' ? [{value: 'blackboard', label: '共享黑板'}] : []),
    {value: 'evidence', label: '证据', count: evidence.length},
    {value: 'findings', label: '发现', count: findings.length},
    {value: 'report', label: '报告'},
    {value: 'chat', label: '连续追问', count: task.mode === 'native' && sideQuestionCount !== null ? sideQuestionCount : (task.messages?.length ?? 0)},
    ...(task.mode === 'native' ? [{value: 'runtime', label: '执行历史'}] : []),
  ]
  const replans = events.filter(event => /replan|plan_changed/.test(event.kind) || /重规划|重新规划|增补/.test(event.message))
  const act = (action: string, success: string) => void mutate(`${action}-${task.id}`, `/api/tasks/${task.id}/${action}`, {}, action==='start'&&task.mode==='native'?'启动检查已完成，请查看任务状态':success)
  const requestStart = () => {
    if (task.mode === 'native' && agentFeatures?.task_preflight && preflightReport && !preflightReport.ready && !preflightConfirm) {
      setPreflightConfirm(true)
      window.setTimeout(() => document.getElementById('task-preflight-gate')?.scrollIntoView({ behavior: 'smooth', block: 'center' }), 30)
      return
    }
    setPreflightConfirm(false)
    act('start', '任务已提交调度，执行状态将自动同步')
  }
  async function changeGuard(enabled:boolean) {
    setGuardChoice(enabled)
    await mutate(`guard-${task.id}`, `/api/tasks/${task.id}/guard`, {enabled}, enabled?'任务护栏已开启':'任务护栏已关闭')
    setGuardChoice(null)
  }
  return <>
    <button className="back-link" onClick={back}><Icon name="arrow" size={15}/>全部任务</button>
    <PageHeading eyebrow={moduleName(task.module).toUpperCase()} title={task.name} description={`${project?.name || '未关联项目'} · 创建于 ${date(task.created_at)}`} action={<><Badge value={taskDisplayStatus(task)}/>{!task.api_discovery && task.status === 'draft' && <Button className="primary" icon="play" disabled={!!busy||(task.login_preparation?.mode==='install'&&task.login_preparation.status!=='ready')} onClick={requestStart}>{task.mode==='native'?'启动 BaizAgent 任务':'启动模拟任务'}</Button>}{['running','queued'].includes(task.status)&&<Button icon="pause" disabled={!!busy} onClick={()=>act('pause','任务已暂停，线程与证据已保留')}>暂停任务</Button>}{['running', 'queued','waiting_user','needs_evidence','waiting_device'].includes(task.status) && <Button icon={task.status === 'queued' ? 'close' : 'stop'} disabled={!!busy} onClick={() => act('cancel', task.status === 'queued' ? '排队任务已取消，队列将继续调度' : '任务已取消，已完成节点保留')}>{task.status === 'queued' ? '取消排队' : '取消任务'}</Button>}{!task.packing_review&&['paused', 'failed', 'cancelled', 'needs_evidence','blocked'].includes(task.status) && <Button className="primary" icon="refresh" disabled={!!busy} onClick={() => act('resume', '任务已重新提交调度，将跳过已完成节点')}>恢复任务</Button>}<TaskDeleteButton task={task} onDeleted={onDeleted} disabled={!!busy}/></>}/>
    {task.api_discovery && <section className="panel"><h2>服务端接口采集</h2>
      <p>操作设备上的 App，系统会自动整理实际流量。HTTPS 密文只展示目的地址，不推测路径。</p>
      {['preparing','observing','stopping'].includes(task.api_discovery.status||'') ? <Button disabled={!!busy||task.api_discovery.status==='stopping'} onClick={()=>act('discovery/stop','采集已结束')}>{task.api_discovery.status==='preparing'?'正在准备 · 停止采集':'结束采集'}</Button> : <Button disabled={!!busy} onClick={()=>act('discovery/start','已提交设备采集')}>开始采集</Button>}
      {task.api_discovery.error && <p role="alert">{task.api_discovery.error}</p>}
      {!task.api_discovery.candidates.length && <p>尚无可识别的 HTTP 或 TLS 连接。</p>}
      {Array.from(new Set(task.api_discovery.candidates.map(item=>item.origin))).map(origin=><div key={origin}><strong>{origin}</strong> <Button disabled={!!busy||task.api_discovery?.selected===origin} onClick={()=>void mutate(`origin-${task.id}`,`/api/tasks/${task.id}/discovery/select`,{origin},'已标记入口，未启动测试')}>{task.api_discovery?.selected===origin?'已标记业务入口':'标记为业务入口'}</Button><ul>{task.api_discovery?.candidates.filter(item=>item.origin===origin).map(item=><li key={`${item.method} ${item.path}`}><code>{item.method?`${item.method} ${item.path}`:'TLS 连接（路径不可见）'}</code></li>)}</ul></div>)}
      {task.api_discovery.suggested && <p>AI 建议优先核对：<strong>{task.api_discovery.suggested}</strong>（不是授权结论）</p>}
      {task.api_discovery.truncated && <p>已达到 256 条候选记录上限。</p>}</section>}
    <TokenUsageSummary usage={task.token_usage}>
      <TaskExecutionDetails task={task} project={project} folderSupported={agentFeatures?.open_task_directory===true} sampleInfoSupported={agentFeatures?.task_sample_info===true} onViewFindings={()=>setTab('findings')} sample={inputSample} sampleId={inputSampleId} deviceControl={task.mode==='native'?<div className="task-device-selection"><code>{task.device_serial||'尚未绑定设备'}</code><DevicePicker hideLabel label="执行设备 / 模拟器" value={deviceChoice??task.device_serial??''} disabled={!!busy||['running','queued','deleting'].includes(task.status)} onChange={setDeviceChoice} confirm={{disabled:!deviceChoice||deviceChoice===task.device_serial,busy:busy===`device-${task.id}`,onClick:()=>{if(deviceChoice&&deviceChoice!==task.device_serial)void mutate(`device-${task.id}`,`/api/tasks/${task.id}/device`,{serial:deviceChoice},'任务执行设备已更新')}}}/>{task.status!=='completed'&&<p className="field-hint">{['running','queued'].includes(task.status)?'先暂停任务，等待原回合退出后可更换设备。':'可选择其他已注册设备；历史证据保留，新设备需重新准备登录和采集环境。'}</p>}</div>:undefined}/>
    </TokenUsageSummary>
    <ValidationWaitingUser task={task} busy={!!busy} onMutate={(path,body,message)=>mutate(`validation-login-${task.id}`,path,body,message)}/>
    {task.packing_review || task.unpack ? <UnpackPanel task={task} busy={busy} mutate={mutate} onReviewOriginal={()=>act('review-original','已记录决定，按原包继续')}/> : task.status==='paused'&&<p className="task-paused-note">任务已暂停。恢复后续接已有线程，继续未完成阶段；模型、设备与流量资源会在停止过程中释放。</p>}
    <div ref={dossier} className={verticalIndex ? 'task-dossier has-side-index' : 'task-dossier'}>
      <div className="task-dossier-index">
        <h2 id="task-index-heading">任务内容</h2>
        <div role="tablist" aria-labelledby="task-index-heading" aria-orientation={verticalIndex ? 'vertical' : 'horizontal'}>
          {sections.map(({value, label, count}, index) => <button
            type="button"
            key={value}
            id={`tab-${value}`}
            role="tab"
            tabIndex={tab === value ? 0 : -1}
            aria-selected={tab === value}
            aria-controls="task-tabpanel"
            onClick={() => {
              if (tab === value) return
              setTab(value)
              if (dossier.current && dossier.current.getBoundingClientRect().top < 0) {
                dossier.current.scrollIntoView({block: 'start'})
              }
            }}
            onKeyDown={event => {
              const forward = verticalIndex ? 'ArrowDown' : 'ArrowRight'
              const backward = verticalIndex ? 'ArrowUp' : 'ArrowLeft'
              let next: number
              switch (event.key) {
                case forward: next = (index + 1) % sections.length; break
                case backward: next = (index + sections.length - 1) % sections.length; break
                case 'Home': next = 0; break
                case 'End': next = sections.length - 1; break
                default: return
              }
              event.preventDefault()
              const button = document.getElementById(`tab-${sections[next].value}`)
              button?.click()
              button?.focus()
            }}
          >{label}{count !== undefined && <span>{count}</span>}</button>)}
        </div>
      </div>
      <div role="tabpanel" id="task-tabpanel" className="task-dossier-content" tabIndex={0} aria-labelledby={`tab-${tab}`}>
      {tab === 'graph' && <div className="task-columns route-task-columns"><Panel className="route-panel" title="证据驱动的执行路径" subtitle="拖动和缩放查看路由，点击节点查看详情与证据" action={<span className="graph-version">GRAPH v{task.graph_version}</span>}>
        <ExecutionRoute key={task.id} task={task} onEvidence={()=>setTab('evidence')}/>
        <details className="route-capabilities"><summary><span><Icon name="route" size={14}/>Agent / Skill 调用记录</span><span>{(task.capability_uses||[]).length} 条<Icon name="chevron" size={13}/></span></summary><CapabilityTrace items={task.capability_uses}/></details>
        {replans.length>0&&<div className="route-replan-summary" title={replans[replans.length-1].message}><Icon name="route" size={13}/><span>路径已重规划 · v{task.graph_version}</span></div>}
      </Panel><Panel className="route-timeline-panel" title="任务时间线" subtitle={<TimelineSummary events={events} dispatchRound={task.dispatch_round}/>}><TaskTimeline dispatchRound={task.dispatch_round} events={events} commands={task.command_observations}/></Panel></div>}
      {tab === 'evidence' && <Panel title="证据材料" subtitle={task.mode==='native'?'模型执行记录 · 保留来源与验证限制':'所有材料来自模拟执行；保留原始记录与关联标识'}>{evidence.length ? <div className="evidence-list">{evidence.map(item => <details className="evidence-card" key={item.id}><summary><span className="square-icon teal"><Icon name="file" size={19}/></span><span><strong>{item.title}</strong><small>{sourceName(item.module || (task.module === 'both' ? undefined : task.module)) && `${sourceName(item.module || task.module)} · `}{item.kind} · {date(item.created_at)}</small></span><span className="type-tag">{item.kind==='simulation'?'模拟证据':'执行记录'}</span><Icon name="chevron" size={17}/></summary><pre>{item.content}</pre><div className="evidence-id">证据 ID：{item.id}</div></details>)}</div> : <Empty title="证据尚未产生" icon="file">执行节点完成后，在这里查看请求差异、静态线索与动态复核记录。</Empty>}</Panel>}
      {tab === 'findings' && (()=>{const overview=taskValidationOverview(task);return <Panel title="安全发现" subtitle="验证状态与严重程度分别展示，保留证据引用">
        {overview&&<div className="finding-validation-banner" role="region" aria-label="动态验证结论总览">
          <div>
            <strong>{overview.status==='running'?'专属动态验证进行中':'专属动态验证结论总览'} · 共核验 {overview.total} 项候选{overview.researchCandidates>0?`（含 ${overview.researchCandidates} 项代码弱信号 / 黑板假设）`:''}</strong>
            <p>已确认漏洞 <b>{overview.confirmed}</b> 项 · 局部已复现（待危害闭环） <b>{overview.reproduced}</b> 项 · 验证受阻 <b>{overview.blocked}</b> 项 · 实测未复现 <b>{overview.notReproduced}</b> 项{overview.pending>0?<> · 待核验 <b>{overview.pending}</b> 项</>:null}。仅完成完整业务危害闭环的候选会升格为「动态验证确认」。</p>
          </div>
          <button type="button" className="button" onClick={()=>document.getElementById('task-validation-panel')?.scrollIntoView({behavior:'smooth',block:'start'})}>查看逐项验证记录<Icon name="arrow" size={14}/></button>
        </div>}
        {findings.length ? <div className="findings-list">{findings.map(item => {const fv=findingValidationView(task,item);return <article className="finding-card" key={item.id}><div className="finding-heading"><span className={`severity severity-${item.severity}`}>{(severityNames[item.severity] || item.severity)}</span><h3>{item.title}</h3>{sourceName(item.module || (task.module === 'both' ? undefined : task.module)) && <span className="type-tag">{sourceName(item.module || task.module)}</span>}<Badge value={fv.badgeValue} label={fv.badgeLabel}/></div><p>{item.description}</p>{fv.noteTitle&&<div className={`finding-validation-note tone-${fv.tone}`}><strong>{fv.noteTitle}</strong>{fv.noteDetail&&<p>{fv.noteDetail}</p>}{fv.noteFullDetail&&<details className="acceptance-raw-details"><summary>查看完整实测记录</summary><p>{fv.noteFullDetail}</p></details>}</div>}{item.gates?.length ? <div className="evidence-gates">{item.gates.map(gate=><div key={gate.id}><strong>{gate.id} {gate.title}</strong><span>{gate.status === 'simulated' ? '模拟观察' : fv.gateLabel || '待验证'}</span><p>{gate.detail}</p></div>)}{item.acceptance && <p className="acceptance-note">{item.acceptance}</p>}</div> : null}<div className="evidence-refs">{item.evidence_ids?.map(id => <button key={id} className="inline-link" onClick={() => setTab('evidence')}><Icon name="link" size={13}/>{evidence.find(ev => ev.id === id)?.title || id}</button>)}</div></article>})}</div> : <Empty title="还没有安全发现" icon="shield">{overview&&overview.total>0?'本次动态验证核验的候选均为未复现、条件受阻或尚未形成可验收业务危害闭环，可点击上方「查看逐项验证记录」查阅详细验证过程。':'发现会随执行进展登记，模拟验证通过仅说明演示链路完成。'}</Empty>}
      </Panel>})()}
      {tab === 'report' && <Panel title={task.module === 'both' ? '两端汇总报告' : '任务报告'} subtitle="按任务记录汇总已确认漏洞、待确认观察和测试缺口" className="task-report-panel"><TaskReportDelivery task={task} knowledgeAction={task.status === 'completed' ? <Button icon="book" disabled={!!busy || knowledgeCreated} onClick={() => act('knowledge', '知识已入库，任务可直接检索使用')}>{knowledgeCreated ? '已沉淀知识' : '沉淀到知识库'}</Button> : undefined} busy={!!busy} cancel={() => mutate(`report-cancel-${task.id}`, `/api/tasks/${task.id}/report/cancel`, {}, '已请求取消报告生成')} generate={() => mutate<Task>(`report-${task.id}`, `/api/tasks/${task.id}/report/generate`, {}, '报告作业已请求，生成状态将在任务报告页更新')}/></Panel>}
      {tab === 'blackboard' && task.mode==='native' && <TaskBlackboard taskId={task.id} running={task.status==='running'}/>}
      {tab === 'runtime' && <RuntimeRuns projectId={task.project_id} taskId={task.id}/>}
      {tab === 'chat' && task.mode==='native' && agentFeatures?.side_questions && <Panel title="任务对话" subtitle="围绕当前任务连续追问"><TaskSideQuestions taskId={task.id} onCountChange={setSideQuestionCount}/></Panel>}
      {tab === 'findings' && task.mode==='native' && agentFeatures?.finding_retests && <TaskFindingRetests task={task}/>}
      {tab === 'runtime' && task.mode==='native' && agentFeatures?.model_calls && <TaskModelCalls taskId={task.id}/>}
      {tab === 'chat' && (task.mode!=='native'||agentFeatures!==null&&!agentFeatures.side_questions) && <Panel title="围绕任务继续追问" subtitle="任务事实摘要 · 此入口不发起新的模型调用"><div className="chat-area">{task.messages?.length ? task.messages.map((item, index) => <div className={`chat-message ${item.role === 'user' ? 'user' : 'assistant'}`} key={`${item.created_at}-${index}`}><span className="chat-label">{item.role === 'user' ? '你' : '任务摘要'}<span>{date(item.created_at)}</span></span><MarkdownText>{item.content}</MarkdownText></div>) : <div className="chat-starter"><Icon name="chat" size={29}/><h3>让结论更清楚一些</h3><p>可以询问任务进度、证据依据或验证限制。</p><div>{['当前任务有什么发现？', '动态验证是如何完成的？', '有哪些覆盖限制？'].map(prompt => <button className="prompt-chip" key={prompt} onClick={() => setMessage(prompt)}>{prompt}</button>)}</div></div>}</div><form className="chat-form" onSubmit={async event => { event.preventDefault(); const result = await mutate<Task>(`chat-${task.id}`, `/api/tasks/${task.id}/follow-ups`, { message }, '任务摘要已更新'); if (result) setMessage('') }}><label className="sr-only" htmlFor="follow-up">追问内容</label><textarea id="follow-up" rows={2} placeholder="输入关于这个任务的问题…" value={message} maxLength={4000} onChange={event => setMessage(event.target.value)} required/><Button className="primary" icon="send" disabled={!!busy || !message.trim()} type="submit">{busy.startsWith('chat-') ? '回复中…' : '发送'}</Button></form></Panel>}
      </div>
    </div>
    {!task.api_discovery&&task.mode==='native'&&<section className="task-support-tools" aria-label="准备与辅助工具"><header><h2>准备与辅助工具</h2><p>环境体检、安装登录与离线作业集中在此，执行内容在上方切换。</p></header>
    <div className="task-support-sections">{agentFeatures?.task_preflight && ['draft','paused','blocked','needs_evidence'].includes(task.status) && <TaskPreflightGate task={task} busy={!!busy} confirmPending={preflightConfirm} onCancelConfirm={()=>setPreflightConfirm(false)} onProceedStart={()=>{setPreflightConfirm(false);act('start','任务已提交调度，执行状态将自动同步')}} onReportChange={setPreflightReport}/>}
    <TaskLoginPreparation task={task} busy={!!busy} onMutate={(path,body,message)=>mutate(`login-${task.id}`,path,body,message)}/>
    {task.module!=='backend'&&<TaskReverseJobs taskId={task.id} running={task.status==='running'}/>}</div>
    </section>}
    <section className="task-secondary-context"><h2>任务设置与验收目标</h2>
    {!task.api_discovery&&task.mode==='native'&&<div className="runtime-agent-strip">{task.module!=='reverse'&&<DirectionAgent label="服务端 Agent" icon="shield" runtime={task.runtime}/>}{task.module!=='backend'&&<DirectionAgent label="客户端 Agent" icon="phone" runtime={task.client_runtime||task.runtime}/>}</div>}
    {!task.api_discovery&&task.mode==='native'&&<div className="task-traffic-link"><span><Icon name="activity" size={16}/>任务阶段均可使用 Hook、HTTP / HTTPS 明文流量</span><a className="button" href={`?project=${encodeURIComponent(task.project_id)}&task=${encodeURIComponent(task.id)}#traffic`}>查看本任务流量<Icon name="arrow" size={15}/></a></div>}
    {!task.api_discovery&&task.mode==='native'&&<TaskGuardControl policy={task.guard_policy} enabled={guardChoice ?? (task.runtime?.selection.guard_enabled !== false)} disabled={!!busy} onChange={task.status==='draft'?enabled=>{void changeGuard(enabled)}:undefined}/>}
    {!!(task.runtime?.warnings?.length||task.client_runtime?.warnings?.length) && <div className="queue-notice" role="status"><Icon name="info" size={20}/><div><strong>运行时配置降级</strong>{task.runtime?.warnings?.map(warning=><p key={warning}>{warning}</p>)}{task.client_runtime?.warnings?.map(warning=><p key={`client-${warning}`}>客户端方向：{warning}</p>)}</div></div>}
    <TaskAudit task={task}/>
    {task.status === 'queued' && <div className="queue-notice" role="status"><Icon name="clock" size={20}/><div><strong>排队中 · 队列 {queuePosition(task)}</strong><p>在统一执行队列中等待，可拖动当前任务的各模块调整顺序。 排队期间不执行节点、不产生新证据。</p></div></div>}
    <UIDisclosure title="任务约定" description="入口、原始目标与路径进度"><div className="task-contract"><div className="contract-entries"><span className="contract-label"><Icon name="globe" size={15}/>{task.module === 'both' ? '服务端入口' : task.module === 'backend' ? '服务端入口' : '客户端入口'}</span><code>{task.entry}</code>{task.module === 'both' && <><span className="contract-label secondary-entry-label"><Icon name="phone" size={15}/>客户端入口</span><code>{task.client_entry || task.entry}</code></>}</div><div><span className="contract-label"><Icon name="radar" size={15}/>终点 / 验收目标</span><p>{task.goal}</p></div><div><span className="contract-label"><Icon name="route" size={15}/>路径进度</span><strong>{done}<span> / {nodes.length} 节点</span></strong><div className="progress-track"><span style={{ width: `${nodes.length ? done / nodes.length * 100 : 0}%` }}/></div></div></div></UIDisclosure>
    </section>
  </>
}


function SampleUpload({ busy, upload }: { busy: string; upload: (file: File) => Promise<boolean> }) {
  const [dragging, setDragging] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)
  async function select(file?: File) { if (!file) return; await upload(file); if (inputRef.current) inputRef.current.value = '' }
  return <><div className={`upload-zone ${dragging ? 'dragging' : ''}`} onDragOver={event => { event.preventDefault(); setDragging(true) }} onDragLeave={() => setDragging(false)} onDrop={event => { event.preventDefault(); setDragging(false); if (!busy) void select(event.dataTransfer.files[0]) }}><div className="upload-icon"><Icon name="upload" size={25}/></div><div><h2>{busy === 'upload' ? '正在上传并计算哈希…' : '导入分析样本'}</h2><p>拖放文件到这里，或选择本地文件。支持 APK、IPA、固件及运行资源。</p></div><input ref={inputRef} type="file" aria-label="选择样本文件" id="sample-file" className="sr-only" disabled={!!busy} onChange={event => void select(event.target.files?.[0])}/><Button icon="plus" disabled={!!busy} onClick={() => inputRef.current?.click()}>选择文件</Button></div></>
}

function Modal({ title, subtitle, children, onClose, busy=false }: { title: string; subtitle: string; children: ReactNode; onClose: () => void;busy?:boolean }) {
  const ref = useRef<HTMLDivElement>(null)
  const closeRef = useRef(onClose)
  closeRef.current = ()=>{if(!busy)onClose()}
  useEffect(() => { const before = document.activeElement as HTMLElement; const overflow = document.body.style.overflow; document.body.style.overflow = 'hidden'; (ref.current?.querySelector<HTMLElement>('input,textarea,select') || ref.current?.querySelector<HTMLElement>('button'))?.focus(); const handler = (event: KeyboardEvent) => { if (event.key === 'Escape') closeRef.current(); if (event.key === 'Tab') { const els = ref.current?.querySelectorAll<HTMLElement>('button:not(:disabled),input:not(:disabled),select:not(:disabled),textarea:not(:disabled),a[href]'); if (!els?.length) return; const first = els[0]; const last = els[els.length - 1]; if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus() } else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus() } } }; document.addEventListener('keydown', handler); return () => { document.removeEventListener('keydown', handler); document.body.style.overflow = overflow; before?.focus() } }, [])
  return <div className="modal-backdrop" onMouseDown={event => { if (event.target === event.currentTarget&&!busy) onClose() }}><div className="modal" role="dialog" aria-modal="true" aria-labelledby="modal-title" ref={ref}><div className="modal-header"><div><h2 id="modal-title">{title}</h2><p>{subtitle}</p></div><button className="icon-button" aria-label="关闭对话框" disabled={busy} onClick={onClose}><Icon name="close"/></button></div>{children}</div></div>
}
function CreateModal({ kind, state, initialProjectId, initialTask, contextTaskId, onClose, onSubmit }: { kind: Exclude<ModalKind, null>; state: State; initialProjectId: string; contextTaskId?: string; initialTask?: TaskPrefill; onClose: () => void; onSubmit: (path: string, body: unknown) => Promise<void> }) {
  const [name, setName] = useState(initialTask?.name || '')
  const [description, setDescription] = useState('')
  const [scope, setScope] = useState('')
  const [projectId, setProjectId] = useState(initialProjectId || state.projects[0]?.id || '')
  const [deviceSerial,setDeviceSerial]=useState(kind==='task'?state.projects.find(project=>project.id===(initialProjectId||state.projects[0]?.id))?.device_serial||'':'')
  const [loginMode,setLoginMode]=useState<'skip'|'install'>('skip')
  useEffect(()=>{if(kind==='task')setDeviceSerial(state.projects.find(project=>project.id===projectId)?.device_serial||'')},[projectId,kind])
  const [serverSelected, setServerSelected] = useState(!initialTask)
  const [clientSelected, setClientSelected] = useState(!!initialTask)
  const [runtime,setRuntime]=useState<ExecutionSelection>({provider_id:'',agent_id:'',network:false,guard_enabled:true})
  const hasDirection = serverSelected || clientSelected
  const module = serverSelected && clientSelected ? 'both' : serverSelected ? 'backend' : 'reverse'
  const [serverEntry,setServerEntry] = useState(initialTask?.entry.startsWith('sample:')?'':initialTask?.entry||'')
  const [discoveryProvider,setDiscoveryProvider]=useState('')
  const discovering = module === 'backend' && !serverEntry.trim()
  const [sampleRef,setSampleRef] = useState(initialTask?.entry.startsWith('sample:')?initialTask.entry:'')
  const [goals, setGoals] = useState(() => ({ ...defaultTaskGoals }))
  const goal = goals[module]
  const setGoal = (value: string) => setGoals(current => ({ ...current, [module]: value }))
 const [type, setType] = useState('url')
  const [value, setValue] = useState('')
  const [source, setSource] = useState('')
  const [error, setError] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const title = kind === 'project' ? '创建项目空间' : kind === 'task' ? '创建安全任务' : '添加情报记录'
  async function submit(event: FormEvent) {
    event.preventDefault(); setError(''); if((kind==='task'||kind==='project')&&!deviceSerial){setError('请选择执行设备或模拟器');return}; if (kind === 'task' && !hasDirection) { setError('请至少选择服务端或客户端中的一个测试方向。'); return }; if (kind === 'task' && (module !== 'backend' || discovering || loginMode==='install') && (!sampleRef.startsWith('sample:')||sampleRef.length<=7)) { setError('请从样本库选择测试 APK 样本'); return }; if(kind==='task'){const chosen=state.samples.find(item=>item.id===sampleRef.slice(7));if(chosen&&!isAndroidAPK(chosen)){setError('请选择 Android APK 样本');return}}; setSubmitting(true)
    try {
      if (kind === 'project') await onSubmit('/api/projects', { name: name.trim(), description: description.trim(), device_serial:deviceSerial, scope: scope.split(/[\n,，]/).map(item => item.trim()).filter(Boolean) })
      else if (kind === 'task') await onSubmit('/api/tasks', { project_id: projectId, device_serial:deviceSerial, name: name.trim(), module, mode:'native', login_mode:loginMode, runtime:{...runtime,...(discovering?{network:true,provider_id:discoveryProvider,agent_id:''}:{}),...(module==='both'?{}:{client_agent_id:''})}, entry: module==='reverse'?sampleRef:serverEntry.trim(), goal: goal.trim(), ...(module === 'both' ? { client_entry: sampleRef } : {}), ...(module === 'backend' ? { sample_id: sampleRef.slice(7) } : {}) })
      else await onSubmit('/api/intelligence', { project_id: projectId, ...(contextTaskId?{task_id:contextTaskId}:{}), type, value: value.trim(), source: source.trim() })
    } catch (err) { setError(err instanceof Error ? err.message : '保存失败，请重试') }
    finally { setSubmitting(false) }
  }
  const projectField = <label>所属项目<select required value={projectId} onChange={event => setProjectId(event.target.value)}>{state.projects.map(project => <option key={project.id} value={project.id}>{project.name}</option>)}</select></label>
  return <Modal title={title} busy={submitting} subtitle={kind === 'project' ? '项目集中管理任务与材料，目标范围可留空。' : kind === 'task' ? '选择项目、材料和审查目标。' : '填写情报内容和来源，按原文保存。'} onClose={onClose}><form onSubmit={event => void submit(event)}><div className="modal-fields">{kind === 'project' ? <><label>项目名称<input value={name} onChange={event => setName(event.target.value)} required maxLength={60} placeholder="例如：移动业务安全评估" autoFocus/></label><label>项目说明<textarea value={description} onChange={event => setDescription(event.target.value)} rows={3} maxLength={4000} placeholder="描述应用背景、测试环境与预期成果"/></label><label>授权范围（可选）<textarea value={scope} onChange={event => setScope(event.target.value)} rows={3} maxLength={8000} placeholder={'https://test.example.com\napi.example.com'}/><span className="field-hint">留空不额外过滤 HTTP(S) 地址；采集到的第三方地址不代表已授权测试。填写后按 URL / 域名 / IP 校验，不支持 CIDR 网段。</span></label><DevicePicker value={deviceSerial} onChange={setDeviceSerial} label="项目执行设备 / 模拟器"/></> : kind === 'task' ? <>{projectField}<label>任务名称<input value={name} onChange={event => setName(event.target.value)} required maxLength={60} placeholder="例如：订单访问控制验证"/></label><section className="task-device-section"><DevicePicker value={deviceSerial} onChange={setDeviceSerial}/><p className="field-hint">选择用于本任务的设备。创建后固定设备，资源采集按需单独操作。</p></section><fieldset className="direction-picker"><legend>测试方向 <span>可同时选择</span></legend>{[{ id: 'backend', icon: 'shield', label: '服务端', desc: '身份、接口、对象与输入解析', checked: serverSelected, change: setServerSelected }, { id: 'reverse', icon: 'code', label: '客户端', desc: '本地信任边界、凭证与 App UID 候选', checked: clientSelected, change: setClientSelected }].map(option => <label key={option.id} className={option.checked ? 'selected' : ''}><input type="checkbox" checked={option.checked} onChange={event => option.change(event.target.checked)} aria-label={option.label}/><Icon name={option.icon} size={20}/><span><strong>{option.label}</strong><small>{option.desc}</small></span></label>)}</fieldset>{!hasDirection && <p className="direction-error" role="alert">请至少选择服务端或客户端中的一个测试方向。</p>}<div className="traffic-scope-note"><Icon name="lock" size={17}/><div><strong>{discovering?'设备流量采集':'HTTP / HTTPS 明文采集'}</strong><p>{discovering?'记录 HTTP 方法和路径；HTTPS 只记录目的地址。':'任务先准备并验证 CA，再采集解密后的请求与响应。已 Root 的 Android 8–13 模拟器可自动临时配置信任；其他设备需手动准备。无法解密的连接单独记录原因。'}</p></div></div><SampleEntryPicker samples={state.samples} optional={module==='backend'&&!discovering&&loginMode!=='install'} label="测试样本" value={sampleRef} onChange={setSampleRef} hint={module === 'reverse' ? '样本 APK 作为分析入口，由 BaizAgent 开展本地信任边界与凭证分析。' : module === 'both' ? '样本 APK 作为客户端入口，同时供服务端方向本地 Hook 与客户端功能分析。' : '不知道 API 时选择 APK 并留空服务端入口；已有入口且无需安装登录时，样本可选。'}/>{serverSelected && <label>服务端入口{!clientSelected && "（可选，未知可留空）"}<input value={serverEntry} onChange={event => setServerEntry(event.target.value)} required={clientSelected} maxLength={2048} placeholder="https://test.example.com/api"/><span className="field-hint">{`授权范围：${state.projects.find(project => project.id === projectId)?.scope.join('、') || '未设地址过滤'}`}</span></label>}<details className="optional-capture"><summary><Icon name="box" size={17}/>资源采集<span>可选 · 没有安装包时从设备拉取</span><Icon name="chevron" size={15}/></summary><TaskCapturePicker projectId={projectId} serial={deviceSerial} module={module} onPick={setSampleRef}/></details>{!discovering && <div className="traffic-scope-note"><Icon name="activity" size={16}/>客户端与服务端均可由 AI 按需调用 Hook、明文流量、情报、知识、Skill 与 MCP。知识只在任务完成后由你主动沉淀。</div>}<>{discovering ? <><TaskRuntimeFields discovery module={module} selection={{...runtime,provider_id:discoveryProvider}} onSelection={value=>setDiscoveryProvider(value.provider_id)}/><p className="form-notice">启动后将安装并打开选定 APK、启用设备网络。操作 App 即可记录候选入口；不解密 TLS、不自动探测。</p></> : <><TaskRuntimeFields module={module} selection={runtime} onSelection={setRuntime}/><label>任务开始前安装与登录<select aria-label="任务开始前安装与登录" value={loginMode} onChange={event=>{const mode=event.target.value as 'skip'|'install';setLoginMode(mode);if(mode==='install')setRuntime(value=>({...value,network:true}))}}><option value="skip">否，不安装、不准备登录态</option><option value="install">是，安装并打开 App，由我登录（启用本任务网络）</option></select></label></>}</><TaskGoalField module={module} value={goal} onChange={setGoal} hasDirection={hasDirection}/><div className="form-notice"><Icon name="info" size={17}/>{discovering?'保存后在任务详情点击「开始采集」。':'保存后需显式启动，也可将模块拖入统一队列。'}</div></> : <>{projectField}<label>情报类型<select value={type} onChange={event => setType(event.target.value)}>{Object.entries(typeNames).map(([key, label]) => <option key={key} value={key}>{label}</option>)}</select></label><label>情报内容<textarea value={value} onChange={event => setValue(event.target.value)} required rows={3} maxLength={16000} placeholder={['credential', 'aksk', 'token', 'secret'].includes(type) ? '填写完整内容，保存后原文可见' : '输入 IP、域名或接口地址'}/></label><label>来源说明<input value={source} onChange={event => setSource(event.target.value)} required maxLength={1000} placeholder="例如：授权接口文档 / 证据编号"/></label><div className="form-notice"><Icon name="lock" size={17}/>记录仅保存在当前项目中，不会触发主动探测。</div></>}{error && <p className="field-error" role="alert">{error}</p>}</div><div className="modal-footer"><Button type="button" disabled={submitting} onClick={onClose}>取消</Button><Button type="submit" className="primary" icon={submitting ? 'clock' : 'plus'} disabled={submitting || ((kind==='task'||kind==='project')&&!deviceSerial) || (kind === 'task' && !hasDirection)}>{submitting ? '正在保存…' : kind === 'task' ? '创建 BaizAgent 任务' : kind === 'project' ? '创建项目' : '保存情报'}</Button></div></form></Modal>
}
