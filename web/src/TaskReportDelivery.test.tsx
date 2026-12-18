import {fireEvent,render,screen,waitFor} from '@testing-library/react'
import {it,expect,vi} from 'vitest'
import TaskReportDelivery,{reportImageURL} from './TaskReportDelivery'
import type {Task,Finding} from './types'

const finding=(id:string,severity:string,verdict='verified_dynamic'):Finding=>({id,title:`${id}标题`,severity,verdict,description:`${id}简介`,evidence_ids:['proof'],analysis:{cause:`${id}详细成因`,impact:`${id}影响面`,remediation:`${id}修复`},dynamic_validation:{status:'verified',detail:'真实宿主观察',evidence_ids:['proof']}})
const files=[{id:'md',module:'host',run_id:'run',title:'成品',kind:'final',format:'markdown' as const,path:'result/final.md',source_path:'result/final.md',sha256:'a',bytes:100,status:'published' as const,created_at:''},{id:'word',module:'host',run_id:'run',title:'成品',kind:'final',format:'docx' as const,path:'result/final.docx',source_path:'result/final.docx',sha256:'b',bytes:200,status:'published' as const,created_at:''}]
const task:Task={id:'task-report',project_id:'project-report',name:'合成报告任务',module:'reverse',mode:'native',status:'completed',entry:'sample:test',goal:'合成检查',graph_version:1,nodes:[],events:[],evidence:[{id:'proof',module:'reverse',kind:'command',title:'宿主记录',content:'observed',created_at:''}],findings:[finding('high','high'),finding('low','low'),finding('pending','critical','unverified')],report:'# 历史报告\nINTEL-EXCLUDED\nLOCAL-KEY-EXCLUDED',messages:[],created_at:'',updated_at:''}

it('only shows a finished report, never candidate previews or historical analysis',()=>{
 vi.stubGlobal('fetch',vi.fn().mockResolvedValue({ok:true,json:async()=>({report_export:false})}))
 render(<TaskReportDelivery task={{...task,report_files:[{id:'old',module:'reverse',run_id:'run',title:'历史材料',kind:'analysis',path:'artifacts/old.md',source_path:'artifacts/old.md',sha256:'a',bytes:10,status:'agent_authored',created_at:''}]}}/>)
 expect(screen.getByText('最终报告尚未生成。')).toBeInTheDocument()
 for(const text of ['high标题','high简介','low标题','low影响面','pending标题','INTEL-EXCLUDED','LOCAL-KEY-EXCLUDED','历史材料'])expect(screen.queryByText(text)).not.toBeInTheDocument()
})
it('offers the host report job with visible progress and duplicate generation disabled',async()=>{
 vi.stubGlobal('fetch',vi.fn().mockResolvedValue({ok:true,json:async()=>({report_export:true})}));const generate=vi.fn().mockResolvedValue(undefined)
 const view=render(<TaskReportDelivery task={task} generate={generate}/>);fireEvent.click(await screen.findByRole('button',{name:'生成 MD 与 Word'}));expect(generate).toHaveBeenCalledOnce()
 const cancel=vi.fn().mockResolvedValue(undefined)
 view.rerender(<TaskReportDelivery task={{...task,report_generation:{id:'job',role_id:'report-writer',source_hash:'a',status:'writing',started_at:''}}} generate={generate} cancel={cancel}/>)
 await waitFor(()=>expect(screen.getByRole('button',{name:'正在生成…'})).toBeDisabled());expect(screen.getByRole('status')).toHaveTextContent('报告 Agent 撰写中')
 fireEvent.click(screen.getByRole('button',{name:'取消报告生成'}));expect(cancel).toHaveBeenCalledOnce()
})
it('renders only task manifest screenshots in a published report',()=>{
 vi.stubGlobal('fetch',vi.fn().mockResolvedValue({ok:true,json:async()=>({report_export:true})}))
 const published={...task,report_files:files,report:'# 正式报告\n![宿主截图](screenshots/own.png)\n![外部图片](https://outside.test/image.png)',report_generation:{id:'job',role_id:'report-writer',source_hash:'a',status:'completed',started_at:'',file_ids:['md','word'],assets:[{path:'result/screenshots/own.png',sha256:'a'}]}}
 render(<TaskReportDelivery task={published}/>)
 expect(screen.getByRole('img',{name:'宿主截图'})).toHaveAttribute('src','/api/tasks/task-report/result-assets/own.png');expect(screen.queryByRole('img',{name:'外部图片'})).not.toBeInTheDocument()
 expect(reportImageURL(published,'screenshots/foreign.png')).toBe('')
})

it('opens the derived result folder through the task endpoint',async()=>{
 const fetcher=vi.fn(async(input:RequestInfo|URL)=>({ok:true,json:async()=>String(input).endsWith('/api/runtime/status')?{report_export:true,open_result_directory:true}:{opened:true,path:'/managed/result'}}))
 vi.stubGlobal('fetch',fetcher)
 render(<TaskReportDelivery task={{...task,report_files:files,report:'# 成品报告',report_generation:{id:'job',role_id:'report-writer',source_hash:'a',status:'completed',started_at:'',file_ids:['md','word']}}}/>)
 const button=screen.getByRole('button',{name:'打开 result 文件夹'});await waitFor(()=>expect(button).toBeEnabled());fireEvent.click(button)
 expect(await screen.findByText('已打开本地 result 文件夹。')).toBeInTheDocument()
 expect(fetcher).toHaveBeenCalledWith('/api/tasks/task-report/result/open',expect.objectContaining({method:'POST',body:'{}'}))
 expect(screen.queryByText(/历史分析材料/)).not.toBeInTheDocument()
})

it('automatically shows current host observations for a blocked task without generating a report, while allowing manual export', async () => {
 const fetcher = vi.fn(async (input: RequestInfo | URL) => ({
  ok: true,
  json: async () => String(input).endsWith('/api/runtime/status')
   ? {report_export: true, report_summary: true}
   : {task_id: task.id, markdown: '已记录一项待确认观察'},
 }))
 vi.stubGlobal('fetch', fetcher)
 const generate = vi.fn().mockResolvedValue(undefined)
 render(<TaskReportDelivery task={{...task, status: 'blocked'}} generate={generate}/>)
 expect(await screen.findByText('已记录一项待确认观察')).toBeInTheDocument()
 expect(generate).not.toHaveBeenCalled()
 expect(fetcher.mock.calls.map(([path])=>String(path))).toEqual(['/api/runtime/status', '/api/tasks/task-report/report/summary'])
 fireEvent.click(await screen.findByRole('button', {name: '生成 MD 与 Word'}))
 expect(generate).toHaveBeenCalledOnce()
})

it('renders report tables as tables in the published report and the current summary', async () => {
 const table='| 项目 | 内容 |\n| --- | --- |\n| 应用名称 | 合成 \\| 应用 |'
 vi.stubGlobal('fetch',vi.fn(async (url:string)=>({ok:true,json:async()=>url.endsWith('/status')?{report_export:true,report_summary:true}:{task_id:task.id,markdown:`## 当前内审摘要\n${table}`,matches_published:false}})))
 render(<TaskReportDelivery task={{...task,report_files:files,report:`## 第一章 App 信息\n${table}`}}/>)
 await waitFor(()=>expect(screen.getAllByRole('table')).toHaveLength(2))
 for(const cell of ['项目','内容','应用名称','合成 | 应用'])expect(screen.getAllByText(cell)).toHaveLength(2)
})

it('distinguishes a changed summary from the last export and hides the duplicate once they match', async () => {
 let matches = false
 vi.stubGlobal('fetch', vi.fn(async (url: string) => ({
  ok: true,
  json: async () => url.endsWith('/status')
   ? {report_export: true, report_summary: true}
   : {task_id: task.id, markdown: '新增一项有证据的观察', matches_published: matches},
 })))
 const published = {...task, report_files: files, report: '已保存的文档正文'}
 const view = render(<TaskReportDelivery task={published}/>)
 expect(await screen.findByText('新增一项有证据的观察')).toBeInTheDocument()
 expect(screen.getByRole('heading', {name: '上次导出的报告'})).toBeInTheDocument()
 expect(screen.getByText('已保存的文档正文')).toBeInTheDocument()
 matches = true
 view.rerender(<TaskReportDelivery task={{...published, updated_at: 'new-export'}}/>)
 await waitFor(() => expect(screen.queryByText('新增一项有证据的观察')).not.toBeInTheDocument())
 expect(screen.queryByRole('heading', {name: '上次导出的报告'})).not.toBeInTheDocument()
})
