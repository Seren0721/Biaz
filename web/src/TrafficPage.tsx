import {beijingTime} from './time'
import TrafficReplay from './TrafficReplay'
import { packetView, replayAvailable } from './TrafficPacket'
import { useEffect, useRef, useState } from 'react'
import { api } from './api'
import { Icon } from './Icon'
import type { Task } from './types'
import './traffic.css'

export type TrafficEntry = {replay_of?:string;replay_actor?:string;payload_kind?:string;source?:string;id:string;project_id:string;task_id:string;queue_id:string;run_id:string;module:string;started_at:string;method:string;url:string;host:string;path:string;scheme:string;status:number;state:string;content_type:string;duration_ms:number;error?:string;request_bytes:number;response_bytes:number;request_truncated:boolean;response_truncated:boolean}
type TrafficMessage = {trailers?:Record<string,string[]>;protocol:string;headers:Record<string,string[]>;body_base64:string|null;bytes:number;truncated:boolean;sha256:string;read_complete?:boolean;text:string;text_available:boolean;decode_note?:string}
export type TrafficDetail = TrafficEntry & {request:TrafficMessage;response:TrafficMessage;representation:string}
type Capture = {id:string;run_id:string;status:string;recorded:number;failures:number;error?:string;created_at:string}
type Collection = 'plaintext'|'issues'|'diagnostics'|'all'
type TrafficData = {plaintext?:number;issues?:number;diagnostics?:number;entries:TrafficEntry[];captures:Capture[];total:number;requests:number;failed:number;limit:number;offset:number;body_limit:number}
const empty:TrafficData={entries:[],captures:[],total:0,requests:0,failed:0,limit:100,offset:0,body_limit:2*1024*1024}
const size=(bytes:number)=>bytes>=1024*1024?`${(bytes/1024/1024).toFixed(1)} MiB`:bytes>=1024?`${(bytes/1024).toFixed(1)} KiB`:`${bytes} B`
const stamp=(value:string)=>beijingTime(value,'time')
const statusClass=(entry:TrafficEntry)=>['failed','interrupted','blocked','decryption_pending'].includes(entry.state)?'failure':entry.status>=500?'server-error':entry.status>=400?'client-error':entry.status>=300?'redirect':'success'
const statusText=(entry:TrafficEntry)=>entry.source==='device_packet'?({dns_metadata:'DNS',blocked_udp:'UDP 已阻止',unsupported_ipv6:'IPv6 未覆盖',unsupported_fragment:'分片未覆盖',tcp_packet:'TCP 包',received_packet:'接收包'}[entry.state]||'数据包'):entry.state==='unsupported'?'未覆盖':entry.state==='opaque'?'TLS 密文':entry.state==='observed'?'Hook 观察':entry.state==='decryption_pending'?'等待解密':entry.state==='blocked'?'已阻止':entry.state==='running'?'进行中':entry.state==='interrupted'?'已中断':entry.status||'失败'
const headerText=(message:TrafficMessage)=>Object.entries(message.headers||{}).flatMap(([name,values])=>values.map(value=>`${name}: ${value}`)).join('\r\n')
function safeSearchParams(raw:string):[string,string][]{
  try{return Array.from(new URL(raw).searchParams)}catch{return []}
}
const bodyBytes=(message:TrafficMessage)=>Uint8Array.from(atob(message.body_base64||''),c=>c.charCodeAt(0))
function rawBody(message:TrafficMessage){return new TextDecoder().decode(bodyBytes(message))}
function hex(message:TrafficMessage){const bytes=bodyBytes(message);const lines=[];for(let offset=0;offset<Math.min(bytes.length,65536);offset+=16){const row=bytes.slice(offset,offset+16);lines.push(`${offset.toString(16).padStart(8,'0')}  ${Array.from(row,b=>b.toString(16).padStart(2,'0')).join(' ').padEnd(47)}  ${Array.from(row,b=>b>=32&&b<127?String.fromCharCode(b):'.').join('')}`)}if(bytes.length>65536)lines.push('… Hex 预览仅显示前 64 KiB，可下载捕获正文查看全部。');return lines.join('\n')}
function bodyText(message:TrafficMessage,view:string){if(view==='hex')return hex(message);if(view==='raw')return rawBody(message);if(!message.text_available)return message.decode_note||'无可显示正文';try{return JSON.stringify(JSON.parse(message.text),null,2)}catch{return message.text}}

export function isHTTPPlaintext(entry:TrafficEntry){
  if(entry.payload_kind)return entry.payload_kind==='http_plaintext'
  return !['device_packet','device_hook'].includes(entry.source||'')&&entry.state==='completed'&&['http','https'].includes(entry.scheme)&&!['CONNECT','TCP','PACKET'].includes(entry.method)
}
export function plaintextReport(detail:TrafficDetail){
 return `URL: ${detail.url}\r\n时间: ${beijingTime(detail.started_at)}（北京时间）\r\n来源: ${detail.source||'agent'}\r\n\r\n=== REQUEST ===\r\n${packetView(detail,'request')}\r\n\r\n=== RESPONSE ===\r\n${packetView(detail,'response')}`
}

function downloadPlaintext(detail:TrafficDetail){
  const blob=new Blob([plaintextReport(detail)],{type:'text/plain;charset=utf-8'}),url=URL.createObjectURL(blob),a=document.createElement('a')
  a.href=url;a.download=`${detail.id}-http.txt`;a.click();URL.revokeObjectURL(url)
}
function initialCollection():Collection{
  const params=new URLSearchParams(window.location.search),value=params.get('view')
  if(['plaintext','issues','diagnostics','all'].includes(value||''))return value as Collection
  return ['device_packet','device_hook'].includes(params.get('source')||'')?'diagnostics':'plaintext'
}

function MessagePane({title,message,firstLine,view}:{title:string;message:TrafficMessage;firstLine:string;view:string}){
  const [copied,setCopied]=useState(false)
  const text=`${firstLine}\r\n${headerText(message)}\r\n\r\n${bodyText(message,view)}`
  function download(){const blob=new Blob([bodyBytes(message)]);const url=URL.createObjectURL(blob);const a=document.createElement('a');a.href=url;a.download=`${title==='REQUEST'?'request':'response'}-body.bin`;a.click();URL.revokeObjectURL(url)}
  return <section className="traffic-message"><header><strong>{title}</strong><span>{size(message.bytes)}</span><button className="icon-button" aria-label={`复制 ${title} 报文`} onClick={()=>void navigator.clipboard.writeText(text).then(()=>setCopied(true)).catch(()=>setCopied(false))}><Icon name={copied?'check':'copy'} size={15}/></button><button className="icon-button" aria-label={`下载 ${title} 捕获正文`} onClick={download}><Icon name="download" size={15}/></button></header>{message.truncated&&<div className="traffic-body-note">正文已截断：保存前 2 MiB；下载仅包含已捕获部分。</div>}{message.decode_note&&view==='pretty'&&<div className="traffic-body-note">{message.decode_note}</div>}<pre tabIndex={0} aria-label={`${title} 报文内容`}>{text}</pre></section>
}

export default function TrafficPage({projectId,taskId,tasks}:{projectId:string;taskId:string;tasks:Task[]}){
  const [replaying,setReplaying]=useState<TrafficDetail|null>(null),[attachBusy,setAttachBusy]=useState(false),[attachNotice,setAttachNotice]=useState(''),[attachError,setAttachError]=useState('')
  const [query,setQuery]=useState(''),[search,setSearch]=useState(''),[method,setMethod]=useState(''),[status,setStatus]=useState('all'),[source,setSource]=useState(()=>{const value=new URLSearchParams(window.location.search).get('source')||'';return ['agent','device','device_hook','device_packet','replay'].includes(value)?value:''}),[runId,setRunId]=useState(''),[offset,setOffset]=useState(0)
  const [collection,setCollection]=useState<Collection>(initialCollection)
  const [data,setData]=useState<TrafficData>(empty),[selected,setSelected]=useState(''),[detail,setDetail]=useState<TrafficDetail|null>(null),[view,setView]=useState('pretty'),[error,setError]=useState(''),[detailError,setDetailError]=useState(''),[refresh,setRefresh]=useState(0),[loading,setLoading]=useState(false)
  const attachSequence=useRef(0),sequence=useRef(0),detailSequence=useRef(0),requestedFlow=useRef(new URLSearchParams(window.location.search).get("flow"))
  useEffect(()=>{attachSequence.current++;setAttachNotice('');setAttachError('');setAttachBusy(false);return()=>{attachSequence.current++}},[projectId,taskId,selected])
  useEffect(()=>{const timer=setTimeout(()=>{setSearch(query);setOffset(0)},250);return()=>clearTimeout(timer)},[query])
  useEffect(()=>{setRunId('');setOffset(0);setSelected('');setDetail(null)},[projectId,taskId])
  useEffect(()=>{
    const version=++sequence.current
    if(!projectId){setData(empty);return}
    let active=true,inFlight=false
    setLoading(true);setData(empty);setSelected('');setDetail(null)
    async function load(){if(inFlight)return;inFlight=true;const params=new URLSearchParams({project_id:projectId,view:collection,limit:'100',offset:String(offset)});if(taskId)params.set('task_id',taskId);if(search)params.set('q',search);if(method)params.set('method',method);if(status!=='all')params.set('status',status);if(runId)params.set('run_id',runId);if(source)params.set('source',source)
      try{const result=await api<TrafficData>(`/api/traffic?${params}`);if(active&&sequence.current===version){setData({...empty,...result,entries:result.entries||[],captures:result.captures||[]});setError('');setSelected(current=>{const requested=requestedFlow.current;requestedFlow.current=null;return requested|| (result.entries?.some(entry=>entry.id===current)?current:result.entries?.[0]?.id||'')})}}catch(reason){if(active&&sequence.current===version)setError(reason instanceof Error?reason.message:'无法读取流量')}finally{inFlight=false;if(active&&sequence.current===version)setLoading(false)}}
    void load();const timer=setInterval(()=>void load(),2500);return()=>{active=false;clearInterval(timer)}
  },[projectId,taskId,search,method,status,runId,source,collection,offset,refresh])
  const selectedEntry=data.entries.find(entry=>entry.id===selected)
  useEffect(()=>{const version=++detailSequence.current;setDetail(null);setDetailError('');if(!projectId||!selected)return;let active=true;const params=new URLSearchParams({project_id:projectId});if(taskId)params.set('task_id',taskId);void api<TrafficDetail>(`/api/traffic/${encodeURIComponent(selected)}?${params}`).then(value=>{if(active&&detailSequence.current===version)setDetail(value)}).catch(reason=>{if(active&&detailSequence.current===version)setDetailError(reason instanceof Error?reason.message:'无法读取报文')});return()=>{active=false}},[projectId,taskId,selected,selectedEntry?.state,selectedEntry?.status])
  async function attachReport(){
   if(!detail)return
   const version=++attachSequence.current
   setAttachBusy(true);setAttachNotice('');setAttachError('')
   try{await api(`/api/traffic/${encodeURIComponent(detail.id)}/report`,{project_id:detail.project_id,task_id:detail.task_id,note:`${detail.method} ${detail.path}${detail.replay_of?' · 重放复核':' · 网络证据'}`});if(version===attachSequence.current)setAttachNotice('已关联到该任务报告，导出时包含请求和响应原文。')}catch(reason){if(version===attachSequence.current)setAttachError(reason instanceof Error?reason.message:'关联报告失败')}finally{if(version===attachSequence.current)setAttachBusy(false)}
  }
  const exportScope=new URLSearchParams({project_id:projectId});if(taskId)exportScope.set('task_id',taskId);if(runId)exportScope.set('run_id',runId)
  const chooseStatus=(value:string)=>{setStatus(value);setOffset(0)}
  const chooseCollection=(value:Collection)=>{setCollection(value);setOffset(0);setStatus('all');if(value==='plaintext'&&['device_packet','device_hook'].includes(source))setSource('')}
  const task=tasks.find(task=>task.id===taskId)
  const pages=Math.max(1,Math.ceil(data.total/100)),page=Math.floor(offset/100)+1
  return <>
    <div className="page-heading"><div><div className="eyebrow">TRAFFIC AUDIT</div><h1>流量审计</h1><p>默认展示 Agent 与设备 App 的 HTTP 明文：原始 Header、Cookie、参数与正文，按项目、任务和运行批次留存。</p></div><div className="export-actions">{projectId&&<><a className="button" href={`/api/traffic/export?${exportScope}&format=pcap`} target="_blank" rel="noreferrer" download>导出 IP 包（PCAP）</a><a className="button" href={`/api/traffic/export?${exportScope}&format=jsonl`} target="_blank" rel="noreferrer" download>导出流量索引</a></>}<button className="button" onClick={()=>setRefresh(value=>value+1)}><Icon name="refresh" size={16}/>刷新流量</button></div></div>
    <p className="traffic-scope-note">导出当前项目、任务和运行范围，不受列表分类或搜索限制。PCAP 仅含已保存的设备 IP 包（每包最多 4096 字节）；索引仅含元数据。导出可能含敏感信息。</p>
    <div className="traffic-summary"><span><Icon name="activity" size={17}/><strong>{(data.plaintext??(collection==='plaintext'?data.total:0)).toLocaleString()}</strong> 条 HTTP 明文</span><span><i className={`status-light ${data.captures.some(c=>c.status==='running')?'':'traffic-idle'}`}/>{data.captures.some(c=>c.status==='running')?'正在采集':'历史记录'}</span><span>{data.issues??data.failed} 条未完成 / 异常</span><span>{data.diagnostics??0} 条原始包 / 诊断</span></div>
    {task?.module==='reverse'&&<p className="traffic-scope-note">客户端阶段同样提供任务代理、设备流量与 Hook 能力，由 AI 按分析需要调用。</p>}
    {error&&<p className="field-error" role="alert">{error}</p>}
    <section className="traffic-workbench panel" aria-label="HTTP 流量工作台">
      <div className="traffic-collections segmented" aria-label="采集内容视图">{[['plaintext','HTTP 明文'],['issues','未完成 / 异常'],['diagnostics','原始包 / 诊断'],['all','全部记录']].map(([value,label])=><button key={value} aria-pressed={collection===value} className={collection===value?'selected':''} onClick={()=>chooseCollection(value as Collection)}>{label}</button>)}</div>
      <div className="traffic-toolbar"><div className="search-input"><Icon name="search" size={17}/><input aria-label="搜索流量" value={query} onChange={e=>setQuery(e.target.value)} placeholder="搜索 URL、Host、路径"/></div><select aria-label="请求方法" value={method} onChange={e=>{setMethod(e.target.value);setOffset(0)}}><option value="">全部方法</option>{['GET','POST','PUT','PATCH','DELETE','HEAD','OPTIONS','CONNECT'].map(value=><option key={value}>{value}</option>)}</select><div className="traffic-status-filters" aria-label="响应状态筛选">{[['all','全部'],['2xx','2xx'],['3xx','3xx'],['4xx','4xx'],['5xx','5xx'],['failed','失败']].map(([value,label])=><button key={value} aria-pressed={status===value} className={status===value?'selected':''} onClick={()=>chooseStatus(value)}>{label}</button>)}</div><select aria-label="流量来源" value={source} onChange={e=>{setSource(e.target.value);if(['device_packet','device_hook'].includes(e.target.value))setCollection('diagnostics');setOffset(0)}}><option value="">全部来源</option><option value="agent">Agent 工具</option><option value="device">设备 App 请求 / 响应</option><option value="replay">流量重放</option><option value="device_hook">被动 Hook</option><option value="device_packet">设备数据包</option></select><select aria-label="运行批次" value={runId} onChange={e=>{setRunId(e.target.value);setOffset(0)}}><option value="">全部运行批次</option>{data.captures.filter((c,index,all)=>all.findIndex(item=>item.run_id===c.run_id)===index).map(c=><option key={c.id} value={c.run_id}>{c.run_id.slice(-8)} · {c.status==='running'?'采集中':c.status==='interrupted'?'已中断':c.status==='failed'?'采集异常':'已结束'}</option>)}</select></div>
      <div className="traffic-table-scroll"><table className="traffic-table"><thead><tr>{['时间','来源','方法','HOST','路径','状态','类型','响应长度','耗时','运行批次'].map(label=><th key={label} scope="col">{label}</th>)}</tr></thead><tbody>{data.entries.map(entry=><tr key={entry.id} className={selected===entry.id?'selected':''} onClick={()=>setSelected(entry.id)}><td>{stamp(entry.started_at)}</td><td>{{agent:"Agent",device:"设备 App",device_hook:"Hook",device_packet:"数据包",replay:"重放"}[entry.source||"agent"]||entry.source}</td><td><span className={`traffic-method method-${entry.method.toLowerCase()}`}>{entry.method}</span></td><td title={entry.host}>{entry.scheme==='https'&&<Icon name="lock" size={11}/>} {entry.host}</td><td><button title={entry.url} aria-pressed={selected===entry.id} className="traffic-row-select" onClick={()=>setSelected(entry.id)}>{entry.path}</button>{(entry.request_truncated||entry.response_truncated)&&<span className="traffic-cut">截断</span>}</td><td><span className={`traffic-status ${statusClass(entry)}`}>{statusText(entry)}</span></td><td title={entry.content_type}>{entry.content_type.split(';')[0].replace('application/','')||'—'}</td><td>{size(entry.response_bytes)}</td><td>{entry.duration_ms} ms</td><td><code title={entry.run_id}>{entry.run_id.slice(-8)}</code></td></tr>)}</tbody></table>{!data.entries.length&&<div className="traffic-empty"><Icon name="activity" size={28}/><strong>{loading?'正在读取流量…':search||method||status!=='all'?'没有符合筛选条件的流量':collection==='plaintext'?'等待 HTTP 明文请求':collection==='issues'?'暂无未完成或异常连接':collection==='diagnostics'?'暂无原始包或诊断记录':'等待服务端任务产生流量'}</strong><p>HTTP 直接解析，HTTPS 在任务 CA 受信任后解密。等待证书、握手失败及未完成连接可在「未完成 / 异常」查看；旧 TLS 密文不能事后变为明文。</p></div>}</div>
      <div className="traffic-pagination"><span>{data.total?offset+1:0}–{Math.min(offset+100,data.total)} 项，共 {data.total.toLocaleString()} 条</span><button className="button" disabled={offset===0} onClick={()=>setOffset(value=>Math.max(0,value-100))}>上一页</button><span>{page} / {pages}</span><button className="button" disabled={offset+100>=data.total} onClick={()=>setOffset(value=>value+100)}>下一页</button></div>
      <div className="traffic-detail-toolbar"><div className="segmented" aria-label="报文视图">{[['pretty','Pretty'],['raw','Raw'],['hex','Hex']].map(([value,label])=><button key={value} aria-pressed={view===value} className={view===value?'selected':''} onClick={()=>setView(value)}>{label}</button>)}</div><span>结构化报文重建 · 原文展示</span>{detail&&isHTTPPlaintext(detail)&&<div className="traffic-replay-actions"><button className="button" disabled={!replayAvailable(detail)} title={replayAvailable(detail)?'编辑并重放此请求':'请求不完整或不支持重放'} onClick={()=>setReplaying(detail)}><Icon name="refresh" size={14}/>重放请求</button><button className="button" disabled={attachBusy} onClick={()=>void attachReport()}><Icon name="file" size={14}/>{attachBusy?'关联中…':'加入任务报告'}</button><button className="button" onClick={()=>downloadPlaintext(detail)}><Icon name="download" size={14}/>下载 HTTP 明文</button></div>}</div>
      {attachError&&<p className="field-error traffic-replay-notice" role="alert">{attachError}</p>}
      {attachNotice&&<p className="traffic-replay-notice" role="status">{attachNotice}</p>}
      {detailError?<p className="field-error" role="alert">{detailError}</p>:detail?<><div className={`traffic-detail-state ${detail.request_truncated||detail.response_truncated||detail.state!=='completed'||detail.error?'incomplete':''}`}><Icon name={detail.state==='completed'&&!detail.error?'check':'info'} size={14}/>{detail.state==='running'?'请求进行中，正文将在结束后刷新':detail.state==='interrupted'?'服务中断，此条记录可能不完整':detail.error|| (detail.request_truncated||detail.response_truncated?'正文达到捕获上限，保留长度与 SHA256':isHTTPPlaintext(detail)?'HTTP 明文请求与响应已记录':'诊断记录，不代表已解密 HTTP')}<span>{detail.representation}</span></div><div className="traffic-inspection"><MessagePane key={`${detail.id}-request-${view}`} title="REQUEST" message={detail.request} firstLine={`${detail.method} ${detail.path} ${detail.request.protocol}`} view={view}/><MessagePane key={`${detail.id}-response-${view}`} title="RESPONSE" message={detail.response} firstLine={`${detail.response.protocol||'HTTP'} ${detail.status||'无响应'}`} view={view}/><aside className="traffic-inspector"><h2>INSPECTOR</h2><dl>{[['内容',isHTTPPlaintext(detail)?'HTTP 明文':detail.payload_kind||'诊断记录'],['来源',detail.source||'agent'],['Method',detail.method],['URL',detail.url],['请求协议',detail.request.protocol],['响应协议',detail.response.protocol||'—'],['Status',String(detail.status||'无响应')],['状态',detail.state],['Task',detail.task_id],['Run',detail.run_id],...(detail.replay_of?[['原始流量',detail.replay_of],['重放发起',detail.replay_actor||'user']]:[])].map(([label,value])=><div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl><details><summary>URL 参数（{safeSearchParams(detail.url).length}）</summary><pre>{safeSearchParams(detail.url).map(([key,value])=>`${key}: ${value}`).join('\n')||'无参数'}</pre></details><details><summary>请求 Headers（{Object.keys(detail.request.headers||{}).length}）</summary><pre>{headerText(detail.request)}</pre></details><details><summary>响应 Headers（{Object.keys(detail.response.headers||{}).length}）</summary><pre>{headerText(detail.response)}</pre></details><details><summary>完整性与指纹</summary><pre>{`请求 SHA256\n${detail.request.sha256||'尚无'}\n\n响应 SHA256\n${detail.response.sha256||'尚无'}\n\n${detail.error||'无传输错误'}`}</pre></details></aside></div></>:<div className="traffic-detail-empty">{selected?'正在读取报文…':'选择一条流量查看请求、响应和 Inspector。'}</div>}
    </section>
    {replaying&&<TrafficReplay key={replaying.id} detail={replaying} onClose={()=>setReplaying(null)} onReplayed={result=>{requestedFlow.current=result.id;setQuery('');setSearch('');setMethod('');setSource('');setRunId('');setStatus('all');setCollection('plaintext');setOffset(0);setRefresh(value=>value+1)}}/>}
    <details className="traffic-coverage"><summary>采集范围与完整性</summary><p>记录任务工具经代理发送的 HTTP/HTTPS，包含失败请求及重定向各跳。选定 App 可使用专用 VPN 经 ADB 接入本机：HTTP 进入报文审计，新任务默认先配置 CA 并验证信任，成功后解密 HTTPS；未完成信任准备时不回退转发密文，记录原因供重试。历史 TLS 密文与原始包仅在诊断视图保留，被动 Hook 单独记为观察。IPv6、非 DNS UDP/QUIC 会阻止并记录，不能声明已解密或完整协议覆盖。每侧正文保存前 2 MiB，完整读取时记录总长度与全文 SHA256；中断时指纹仅对应已读部分。Pretty 可解码 gzip；Raw 为结构化还原，Hex 展示捕获的正文，不代表原始 TCP/TLS 数据包。忽略代理的工具、远程 MCP、固定证书校验、自定义协议和外部设备流量不保证覆盖。WebSocket 等升级连接仅记录 HTTP 握手，保持隧道转发，不记录数据帧。Provider 与平台内部会话不采集，流量记录不自动认定漏洞。</p>{data.captures.filter(c=>c.error).map(c=><p key={c.id}>{c.run_id.slice(-8)}：{c.error}</p>)}</details>
  </>
}
