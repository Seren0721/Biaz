import type {Finding,Task} from './types'

const severityOrder=['critical','high','medium','low','info']
export function confirmedTaskFindings(task:Task):Finding[]{
 if(task.mode==='simulation')return []
 return (task.findings||[]).filter(f=>f.verdict==='verified_dynamic'&&f.dynamic_validation?.status==='verified'&&!!f.dynamic_validation.detail&&(f.dynamic_validation.evidence_ids||[]).some(id=>(task.evidence||[]).some(e=>e.id===id&&e.kind!=='simulation')))
  .sort((a,b)=>{const rank=(s:string)=>{const i=severityOrder.indexOf(s);return i<0?severityOrder.length:i};return rank(a.severity)-rank(b.severity)})
}

// Pick a prose observation, rather than the host's run/candidate bookkeeping or
// a proposed hypothesis. Full text is preserved in the finding and review.
function proseParagraph(raw:string):string{
 for(const block of raw.split(/\n\s*\n/)){
  let text=block.split(/\n\s*(?:\d+[)）.、]|[-*]\s)/)[0].trim()
  text=text.replace(/^复现候选\s+\S+\s*[（(][^\n]*?[）)]\s*[：:]\s*/,'')
  const result=text.match(/^(?:reproduced|复现)\s*([（(][^\n]*[）)])?\s*[：:]\s*(.*)$/i)
  if(result){if(!result[2].trim())continue;text=[result[1],result[2]].filter(Boolean).join(' ')}
  text=text.replace(/\s+/g,' ').trim()
  // Runtime ids, proof packet dumps, and bare machine payloads do not make a
  // useful short explanation. They remain accessible in the original records.
  if(!text||/^(?:reproduced|not_reproduced|blocked|\d+[)）.、]|\{|\[)/i.test(text)||/\b(?:runtime_run|probe_event|command|flow|ui_snapshot|ui_action)_[a-z0-9_-]+/i.test(text)||/[A-Za-z0-9_+/=-]{80,}/.test(text))continue
  return text
 }
 return ''
}

export function findingOutcomeText(task:Task,finding:Finding):string{
 const refs=new Set([...(finding.evidence_ids||[]),...(finding.dynamic_validation?.evidence_ids||[])])
 const contributorList:string[]=finding.acceptance?.match(/原始候选[：:]\s*([^；;]+)/)?.[1].match(/[A-Za-z0-9_-]+/g)||[]
 const candidates=(task.validation?.candidates||[]).filter(c=>contributorList.includes(c.finding_id)&&c.status==='reproduced'&&(c.evidence_ids||[]).some(id=>refs.has(id)))
 const sources=[...candidates.map(c=>c.detail||''),finding.analysis?.impact||'',finding.dynamic_validation?.detail||'',finding.description,finding.analysis?.cause||'']
 for(const source of sources){
  const text=proseParagraph(source)
  if(text)return text
 }
 return ''
}

export function shortOutcomeText(raw:string,max=240):string{
 const chars=Array.from(raw)
 if(chars.length<=max)return raw
 const preview=chars.slice(0,max).join('')
 // Keep the leading premise and lab qualifier; the ellipsis signals that the
 // complete record, including later limitations, is available in the details.
 const boundary=Math.max(preview.lastIndexOf('。'),preview.lastIndexOf('；'))
 return (boundary>=max/2?preview.slice(0,boundary+1):preview)+'…'
}

export function plainHumanText(raw:string|undefined,max=140):string{
 if(!raw)return ''
 let text=raw
  .replace(/未提交任何业务漏洞[，,]?\s*findings\s*=\s*\[\][。.]?/gi,'暂未发现可确认漏洞。')
  .replace(/\bfindings\s*=\s*\[\]/gi,'暂未发现可确认漏洞')
  .replace(/\bpending_count\s*=\s*0\b/gi,'全部候选已核验')
  .replace(/[（(]\s*blocked\s*[）)]/gi,'（缺少前提条件）')
  .replace(/[（(]\s*reproduced\s*[）)]/gi,'（局部复现）')
  .replace(/[（(]\s*not_reproduced\s*[）)]/gi,'（实测未复现）')
  .replace(/[（(]\s*unverified\s*[）)]/gi,'（待核实）')
  .replace(/\bWAITING_USER\b/g,'等待人工确认')
  .replace(/\bwaiting_user\b/gi,'等待人工确认')
  .replace(/\bnot_reproduced\b/gi,'实测未复现')
  .replace(/\breproduced\b/gi,'局部复现')
  .replace(/\bunverified\b/gi,'待核实')
  .replace(/\bblocked\b/gi,'条件受限')
  .replace(/[（(]\s*(?:(?:probe_event|attempt|board|intel|runtime_run|login_run|evidence|command|flow|ui_snapshot|ui_action)_[a-z0-9_-]{6,}[\s,、/]*)+[）)]/gi,'')
  .replace(/\b(?:probe_event|attempt|board|intel|runtime_run|login_run|evidence|ui_snapshot|ui_action)_[a-z0-9_-]{6,}\b/gi,'')
  .replace(/[（(]\s*[）)]/g,'')
  .replace(/\s+/g,' ')
  .replace(/([，；。、])\1+/g,'$1')
  .replace(/[，、]\s*([。；])/g,'$1')
  .trim()
 if(max>0)text=shortOutcomeText(text,max)
 return text
}

export type FindingValidationView={
 badgeValue:string
 badgeLabel?:string
 tone:'success'|'warning'|'danger'|'active'|'neutral'
 noteTitle?:string
 noteDetail?:string
 noteFullDetail?:string
 gateLabel?:string
}

export function findingValidationView(task:Task,finding:Finding):FindingValidationView{
 if(finding.verdict==='verified_simulation'){
  return {badgeValue:'verified_simulation',tone:'success',gateLabel:'模拟观察'}
 }
 if(finding.verdict==='verified_dynamic'){
  const rawDetail=(finding.dynamic_validation?.detail||'').trim()
  const concise=rawDetail?plainHumanText(rawDetail,150):undefined
  return {
   badgeValue:'verified_dynamic',
   tone:'success',
   noteTitle:'动态验证已闭环确认',
   noteDetail:concise,
   noteFullDetail:rawDetail&&concise&&rawDetail!==concise?rawDetail:undefined,
   gateLabel:'动态已核实',
  }
 }
 if(finding.disposition==='fixed'){
  return {badgeValue:'completed',badgeLabel:'复测已修复',tone:'success',noteTitle:'漏洞复测结论',noteDetail:'最近一次绑定复测已确认该问题修复。',gateLabel:'复测已修复'}
 }
 const promoted=(task.findings||[]).find(other=>{
  if(other.id===finding.id||other.verdict!=='verified_dynamic')return false
  const refs:string[]=other.acceptance?.match(/原始候选[：:]\s*([^；;]+)/)?.[1]?.match(/[A-Za-z0-9_-]+/g)||[]
  return refs.includes(finding.id)
 })
 if(promoted){
  return {
   badgeValue:'published',
   badgeLabel:'已升格确认漏洞',
   tone:'success',
   noteTitle:'已通过验收复核并生成正式漏洞条目',
   noteDetail:`对应确认漏洞：「${promoted.title}」，完整成因与危害见上方正式确认条目。`,
   gateLabel:'已升格确认',
  }
 }
 const candidate=(task.validation?.candidates||[]).find(c=>c.finding_id===finding.id||c.source_id===finding.id||(c.source_ids||[]).includes(finding.id))
 const dv=finding.dynamic_validation
 const status=candidate?.status||''
 const detail=(candidate?.detail||dv?.detail||'').trim()
 if(status==='reproduced'||dv?.status==='performed'){
  const concise=detail?plainHumanText(detail,140):'已观察到入口或局部行为触发，但尚缺独立敏感影响/归属证据，未直接升格为已确认漏洞。'
  return {
   badgeValue:'candidate',
   badgeLabel:'局部已复现 · 待危害闭环',
   tone:'warning',
   noteTitle:'已观察到局部触发，但尚未证实实际安全危害',
   noteDetail:concise,
   noteFullDetail:detail&&detail!==concise?detail:undefined,
   gateLabel:'局部已复现',
  }
 }
 if(status==='not_reproduced'||finding.verdict==='not_reproduced'||dv?.status==='not_reproduced'){
  const concise=detail?plainHumanText(detail,140):'实测按候选路径验证后，未触发预期越权或异常行为。'
  return {
   badgeValue:'not_reproduced',
   badgeLabel:'实测未复现',
   tone:'neutral',
   noteTitle:'实测未触发风险行为',
   noteDetail:concise,
   noteFullDetail:detail&&detail!==concise?detail:undefined,
   gateLabel:'已实测排除',
  }
 }
 if(status==='blocked'||dv?.status==='blocked'){
  const concise=detail?plainHumanText(detail,140):'因缺少有效登录态、可控域名或调试环境，本条线索暂时无法完成实测。'
  return {
   badgeValue:'blocked',
   badgeLabel:'验证受阻',
   tone:'danger',
   noteTitle:'缺少前提条件，暂无法完成实测（非程序报错）',
   noteDetail:concise,
   noteFullDetail:detail&&detail!==concise?detail:undefined,
   gateLabel:'条件受限',
  }
 }
 if(status==='running'||(task.validation?.status==='running'&&candidate&&status==='pending')){
  return {
   badgeValue:'running',
   badgeLabel:'动态验证中',
   tone:'active',
   noteTitle:'专属动态验证进行中',
   noteDetail:'动态验证 Agent 正在实测核验此候选线索…',
   gateLabel:'正在验证',
  }
 }
 if(task.mode==='native'&&(task.validation?.status==='pending'||task.validation?.status==='queued')){
  return {
   badgeValue:finding.verdict,
   tone:'warning',
   noteTitle:'等待专属动态验证',
   noteDetail:'主分析阶段已登记此候选，将在自动追加的动态验证阶段逐项实测。',
  }
 }
 return {badgeValue:finding.verdict,tone:'warning'}
}

export type TaskValidationOverview={
 total:number
 findingCandidates:number
 researchCandidates:number
 confirmed:number
 reproduced:number
 blocked:number
 notReproduced:number
 pending:number
 status:string
}

export function taskValidationOverview(task:Task):TaskValidationOverview|null{
 if(task.mode!=='native'||!task.validation)return null
 const candidates=task.validation.candidates||[]
 const confirmed=confirmedTaskFindings(task).length
 if(!candidates.length&&!confirmed&&!task.validation.summary)return null
 let findingCandidates=0,researchCandidates=0,reproduced=0,blocked=0,notReproduced=0,pending=0
 for(const c of candidates){
  if(c.source_kind==='finding')findingCandidates++;else researchCandidates++
  if(c.status==='reproduced')reproduced++
  else if(c.status==='blocked')blocked++
  else if(c.status==='not_reproduced')notReproduced++
  else pending++
 }
 return {
  total:candidates.length,
  findingCandidates,
  researchCandidates,
  confirmed,
  reproduced,
  blocked,
  notReproduced,
  pending,
  status:task.validation.status,
 }
}
