import type {Task} from './types'
export default function ValidationWaitingUser({task,busy,onMutate}:{task:Task;busy:boolean;onMutate:(path:string,body:unknown,message:string)=>Promise<unknown>}){
 const login=!task.goal_review||/登录|账号/.test(task.goal_review.summary)
 if(task.status!=='waiting_user')return null
 return <section className="panel" aria-label="验证等待人工登录"><header><h2>{login?'验证等待人工登录':'验证等待人工条件'}</h2><span className="type-tag">等待人工确认</span></header><p>{task.goal_review?.summary||task.validation?.login_gate?.reason||'宿主未取得本任务的登录准备，请在设备完成登录后确认。'}等待期间不调用验证模型，也不占用任务执行位置。</p>{login&&<p className="field-hint">请在任务设备上登录自有测试账号。若本次不提供登录态，可只继续无需登录的验证；依赖账号的候选由宿主保留为受阻。</p>}<div className="button-group"><button className="button primary" disabled={busy} onClick={()=>void onMutate(`/api/tasks/${task.id}/validation/login`,{decision:'confirmed'},'已记录人工登录确认，继续验证')}>{login?'我已在设备登录，继续验证':'条件已满足，继续验证'}</button>{login&&<button className="button" disabled={busy} onClick={()=>void onMutate(`/api/tasks/${task.id}/validation/login`,{decision:'continue_without_login'},'仅继续无需登录的验证，账号依赖项保持受阻')}>本次不提供登录态</button>}</div></section>
}
