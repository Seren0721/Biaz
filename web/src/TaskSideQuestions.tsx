import {useEffect,useRef,useState,type KeyboardEvent} from 'react'
import Markdown from 'react-markdown'
import {api} from './api'
import {Icon} from './Icon'
import {beijingTime} from './time'
import {createRequestId,mergeQuestions,questionActive,questionStatus,type SideQuestion} from './sideQuestionState'
import './side-question-chat.css'

const suggestions=['目前确认了哪些问题？','这个漏洞怎么触发，有什么危害？','还缺哪些验证条件？']
const brand='/brand/baize-cinnabar-c-v1.png'
function localImage(src:string|undefined){try{return !!src&&new URL(src,window.location.href).origin===window.location.origin}catch{return false}}
function elapsed(start:string|undefined,now:number){const seconds=Math.max(0,Math.floor((now-Date.parse(start||''))/1000)||0);return `${Math.floor(seconds/60)}:${String(seconds%60).padStart(2,'0')}`}

export default function TaskSideQuestions({taskId,onCountChange}:{taskId:string;onCountChange?:(count:number)=>void}){
 return <SideQuestionChat key={taskId} taskId={taskId} onCountChange={onCountChange}/>
}
function SideQuestionChat({taskId,onCountChange}:{taskId:string;onCountChange?:(count:number)=>void}){
 const [items,setItems]=useState<SideQuestion[]>([]),[message,setMessage]=useState(''),[error,setError]=useState(''),[loading,setLoading]=useState(true)
 const [sending,setSending]=useState(false),[cancelling,setCancelling]=useState(false),[connection,setConnection]=useState<'connecting'|'live'|'polling'|'reconnecting'>('connecting')
 const [now,setNow]=useState(Date.now()),[copied,setCopied]=useState(''),[unseen,setUnseen]=useState(false)
 const receipt=useRef({id:'',question:''}),mounted=useRef(true),sendingRef=useRef(false),follow=useRef(true),composing=useRef(false)
 const transcript=useRef<HTMLDivElement>(null),input=useRef<HTMLTextAreaElement>(null),copyTimer=useRef<ReturnType<typeof setTimeout>|undefined>(undefined)
 const running=items.find(q=>q.status==='running'),active=items.find(questionActive)
 const base=`/api/tasks/${encodeURIComponent(taskId)}/side-questions`

 useEffect(()=>{mounted.current=true;let stopped=false,pending=false
  const load=async()=>{if(pending)return;pending=true;try{const rows=await api<SideQuestion[]>(base);if(!stopped){setItems(old=>mergeQuestions(old,Array.isArray(rows)?rows:[]));if(Array.isArray(rows)&&receipt.current.id&&rows.some(q=>q.request_id===receipt.current.id)){const confirmed=receipt.current.question;receipt.current={id:'',question:''};setMessage(current=>current.trim()===confirmed?'':current);setError('')}setLoading(false);setConnection(c=>c==='reconnecting'?'polling':c)}}catch(e){if(!stopped){setLoading(false);setConnection('reconnecting')}}finally{pending=false}}
  void load();const timer=setInterval(()=>void load(),5000)
  return()=>{stopped=true;mounted.current=false;clearInterval(timer);clearTimeout(copyTimer.current)}
 },[base])

 useEffect(()=>{
  if(!running){setConnection('live');setCancelling(false);return}
  let disposed=false,terminal=false,source:EventSource|undefined,pending=false
  let fallback:ReturnType<typeof setInterval>|undefined
  const accept=(question:SideQuestion)=>{
   if(disposed||question.id!==running.id)return
   setItems(old=>mergeQuestions(old,[question]))
   if(question.status!=='running'){terminal=true;source?.close();if(fallback)clearInterval(fallback)}
  }
  const poll=async()=>{if(pending||disposed)return;pending=true;try{const question=await api<SideQuestion>(`${base}/${encodeURIComponent(running.id)}`);if(!disposed){accept(question);setConnection('polling')}}catch{
    try{const rows=await api<SideQuestion[]>(base);if(!disposed){const q=rows.find(v=>v.id===running.id);if(q)accept(q);setConnection('polling')}}catch{if(!disposed)setConnection('reconnecting')}
   }finally{pending=false}}
  const usePolling=()=>{if(disposed||terminal)return;source?.close();setConnection('reconnecting');void poll();if(!fallback)fallback=setInterval(()=>void poll(),1200)}
  if(typeof EventSource==='undefined'){setConnection('polling');void poll();fallback=setInterval(()=>void poll(),1200)}
  else{
   setConnection('connecting')
   source=new EventSource(`${base}/${encodeURIComponent(running.id)}?stream=1`)
   source.onopen=()=>{if(!disposed)setConnection('live')}
   source.addEventListener('question',event=>{try{const q=JSON.parse((event as MessageEvent).data) as SideQuestion;if(typeof q.id!=='string'||typeof q.answer!=='string')return;accept(q);if(!disposed)setConnection('live')}catch{usePolling()}})
   source.onerror=usePolling
  }
  return()=>{disposed=true;source?.close();if(fallback)clearInterval(fallback)}
 },[base,running?.id])

 useEffect(()=>{if(!active)return;setNow(Date.now());const timer=setInterval(()=>setNow(Date.now()),1000);return()=>clearInterval(timer)},[active?.id])
 useEffect(()=>{onCountChange?.(items.length)},[items.length,onCountChange])
 useEffect(()=>{const el=transcript.current;if(!el)return;if(follow.current){el.scrollTop=el.scrollHeight;setUnseen(false)}else setUnseen(true)},[items])
 useEffect(()=>{const el=input.current;if(el){el.style.height='auto';el.style.height=`${Math.min(160,Math.max(56,el.scrollHeight))}px`}},[message])
 function latest(){const el=transcript.current;if(el){follow.current=true;el.scrollTop=el.scrollHeight;setUnseen(false)}}
 async function submit(override?:string,fresh=false){
  const question=(override??message).trim()
  if(!question||sendingRef.current||running)return
  sendingRef.current=true;setSending(true);setError('');follow.current=true
  let requestId='',optimisticId=''
  try{
   if(fresh||receipt.current.question!==question||!receipt.current.id)receipt.current={id:createRequestId(),question}
   requestId=receipt.current.id;optimisticId=`pending-${requestId}`
   const started=new Date().toISOString()
   const optimistic:SideQuestion={id:optimisticId,request_id:requestId,question,answer:'',status:'submitting',snapshot_at:started,started_at:started}
   setItems(old=>mergeQuestions(old,[optimistic]))
   const result=await api<SideQuestion>(base,{request_id:requestId,question})
   if(!mounted.current)return
   setItems(old=>mergeQuestions(old,[{...result,request_id:result.request_id||requestId}]))
   if(receipt.current.id===requestId)receipt.current={id:'',question:''}
   setMessage(current=>current.trim()===question?'':current)
  }catch(e){if(mounted.current&&(!requestId||receipt.current.id===requestId)){setError((e as Error).message);if(optimisticId)setItems(old=>old.map(q=>q.id===optimisticId?{...q,status:'send_failed'}:q))}}
  finally{sendingRef.current=false;if(mounted.current)setSending(false)}
 }
 async function cancel(q:SideQuestion){
  if(cancelling)return;setCancelling(true);setError('')
  try{await api(`${base}/${encodeURIComponent(q.id)}/cancel`,{});if(mounted.current)setItems(old=>old.map(v=>v.id===q.id&&v.status==='running'?{...v,phase:'cancelling'}:v))}
  catch(e){if(mounted.current){setError((e as Error).message);setCancelling(false)}}
 }
 async function copy(q:SideQuestion){try{await navigator.clipboard.writeText(q.answer);if(!mounted.current)return;setCopied(q.id);clearTimeout(copyTimer.current);copyTimer.current=setTimeout(()=>setCopied(''),1800)}catch{if(mounted.current)setError('未能复制，请选择回答文本复制。')}}
 function keyboard(event:KeyboardEvent<HTMLTextAreaElement>){if(event.key==='Enter'&&!event.shiftKey&&!composing.current&&!event.nativeEvent.isComposing&&event.keyCode!==229){event.preventDefault();void submit()}}
 const linkStatus=connection==='reconnecting'?'连接恢复中':connection==='connecting'&&running?'正在连接实时更新':'对话已保存'
 return <section aria-label="任务旁路问答" className="task-side-questions side-chat">
  <header className="side-chat-heading"><div><span className={`side-chat-connection ${connection==='reconnecting'?'is-reconnecting':''}`} aria-hidden="true"/><strong>Baiz 任务助手</strong><span>{active?(connection==='reconnecting'?'连接恢复中':active.status==='submitting'?'正在提交':'实时更新中'):linkStatus}</span></div><span className="side-chat-snapshot" title="每次提问参考提交时的任务资料及已保存的对话，主任务继续执行。"><Icon name="info" size={14}/>基于任务资料回答</span></header>
  <div className="side-chat-body">
   <div className="side-chat-transcript" ref={transcript} role="log" aria-label="对话记录" aria-live="off" tabIndex={0} onScroll={()=>{const el=transcript.current;if(el){follow.current=el.scrollHeight-el.scrollTop-el.clientHeight<96;if(follow.current)setUnseen(false)}}}>
    {!items.length&&(loading?<div className="side-chat-loading" role="status"><span className="side-chat-dots"><i/><i/><i/></span>正在加载对话</div>:<div className="side-chat-empty"><img src={brand} alt=""/><h3>想了解任务的哪一部分？</h3><p>从发现、触发方式到证据缺口，接着聊。</p><div>{suggestions.map(text=><button type="button" key={text} onClick={()=>{setMessage(text);input.current?.focus()}}>{text}<Icon name="arrow" size={14}/></button>)}</div></div>)}
    {items.map(q=><div className="side-chat-exchange" key={q.id}>
     <article className="side-chat-message is-user" aria-label="你的消息"><div className="side-chat-user-bubble">{q.question}</div><span className="side-chat-time">你 · {beijingTime(q.started_at||q.snapshot_at,'short')}</span></article>
     <article className={`side-chat-message is-assistant ${questionActive(q)?'is-active':''}`} aria-label="AI 回答" aria-busy={questionActive(q)}><img className="side-chat-avatar" src={brand} alt=""/><div className="side-chat-response"><div className="side-chat-author"><strong>Baiz</strong>{questionActive(q)&&<span className="side-chat-working" role="status"><span className="side-chat-dots" aria-hidden="true"><i/><i/><i/></span>{questionStatus(q)}<time aria-hidden="true">{elapsed(q.started_at,now)}</time></span>}</div>
      {q.answer?<div className="side-chat-markdown"><Markdown components={{a:({children,href})=><a href={href} target="_blank" rel="noreferrer">{children}</a>,img:({src,alt})=>localImage(src)?<img src={src} alt={alt||'任务图片'} loading="lazy"/>:<a href={src} target="_blank" rel="noreferrer">查看图片：{alt||'外部图片'}</a>}}>{q.answer}</Markdown></div>:questionActive(q)?<div className="side-chat-placeholder" aria-hidden="true"><span/><span/><span/></div>:q.status==='send_failed'?<p className="side-chat-notice">问题尚未确认提交，重试会沿用同一请求，避免重复生成。</p>:<p className="side-chat-notice">{q.status==='interrupted'?(q.phase==='stopped'?'本次回答已停止。':'本次回答已中断。'):'暂未生成完整回答。'}</p>}
      {q.error&&q.status!=='interrupted'&&<p className="side-chat-notice is-error">{q.error}</p>}{q.status==='interrupted'&&q.answer&&<p className="side-chat-notice">{q.phase==='stopped'?'已生成的内容已保留。':q.error==='context deadline exceeded'?'回答超时，已保留生成内容，可以重新回答。':q.error||'回答中断，已保留生成内容。'}</p>}
      {!questionActive(q)&&<footer className="side-chat-message-actions"><span>{questionStatus(q)}{q.usage?.total_tokens?` · ${q.usage.total_tokens.toLocaleString()} tokens`:''}</span>{q.answer&&<button type="button" onClick={()=>void copy(q)} aria-label={copied===q.id?'已复制回答':'复制回答'} title="复制回答"><Icon name={copied===q.id?'check':'copy'} size={14}/>{copied===q.id?'已复制':''}</button>}{['failed','interrupted','send_failed'].includes(q.status)&&<button type="button" disabled={!!active||sending} onClick={()=>void submit(q.question,q.status!=='send_failed')}><Icon name="refresh" size={13}/>{q.status==='send_failed'?'重试发送':'重新回答'}</button>}</footer>}
     </div></article>
    </div>)}
   </div>
   {unseen&&<button className="side-chat-latest" type="button" onClick={latest}><Icon name="download" size={13}/>回到最新</button>}
  </div>
  <div className="sr-only" role="status">{!active&&items.length?`最近一条${questionStatus(items[items.length-1])}`:''}</div>
  <div className="side-chat-compose-area">
   {error&&<p className="side-chat-error" role="alert"><Icon name="info" size={14}/>{error}</p>}
   <form className="side-chat-composer" onSubmit={e=>{e.preventDefault();void submit()}}><label className="sr-only" htmlFor={`side-question-${taskId}`}>追问内容</label><textarea id={`side-question-${taskId}`} ref={input} rows={2} value={message} maxLength={4000} onChange={e=>setMessage(e.target.value)} onKeyDown={keyboard} onCompositionStart={()=>{composing.current=true}} onCompositionEnd={()=>{composing.current=false}} onBlur={()=>{composing.current=false}} placeholder={running?'可以先输入下一条问题…':'继续追问这个任务…'} aria-describedby={`side-chat-hint-${taskId}`}/>
    <div className="side-chat-composer-bottom"><span id={`side-chat-hint-${taskId}`}>{running?'回答生成中，可先写下一条问题':'Enter 发送 · Shift + Enter 换行'}</span>{running?<button className="side-chat-send is-stop" type="button" aria-label="停止回答" title="停止回答" disabled={cancelling||running.phase==='cancelling'} onClick={()=>void cancel(running)}><Icon name="stop" size={17}/></button>:<button className="side-chat-send" type="submit" aria-label={sending?'正在发送':'发送'} title="发送" disabled={sending||!message.trim()}><Icon name="send" size={18}/></button>}</div>
   </form>
   <p className="side-chat-footnote"><span aria-live="polite">{connection==='reconnecting'?'连接中断，正在重连；已显示的内容会保留。':'回答基于提问时的任务资料，主任务继续执行。'}</span></p>
  </div>
 </section>
}
