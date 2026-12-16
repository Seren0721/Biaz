import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import TrafficPage, {isHTTPPlaintext, plaintextReport, type TrafficEntry, type TrafficDetail} from './TrafficPage'

const entry:TrafficEntry={id:'flow-1',project_id:'p',task_id:'t',queue_id:'q',run_id:'run-synthetic',module:'backend',started_at:'2026-10-20T09:00:00Z',method:'GET',url:'https://api.example.test/items?scope=own',host:'api.example.test',path:'/items?scope=own',scheme:'https',status:200,state:'completed',content_type:'application/json',duration_ms:35,request_bytes:0,response_bytes:16,request_truncated:false,response_truncated:false}
const message={protocol:'HTTP/1.1',headers:{},body_base64:'',bytes:0,truncated:false,sha256:'synthetic-sha',text:'',text_available:true}
const detail:TrafficDetail={...entry,request:{...message,headers:{Authorization:['Bearer target-raw-token'],Cookie:['account=A']}},response:{...message,protocol:'HTTP/2.0',headers:{'Content-Type':['application/json'],'Set-Cookie':['one=1','two=2']},body_base64:btoa('{"owner":"A"}'),text:'{"owner":"A"}',bytes:13},representation:'结构化重建，不是原始 TCP 字节流'}
function mockAPI(){const fetcher=vi.fn(async(path:string)=>({ok:true,json:async()=>path.startsWith('/api/traffic/flow-1?')?detail:{entries:[entry],captures:[{id:'capture-1',run_id:entry.run_id,status:'completed',recorded:1,failures:0,created_at:entry.started_at}],total:1,requests:12,plaintext:1,issues:2,diagnostics:9,failed:0,limit:100,offset:0,body_limit:2097152}} as Response));vi.stubGlobal('fetch',fetcher);return fetcher}

describe('traffic audit',()=>{
 it('shows original request/response data and switches Pretty, Raw and Hex views',async()=>{
  mockAPI();render(<TrafficPage projectId="p" taskId="t" tasks={[]}/>);
  expect(await screen.findByLabelText('REQUEST 报文内容')).toHaveTextContent('Bearer target-raw-token');expect(screen.getByLabelText('REQUEST 报文内容')).toHaveTextContent('account=A')
  expect(screen.getByLabelText('RESPONSE 报文内容')).toHaveTextContent('"owner": "A"');expect(screen.getByLabelText('RESPONSE 报文内容')).toHaveTextContent('Set-Cookie: one=1');expect(screen.getByLabelText('RESPONSE 报文内容')).toHaveTextContent('Set-Cookie: two=2')
  fireEvent.click(screen.getByRole('button',{name:'Raw'}));expect(screen.getByLabelText('RESPONSE 报文内容')).toHaveTextContent('{"owner":"A"}')
  fireEvent.click(screen.getByRole('button',{name:'Hex'}));expect(screen.getByLabelText('RESPONSE 报文内容')).toHaveTextContent('00000000 7b 22 6f 77')
  expect(screen.getByText('结构化报文重建 · 原文展示')).toBeInTheDocument()
 })

 it('scopes every query to project/task and sends method, status, URL and run filters',async()=>{
  const fetcher=mockAPI();render(<TrafficPage projectId="p" taskId="t" tasks={[]}/>);await screen.findByLabelText('REQUEST 报文内容')
  fireEvent.change(screen.getByLabelText('请求方法'),{target:{value:'POST'}})
  fireEvent.click(screen.getByRole('button',{name:'4xx'}))
  fireEvent.change(screen.getByLabelText('搜索流量'),{target:{value:'literal%value'}})
  await waitFor(()=>expect(fetcher.mock.calls.some(([path])=>{const query=new URL(path,'http://local').searchParams;return query.get('q')==='literal%value'&&query.get('method')==='POST'&&query.get('status')==='4xx'})).toBe(true))
  fireEvent.change(screen.getByLabelText('运行批次'),{target:{value:entry.run_id}})
  for(const [name,format] of [['导出 IP 包（PCAP）','pcap'],['导出流量索引','jsonl']]){
   const params=new URL((screen.getByRole('link',{name}) as HTMLAnchorElement).href).searchParams
   expect(Object.fromEntries(params)).toEqual({project_id:'p',task_id:'t',run_id:entry.run_id,format})
  }
  await waitFor(()=>expect(fetcher.mock.calls.some(([path])=>new URL(path,'http://local').searchParams.get('run_id')===entry.run_id)).toBe(true))
  for(const [path]of fetcher.mock.calls){const params=new URL(path,'http://local').searchParams;expect(params.get('project_id')).toBe('p');expect(params.get('task_id')).toBe('t')}
 })

 it('defaults to plaintext and separates capture problems and raw packet diagnostics',async()=>{
  const fetcher=mockAPI();render(<TrafficPage projectId="p" taskId="t" tasks={[]}/>);await screen.findByLabelText('REQUEST 报文内容')
  expect(fetcher.mock.calls.some(([path])=>new URL(path,'http://local').searchParams.get('view')==='plaintext')).toBe(true)
  expect(screen.getByText('条 HTTP 明文')).toBeInTheDocument();expect(screen.getByText('2 条未完成 / 异常')).toBeInTheDocument();expect(screen.getByText('9 条原始包 / 诊断')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button',{name:'未完成 / 异常'}))
  await waitFor(()=>expect(fetcher.mock.calls.some(([path])=>new URL(path,'http://local').searchParams.get('view')==='issues')).toBe(true))
  fireEvent.change(screen.getByLabelText('流量来源'),{target:{value:'device_packet'}})
  await waitFor(()=>expect(fetcher.mock.calls.some(([path])=>{const params=new URL(path,'http://local').searchParams;return params.get('view')==='diagnostics'&&params.get('source')==='device_packet'})).toBe(true))
  fireEvent.click(screen.getByRole('button',{name:'HTTP 明文'}))
  await waitFor(()=>{const lists=fetcher.mock.calls.filter(([path])=>path.startsWith('/api/traffic?'));const params=new URL(lists.at(-1)![0],'http://local').searchParams;expect(params.get('view')).toBe('plaintext');expect(params.has('source')).toBe(false)})
 })

 it('exports readable HTTP headers and body and never labels ciphertext or Hook observations plaintext',()=>{
  const text=plaintextReport(detail)
  expect(text).toContain('Authorization: Bearer target-raw-token');expect(text).toContain('Cookie: account=A');expect(text).toContain('{"owner":"A"}')
  expect(isHTTPPlaintext(detail)).toBe(true)
  for(const item of [{...detail,state:'opaque'},{...detail,source:'device_packet'},{...detail,source:'device_hook'},{...detail,payload_kind:'capture_failure'}])expect(isHTTPPlaintext(item)).toBe(false)
 })

 it('clears old packets when the project changes and ignores late old responses',async()=>{
  let resolveOld:(value:Response)=>void=()=>{}
  vi.stubGlobal('fetch',vi.fn((path:string)=>path.includes('project_id=p&')?new Promise<Response>(resolve=>{resolveOld=resolve}):Promise.resolve({ok:true,json:async()=>({entries:[],captures:[],total:0,requests:0,failed:0})} as Response)))
  const {rerender}=render(<TrafficPage projectId="p" taskId="t" tasks={[]}/>);
  rerender(<TrafficPage projectId="other" taskId="" tasks={[]}/>);
  await screen.findByText('等待 HTTP 明文请求')
  resolveOld({ok:true,json:async()=>({entries:[entry],captures:[],total:1,requests:1,failed:0})} as Response)
  await waitFor(()=>expect(screen.queryByTitle(entry.url)).not.toBeInTheDocument())
 })

 it('renders packet diagnostics with empty or bare IPv6 URLs without crashing',async()=>{
  const packetEntry:TrafficEntry={...entry,id:'flow-ipv6',source:'device_packet',payload_kind:'diagnostic',method:'PACKET',url:'packet://fd77::2/',host:'fd77::2',path:'/',scheme:'packet',state:'unsupported_ipv6'}
  const packetDetail:TrafficDetail={...detail,...packetEntry,url:''}
  vi.stubGlobal('fetch',vi.fn(async(path:string)=>({ok:true,json:async()=>path.startsWith('/api/traffic/flow-ipv6?')?packetDetail:{entries:[packetEntry],captures:[],total:1,requests:1,failed:0,limit:100,offset:0,body_limit:2097152}} as Response)))
  render(<TrafficPage projectId="p" taskId="t" tasks={[]}/>)
  expect(await screen.findByText('URL 参数（0）')).toBeInTheDocument()
  expect(plaintextReport(packetDetail)).toContain('PACKET /')
 })
})
