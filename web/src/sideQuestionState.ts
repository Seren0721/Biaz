export type SideQuestion={id:string;request_id?:string;question:string;answer:string;status:string;phase?:string;revision?:number;error?:string;snapshot_at:string;started_at?:string;ended_at?:string;updated_at?:string;usage?:{total_tokens:number}}
export function createRequestId():string{
 if(typeof crypto!=='undefined'&&typeof crypto.randomUUID==='function'){
  try{return crypto.randomUUID()}catch{/* fall back for non-secure HTTP contexts */}
 }
 if(typeof crypto!=='undefined'&&typeof crypto.getRandomValues==='function'){
  const bytes=new Uint8Array(16);crypto.getRandomValues(bytes)
  return 'req_'+Array.from(bytes,b=>b.toString(16).padStart(2,'0')).join('')
 }
 return `req_${Date.now().toString(36)}_${Math.random().toString(36).slice(2,10)}`
}
export const questionActive=(q:SideQuestion)=>q.status==='running'||q.status==='submitting'
export function questionStatus(q:SideQuestion){
 if(q.status==='submitting')return '正在提交问题'
 if(q.status==='send_failed')return '提交尚未确认'
 if(q.status==='completed')return '回答完成'
 if(q.status==='interrupted')return q.phase==='stopped'?'已停止回答':'回答已中断'
 if(q.status==='failed')return '回答未完成'
 return ({preparing:'整理任务上下文',waiting_model:'等待模型响应',answering:'正在生成回答',compacting:'整理较长的上下文',correcting:'正在修正响应',finishing:'正在保存回答',cancelling:'正在停止回答'} as Record<string,string>)[q.phase||'']||(q.answer?'正在生成回答':'整理任务上下文')
}

// Histories are append-only. A late POST/poll must not roll a newer stream
// revision back to an empty draft, or replace a completed answer with running.
export function mergeQuestions(previous:SideQuestion[],incoming:SideQuestion[]):SideQuestion[]{
 const next=[...previous];let changed=false
 for(const value of incoming){
  const i=next.findIndex(q=>q.id===value.id||!!value.request_id&&q.request_id===value.request_id)
  if(i<0){next.push(value);changed=true;continue}
  const old=next[i]
  if((value.revision??0)<(old.revision??0))continue
  if(!questionActive(old)&&old.status!=='send_failed'&&questionActive(value))continue
  if(value.revision!=null&&old.revision===value.revision&&old.status===value.status)continue
  if(value.revision==null&&value.status==='running'&&value.answer.length<old.answer.length)continue
  if(old.id===value.id&&old.status===value.status&&old.answer===value.answer&&old.phase===value.phase&&old.error===value.error&&old.revision===value.revision&&old.usage?.total_tokens===value.usage?.total_tokens)continue
  next[i]=value;changed=true
 }
 if(!changed)return previous
 return next.sort((a,b)=>(Date.parse(a.started_at||a.snapshot_at)||0)-(Date.parse(b.started_at||b.snapshot_at)||0))
}
