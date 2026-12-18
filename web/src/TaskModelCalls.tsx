import {useEffect,useState} from 'react'
import {api} from './api'
import {beijingTime} from './time'
type Call={id:string;model:string;role_id?:string;operation:string;status:string;started_at:string;duration_ms:number;first_token_ms?:number;usage?:{total_tokens:number;output_tokens?:number;reasoning_output_tokens?:number};error?:string;request?:{MaxOutput?:number};response?:unknown;partial?:string;rejected_response?:string}
function CallLimitNotice({call}:{call:Call}){
 if(call.status!=='incomplete')return null
 const limit=call.request?.MaxOutput,used=call.usage?.output_tokens,reasoning=call.usage?.reasoning_output_tokens
 const explicit=typeof limit==='number'&&limit>0
 const capped=explicit&&used===limit
 let text='本轮输出未完成。'
 if(capped)text=`本轮达到输出上限：${used}/${limit} tokens。`
 else if(!explicit)text=`本轮输出未完成（未指定上限，由服务端决定）。${typeof used==='number'?`已用 ${used} tokens。`:''}`
 if((capped||!explicit)&&typeof reasoning==='number')text+=`其中推理用量为 ${reasoning} tokens。`
 if(call.operation==='turn')text+='本轮未执行工具。'
 return <p>{text}</p>
}
const status:Record<string,string>={running:'请求中',completed:'完成',failed:'失败',interrupted:'中断',incomplete:'输出未完成',invalid:'响应无效'}
export default function TaskModelCalls({taskId}:{taskId:string}){
 const [rows,setRows]=useState<Call[]>([]),[loading,setLoading]=useState(true),[detail,setDetail]=useState<Call|null>(null),[error,setError]=useState(''),[page,setPage]=useState(0)
 useEffect(()=>{setPage(0);setDetail(null)},[taskId])
 useEffect(()=>{let alive=true;setLoading(true);const load=()=>api<Call[]>(`/api/tasks/${encodeURIComponent(taskId)}/model-calls?limit=20&offset=${page*20}`).then(v=>{if(alive){setRows(Array.isArray(v)?v:[]);setError('');setLoading(false)}}).catch(e=>{if(alive){setError((e as Error).message);setLoading(false)}});void load();const timer=setInterval(load,3000);return()=>{alive=false;clearInterval(timer)}},[taskId,page])
 async function inspect(id:string){try{setDetail(await api<Call>(`/api/tasks/${encodeURIComponent(taskId)}/model-calls/${encodeURIComponent(id)}`));setError('')}catch(e){setError((e as Error).message)}}
 return <details className="model-call-diagnostics"><summary>模型调用诊断</summary><p className="muted">这里显示单次模型调用，不代表整个任务的状态。</p>{error&&<p role="alert">{error}</p>}<div className="table-scroll"><table><thead><tr><th>北京时间</th><th>模型 / 角色</th><th>调用状态</th><th>耗时 / 首字</th><th>用量</th><th>详情</th></tr></thead><tbody>{rows.map(c=><tr key={c.id}><td>{beijingTime(c.started_at)}</td><td>{c.model||'—'}<small> {c.role_id||'主 Agent'} · {c.operation}</small></td><td>{status[c.status]||c.status}</td><td>{((c.status==='running'?Math.max(0,Date.now()-Date.parse(c.started_at)):c.duration_ms)/1000).toFixed(1)} 秒 / {c.first_token_ms==null?'—':`${(c.first_token_ms/1000).toFixed(1)} 秒`}</td><td>{c.usage?.total_tokens??0}</td><td><button className="button" onClick={()=>void inspect(c.id)}>查看请求</button></td></tr>)}</tbody></table></div>{loading&&!rows.length&&<p className="muted">正在加载调用记录…</p>}{!loading&&!error&&!rows.length&&<p>暂无调用记录；历史任务从新增调用开始记录。</p>}<div className="workbench-pagination"><button className="button" disabled={!page} onClick={()=>setPage(page-1)}>上一页</button><span>第 {page+1} 页</span><button className="button" disabled={rows.length<20} onClick={()=>setPage(page+1)}>下一页</button></div>{detail&&<section aria-label="模型请求详情"><h3>{detail.model||'—'} · {status[detail.status]||detail.status}</h3><CallLimitNotice call={detail}/>{detail.error&&<p role="alert">{detail.error}</p>}<details><summary>完整请求</summary><pre>{JSON.stringify(detail.request,null,2)}</pre></details><details><summary>响应与部分输出</summary><pre>{detail.rejected_response||JSON.stringify(detail.response,null,2)}{detail.partial}</pre></details><button className="button" onClick={()=>setDetail(null)}>收起详情</button></section>}</details>
}
