import {useState,type ReactNode} from 'react'
import {Icon} from './Icon'
import {beijingTime} from './time'
import {plainHumanText} from './taskOutcome'
import {candidateGroup,conciseTaskTitle,validationGroups,validationPresentation,type ValidationCandidate} from './validationPresentation'
import type {Task} from './types'

const candidateStates:Record<string,string>={reproduced:'已复现',not_reproduced:'未复现',blocked:'验证受限',unverified:'待补证',needs_evidence:'待补证',pending:'待验证',queued:'已排队',running:'验证中',failed:'执行失败',cancelled:'已取消'}
function Candidate({task,candidate,index,reference}:{task:Task;candidate:ValidationCandidate;index:number;reference:(ref:string,attemptRun?:string)=>ReactNode}){
 const [open,setOpen]=useState(false),[raw,setRaw]=useState(false)
 const state=candidateStates[candidate.status]||'待完成'
 const title=conciseTaskTitle(candidate.title,`${state}记录 ${index+1}`)
 const attempts=(task.validation_attempts||[]).filter(a=>a.finding_id===candidate.finding_id)
 return <details className="validation-record" open={open}><summary onClick={e=>{e.preventDefault();setOpen(!open)}}><strong>{title}</strong><Icon name="chevron" size={13}/></summary>{open&&<div className="validation-record-body"><p>{candidate.detail||'尚未记录具体观察。'}</p>{!!candidate.evidence_ids?.length&&<div className="validation-record-evidence"><span>相关证据</span>{candidate.evidence_ids.map(ref=>reference(ref))}</div>}{!!attempts.length&&<div className="validation-attempt-list">{attempts.map((a,i)=><div key={a.id}><strong>验证记录 {i+1}</strong><span>{candidateStates[a.status]||a.status} · {beijingTime(a.started_at)}</span><p>{a.detail}</p>{(a.evidence_ids||[]).map(ref=>reference(ref,a.run_id))}</div>)}</div>}<details className="validation-source" open={raw}><summary onClick={e=>{e.preventDefault();setRaw(!raw)}}>原始记录<Icon name="chevron" size={12}/></summary>{raw&&<pre>{JSON.stringify({candidate,attempts},null,2)}</pre>}</details></div>}</details>
}
export default function TaskValidation({task,reference}:{task:Task;reference:(ref:string,attemptRun?:string)=>ReactNode}){
 const [explanation,setExplanation]=useState(false)
 const validation=task.validation;if(!validation)return null
 const view=validationPresentation(task),candidates=validation.candidates||[]
 return <section id="task-validation-panel" className="panel task-validation" aria-label="动态验证结果">
  <header className="validation-heading"><div><h2>验证结果</h2><p>{candidates.length} 项候选</p></div><span className={`validation-goal-status tone-${view.tone}`}>{view.label}</span></header>
  <p className="validation-overview">{view.description}</p>
  {!!view.gaps.length&&<details className="validation-goal-gaps" open><summary>尚未满足的条件<span>{view.gaps.length} 项</span><Icon name="chevron" size={13}/></summary><ul>{view.gaps.map((c,i)=>{const raw=c.detail||'尚需补充满足该条件的证据。',concise=plainHumanText(raw,120);return <li key={i}><strong>{conciseTaskTitle(c.requirement,'验收条件')}</strong><p>{concise}</p>{raw!==concise&&<details className="acceptance-raw-details"><summary>展开技术细节</summary><p>{raw}</p></details>}</li>})}</ul></details>}
  <div className="validation-groups">{validationGroups.filter(g=>view.counts[g.key]>0).map(group=><details className={`validation-group group-${group.key}`} key={group.key}><summary><span className="validation-group-dot"/><strong>{group.label}</strong><span className="validation-group-count">{view.counts[group.key]} 项</span><Icon name="chevron" size={14}/></summary><div className="validation-group-body"><p className="validation-group-hint">{group.hint}</p>{candidates.filter(c=>candidateGroup(c.status)===group.key).map((c,index)=><Candidate key={c.finding_id} task={task} candidate={c} index={index} reference={reference}/>)}</div></details>)}</div>
  {!candidates.length&&validation.status==='pending'&&<p className="validation-empty">候选清单将在主模块完成后生成。</p>}
  {validation.summary&&<details className="validation-explanation" open={explanation}><summary onClick={e=>{e.preventDefault();setExplanation(!explanation)}}>验证说明<Icon name="chevron" size={13}/></summary>{explanation&&<p>{plainHumanText(validation.summary,260)}</p>}</details>}
 </section>
}
