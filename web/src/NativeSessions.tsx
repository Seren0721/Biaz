import {useEffect,useRef,useState} from 'react'
import {api} from './api'
import {Icon} from './Icon'
import {beijingTime} from './time'
import {ActionButton} from './IntegrationUI'
import {HistoryDisclosure,HistoryFilters,HistoryHeading,HistoryPager,HistoryStatus} from './ExecutionHistoryUI'
import {activePhases,matchesHistoryFilter,needsAttention,progressItems,sessionRole,timeValue,type HistoryFilter,type RuntimeEvent} from './executionHistory'
import {createRequestId} from './sideQuestionState'

type Session={role_id?:string;id:string;parent_id?:string;turn_id:string;phase:string;generation:number;revision:number;updated_at:string;usage:{total_tokens:number};dispatching?:string;error?:string}
const PAGE_SIZE=12
const roleOf=(session:Session)=>sessionRole(session.role_id,session.parent_id)
const iconOf=(session:Session)=>session.role_id==='intel-recorder'?'book':session.role_id==='report-writer'?'file':session.role_id==='side-question'?'chat':session.parent_id?'grid':'route'

export default function NativeSessions({taskId}:{taskId:string}){
 const [sessions,setSessions]=useState<Session[]>([]),[selected,setSelected]=useState(''),[events,setEvents]=useState<RuntimeEvent[]>([])
 const [message,setMessage]=useState(''),[observation,setObservation]=useState(''),[error,setError]=useState(''),[actionError,setActionError]=useState(''),[notice,setNotice]=useState(''),[busy,setBusy]=useState(false)
 const [role,setRole]=useState('all'),[filter,setFilter]=useState<HistoryFilter>('all'),[page,setPage]=useState(1)
 const scope=useRef('');scope.current=`${taskId}/${selected}`
 const receipt=useRef({scope:'',message:'',id:''})
 useEffect(()=>{
  setSelected('');setSessions([]);setRole('all');setFilter('all');setPage(1);setError('')
  let alive=true,inFlight=false
  const load=()=>{if(inFlight)return;inFlight=true;return api<Session[]>(`/api/agent/sessions?task_id=${encodeURIComponent(taskId)}`).then(rows=>{
   if(!alive)return
   setSessions(Array.isArray(rows)?rows.filter(s=>s&&typeof s.id==='string'&&typeof s.phase==='string'&&typeof s.usage?.total_tokens==='number'):[]);setError('')
  }).catch(()=>{if(alive)setError('会话状态暂不可用，正在重试。')}).finally(()=>{inFlight=false})}
  void load();const timer=setInterval(load,2000)
  return()=>{alive=false;clearInterval(timer)}
 },[taskId])
 useEffect(()=>{
  setEvents([]);setMessage('');setObservation('');setActionError('');setNotice('');setBusy(false)
  if(!selected)return
  let alive=true
  const source=new EventSource(`/api/agent/sessions/${encodeURIComponent(selected)}/events?stream=1`)
  source.addEventListener('runtime',event=>{
   if(!alive)return
   try{const value=JSON.parse((event as MessageEvent).data) as RuntimeEvent;if(typeof value.id!=='number'||typeof value.kind!=='string')throw new Error();setEvents(old=>old.some(e=>e.id===value.id)?old:[...old,value].slice(-100))}catch{setActionError('运行事件格式无效，请重新选择会话。')}
  })
  return()=>{alive=false;source.close()}
 },[taskId,selected])
 const current=sessions.find(session=>session.id===selected)
 async function steer(){
  if(!message.trim()||!current||busy)return
  const owner=scope.current
  setBusy(true);setActionError('');setNotice('')
  try{
   if(receipt.current.scope!==owner||receipt.current.message!==message)receipt.current={scope:owner,message,id:createRequestId()}
   await api(`/api/agent/sessions/${encodeURIComponent(current.id)}/steer`,{command_id:receipt.current.id,message})
   if(scope.current===owner){setMessage('');setNotice('补充信息已送达，将在下一轮处理。')}
  }catch(e){if(scope.current===owner)setActionError((e as Error).message)}finally{if(scope.current===owner)setBusy(false)}
 }
 async function reconcile(){
  if(!current?.dispatching||!observation.trim()||busy)return
  const owner=scope.current;setBusy(true);setActionError('');setNotice('')
  try{await api(`/api/agent/sessions/${encodeURIComponent(current.id)}/reconcile`,{call_id:current.dispatching,observation});if(scope.current===owner){setObservation('');setNotice('执行观察已保存，不会重放工具。')}}catch(e){if(scope.current===owner)setActionError((e as Error).message)}finally{if(scope.current===owner)setBusy(false)}
 }
 if(!sessions.length)return error?<p role="alert" className="history-notice history-notice-issue">{error}</p>:null
 const inRole=sessions.filter(s=>role==='all'||roleOf(s)===role)
 const counts={all:inRole.length,active:inRole.filter(s=>activePhases.has(s.phase)).length,attention:inRole.filter(s=>needsAttention(s.phase,s.dispatching)).length}
 const visible=inRole.filter(s=>matchesHistoryFilter(s.phase,filter,s.dispatching)).sort((a,b)=>timeValue(b.updated_at)-timeValue(a.updated_at)||a.id.localeCompare(b.id))
 const pages=Math.max(1,Math.ceil(visible.length/PAGE_SIZE)),currentPage=Math.min(page,pages)
 const roles=[...new Set(sessions.map(roleOf))]
 const progress=progressItems(events)
 const canSteer=current&&!['completed','failed','cancelled'].includes(current.phase)
 return <section className="history-section history-sessions" aria-label="原生Agent会话">
  <HistoryHeading icon="route" title="Agent 会话与实时进度" description="选择会话查看关键进度，完整事件按需展开。" count={`${sessions.length} 个`}/>
  <div className="history-toolbar"><HistoryFilters value={filter} onChange={v=>{setFilter(v);setPage(1)}} counts={counts} label="会话状态筛选"/>{roles.length>1&&<label className="history-select"><span className="sr-only">会话角色筛选</span><select value={role} onChange={e=>{setRole(e.target.value);setPage(1)}}><option value="all">全部角色</option>{roles.map(name=><option key={name} value={name}>{name}</option>)}</select></label>}</div>
  {error&&<p role="alert" className="history-notice history-notice-issue">{error}</p>}
  <div className={`history-session-layout${current?' has-selection':''}`}>
   <div className="history-session-master">
    <div className="history-session-list" aria-label="会话列表">
     {visible.slice((currentPage-1)*PAGE_SIZE,currentPage*PAGE_SIZE).map(s=><button type="button" key={s.id} className={`history-session-row${selected===s.id?' is-selected':''}`} aria-pressed={selected===s.id} aria-label={`查看${roleOf(s)}会话实时事件 · ${s.id}`} onClick={()=>setSelected(s.id)}>
      <span className="history-row-icon"><Icon name={iconOf(s)} size={17}/></span>
      <span className="history-session-copy"><span className="history-row-title"><strong>{roleOf(s)}</strong><HistoryStatus status={s.phase}/></span><span className="history-row-meta"><code>{s.id.slice(-8)}</code><span>{s.usage.total_tokens.toLocaleString()} tokens</span><time dateTime={s.updated_at}>{beijingTime(s.updated_at,'time')}</time></span>{(s.dispatching||s.error)&&<span className="history-row-error">{s.dispatching?'有工具结果待核对':s.error}</span>}</span>
      <Icon name="chevron" size={14} className="history-row-chevron"/>
     </button>)}
     {!visible.length&&<p className="history-empty">当前筛选下没有会话。</p>}
    </div>
    <HistoryPager page={currentPage} pages={pages} total={visible.length} onChange={setPage} label="会话分页"/>
   </div>
   {current&&<section className="history-session-detail" aria-label="选中会话详情">
    <header className="history-detail-heading"><div><span className="history-eyebrow">会话进度 · {current.id.slice(-8)}</span><h4>{roleOf(current)}<HistoryStatus status={current.phase}/></h4></div><button type="button" className="icon-button" aria-label="关闭会话详情" onClick={()=>setSelected('')}><Icon name="close" size={16}/></button></header>
    {current.error&&<p className="history-notice history-notice-issue">{current.error}</p>}
    <ol className="history-event-feed" aria-label="关键执行进度">{progress.length?progress.map(item=><li key={item.event.id}><span className={`history-event-icon history-tone-${item.tone}`}><Icon name={item.icon} size={14}/></span><div><strong>{item.title}</strong>{item.description&&<p>{item.description}</p>}</div><time dateTime={item.event.at}>{beijingTime(item.event.at,'time')}</time></li>):<li className="history-event-waiting"><Icon name={activePhases.has(current.phase)?'activity':'clock'} size={16}/><span>{activePhases.has(current.phase)?'等待关键进度更新…':'当前窗口暂无关键事件，可展开原始事件查看。'}</span></li>}</ol>
    <div className="history-detail-disclosures"><HistoryDisclosure key={`${current.id}/events`} title="原始事件" meta={`${events.length} 条`}>{()=> <pre className="history-raw-output">{events.length?events.map(e=>`${beijingTime(e.at,'time')} ${e.kind}\n${JSON.stringify(e.data,null,2)}`).join('\n\n'):'暂无事件。'}</pre>}</HistoryDisclosure><HistoryDisclosure key={`${current.id}/metadata`} title="会话信息"><dl className="history-metadata"><dt>会话</dt><dd>{current.id}</dd><dt>角色</dt><dd>{current.role_id||roleOf(current)}</dd><dt>父会话</dt><dd>{current.parent_id||'根会话'}</dd><dt>运行代次</dt><dd>{current.generation??'—'}</dd><dt>更新时间</dt><dd>{beijingTime(current.updated_at)}</dd></dl></HistoryDisclosure>
     {canSteer&&<HistoryDisclosure key={`${current.id}/steer`} title="补充执行信息"><form className="history-session-form" onSubmit={e=>{e.preventDefault();void steer()}}><label htmlFor="session-steer" className="sr-only">补充执行信息</label><textarea id="session-steer" rows={2} value={message} onChange={e=>setMessage(e.target.value)} placeholder="补充线索或调整方向，下一轮送达"/><button type="submit" className="button" disabled={busy||!message.trim()}><Icon name="send" size={14}/>{busy?'发送中…':'发送补充信息'}</button></form></HistoryDisclosure>}
    </div>
    {current.dispatching&&<div className="history-reconcile"><div><Icon name="info" size={16}/><strong>工具结果待核对</strong></div><p>先核对实际产物再保存观察。此操作不会重新执行工具。</p><code>{current.dispatching}</code><label htmlFor="session-reconcile" className="sr-only">核对后的执行观察</label><textarea id="session-reconcile" rows={2} value={observation} onChange={e=>setObservation(e.target.value)} placeholder="记录实际执行结果与核对依据"/><ActionButton disabled={busy||!observation.trim()} onClick={()=>void reconcile()}>{busy?'保存中…':'保存核对结果'}</ActionButton></div>}
    {actionError&&<p role="alert" className="history-notice history-notice-issue">{actionError}</p>}{notice&&<p role="status" className="history-notice">{notice}</p>}
   </section>}
  </div>
 </section>
}
