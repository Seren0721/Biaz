import {useCallback,useEffect,useRef,useState} from 'react'
import {api} from './api'
import {Icon} from './Icon'
import type {Task} from './types'

export type PreflightItem={id:string;label:string;status:'ready'|'warning'|'blocked';detail:string}
export type PreflightReport={task_id:string;serial?:string;device_online:boolean;device_required:boolean;ready:boolean;blocking:boolean;has_warnings:boolean;summary:string;items:PreflightItem[];checked_at:string}

const statusLabels:Record<PreflightItem['status'],string>={ready:'已就绪',warning:'建议处理',blocked:'存在阻塞'}

export default function TaskPreflightGate({task,busy,confirmPending,onCancelConfirm,onProceedStart,onReportChange}:{task:Task;busy:boolean;confirmPending:boolean;onCancelConfirm:()=>void;onProceedStart:()=>void;onReportChange?:(report:PreflightReport|null)=>void}){
 const [report,setReport]=useState<PreflightReport|null>(null),[checking,setChecking]=useState(false),[preparing,setPreparing]=useState(false),[notice,setNotice]=useState(''),[error,setError]=useState('')
 const mounted=useRef(true)
 const check=useCallback(async()=>{
  setChecking(true);setError('')
  try{
   const next=await api<PreflightReport>(`/api/tasks/${encodeURIComponent(task.id)}/preflight`)
   if(!mounted.current)return
   if(next&&Array.isArray(next.items)){setReport(next);onReportChange?.(next)}
  }catch(e){if(mounted.current)setError(e instanceof Error?e.message:'环境体检暂不可用')}
  finally{if(mounted.current)setChecking(false)}
 },[task.id,onReportChange])

 useEffect(()=>{
  mounted.current=true;void check()
  return()=>{mounted.current=false;onReportChange?.(null)}
 },[check,task.device_serial,task.https_mode,onReportChange])

 async function prepareDevice(){
  if(!task.device_serial||preparing)return
  setPreparing(true);setError('');setNotice('')
  try{
   await api(`/api/devices/${encodeURIComponent(task.device_serial)}/environment/prepare`,{})
   if(!mounted.current)return
   setNotice('已完成设备助手、CA 与 VPN 环境准备，已自动刷新体检结果。')
   await check()
  }catch(e){if(mounted.current)setError(e instanceof Error?e.message:'设备环境准备失败，请前往设备页排查')}
  finally{if(mounted.current)setPreparing(false)}
 }

 const canPrepare=!!report?.device_online&&!!task.device_serial&&(report.items||[]).some(i=>i.id==='capture'&&i.status!=='ready')
 const providerBlocked=!!report?.items?.some(i=>i.id==='provider'&&i.status==='blocked')
 const tone=report?.blocking?'danger':report?.has_warnings?'warning':'ready'

 return <section id="task-preflight-gate" className={`task-preflight-gate tone-${tone} ${confirmPending?'is-confirming':''}`} aria-label="启动前环境体检">
  <header className="task-preflight-header">
   <div>
    <Icon name={report?.blocking?'info':report?.has_warnings?'activity':'check'} size={16}/>
    <strong>启动前环境体检</strong>
    <span className={`preflight-pill tone-${tone}`}>{checking&&!report?'正在检测…':report?.blocking?'存在阻塞项':report?.has_warnings?'部分能力待就绪':'全部就绪'}</span>
   </div>
   <div className="task-preflight-actions">
    {canPrepare&&<button type="button" className="button primary" disabled={busy||preparing||checking} onClick={()=>void prepareDevice()}><Icon name="shield" size={14}/>{preparing?'正在准备设备…':'一键准备设备环境'}</button>}
    {report?.blocking&&!providerBlocked&&<a className="button" href="#devices">前往设备管理</a>}
    {providerBlocked&&<a className="button" href="#settings">前往设置配置模型</a>}
    <button type="button" className="button" disabled={checking||preparing} onClick={()=>void check()}><Icon name="refresh" size={14}/>{checking?'检测中…':'重新体检'}</button>
   </div>
  </header>
  {report&&<p className="task-preflight-summary">{report.summary}</p>}
  {error&&<p className="field-error" role="alert">{error}</p>}
  {notice&&<p className="task-preflight-notice" role="status">{notice}</p>}
  {report&&<ul className="task-preflight-list">
   {report.items.map(item=><li key={item.id} className={`status-${item.status}`}>
    <span className="preflight-item-label"><strong>{item.label}</strong><em>{statusLabels[item.status]}</em></span>
    <span className="preflight-item-detail">{item.detail}</span>
   </li>)}
  </ul>}
  {confirmPending&&report&&!report.ready&&<div className="task-preflight-confirm" role="alertdialog" aria-label="确认降级启动">
   <div>
    <strong>{report.blocking?'检测到阻塞项，建议修复后再启动':'部分动态采集/调试条件尚未就绪'}</strong>
    <p>{providerBlocked?'当前缺少可用模型凭证，启动后将直接报错停止，请先到设置页配置模型。':'若现在直接启动，未就绪的抓包或 Frida 动态能力将自动跳过并如实标记缺少前置条件，Agent 不会反复折腾底层连接。'}</p>
   </div>
   <div className="button-group">
    {canPrepare&&<button type="button" className="button primary" disabled={busy||preparing} onClick={()=>void prepareDevice()}>{preparing?'正在准备…':'先一键准备环境'}</button>}
    {!providerBlocked&&<button type="button" className="button" disabled={busy||preparing} onClick={onProceedStart}>知晓限制，按降级模式继续启动</button>}
    <button type="button" className="button" disabled={busy} onClick={onCancelConfirm}>暂不启动</button>
   </div>
  </div>}
 </section>
}
