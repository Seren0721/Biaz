import type { TrafficDetail } from './TrafficPage'
export function encodeBody(text:string){const bytes=new TextEncoder().encode(text);let raw='';for(let i=0;i<bytes.length;i+=32768)raw+=String.fromCharCode(...bytes.subarray(i,i+32768));return btoa(raw)}
export function headerLines(headers:Record<string,string[]>){return Object.entries(headers||{}).flatMap(([key,values])=>values.map(value=>`${key}: ${value}`)).join('\r\n')}
export function requestBodyDraft(detail:TrafficDetail){const encoding=Object.entries(detail.request.headers||{}).find(([key])=>key.toLowerCase()==='content-encoding')?.[1]?.[0];try{if(encoding&&encoding!=='identity')throw Error();const bytes=Uint8Array.from(atob(detail.request.body_base64||''),c=>c.charCodeAt(0));return {format:'utf8',value:new TextDecoder('utf-8',{fatal:true}).decode(bytes)}}catch{return {format:'base64',value:detail.request.body_base64||''}}}
function requestTarget(detail:TrafficDetail){
 try{const parsed=new URL(detail.url);return `${parsed.pathname}${parsed.search}`}catch{return detail.path||'/'}
}
export function packetView(detail:TrafficDetail,side:'request'|'response'){
 const data=detail[side],start=side==='request'?`${detail.method} ${requestTarget(detail)} ${data.protocol}`:`${data.protocol} ${detail.status}`
 let body='';const encoding=Object.entries(data.headers||{}).find(([key])=>key.toLowerCase()==='content-encoding')?.[1]?.[0]
 try{if(encoding&&encoding!=='identity')throw Error();body=new TextDecoder('utf-8',{fatal:true}).decode(Uint8Array.from(atob(data.body_base64||''),c=>c.charCodeAt(0)))}catch{body=`[捕获正文 Base64]\r\n${data.body_base64||''}`}
 return `${start}\r\n${headerLines(data.headers)}\r\n\r\n${body}${data.trailers&&Object.keys(data.trailers).length?`\r\n\r\n[Trailers]\r\n${headerLines(data.trailers)}`:''}${data.truncated?'\r\n[正文已截断，仅含已捕获部分]':data.read_complete===false?'\r\n[正文读取未完成或完整性未知]':''}`
}
export function replayAvailable(detail:TrafficDetail){return (!detail.payload_kind||detail.payload_kind==='http_plaintext')&&detail.state==='completed'&&!['device_hook','device_packet'].includes(detail.source||'')&&!['CONNECT','TCP','PACKET'].includes(detail.method)&&detail.status!==101&&!detail.request.truncated&&detail.request.read_complete===true}
