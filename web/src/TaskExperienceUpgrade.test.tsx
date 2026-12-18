import {fireEvent,render,screen,waitFor} from '@testing-library/react'
import {afterEach,describe,expect,it,vi} from 'vitest'
import TaskSideQuestions from './TaskSideQuestions'
import TaskPreflightGate from './TaskPreflightGate'
import {findingValidationView,plainHumanText,taskValidationOverview} from './taskOutcome'
import type {Finding,Task} from './types'

const baseTask:Task={
 id:'task-exp',
 project_id:'proj-1',
 name:'App 体验验收',
 module:'both',
 entry:'https://api.example.test',
 client_entry:'sample:apk-1',
 goal:'全面验证客户端与服务端安全边界',
 status:'running',
 mode:'native',
 graph_version:1,
 nodes:[],
 events:[],
 evidence:[{id:'ev-1',title:'观察记录',kind:'validation_attempt',content:'真实观察',created_at:'2026-12-16T02:00:00Z'}],
 findings:[],
 report:'',
 messages:[],
 started_at:'2026-12-16T02:00:00Z',
 created_at:'2026-12-16T02:00:00Z',
 updated_at:'2026-12-16T02:02:00Z',
}

describe('Workbench experience upgrades',()=>{
 afterEach(()=>{vi.unstubAllGlobals();vi.restoreAllMocks()})

 it('sends side questions even without crypto.randomUUID and resets IME composition on blur',async()=>{
  const originalUUID=crypto.randomUUID
  Object.defineProperty(crypto,'randomUUID',{value:undefined,configurable:true})
  try{
   const counts:number[]=[]
   const fetcher=vi.fn(async(_url:RequestInfo|URL,init?:RequestInit)=>{
    if(init?.method==='POST'){
     const body=JSON.parse(String(init.body))
     return {ok:true,status:202,json:async()=>({id:'sq-1',request_id:body.request_id,question:body.question,answer:'正在核验第 3 项候选',status:'completed',snapshot_at:'2026-12-16T02:01:00Z',started_at:'2026-12-16T02:01:00Z'})} as Response
    }
    return {ok:true,status:200,json:async()=>[]} as Response
   })
   vi.stubGlobal('fetch',fetcher)
   render(<TaskSideQuestions taskId="task-exp" onCountChange={n=>counts.push(n)}/>)
   const input=screen.getByLabelText('追问内容')
   fireEvent.compositionStart(input)
   fireEvent.blur(input)
   fireEvent.change(input,{target:{value:'现在测到哪一步了？'}})
   fireEvent.keyDown(input,{key:'Enter'})
   expect(await screen.findByText('正在核验第 3 项候选')).toBeInTheDocument()
   expect(counts.at(-1)).toBe(1)
  }finally{
   Object.defineProperty(crypto,'randomUUID',{value:originalUUID,configurable:true})
  }
 })

 it('maps finding validation statuses cleanly without mislabeling unverified items as confirmed',()=>{
  const rawReproduced:Finding={id:'f-rep',title:'WebView 桥接调用',severity:'high',verdict:'unverified',description:'desc',evidence_ids:['ev-1']}
  const rawBlocked:Finding={id:'f-blk',title:'登录后订单越权',severity:'medium',verdict:'unverified',description:'desc',evidence_ids:['ev-1']}
  const rawExcluded:Finding={id:'f-exc',title:'公开配置读取',severity:'low',verdict:'unverified',description:'desc',evidence_ids:['ev-1']}
  const rawPromotedSrc:Finding={id:'f-src',title:'Token 外带候选',severity:'high',verdict:'unverified',description:'desc',evidence_ids:['ev-1']}
  const promotedConfirmed:Finding={id:'finding_abc',title:'确认凭证外带',severity:'high',verdict:'verified_dynamic',acceptance:'宿主验收提升；原始候选：f-src；验收条目指纹 abc',description:'desc',evidence_ids:['ev-1'],dynamic_validation:{status:'verified',detail:'独立闭环确认',evidence_ids:['ev-1']}}

  const task:Task={
   ...baseTask,
   findings:[rawReproduced,rawBlocked,rawExcluded,rawPromotedSrc,promotedConfirmed],
   validation:{
    status:'completed',
    agent_ready:true,
    candidates:[
     {finding_id:'f-rep',source_kind:'finding',title:'WebView 桥接调用',module:'reverse',severity:'high',priority:4,status:'reproduced',detail:'桥可调但未见敏感返回值',evidence_ids:['ev-1']},
     {finding_id:'f-blk',source_kind:'finding',title:'登录后订单越权',module:'backend',severity:'medium',priority:3,status:'blocked',detail:'缺少测试账号登录态',evidence_ids:[]},
     {finding_id:'f-exc',source_kind:'finding',title:'公开配置读取',module:'backend',severity:'low',priority:2,status:'not_reproduced',detail:'服务端正常校验拒绝',evidence_ids:['ev-1']},
     {finding_id:'intel-weak-1',source_kind:'intelligence',title:'弱信号线索',module:'validation',severity:'info',priority:1,status:'not_reproduced',detail:'仅内部常量',evidence_ids:['ev-1']},
    ],
   },
  }

  expect(findingValidationView(task,rawReproduced).badgeLabel).toBe('局部已复现 · 待危害闭环')
  expect(findingValidationView(task,rawReproduced).badgeValue).not.toBe('verified_dynamic')
  expect(findingValidationView(task,rawBlocked).badgeLabel).toBe('验证受阻')
  expect(findingValidationView(task,rawExcluded).badgeLabel).toBe('实测未复现')
  expect(findingValidationView(task,rawPromotedSrc).badgeLabel).toBe('已升格确认漏洞')
  expect(findingValidationView(task,promotedConfirmed).badgeValue).toBe('verified_dynamic')

  const overview=taskValidationOverview(task)!
  expect(overview.total).toBe(4)
  expect(overview.researchCandidates).toBe(1)
  expect(overview.confirmed).toBe(1)
  expect(overview.reproduced).toBe(1)
  expect(overview.blocked).toBe(1)
  expect(overview.notReproduced).toBe(2)
 })

 it('renders preflight readiness and triggers one-click device preparation',async()=>{
  const proceed=vi.fn()
  const fetcher=vi.fn(async(input:RequestInfo|URL)=>{
   const url=String(input)
   if(url.endsWith('/environment/prepare')){
    return {ok:true,status:200,json:async()=>({status:'ready'})} as Response
   }
   return {
    ok:true,status:200,json:async()=>({
     task_id:'task-exp',serial:'emulator-5554',device_online:true,device_required:true,
     ready:false,blocking:false,has_warnings:true,
     summary:'设备在线，建议先一键准备抓包环境。',
     checked_at:'2026-12-16T02:00:00Z',
     items:[
      {id:'provider',label:'模型连接配置',status:'ready',detail:'DeepSeek 已就绪'},
      {id:'capture',label:'抓包与证书环境',status:'warning',detail:'尚未预热设备助手与 VPN'},
     ],
    }),
   } as Response
  })
  vi.stubGlobal('fetch',fetcher)
  render(<TaskPreflightGate task={{...baseTask,status:'draft',device_serial:'emulator-5554'}} busy={false} confirmPending={true} onCancelConfirm={vi.fn()} onProceedStart={proceed}/>)
  expect(await screen.findByText('设备在线，建议先一键准备抓包环境。')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button',{name:'一键准备设备环境'}))
  await waitFor(()=>expect(fetcher).toHaveBeenCalledWith('/api/devices/emulator-5554/environment/prepare',expect.objectContaining({method:'POST'})))
  fireEvent.click(screen.getByRole('button',{name:'知晓限制，按降级模式继续启动'}))
  expect(proceed).toHaveBeenCalledTimes(1)
 })

 it('translates English status jargon and noisy IDs into concise plain Chinese text',()=>{
  const raw='后缀域白名单绕过仍为未验证断点（blocked），已核对 probe_event_bec9940765853c66560f1c94 与 attempt_7ac8e13a63a351adc238b932。未提交任何业务漏洞，findings=[]。'
  const clean=plainHumanText(raw,140)
  expect(clean).not.toMatch(/\bblocked\b/i)
  expect(clean).not.toMatch(/findings=\[\]/i)
  expect(clean).not.toMatch(/probe_event_|attempt_/)
  expect(clean).toContain('缺少前提条件')
  expect(clean).toContain('暂未发现可确认漏洞')
 })
})
