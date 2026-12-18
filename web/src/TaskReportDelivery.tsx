import {useEffect,useState,type ReactNode} from 'react'
import Markdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import {ReportDownloadLinks,finalReportFiles} from './TaskReportFiles'
import {api} from './api'
import {Icon} from './Icon'
import type {Task} from './types'

const stages:Record<string,string>={preparing:'整理宿主事实与截图',writing:'报告 Agent 撰写中',exporting:'导出 Markdown 和 Word',completed:'已生成',fallback:'已使用宿主现有分析导出',failed:'生成未完成'}

function CurrentReportSummary({taskId, revision, running, published}: {taskId: string; revision: string; running: boolean; published: boolean}) {
 const [summary, setSummary] = useState<{markdown: string; matchesPublished: boolean}>()
 const [error, setError] = useState('')
 useEffect(() => {
  const controller = new AbortController()
  let timer: ReturnType<typeof setTimeout>
  async function load() {
   try {
    const response = await fetch(`/api/tasks/${encodeURIComponent(taskId)}/report/summary`, {cache: 'no-store', signal: controller.signal})
    if (!response.ok) throw new Error()
    const result = await response.json()
    if (result.task_id !== taskId || typeof result.markdown !== 'string') throw new Error()
    if (!controller.signal.aborted) {
     setSummary({markdown: result.markdown, matchesPublished: result.matches_published === true})
     setError('')
    }
   } catch {
    if (!controller.signal.aborted) setError('当前内审摘要读取失败。')
   } finally {
    if (running && !controller.signal.aborted) timer = setTimeout(load, 15000)
   }
  }
  void load()
  return () => { controller.abort(); clearTimeout(timer) }
 }, [taskId, revision, running])
 if (error) return <p className="field-error" role="alert">{error}</p>
 if (!summary) return published ? null : <p className="field-hint">正在读取内审摘要…</p>
 if (published && summary.matchesPublished) return null
 return <>
  <div className="markdown"><Markdown remarkPlugins={[remarkGfm]} skipHtml disallowedElements={['img']}>{summary.markdown}</Markdown></div>
  {published && <h3>上次导出的报告</h3>}
 </>
}

export function reportImageURL(task:Task,path:string){
 const relative=path.startsWith('screenshots/')?`result/${path}`:''
 if(!relative||!task.report_generation?.assets?.some(asset=>asset.path===relative))return ''
 return `/api/tasks/${encodeURIComponent(task.id)}/result-assets/${encodeURIComponent(path.slice('screenshots/'.length))}`
}
export default function TaskReportDelivery({task,busy=false,generate,cancel,knowledgeAction}:{task:Task;busy?:boolean;generate?:()=>Promise<unknown>;cancel?:()=>Promise<unknown>;knowledgeAction?:ReactNode}){
 const [supported,setSupported]=useState(false),[folderSupported,setFolderSupported]=useState(false),[opening,setOpening]=useState(false),[folderMessage,setFolderMessage]=useState(''),[folderError,setFolderError]=useState('')
 const [summarySupported, setSummarySupported] = useState(false)
 useEffect(()=>{let alive=true;void fetch('/api/runtime/status').then(r=>r.ok?r.json():null).then(v=>{if(alive){setSupported(v?.report_export===true);setFolderSupported(v?.open_result_directory===true);setSummarySupported(v?.report_summary===true)}}).catch(()=>{});return()=>{alive=false}},[])
 const job=task.report_generation,pending=!!job&&['preparing','writing','exporting'].includes(job.status)
 const published=finalReportFiles(task).length>0
 const showSummary = summarySupported && task.mode === 'native'
 async function openFolder(){
  setOpening(true);setFolderMessage('');setFolderError('')
  try{await api(`/api/tasks/${encodeURIComponent(task.id)}/result/open`,{});setFolderMessage('已打开本地 result 文件夹。')}
  catch(error){setFolderError(error instanceof Error?error.message:'无法打开文件夹')}
  finally{setOpening(false)}
 }
 const exportable=task.status==='completed'||task.status==='blocked'
 return <section aria-label="报告交付" className="report-delivery">
  <div className="report-delivery-toolbar"><p role="status" className={pending?'is-pending':''}>{job?stages[job.status]||job.status:task.status==='completed'?'可生成正式报告':task.status==='blocked'?'验证存在阻塞 · 可导出阶段正式报告':'等待任务收尾'}</p><div className="report-actions" role="group" aria-label="报告操作">
   {published&&<><ReportDownloadLinks task={task}/><button type="button" className="button" disabled={!folderSupported||opening} title={!folderSupported?'需要启用新版宿主的本地目录入口':undefined} onClick={()=>void openFolder()}><Icon name="folder" size={16}/>{opening?'正在打开…':'打开 result 文件夹'}</button></>}
   {supported&&generate&&exportable&&task.mode==='native'&&<button className={`button ${published?'':'primary'}`} disabled={busy||pending} onClick={()=>void generate()}><Icon name="refresh" size={16}/>{pending?'正在生成…':published?'重新生成报告':'生成 MD 与 Word'}</button>}
   {supported&&pending&&cancel&&<button className="button" onClick={()=>void cancel()}>取消报告生成</button>}
   {knowledgeAction}
  </div></div>
  {job?.error&&<p className={job.status === 'fallback' ? 'field-hint' : 'field-error'}>{job.error}。任务验收结论与原始证据保留。</p>}
  {!supported&&task.mode==='native'&&exportable&&!published&&<p className="field-hint">当前运行的宿主尚未提供新版报告导出；在下一次正常启动新版服务后可生成 MD 与 Word。</p>}
  {folderMessage&&<p role="status" className="field-hint">{folderMessage}</p>}{folderError&&<p role="alert" className="field-error">{folderError}</p>}
  {showSummary && <CurrentReportSummary key={task.id} taskId={task.id} revision={task.status === 'running' ? 'running' : task.updated_at} running={task.status === 'running'} published={published}/>}
  {published?<div className="markdown"><Markdown remarkPlugins={[remarkGfm]} components={{img:({src,alt})=>{const url=reportImageURL(task,typeof src==='string'?src:'');return url?<img src={url} alt={alt||'本任务截图'} loading="lazy"/>:null}}}>{task.report}</Markdown></div>:task.mode==='simulation'&&task.status==='completed'&&task.report?<div className="markdown"><Markdown remarkPlugins={[remarkGfm]}>{task.report}</Markdown></div>:<p className="report-final-empty">{pending?'最终报告正在整理，完成后在这里展示。':'最终报告尚未生成。'}</p>}
 </section>
}
