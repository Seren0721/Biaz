import { deviceDisplayName } from './deviceName'
import { useCallback, useEffect, useRef, useState } from 'react'
import { api } from './api'
import ResourcePanel from './ResourcePanel'
import DeviceEnvironmentSettings from './DeviceEnvironmentSettings'
import EmulatorManager from './EmulatorManager'
import FormDialog from './FormDialog'
import type {TaskSummary,Project} from './types'
import { Icon } from './Icon'
import { ActionButton, ConfirmDeviceDialog, IntegrationEmpty, IntegrationError, IntegrationHeading, IntegrationLoading } from './IntegrationUI'

export type Device = { provider?:string; instance_name?:string; name?:string; avd_name?:string; device_name?:string; serial: string; platform: 'android'; state: 'online' | 'offline' | 'unauthorized' | 'unknown'; model: string; android_version: string; emulator: boolean; root_status: 'root' | 'shell' | 'unknown'; registered: boolean }
export type Inventory = { adb_available: boolean; adb_error?: string; devices: Device[]; updated_at: string }
export type LocalEmulator = { name: string; running: boolean; serial?: string; state?: string; launching?: boolean; error?: string }
export type LocalEmulators = { available: boolean; error?: string; emulators: LocalEmulator[] }
const stateNames: Record<Device['state'], string> = { online: '在线', offline: '离线', unauthorized: '未授权', unknown: '状态未知' }
const errorText = (error: unknown) => error instanceof Error ? error.message : '请求失败，请重试'

export default function DevicesPage({projectId,taskId,readOnly=false,tasks=[],projects=[]}: {tasks?:TaskSummary[];projects?:Project[];projectId?:string;taskId?:string;readOnly?:boolean} = {}) {
 const context={...(projectId?{project_id:projectId}:{}),...(taskId?{task_id:taskId}:{})};const params=new URLSearchParams(context);const suffix=params.size?`?${params}`:''
  const [inventory, setInventory] = useState<Inventory>()
  const [emulators, setEmulators] = useState<LocalEmulators>()
  const [deviceError, setDeviceError] = useState('')
  const [emulatorError, setEmulatorError] = useState('')
  const [actionError, setActionError] = useState('')
  const [notice, setNotice] = useState('')
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [busy, setBusy] = useState('')
  const [confirmation, setConfirmation] = useState<Device>()
 const [deleting,setDeleting]=useState<Device>(),[deleteError,setDeleteError]=useState('')
 const mutationVersion=useRef(0)
 const [renaming,setRenaming]=useState<Device>(),[deviceName,setDeviceName]=useState(''),[renameError,setRenameError]=useState('')
  const active = useRef(false)
  const inFlight = useRef(false)
  const [autoDetect,setAutoDetect]=useState(()=>{try{return localStorage.getItem('baiz.autoDetectMuMu')==='true'}catch{return false}})
  const [detecting,setDetecting]=useState(false)
  const [detection,setDetection]=useState('')
  const detectingRef=useRef(false)
  const detectionGeneration=useRef(0)
  const refresh = useCallback(async () => {
    if (inFlight.current) return
    inFlight.current = true
    const version=mutationVersion.current
    if (active.current) setRefreshing(true)
    const results = await Promise.allSettled([api<Inventory>(`/api/devices${suffix}`), api<LocalEmulators>(`/api/devices/local-emulators${suffix}`)])
    if (active.current) {
      if (results[0].status === 'fulfilled' && version===mutationVersion.current) { setInventory(results[0].value); setDeviceError('') } else if(results[0].status==='rejected') setDeviceError(errorText(results[0].reason))
      if (results[1].status === 'fulfilled') { setEmulators(results[1].value); setEmulatorError('') } else setEmulatorError(errorText(results[1].reason))
      setLoading(false); setRefreshing(false)
    }
    inFlight.current = false
  }, [suffix])
  useEffect(() => { active.current = true; void refresh(); const timer = window.setInterval(() => void refresh(), 6000); return () => { active.current = false; clearInterval(timer) } }, [refresh])

  useEffect(()=>{
    const generation=++detectionGeneration.current
    if(!autoDetect||readOnly)return
    let stopped=false
    const controller=new AbortController()
    let timer:ReturnType<typeof setTimeout>
    async function detect(){
      if(stopped)return
      if(detectingRef.current){timer=setTimeout(()=>void detect(),1000);return}
      detectingRef.current=true;setDetecting(true)
      try{
        const result=await api<{instances:{name:string;serial?:string;status:string;error?:string}[]}>('/api/devices/discover-mumu',{},'POST',controller.signal)
        if(!stopped&&generation===detectionGeneration.current){
          const online=result.instances.filter(item=>['connected','already_connected'].includes(item.status))
          const failures=result.instances.filter(item=>item.status==='failed')
          setDetection('MuMu：'+online.length+' 台在线'+(failures.length?'；'+failures.map(item=>item.name+'：'+item.error).join('；'):result.instances.length===0?'，未发现实例':''))
          await refresh()
        }
      }catch(error){if(!stopped)setDetection(errorText(error))}
      finally{detectingRef.current=false;if(generation===detectionGeneration.current)setDetecting(false);if(!stopped)timer=setTimeout(()=>void detect(),15000)}
    }
    void detect()
    return()=>{stopped=true;controller.abort();clearTimeout(timer);setDetecting(false)}
  },[autoDetect,readOnly,refresh])

  async function register(device: Pick<Device,'serial'|'model'|'name'>) {
    setBusy(`register-${device.serial}`); setActionError(''); setNotice('')
    try {
      const result = await api<Device>(`/api/devices/${encodeURIComponent(device.serial)}/register`, {})
      if (active.current) { mutationVersion.current++;setInventory(previous => previous ? { ...previous, devices: previous.devices.map(item => item.serial === result.serial ? result : item) } : previous); setNotice(`已注册设备 ${deviceDisplayName(result)}`) }
    } catch (error) { if (active.current) setActionError(errorText(error)) }
    finally { if (active.current) setBusy('') }
  }
  async function changeRoot() {
    if (!confirmation) return
    const device = confirmation
    setBusy(`root-${device.serial}`); setActionError(''); setNotice('')
    try {
      const result = await api<Device>(`/api/devices/${encodeURIComponent(device.serial)}/root`, { ...context, unroot: device.root_status === 'root' })
      if (active.current) { mutationVersion.current++;setInventory(previous => previous ? { ...previous, devices: previous.devices.map(item => item.serial === result.serial ? result : item) } : previous); setNotice(`${deviceDisplayName(result)} 的 adbd 身份已核验：${result.root_status === 'root' ? 'Root' : result.root_status === 'shell' ? 'Shell' : '未知'}`) }
    } catch (error) { if (active.current) setActionError(errorText(error)) }
    finally { if (active.current) { setBusy(''); setConfirmation(undefined) } }
  }
  async function launch(emulator: LocalEmulator) {
    setBusy(`launch-${emulator.name}`); setActionError(''); setNotice('')
    try {
      const result = await api<{ name: string; status: string }>('/api/devices/local-emulators', {...context, name: emulator.name })
      if (active.current) {
        setNotice(result.status === 'running' ? `${result.name} 已在运行` : `${result.name} 启动请求已提交，请等待 ADB 上线`)
        setEmulators(previous => previous ? { ...previous, emulators: previous.emulators.map(item => item.name === emulator.name ? { ...item, launching: result.status === 'starting', running: result.status === 'running' } : item) } : previous)
      }
    } catch (error) { if (active.current) setActionError(errorText(error)) }
    finally { if (active.current) setBusy('') }
  }
  async function rename() {
   if(!renaming)return
   setBusy(`name-${renaming.serial}`);setRenameError('')
   try {const result=await api<Device>(`/api/devices/${encodeURIComponent(renaming.serial)}/name`,{name:deviceName.trim()});if(active.current){mutationVersion.current++;setInventory(previous=>previous?{...previous,devices:previous.devices.map(item=>item.serial===result.serial?{...item,name:result.name}:item)}:previous);setNotice(`设备已改名为 ${result.name}`);setRenaming(undefined)}}
   catch(error){if(active.current)setRenameError(errorText(error))}finally{if(active.current)setBusy('')}
  }
  async function removeDevice(){
   if(!deleting)return
   setBusy(`delete-${deleting.serial}`);setDeleteError('');setNotice('')
   try{const result=await api<{recovery_pending?:boolean}>(`/api/devices/${encodeURIComponent(deleting.serial)}`,{},'DELETE');if(active.current){mutationVersion.current++;setInventory(previous=>previous?{...previous,devices:previous.devices.flatMap(item=>item.serial!==deleting.serial?[item]:item.state==='offline'||item.state==='unknown'?[]:[{...item,registered:false,name:undefined}])}:previous);setNotice(`已删除设备注册：${deviceDisplayName(deleting)}。任务保留，可在任务中更换设备。${result.recovery_pending?'原设备环境待恢复，恢复记录已保留。':''}`);setDeleting(undefined);void refresh()}}catch(error){if(active.current)setDeleteError(errorText(error))}finally{if(active.current)setBusy('')}
  }
  const devices = inventory?.devices || []
  const registered=devices.filter(device=>device.registered),discovered=devices.filter(device=>!device.registered)
  function card(device:Device){return <article className="device-card" key={device.serial}>
   <div className="device-card-heading"><div className={`square-icon ${device.emulator?'teal':'violet'}`}><Icon name={device.emulator?'code':'phone'}/></div><div><h3>{deviceDisplayName(device)}</h3><span>{device.provider==='mumu'?'MuMu 模拟器':device.emulator?'Android 模拟器':'Android 真机'}{device.android_version?` · Android ${device.android_version}`:''}</span></div><span className={`device-state state-${device.state}`}><i/>{stateNames[device.state]}</span></div>
   <dl className="device-facts">{device.provider==='mumu'&&device.instance_name&&<div><dt>MuMu 实例名称</dt><dd>{device.instance_name}</dd></div>}{device.provider==='mumu'&&device.name&&<div><dt>Baiz 别名</dt><dd>{device.name}</dd></div>}<div><dt>{device.emulator?'镜像名称':'设备名称'}</dt><dd>{device.emulator?(device.avd_name||'未获取，设备上线后刷新'):(device.device_name||device.model||'未知')}</dd></div><div><dt>设备序列号</dt><dd><code>{device.serial}</code></dd></div><div><dt>设备型号</dt><dd>{device.model||'未知'}</dd></div><div><dt>adbd 身份</dt><dd>{device.root_status==='root'?'Root':device.root_status==='shell'?'Shell':'未知'}</dd></div></dl>
   {device.registered&&<DeviceEnvironmentSettings serial={device.serial} emulator={device.emulator} readOnly={readOnly}/>}
   <div className="device-card-footer"><span>{device.state==='unauthorized'?'请在设备上确认 USB 调试授权':device.state!=='online'?'等待设备上线':device.emulator?'操作前会重新核验模拟器身份':device.provider==='mumu'?'MuMu 权限在模拟器设置中管理':'真实手机不提供 Root 切换'}</span><div className="device-actions">{device.registered?<><ActionButton icon="edit" disabled={readOnly||!!busy} onClick={()=>{setRenaming(device);setDeviceName(deviceDisplayName(device));setRenameError('')}}>修改名称</ActionButton>{device.state==='online'&&device.emulator&&<ActionButton icon={device.root_status==='root'?'lock':'bolt'} disabled={readOnly||!!busy} onClick={()=>setConfirmation(device)}>{device.root_status==='root'?'取消 Root':'一键 Root'}</ActionButton>}<ActionButton icon="trash" className="danger" aria-label={`删除设备 ${deviceDisplayName(device)}`} disabled={readOnly||!!busy} onClick={()=>{setDeleting(device);setDeleteError('')}}>删除设备</ActionButton></>:<ActionButton icon="plus" disabled={readOnly||!!busy||device.state!=='online'} onClick={()=>void register(device)}>{busy===`register-${device.serial}`?'注册中…':'注册设备'}</ActionButton>}</div></div>
  </article>}
  return <>
    <IntegrationHeading eyebrow="DEVICES & EMULATORS" title="设备与模拟器" description="连接真机、安装 Android 模拟器，统一管理本机测试设备。" action={<ActionButton icon="refresh" disabled={refreshing || !!busy} onClick={() => void refresh()}>{refreshing ? '刷新中…' : '刷新设备'}</ActionButton>}/>
    {actionError && <IntegrationError>{actionError}</IntegrationError>}
    <div className="integration-capability"><div><label><input type="checkbox" role="switch" checked={autoDetect} disabled={readOnly} onChange={event=>{const enabled=event.target.checked;setAutoDetect(enabled);setDetection('');try{localStorage.setItem('baiz.autoDetectMuMu',String(enabled))}catch{/* Storage may be unavailable. */}}}/> 自动探测在线设备</label><p>开启后，在此页面每 15 秒探测并连接已运行的 MuMu 实例，连接后可在下方注册设备。设置保存在当前浏览器。</p>{autoDetect&&<p role="status">{detecting?'正在探测 MuMu…':detection||'等待探测'}</p>}</div></div>
    {notice && <div className="integration-notice" role="status"><Icon name="check" size={17}/>{notice}</div>}
    <EmulatorManager emulators={emulators} loading={loading} error={emulatorError} readOnly={readOnly} busy={!!busy} onLaunch={emulator=>void launch(emulator)} onRefresh={()=>void refresh()} registeredDevices={<section className="sdk-device-section" aria-label="已注册设备">
     <div className="sdk-list-heading"><h3>已注册设备</h3><span>{registered.length} 台设备</span></div>
     {deviceError&&<IntegrationError retry={()=>void refresh()}>{deviceError}</IntegrationError>}
     {inventory&&!inventory.adb_available&&<IntegrationError retry={()=>void refresh()}>{inventory.adb_error||'ADB 不可用，请安装 Android platform-tools，或配置 BAIZ_ADB_BIN。'}</IntegrationError>}
     {loading?<IntegrationLoading>正在读取已注册设备…</IntegrationLoading>:registered.length?<div className="device-grid">{registered.map(card)}</div>:<IntegrationEmpty icon="phone" title="还没有已注册设备">在下方发现列表注册真机或模拟器后，即可用于项目与任务。</IntegrationEmpty>}
    </section>} discoveredDevices={<section className="sdk-device-section" aria-label="发现的设备">
     <div className="sdk-list-heading"><h3>发现的设备</h3><span>{discovered.length} 台待注册</span></div>
     {deviceError&&<IntegrationError retry={()=>void refresh()}>{deviceError}</IntegrationError>}
     {loading?<IntegrationLoading>正在发现本机 ADB 设备…</IntegrationLoading>:discovered.length?<div className="avd-list">{discovered.map(device=><article className="avd-row" key={device.serial}>
      <div className={`square-icon ${device.emulator?'blue':'violet'}`}><Icon name={device.emulator?'code':'phone'}/></div>
      <div className="avd-info"><h3>{deviceDisplayName(device)}</h3><p>{device.serial}{device.android_version?` · Android ${device.android_version}`:''} · {device.root_status==='root'?'adbd Root':device.root_status==='shell'?'adbd Shell':'adbd 身份未知'}</p>{device.state!=='online'&&<p>{device.state==='unauthorized'?'请在设备上确认 USB 调试授权':'等待设备上线'}</p>}</div>
      <div className="sdk-avd-actions"><span className={device.state==='online'?'live-tag':'type-tag'}>{stateNames[device.state]}</span><ActionButton icon="plus" disabled={readOnly||!!busy||device.state!=='online'} onClick={()=>void register(device)}>{busy===`register-${device.serial}`?'注册中…':'注册设备'}</ActionButton></div>
     </article>)}</div>:<IntegrationEmpty icon="radar" title="暂无待注册设备">连接已开启 USB 调试的真机，或在上方启动本地模拟器。</IntegrationEmpty>}
    </section>} registeredSerials={registered.map(device=>device.serial)} onRegister={item=>{if(item.serial)void register(devices.find(device=>device.serial===item.serial)||{serial:item.serial,model:item.name})}}/>
    <div className="integration-capability"><Icon name="phone" size={20}/><div><strong>全局设备池</strong><p>连接真机或 Android 模拟器，为项目分配执行环境。注册设备后自动准备 CA、采集组件和授权；基础环境按设备管理，任务自动借用。</p></div><span className="live-tag">设备资源</span></div>
    <ResourcePanel projectId={projectId} taskId={taskId} tasks={tasks} projects={projects} devices={inventory?.devices||[]} readOnly={readOnly}/>
    <div className="integration-boundary"><Icon name="info" size={17}/><p>模拟器启动后需要注册才可用于项目任务。创建和删除 AVD 不会自动修改项目的执行设备；更换设备可在任务暂停、退出当前回合后重新选择，已有证据继续保留。</p></div>
    {deleting&&<FormDialog title="删除设备注册？" description="取消 Baiz 中的设备注册，设备数据与模拟器镜像继续保留。" busy={!!busy} onClose={()=>setDeleting(undefined)}><div className="modal-fields">{deleteError&&<IntegrationError>{deleteError}</IntegrationError>}<p>设备：<strong>{deviceDisplayName(deleting)}</strong></p><p className="field-hint">序列号：{deleting.serial}。历史任务保留原设备引用；新任务需选择已注册设备。关联运行与排队任务会暂停，任务、证据和文件全部保留；旧设备恢复记录保留，可在任务中更换设备。</p></div><div className="modal-footer"><ActionButton disabled={!!busy} onClick={()=>setDeleting(undefined)}>取消</ActionButton><ActionButton className="danger" icon="trash" disabled={!!busy} onClick={()=>void removeDevice()}>{busy?'删除中…':'确认删除注册'}</ActionButton></div></FormDialog>}
    {renaming&&<FormDialog title="修改设备名称" description="只修改 Baiz 中的显示名称，序列号、项目绑定和设备数据保持原值。" busy={busy.startsWith('name-')} onClose={()=>setRenaming(undefined)}><form onSubmit={event=>{event.preventDefault();void rename()}}><div className="modal-fields">{renameError&&<IntegrationError>{renameError}</IntegrationError>}<label>设备名称<input autoFocus aria-label="设备名称" required maxLength={64} value={deviceName} onChange={event=>setDeviceName(event.target.value)}/></label><p className="field-hint">序列号：{renaming.serial} · 支持中文，最多 64 个字符；离线设备也可改名。</p></div><div className="modal-footer"><ActionButton disabled={!!busy} onClick={()=>setRenaming(undefined)}>取消</ActionButton><ActionButton type="submit" className="primary" disabled={!!busy||!deviceName.trim()}>{busy?'保存中…':'保存名称'}</ActionButton></div></form></FormDialog>}
    {confirmation && <ConfirmDeviceDialog title={confirmation.root_status === 'root' ? '取消模拟器的 Root 身份？' : '将模拟器 adbd 切换为 Root？'} label={confirmation.root_status === 'root' ? '确认取消 Root' : '确认切换 Root'} busy={busy.startsWith('root-')} onCancel={() => setConfirmation(undefined)} onConfirm={() => void changeRoot()}><p>设备：<strong>{deviceDisplayName(confirmation)}</strong></p><p>这会重启该模拟器的 <code>adbd</code>，当前 ADB 连接和依赖它的调试操作会短暂中断。操作完成后会等待重连并核验实际身份。</p><p className="muted">仅适用于支持此能力的模拟器镜像；失败时展示真实原因，不会尝试破解或更换镜像。</p></ConfirmDeviceDialog>}
  </>
}
