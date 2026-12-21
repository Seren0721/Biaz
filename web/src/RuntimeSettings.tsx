import {detectDefaultsProgress,type DefaultsProgress} from './defaultsProgress'
import ProviderFields from './ProviderFields'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { api } from './api'
import { Icon } from './Icon'
import RuntimeDefaults from './RuntimeDefaults'
import RuntimeLimitsSettings from './RuntimeLimitsSettings'
import TaskGuardControl from './TaskGuardControl'
import { ActionButton as Button, ConfirmDeviceDialog, IntegrationEmpty, IntegrationError, IntegrationPanel, navigateTabs } from './IntegrationUI'
export type RuntimeItem = {token?:string;environment?:Record<string,string>;auth_mode?:string;api_format?:string;vendor?:string;max_output_tokens?:number; id:string;name:string;enabled:boolean;builtin?:boolean;builtin_version?:number;optional?:boolean;base_url?:string;model?:string;context_window?:number;transport?:string;command?:string;args?:string[];url?:string;content?:string;source_path?:string;role?:string;subagent_only?:boolean;subagent_ids?:string[];mcp_ids?:string[];optional_mcp_ids?:string[];skill_ids?:string[];credential_configured?:boolean;environment_keys?:string[] }
export type RuntimeConfig = Record<'providers'|'mcp'|'skills'|'agents',RuntimeItem[]>
export type ExecutionSelection = {provider_id:string;agent_id:string;client_agent_id?:string;guard_enabled?:boolean;network:boolean}
type ToolStatus = {id:string;name:string;available:boolean;path?:string;diagnostic?:string}
export type DefaultsStatus = {tools_directory?:string;tools_directory_available?:boolean;tools_directory_error?:string;custom_tool_paths?:string[];version:number;seeded_at?:string;jadx_cli_ready:boolean;toolchain:{java_home?:string;uv?:string;tools:ToolStatus[]};items:{kind:string;id:string;name:string;role?:string;subagent_only?:boolean;optional?:boolean;installed:boolean;enabled?:boolean;builtin?:boolean;customized?:boolean;status:string;note?:string}[];warnings?:string[]}
type SeedReport = {version:number;jadx_cli_ready:boolean;retired?:string[];seeded:string[];upgraded?:string[];existing:string[];skipped:string[];warnings?:string[]}
export type DefaultsSyncResult = {report:SeedReport;status:DefaultsStatus}
const empty:RuntimeConfig={providers:[],mcp:[],skills:[],agents:[]}
const labels={providers:'模型 Provider',mcp:'MCP 工具',skills:'Skill 技能',agents:'Agent 角色'}
type Kind=keyof typeof labels
const fresh=():RuntimeItem=>({id:'',name:'',enabled:true,transport:'stdio',args:[],role:'specialist'})
// Older configuration responses may still carry deprecated bindings.
function unbound(item:RuntimeItem):RuntimeItem {
 const result={...item}
 delete result.token;delete result.environment;delete result.subagent_ids;delete result.mcp_ids;delete result.optional_mcp_ids;delete result.skill_ids
 return result
}
export default function RuntimeSettings(){
 const [config,setConfig]=useState(empty),[kind,setKind]=useState<Kind>('providers'),[draft,setDraft]=useState<RuntimeItem>(fresh),[editing,setEditing]=useState(false)
 const [environment,setEnvironment]=useState(''),[clearEnvironment,setClearEnvironment]=useState(false)
 const [token,setToken]=useState(''),[clearToken,setClearToken]=useState(false),[error,setError]=useState(''),[notice,setNotice]=useState(''),[busy,setBusy]=useState(false),[remove,setRemove]=useState<RuntimeItem>(),[loading,setLoading]=useState(true),[detecting,setDetecting]=useState(false)
 const [status,setStatus]=useState<{available:boolean;version:string;error:string;protocol:string;data_directory?:string}>()
 const initialized=useRef(false)
 const [checks,setChecks]=useState<{name:string;result:string}[]>()
 async function checkEnvironment(){setBusy(true);setChecks(undefined);setError('');try{setChecks(await api<{name:string;result:string}[]>('/api/runtime/environment-check',{}))}catch(e){setError('环境检测失败：'+(e as Error).message)}finally{setBusy(false)}}
 const [defaults,setDefaults]=useState<DefaultsStatus>()
 const [detection,setDetection]=useState<DefaultsProgress[]>([]),detectAbort=useRef<AbortController|undefined>(undefined)
 useEffect(()=>()=>detectAbort.current?.abort(),[])
 async function load(){setLoading(true);try{const results=await Promise.allSettled([api<RuntimeConfig>('/api/runtime/config'),api<typeof status>('/api/runtime/status'),api<DefaultsStatus>('/api/runtime/defaults')]);if(results[0].status==='fulfilled'){setConfig(results[0].value);if(!initialized.current){initialized.current=true;const saved=results[0].value.providers[0];if(saved)choose('providers',saved)}}else throw results[0].reason;if(results[1].status==='fulfilled')setStatus(results[1].value);if(results[2].status==='fulfilled')setDefaults(results[2].value)}catch(e){setError((e as Error).message)}finally{setLoading(false)}}
 async function detectDefaults(){
  setDetecting(true);setError('');setNotice('');setDetection([{phase:'scanning',message:'开始核对工具链和内置默认项…',completed:0,total:0}])
  const controller=new AbortController();detectAbort.current=controller
  try{
   const result=await detectDefaultsProgress(event=>setDetection(rows=>[...rows,event]),controller.signal)
   setDefaults(result.status)
   setNotice(result.report.upgraded?.length?`检测完成，已安装 ${result.report.seeded.length} 个缺失项，更新 ${result.report.upgraded.length} 个未修改的内置模板。`:result.report.seeded.length?`检测完成，已自动安装 ${result.report.seeded.length} 个缺失默认项。`:'检测完成，内置默认项均已安装。')
   await load()
  }catch(e){if(!controller.signal.aborted){setError((e as Error).message);setDetection(rows=>[...rows,{phase:'failed',message:(e as Error).message,completed:0,total:0}])}}
  finally{if(detectAbort.current===controller){detectAbort.current=undefined;setDetecting(false)}}
 }

 useEffect(()=>{void load()},[])
 function choose(next:Kind,item?:RuntimeItem){setKind(next);setDraft(item?{...unbound(item),source_path:''}:fresh());setEditing(!!item);setToken(item?.token||'');setEnvironment(item?.environment?JSON.stringify(item.environment,null,2):'');setClearEnvironment(false);setClearToken(false);setError('');setNotice('')}
 function update(patch:Partial<RuntimeItem>){setDraft({...draft,...patch})}
 async function save(event:FormEvent){event.preventDefault();setBusy(true);setError('');setNotice('');try{const saved=await api<RuntimeItem>(`/api/runtime/config/${kind}/${encodeURIComponent(draft.id)}`,{...unbound(draft),token:clearToken?'':token,clear_token:clearToken,...(kind==='mcp'?{...(environment.trim()?{environment:JSON.parse(environment)}:{}),clear_environment:clearEnvironment}:{})},'PUT');setDraft({...unbound(saved),source_path:''});setToken(saved.token||'');setEnvironment(saved.environment?JSON.stringify(saved.environment,null,2):'');setClearEnvironment(false);setClearToken(false);setNotice('配置已保存。新建任务时会固定一份快照。');await load();setEditing(true)}catch(e){setError((e as Error).message)}finally{setBusy(false)}}
 async function destroy(){if(!remove)return;setBusy(true);try{await api(`/api/runtime/config/${kind}/${remove.id}`,{},'DELETE');setRemove(undefined);choose(kind);await load()}catch(e){setError((e as Error).message);setRemove(undefined)}finally{setBusy(false)}}
 function editDefault(target:'agents'|'skills'|'mcp',id:string){const item=config[target].find(v=>v.id===id);if(!item)return;choose(target,item);requestAnimationFrame(()=>document.getElementById('runtime-config-editor')?.scrollIntoView?.({behavior:window.matchMedia?.('(prefers-reduced-motion: reduce)').matches?'instant':'smooth',block:'start'}))}

 return <>
  <IntegrationPanel title="BaizAgent 执行器" subtitle="新建任务统一使用 BaizAgent 执行">
   <div className="runtime-status">
    <div className={`square-icon ${status?.available ? 'teal' : 'amber'}`}><Icon name="code"/></div>
    <div>
     <strong>{status?.available ? status.version : loading ? '检测中…' : 'BaizAgent 尚不可用'}</strong>
     <p>{status?.available ? '原生 Agent · 模型直连 · 可取消和恢复' : status?.error || '正在读取执行器状态'}</p>
    </div>
    <div className="runtime-status-actions" role="group" aria-label="BaizAgent 执行器操作">
     <span className={status?.available ? 'live-tag' : 'type-tag'}>{status?.available ? '已就绪' : '待配置'}</span>
     <Button icon="refresh" disabled={loading || busy || detecting} onClick={() => void checkEnvironment()}>一键检测环境</Button>
    </div>
   </div>
  </IntegrationPanel>
  {status?.data_directory&&<p className="field-hint">配置数据库目录：<code>{status.data_directory}</code></p>}
  {checks&&<section aria-label="环境检测结果"><h3>本机工具版本</h3><ul>{checks.map(row=><li key={row.name}>{row.name}：{row.result}</li>)}</ul><p>本次仅检测，不安装工具，也不连接设备。设备端 Frida Server 版本在任务准备时与本机核对。</p></section>}
  <RuntimeLimitsSettings/>
  <RuntimeDefaults progress={detection} status={defaults} busy={loading||busy||detecting} onDetect={()=>void detectDefaults()} onEdit={editDefault} onStatusChange={setDefaults}/>
  <div className="runtime-tabs" role="tablist" aria-label="运行配置">{(Object.keys(labels) as Kind[]).map(key=><button role="tab" onKeyDown={navigateTabs} tabIndex={kind===key?0:-1} disabled={busy} aria-selected={kind===key} key={key} className={kind===key?'selected':''} onClick={()=>choose(key)}>{labels[key]}<span>{config[key].length}</span></button>)}</div>
  {error&&<IntegrationError>{error}</IntegrationError>}{notice&&<div role="status" className="runtime-notice"><Icon name="check"/>{notice}</div>}
  <div className="runtime-layout" id="runtime-config-editor"><IntegrationPanel title={labels[kind]} subtitle="本地工作空间共享的配置模板" action={<Button icon="plus" disabled={busy} onClick={()=>choose(kind)}>新增</Button>}>
   {config[kind].length?<div className="runtime-items">{config[kind].map(item=><button key={item.id} className={`runtime-item ${editing&&draft.id===item.id?'selected':''}`} onClick={()=>choose(kind,item)}><span className="runtime-item-top"><strong>{item.name}</strong><span className={item.enabled?'status-light':'runtime-off'}/></span><code>{kind==='providers'?item.model:item.id}</code>{(item.builtin||kind==='agents'||item.optional)&&<span className="runtime-item-badges">{item.builtin&&<span className="type-tag">内置 v{item.builtin_version||2}</span>}{kind==='agents'&&<span className="type-tag">{(item.role||'specialist')==='orchestrator'?'总览':'专家'}</span>}{kind==='agents'&&<span className="type-tag">{item.subagent_only?'仅任务内子 Agent':'AI 自主选择'}</span>}{item.optional&&<span className="type-tag">可选</span>}</span>}<span className="tiny muted">{item.enabled?'已启用':'已停用'}{item.credential_configured?' · 凭证已加密':''}</span></button>)}</div>:<IntegrationEmpty icon="settings" title="还没有配置">添加{labels[kind]}后，在创建任务时使用。</IntegrationEmpty>}

  </IntegrationPanel><IntegrationPanel title={`${editing?'编辑':'新增'}${labels[kind]}`} subtitle={kind==='providers'?'多服务商与多 API 协议的模型配置':kind==='mcp'?'启用后加入共享工具目录，由 AI 按需调用':kind==='skills'?'可编辑正文，或导入包含 SKILL.md 的本地目录':'定义职责与方法，AI 自主选择子 Agent、Skill 和 MCP'}>
  <form className="runtime-form" onSubmit={e=>void save(e)}><div className="runtime-two"><label>配置 ID<input value={draft.id} required disabled={editing||busy} pattern="[a-z](?:[a-z0-9_]|-){0,63}" placeholder="例如 mobile-audit" onChange={e=>update({id:e.target.value})}/></label><label>显示名称<input value={draft.name} required maxLength={160} onChange={e=>update({name:e.target.value})}/></label></div>
   {kind==='providers'&&<ProviderFields existingIds={config.providers.map(item=>item.id)} draft={draft} onChange={update} token={token} onToken={setToken} editing={editing} clearToken={clearToken} onClearToken={setClearToken}/>}
   {kind==='mcp'&&<><label>连接方式<select value={draft.transport} onChange={e=>update({transport:e.target.value})}><option value="stdio">stdio · 本地进程</option><option value="http">HTTP · 远程 MCP</option></select></label>{draft.transport==='stdio'?<><label>可执行程序<input value={draft.command||''} required placeholder="例如 /usr/local/bin/uvx" onChange={e=>update({command:e.target.value})}/></label><label>启动参数（每行一项）<textarea rows={4} value={(draft.args||[]).join('\n')} placeholder={'server-package\n--port\n8080'} onChange={e=>update({args:e.target.value.split('\n')})}/></label><label>环境变量 JSON（可选）<textarea rows={3} value={environment} placeholder={'{"SERVICE_TOKEN":"..."}'} onChange={e=>setEnvironment(e.target.value)}/><span className="field-hint">{draft.environment_keys?.length?`已加密：${draft.environment_keys.join('、')}；留空保留。`:'环境值加密保存，本机界面与任务 Agent 可读取完整原值。'}</span></label>{!!draft.environment_keys?.length&&<label className="runtime-check"><input type="checkbox" checked={clearEnvironment} onChange={e=>setClearEnvironment(e.target.checked)}/>清除已保存环境变量</label>}</>:<label>MCP URL<input type="url" required value={draft.url||''} placeholder="http://127.0.0.1:8000/mcp" onChange={e=>update({url:e.target.value})}/></label>}</>}
   {(kind==='mcp'&&draft.transport==='http')&&<><label>Bearer Token（可选）<input type="text" autoComplete="off" spellCheck={false} autoCapitalize="none" autoCorrect="off" value={token} placeholder={draft.credential_configured?'已加密保存；留空保留原凭证':'输入完整凭证'} onChange={e=>setToken(e.target.value)}/></label>{draft.credential_configured&&<label className="runtime-check"><input type="checkbox" checked={clearToken} onChange={e=>setClearToken(e.target.checked)}/>清除已保存的凭证</label>}<p className="field-hint">凭证加密保存，本机界面和任务 Agent 使用完整原值。</p></>}
   {(kind==='skills'||kind==='agents')&&<><label>本地导入路径（可选）<input value={draft.source_path||''} placeholder={kind==='skills'?'/absolute/path/to/skill-directory':'/absolute/path/to/agent.md'} onChange={e=>update({source_path:e.target.value})}/><span className="field-hint">保存时读取并复制内容，后续修改源文件不会影响已有任务。</span></label><label>{kind==='skills'?'SKILL.md 正文':'角色指令'}<textarea className="runtime-code" value={draft.content||''} required={!draft.source_path} rows={9} placeholder={kind==='skills'?'描述技能的触发条件、步骤与产出要求':'描述该角色的职责、方法与验收要求'} onChange={e=>update({content:e.target.value})}/></label></>}
   {kind==='agents'&&<>{draft.subagent_only&&<p className="runtime-policy-note"><strong>{draft.id==='guard-auditor'?'任务内隔离审计子 Agent':'任务内研究子 Agent'}</strong>{draft.id==='guard-auditor'?'通过受控工具按需委派，无 Shell、MCP 或目标访问权限；结果保存在执行历史。':'由主 Agent 按需调用，返回情报、组合推演和补证建议。'}创建任务时不作为主 Agent 选择。</p>}{draft.id==='guard-auditor'?<div className="runtime-policy-note"><strong>执行器限制工具权限</strong><p>只接收当前任务的宿主记录，不注册到共享工具的原生子线程；模型输出只解析为审计建议。</p></div>:<div className="runtime-policy-note"><strong>AI 自主选择能力</strong><p>自动提供全部已启用的 Agent、Skills 和 MCP，由 AI 根据任务选择和组合，无需逐项绑定。</p><span>当前可选：{config.agents.filter(item=>item.enabled&&item.id!==draft.id).length} 个子 Agent · {config.skills.filter(item=>item.enabled).length} 个 Skill · {config.mcp.filter(item=>item.enabled).length} 个 MCP</span></div>}<p className="runtime-policy-note">情报使用平台统一规则：技术资产、版本、接口与凭证均按原文登记和读取。</p><label>角色<select aria-label="角色" value={draft.role||'specialist'} onChange={e=>update({role:e.target.value})}><option value="specialist">专家 · 专项分析</option><option value="orchestrator">总览 · 路由与汇总</option></select><span className="field-hint">角色类型只表示职责。任何任务主 Agent 都可自主选择其他启用的角色协作。</span></label></>}
   <label className="runtime-check"><input type="checkbox" checked={draft.enabled} onChange={e=>update({enabled:e.target.checked})}/>启用此配置</label><div className="runtime-form-actions">{editing&&<Button type="button" disabled={busy} icon="trash" onClick={()=>setRemove(draft)}>删除</Button>}<Button type="submit" className="primary" disabled={busy} icon={busy?'clock':'check'}>{busy?'保存中…':'保存配置'}</Button></div>
  </form></IntegrationPanel></div>
  {remove&&<ConfirmDeviceDialog title="删除此配置？" label="确认删除" busy={busy} onCancel={()=>setRemove(undefined)} onConfirm={()=>void destroy()}><p>{remove.name} 将从配置列表中移除。已有任务保留创建时的配置快照，后续任务不能再选择它。</p></ConfirmDeviceDialog>}
 </>
}
export function TaskRuntimeFields({module,selection,onSelection,discovery=false}:{module:'backend'|'reverse'|'both';selection:ExecutionSelection;onSelection:(selection:ExecutionSelection)=>void;discovery?:boolean}){
 const [config,setConfig]=useState<RuntimeConfig>(empty),[error,setError]=useState(''),[loading,setLoading]=useState(true)
 useEffect(()=>{let active=true;api<RuntimeConfig>('/api/runtime/config').then(value=>{
  if(!['providers','agents','mcp','skills'].every(key=>Array.isArray(value[key as keyof RuntimeConfig])))throw new Error('运行配置响应无效，请刷新或检查服务状态')
  if(active)setConfig(value)
 }).catch(e=>{if(active)setError(e.message)}).finally(()=>{if(active)setLoading(false)});return()=>{active=false}},[])
 const customAgents=config.agents.filter(item=>item.enabled&&!item.builtin&&!item.subagent_only&&!['server-lead','client-lead'].includes(item.id))
 if(discovery)return <label>AI 入口归类（可选）<select disabled={loading} value={selection.provider_id} onChange={event=>onSelection({...selection,provider_id:event.target.value})}><option value="">仅本地采集</option>{config.providers.filter(item=>item.enabled&&item.credential_configured).map(item=><option key={item.id} value={item.id}>{item.name} · {item.model}</option>)}</select><span className="field-hint">选择后，结束采集时将候选来源地址发给该模型。不会发送路径或报文；建议由你确认。</span></label>
 const options=<>{['orchestrator','specialist'].map(role=><optgroup key={role} label={role==='orchestrator'?'自定义总览':'自定义专家'}>{customAgents.filter(item=>(item.role||'specialist')===role).map(item=><option key={item.id} value={item.id}>{item.name}</option>)}</optgroup>)}</>
 const primaryAgent=<label>{module==='reverse'?'客户端 Agent':'服务端 Agent'}<select value={selection.agent_id} onChange={event=>onSelection({...selection,agent_id:event.target.value})}><option value="">自动编排</option>{options}</select></label>
 const clientAgent=<label>客户端 Agent<select value={selection.client_agent_id||''} onChange={event=>onSelection({...selection,client_agent_id:event.target.value})}><option value="">自动编排</option>{options}</select></label>
 return <fieldset className="task-runtime-fields"><legend>BaizAgent 执行</legend>
  <p className="field-hint">内置 Agent 按测试方向自动配置，由 AI 按需调用角色、Skills 和 MCP。</p>
  <label>模型 Provider<select required disabled={loading} value={selection.provider_id} onChange={event=>onSelection({...selection,provider_id:event.target.value})}><option value="">{loading?'正在加载 Provider…':'请选择已配置的 Provider'}</option>{config.providers.filter(item=>item.enabled&&item.credential_configured).map(item=><option key={item.id} value={item.id}>{item.name} · {item.model}</option>)}</select></label>
  {!!customAgents.length&&<><div className={`task-agent-grid ${module==='both'?'two-directions':''}`}>{primaryAgent}{module==='both'&&clientAgent}</div><p className="field-hint">可选自定义主 Agent；保持自动编排时，平台使用该方向的内置总览。已启用的内置专家始终供 AI 按需选择。</p></>}
  <label className="runtime-check"><input type="checkbox" checked={selection.network} onChange={event=>onSelection({...selection,network:event.target.checked})}/>允许执行工具联网</label>
  <TaskGuardControl enabled={selection.guard_enabled!==false} onChange={enabled=>onSelection({...selection,guard_enabled:enabled})}/>
  <p className="field-hint">保存后显式启动或拖入统一队列。任务不设总时限，可手动取消。联网开关控制 Shell 工具；MCP 按自身配置连接。</p>
  {error&&<p role="alert" className="field-error">{error}</p>}{!loading&&!config.providers.some(item=>item.enabled&&item.credential_configured)&&<p className="field-hint">请先到「设置」添加 Provider 和凭证。</p>}
 </fieldset>
}
