export type RuntimeEvent = {id:number;kind:string;at:string;data:unknown}
export type HistoryFilter = 'all'|'active'|'attention'

export const activePhases = new Set(['queued','preparing','building_context','compacting','requesting_model','streaming','scheduling_tools','executing_tools','aggregating','completing','running'])
const attentionPhases = new Set(['failed','interrupted','needs_evidence','blocked'])
export const phaseNames:Record<string,string> = {
 queued:'等待执行',preparing:'准备工具',building_context:'整理上下文',compacting:'压缩上下文',requesting_model:'请求模型',streaming:'模型生成中',
 scheduling_tools:'调度工具',executing_tools:'执行工具',aggregating:'汇总结果',completing:'收尾',running:'执行中',completed:'已完成',failed:'失败',paused:'已暂停',cancelled:'已取消',interrupted:'已中断',needs_evidence:'待补证',blocked:'受阻',
}
export function needsAttention(status:string,dispatching?:string){return !!dispatching||attentionPhases.has(status)}
export function matchesHistoryFilter(status:string,filter:HistoryFilter,dispatching?:string){return filter==='all'||(filter==='active'?activePhases.has(status):needsAttention(status,dispatching))}
export function historyTone(status:string){return attentionPhases.has(status)?'issue':status==='completed'?'ready':activePhases.has(status)?'active':'neutral'}
export function sessionRole(role?:string,parent?:string){return ({'intel-recorder':'情报记录员','report-writer':'报告撰写员','side-question':'旁路问答','finding-retester':'漏洞复测员','app-unpack':'脱壳 Agent'} as Record<string,string>)[role||'']||(parent?'子 Agent':'主 Agent')}
export function moduleName(module:string){return ({backend:'服务端',reverse:'客户端',validation:'动态验证'} as Record<string,string>)[module]||module}
export function timeValue(value?:string){const n=Date.parse(value||'');return Number.isFinite(n)?n:0}
export function preview(text:string,length=180){const value=text.replace(/\s+/g,' ').trim();return value.length>length?`${value.slice(0,length)}…`:value}
export function elapsed(start?:string,end?:string){const a=timeValue(start),b=timeValue(end);if(!a||!b||b<a)return '';const seconds=Math.floor((b-a)/1000);return seconds<60?`${seconds} 秒`:seconds<3600?`${Math.floor(seconds/60)} 分 ${seconds%60} 秒`:`${Math.floor(seconds/3600)} 小时 ${Math.floor(seconds%3600/60)} 分`}
const record=(value:unknown):Record<string,unknown>=>value&&typeof value==='object'&&!Array.isArray(value)?value as Record<string,unknown>:{}
const text=(value:unknown)=>typeof value==='string'?value:''

export type ProgressItem = {event:RuntimeEvent;title:string;description:string;icon:string;tone:string}
// This is a display projection. Every source event remains available separately.
export function progressItems(events:RuntimeEvent[]):ProgressItem[]{
 const finishedTools=new Set(events.filter(e=>e.kind==='tool.completed').map(e=>text(record(record(e.data).call).id)))
 const finishedModels=new Set(events.filter(e=>e.kind==='model.finished').map(e=>text(record(e.data).request_id)))
 const result:ProgressItem[]=[]

 const deltas=events.filter(e=>e.kind==='message.delta')
 const latestDelta=deltas.at(-1)
 if(latestDelta&&!finishedModels.has(text(record(latestDelta.data).request_id))){
  const messageId=text(record(latestDelta.data).message_id)
  const partial=deltas.filter(e=>text(record(e.data).message_id)===messageId).map(e=>text(record(e.data).text)).join('').slice(-180)
  result.push({event:latestDelta,title:'正在生成回复',description:partial,icon:'chat',tone:'active'})
 }
 for(const event of events){
  const d=record(event.data),call=record(d.call),tool=record(d.result)
  let title='',description='',icon='activity',tone='neutral'
  switch(event.kind){
   case 'turn.accepted': title='开始本轮任务';description=text(d.prompt);icon='play';break
   case 'tools.ready':title='工具已就绪';description=Array.isArray(d.tools)?`${d.tools.length} 项工具可用`:'';icon='box';break
   case 'model.started':if(finishedModels.has(text(d.request_id)))continue;title='等待模型返回';description=text(d.model);icon='activity';tone='active';break
   case 'model.finished':title=d.status==='failed'?'模型请求失败':d.status==='interrupted'?'模型请求中断':d.status==='incomplete'?'模型输出未完成':d.status==='completed'?'模型请求完成':'模型请求已返回';description=text(d.error)||[typeof d.duration_ms==='number'?`${(d.duration_ms/1000).toFixed(1)} 秒`:'',typeof record(d.usage).total_tokens==='number'?`${record(d.usage).total_tokens} tokens`:''].filter(Boolean).join(' · ');icon='bolt';tone=d.status==='completed'?'ready':d.status==='failed'||d.status==='interrupted'||d.status==='incomplete'?'issue':'neutral';break
   case 'model.response':if(!text(d.Text)&&!text(d.text))continue;title='Agent 回复';description=text(d.Text)||text(d.text);icon='chat';break
   case 'tool.started':if(finishedTools.has(text(d.id)))continue;title=`正在调用 ${text(d.name)||'工具'}`;description=JSON.stringify(d.arguments||{});icon='code';tone='active';break
   case 'tool.completed':title=`${text(call.name)||'工具'}${tool.Error||tool.error?'执行失败':'执行完成'}`;description=text(tool.Text)||text(tool.text);icon='code';tone=tool.Error||tool.error?'issue':'ready';break
   case 'context.compacted':title='上下文已压缩';description='原始记录保留，可按引用展开';icon='file';break
   case 'context.microcompacted':title='已归档较早的工具输出';icon='file';break
   case 'agents.results_received':title='已接收子 Agent 结果';description=typeof d.count==='number'?`${d.count} 个会话`:'';icon='grid';break
   case 'turn.stopped':title=phaseNames[text(d.phase)]||'本轮执行停止';description=text(d.error);icon='info';tone=historyTone(text(d.phase));break
   default:continue
  }
  result.push({event,title,description:preview(description),icon,tone})
 }
 return result.sort((a,b)=>b.event.id-a.event.id).slice(0,20)
}
export function runSummary(output?:string){
 if(!output)return ''
 const clean=output.trim().replace(/^```(?:json)?\s*/,'').replace(/\s*```$/,'')
 try{const value=record(JSON.parse(clean));return preview(text(value.summary),480)}catch{return preview(clean,240)}
}
