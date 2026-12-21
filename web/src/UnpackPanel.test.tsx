import {act,fireEvent,render,screen,waitFor} from '@testing-library/react'
import {afterEach,beforeEach,describe,expect,it,vi} from 'vitest'
import {sessionRole} from './executionHistory'
import UnpackPanel,{type UnpackMutate} from './UnpackPanel'
import type {Task} from './types'

const task:Task={packing_review:'发现 libjiagu.so（文件名为线索）',id:'t',project_id:'p',name:'packed',module:'reverse',entry:'sample:s',goal:'unpack',status:'paused',mode:'native',graph_version:1,nodes:[],events:[],evidence:[],findings:[],report:'',messages:[],created_at:'',updated_at:''}

function stubEmulators(body:unknown){
  const fetcher=vi.fn(async()=>new Response(JSON.stringify(body),{status:200,headers:{'Content-Type':'application/json'}}))
  vi.stubGlobal('fetch',fetcher)
  return fetcher
}

function mutateMock(){return vi.fn(async()=>undefined) as unknown as UnpackMutate}

beforeEach(()=>{stubEmulators({available:true,emulators:[{name:'Pixel_API_35',running:false}]})})
afterEach(()=>{vi.unstubAllGlobals();vi.restoreAllMocks()})

describe('unpack panel',()=>{
  it('offers unpack decisions and posts the selected strategy',async()=>{
    const mutate=mutateMock()
    render(<UnpackPanel task={task} busy="" mutate={mutate} onReviewOriginal={()=>{}}/>)
    expect(screen.getByText('发现疑似加固标记，任务尚未入队')).toBeInTheDocument()
    const existing=screen.getByRole('button',{name:'用本机模拟器脱壳'})
    await waitFor(()=>expect(existing).toBeEnabled())
    fireEvent.click(existing)
    expect(mutate).toHaveBeenCalledWith('unpack-t','/api/tasks/t/unpack',{strategy:'existing'},expect.stringContaining('本机模拟器'))
    fireEvent.click(screen.getByRole('button',{name:'新建模拟器并脱壳'}))
    expect(mutate).toHaveBeenCalledWith('unpack-t','/api/tasks/t/unpack',{strategy:'new'},expect.stringContaining('新建模拟器'))
    fireEvent.click(screen.getByRole('button',{name:'不脱壳，继续审查原包'}))
  })

  it('disables the local emulator choice when no AVD exists',async()=>{
    stubEmulators({available:true,emulators:[]})
    render(<UnpackPanel task={task} busy="" mutate={mutateMock()} onReviewOriginal={()=>{}}/>)
    await waitFor(()=>expect(screen.getByText('本机未发现可用 AVD，请改用新建模拟器。')).toBeInTheDocument())
    expect(screen.getByRole('button',{name:'用本机模拟器脱壳'})).toBeDisabled()
    expect(screen.getByRole('button',{name:'新建模拟器并脱壳'})).toBeEnabled()
  })

  it('keeps all decisions after a failure and shows the reason',()=>{
    render(<UnpackPanel task={{...task,unpack:{id:'u',strategy:'existing',status:'failed',error:'本机未发现 AVD'}}} busy="" mutate={mutateMock()} onReviewOriginal={()=>{}}/>)
    expect(screen.getByText(/上次脱壳失败：本机未发现 AVD/)).toBeInTheDocument()
    expect(screen.getByRole('button',{name:'不脱壳，继续审查原包'})).toBeEnabled()
    expect(screen.getByRole('button',{name:'新建模拟器并脱壳'})).toBeEnabled()
  })

  it('shows progress and can cancel an active unpack',()=>{
    const mutate=mutateMock()
    render(<UnpackPanel task={{...task,unpack:{id:'u',strategy:'new',status:'provisioning',stage:'下载系统镜像',sdk_job_id:'job-1'}}} busy="" mutate={mutate} onReviewOriginal={()=>{}}/>)
    expect(screen.getByText(/正在脱壳 · 准备模拟器/)).toBeInTheDocument()
    expect(screen.getByText(/下载系统镜像/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'取消脱壳'}))
    expect(mutate).toHaveBeenCalledWith('unpack-cancel-t','/api/tasks/t/unpack/cancel',{},expect.any(String))
  })

  it('reports the unpacked artifact and keeps dynamic install on the original',()=>{
    render(<UnpackPanel task={{...task,packing_review:'',status:'running',unpack:{id:'u',strategy:'existing',status:'completed',method:'zero_injection',artifact_sample_id:'sample-9',dex_files:['classes.dex','classes2.dex'],class_count:1234}}} busy="" mutate={mutateMock()} onReviewOriginal={()=>{}}/>)
    expect(screen.getByText(/脱壳完成 · 零注入内存 Dump/)).toBeInTheDocument()
    expect(screen.getByText(/sample:sample-9/)).toBeInTheDocument()
    expect(screen.getByText(/动态安装与流量验证仍使用原包/)).toBeInTheDocument()
  })

  it('streams live unpack logs while running and supports one-click collapse and expand',async()=>{
    const listeners=new Map<string,(event:MessageEvent)=>void>()
    const close=vi.fn()
    class MockEventSource{
      url:string
      onerror:(()=>void)|null=null
      constructor(url:string){this.url=url}
      addEventListener(type:string,cb:(event:MessageEvent)=>void){listeners.set(type,cb)}
      close=close
    }
    vi.stubGlobal('EventSource',MockEventSource)

    render(<UnpackPanel task={{...task,unpack:{
      id:'u-live',
      strategy:'existing',
      status:'running',
      stage:'脱壳 Agent · 执行命令：jadx -d jadx unpacked/dex/classes.dex',
      session_id:'unpack_run_1',
      dex_files:['classes.dex','classes2.dex'],
      class_count:512,
      started_at:'2026-12-18T16:40:00+08:00',
      logs:[
        {time:'2026-12-18T16:40:01+08:00',source:'host',level:'success',title:'零注入导出内存 DEX 完成',detail:'导出 2 个 DEX'},
        {time:'2026-12-18T16:40:02+08:00',source:'agent',level:'info',title:'执行命令',detail:'应由实时流接管以避免重复'},
      ],
    }}} busy="" mutate={mutateMock()} onReviewOriginal={()=>{}}/>)

    // Expanded by default while active
    const toggle=screen.getByRole('button',{name:/收起脱壳日志/})
    expect(toggle).toHaveAttribute('aria-expanded','true')
    expect(screen.getByText('零注入导出内存 DEX 完成')).toBeInTheDocument()
    expect(screen.getByText(/已产出 2 个 DEX（512 个类）/)).toBeInTheDocument()

    // Deliver live SSE agent events
    act(()=>{
      listeners.get('runtime')?.({data:JSON.stringify({id:1,kind:'tool.started',at:'2026-12-18T16:40:05+08:00',data:{id:'c1',name:'shell',arguments:{command:'jadx -d jadx unpacked/dex/classes.dex'}}})} as MessageEvent)
      listeners.get('runtime')?.({data:JSON.stringify({id:2,kind:'model.finished',at:'2026-12-18T16:40:06+08:00',data:{request_id:'r1',status:'completed',duration_ms:2400,usage:{total_tokens:3200,cached_input_tokens:2100}}})} as MessageEvent)
    })

    expect(screen.getByText('正在执行命令')).toBeInTheDocument()
    expect(screen.getByText('jadx -d jadx unpacked/dex/classes.dex')).toBeInTheDocument()
    expect(screen.getByText(/2\.4 秒 · 3,200 tokens · 缓存命中 2,100/)).toBeInTheDocument()
    // Persisted fallback agent row is hidden once live SSE rows arrive to avoid duplicates
    expect(screen.queryByText('应由实时流接管以避免重复')).not.toBeInTheDocument()

    // Collapse and re-expand with one click
    fireEvent.click(toggle)
    expect(screen.getByRole('button',{name:/展开脱壳日志/})).toHaveAttribute('aria-expanded','false')
    expect(screen.queryByRole('log')).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button',{name:/展开脱壳日志/}))
    expect(screen.getByRole('log')).toBeInTheDocument()
    expect(screen.getByText('正在执行命令')).toBeInTheDocument()
  })

  it('defaults completed unpack logs to collapsed and loads session history on expand',async()=>{
    const fetcher=vi.fn(async(url:string)=>{
      if(url.includes('/api/agent/sessions/unpack_run_9/events')){
        return new Response(JSON.stringify([
          {id:10,kind:'tool.completed',at:'2026-12-18T16:41:00+08:00',data:{call:{id:'c9',name:'shell',arguments:{command:'grep -rn LoginApi jadx/'}},result:{Text:'jadx/sources/com/demo/LoginApi.java',Error:false}}},
        ]),{status:200,headers:{'Content-Type':'application/json'}})
      }
      return new Response(JSON.stringify({available:true,emulators:[]}),{status:200,headers:{'Content-Type':'application/json'}})
    })
    vi.stubGlobal('fetch',fetcher)

    render(<UnpackPanel task={{...task,packing_review:'',status:'running',unpack:{
      id:'u-done',
      strategy:'existing',
      status:'completed',
      method:'zero_injection',
      session_id:'unpack_run_9',
      artifact_sample_id:'sample-9',
      dex_files:['classes.dex'],
      class_count:400,
      logs:[{time:'2026-12-18T16:40:50+08:00',source:'host',level:'success',title:'脱壳完成',detail:'已登记脱壳样本'}],
    }}} busy="" mutate={mutateMock()} onReviewOriginal={()=>{}}/>)

    expect(screen.queryByRole('log')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:/展开脱壳日志/}))
    await waitFor(()=>expect(screen.getByText('执行命令完成')).toBeInTheDocument())
    expect(screen.getByText(/grep -rn LoginApi jadx\//)).toBeInTheDocument()
    expect(screen.getByText('脱壳完成')).toBeInTheDocument()
    expect(sessionRole('app-unpack')).toBe('脱壳 Agent')
  })
})
