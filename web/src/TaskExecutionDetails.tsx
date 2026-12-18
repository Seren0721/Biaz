import {beijingTime} from './time'
import {taskHasValidationGaps} from './taskStatus'
import {useEffect,useRef,useState,type ReactNode} from 'react'
import {Icon} from './Icon'
import TaskOutcomeSummary from './TaskOutcomeSummary'
import {confirmedTaskFindings,plainHumanText} from './taskOutcome'
import TaskGoalEditor from './TaskGoalEditor'
import type {Task,Sample,Project} from './types'
import {api} from './api'
import {appDisplayName,taskApps,testDirection,type TaskAppIdentity} from './taskExecutionFacts'
import './task-execution-details.css'

function ExecutionTime({value,empty}:{value?:string;empty:string}){
 if(!value||!Number.isFinite(Date.parse(value)))return <span className="task-fact-empty">{empty}</span>
 return <time dateTime={value}>{beijingTime(value,'full')}</time>
}

export default function TaskExecutionDetails({task,project,sample,sampleId,deviceControl,onViewFindings,folderSupported=false,sampleInfoSupported=false}:{task:Task;project?:Project;sample?:Sample;sampleId?:string;deviceControl?:ReactNode;onViewFindings?:()=>void;folderSupported?:boolean;sampleInfoSupported?:boolean}){
 const [resolved,setResolved]=useState<{owner:string;key:string;apps:TaskAppIdentity[]}>(),[opening,setOpening]=useState(false),[folderMessage,setFolderMessage]=useState(''),[folderError,setFolderError]=useState('')
 const owner=useRef(task.id);owner.current=task.id
 const identityKey=JSON.stringify([task.sample_identities||[],sampleId,sample?.sha256])
 useEffect(()=>{setOpening(false);setFolderMessage('');setFolderError('')},[task.id])
 useEffect(()=>{
  let alive=true
  const originals=task.sample_identities||[]
  if(!sampleInfoSupported||!sampleId&&!originals.length||originals.length>0&&!originals.some(f=>!f.error&&!f.app_name))return
  const controller=new AbortController()
  void fetch(`/api/tasks/${encodeURIComponent(task.id)}/sample-info`,{cache:'no-store',signal:controller.signal}).then(r=>r.ok?r.json():null).then((value:{apps:TaskAppIdentity[]}|null)=>{
   if(!alive||!value||!Array.isArray(value.apps))return
   const apps=(task.sample_identities||[]).map(source=>{const enriched=value.apps.find(f=>f&&source.sample_id===f.sample_id&&source.sha256===f.sha256&&source.package===f.package);return enriched?.app_name?{...source,app_name:enriched.app_name}:source})
   if(!originals.length&&sample){apps.push(...value.apps.filter(f=>f&&f.sample_id===sample.id&&f.sha256===sample.sha256))}
   setResolved({owner:task.id,key:identityKey,apps})
  }).catch(()=>{})
  return()=>{alive=false;controller.abort()}
 },[task.id,identityKey,sampleInfoSupported])
 const identities=resolved?.owner===task.id&&resolved.key===identityKey?resolved.apps:task.sample_identities
 const apps=taskApps(task,sample,identities)
 const projectScope=project&&project.id===task.project_id?project.scope||[]:[]
 const appScope=task.module==='reverse'||task.module==='both'?apps.map(app=>app.package):[]
 const scope=[...projectScope.map(value=>({value,app:false})),...Array.from(new Set(appScope)).filter(value=>!projectScope.includes(value)).map(value=>({value,app:true}))]
 async function openDirectory(){
  if(!folderSupported||!task.work_directory||opening)return
  const taskId=task.id;setOpening(true);setFolderMessage('');setFolderError('')
  try{await api(`/api/tasks/${encodeURIComponent(taskId)}/directory/open`,{});if(owner.current===taskId)setFolderMessage('已打开任务工作目录。')}
  catch(e){if(owner.current===taskId)setFolderError(e instanceof Error?e.message:'无法打开任务工作目录')}
  finally{if(owner.current===taskId)setOpening(false)}
 }
 const native=task.mode==='native'
 const main=task.runtime?.provider,client=task.client_runtime?.provider
 const providers=[main,...(client&&(client.name!==main?.name||client.model!==main?.model)?[client]:[])].filter(item=>item)
 const terminal=['completed','failed','cancelled','blocked'].includes(task.status)
 const endEmpty=terminal?'未记录':task.status==='running'?'执行中':task.status==='paused'?'已暂停 · 尚未结束':task.started_at?'等待续跑':'尚未结束'
 return <div className="task-execution-details" role="group" aria-label="任务执行信息">
  <div className="task-execution-mode"><Icon name={native?'code':'info'} size={15}/><strong>{native?'BaizAgent 执行':'模拟执行'}</strong>
   {native&&<span className="task-execution-provider">{providers.length?providers.map(item=>`${item?.name} / ${item?.model}`).join(' · '):'模型信息未记录'}</span>}
   <span className="task-execution-description">{native?'模型执行记录需复核，动态验证受阻会如实记录。':'当前规划、情报、证据与动态验证由模拟执行器产生，不证明真实目标存在漏洞。'}</span>
  </div>
  {(task.goal_review?.status==='achieved'||confirmedTaskFindings(task).length>0)&&<TaskOutcomeSummary key={task.id} task={task} onViewFindings={onViewFindings}/>}
  {task.goal_review?.status!=='achieved'&&(taskHasValidationGaps(task)||task.goal_review)&&(()=>{
   const rawSummary=task.goal_review?.summary||task.validation?.summary||'仍有验证条件或证据缺口，请查看逐项结果。'
   const concise=plainHumanText(rawSummary,130)
   const hasFull=rawSummary.trim()!==concise.trim()
   const isBlocked=task.goal_review?.status==='blocked'||task.status==='blocked'
   return <section aria-label="验收目标与阻塞" className="acceptance-note">
    <strong>{task.goal_review?.closed_no_work?'已完成（验收未满足）':task.goal_review?.status==='blocked'?'验收条件待满足':task.status==='blocked'||task.status==='completed'&&taskHasValidationGaps(task)?'执行结束，但验证存在阻塞':task.status==='waiting_user'?'验收等待人工条件':'验收目标尚未达成'}</strong>
    {isBlocked&&<p className="acceptance-plain-hint">说明：任务已测完当前环境能覆盖的路线；“受阻 / 条件待满足”不是报错，而是缺少外部前提（如可控域名、测试账号或调试环境），暂无法继续实测。</p>}
    <p>{concise}</p>
    {!!task.goal_review?.next_actions?.length&&<ul>{task.goal_review.next_actions.slice(0,4).map((action,index)=><li key={index}>{plainHumanText(action,120)}</li>)}</ul>}
    {hasFull&&<details className="acceptance-raw-details"><summary>查看完整技术说明</summary><p>{rawSummary}</p></details>}
   </section>
  })()}
  {native&&task.validation&&task.status!=='completed'&&<TaskGoalEditor key={task.id} task={task}/>}
  <dl className="task-execution-facts">
   <div className="task-fact-sample"><dt><Icon name="box" size={14}/>测试样本</dt><dd>{sampleId?<><strong>{sample?.name||sampleId}</strong>{sample?.sha256&&<code className="task-fact-hash" title={`SHA256 ${sample.sha256}`}>SHA256 {sample.sha256}</code>}</>:<span className="task-fact-empty">未记录</span>}</dd></div>
   <div className="task-fact-device"><dt><Icon name="phone" size={14}/>执行设备</dt><dd>{deviceControl||(native?<code>{task.device_serial||'未记录'}</code>:<span>内置模拟环境</span>)}</dd></div>
   <div><dt><Icon name="route" size={14}/>测试方向</dt><dd><strong>{testDirection[task.module]||'未记录'}</strong></dd></div>
   <div className="task-fact-app"><dt><Icon name="box" size={14}/>App 与版本</dt><dd>{apps.length?apps.map(app=><div className="task-app-identity" key={app.sample_id}><strong>{appDisplayName(app,sample)}</strong><span>{app.version_name||'版本未记录'}{app.version_code&&<small> · versionCode {app.version_code}</small>}</span><code>{app.package}</code></div>):<span className="task-fact-empty">{identities?.some(f=>!!f.error)?'身份未核验':sampleId?'待识别':'未指定 App'}</span>}</dd></div>
   <div><dt><Icon name="play" size={14}/>开始时间</dt><dd><ExecutionTime value={task.started_at} empty={task.status==='draft'||task.status==='queued'?'尚未开始':'未记录'}/></dd></div>
   <div><dt><Icon name="clock" size={14}/>结束时间</dt><dd><ExecutionTime value={task.ended_at} empty={endEmpty}/></dd></div>
   <div className="task-fact-scope"><dt><Icon name="shield" size={14}/>授权范围<span>项目 / App</span></dt><dd>{scope.length?<div className="task-scope-values">{scope.map((entry,i)=><code key={`${entry.value}-${i}`}>{entry.app?'App · ':''}{entry.value}</code>)}</div>:<span className="task-fact-empty">未配置域名 / IP 范围</span>}</dd></div>
   <div className="task-fact-directory"><dt><Icon name="folder" size={14}/>任务工作目录</dt><dd><div className="task-directory-row">{task.work_directory?<code title={task.work_directory}>{task.work_directory}</code>:<span className="task-fact-empty">尚未生成</span>}<button type="button" className="button" disabled={!task.work_directory||!folderSupported||opening} title={!folderSupported?'更新宿主后可打开本地任务目录':undefined} onClick={()=>void openDirectory()}><Icon name="folder" size={14}/>{opening?'正在打开…':'打开目录'}</button></div>{folderMessage&&<span role="status" className="task-directory-notice">{folderMessage}</span>}{folderError&&<span role="alert" className="field-error">{folderError}</span>}</dd></div>
  </dl>
 </div>
}
