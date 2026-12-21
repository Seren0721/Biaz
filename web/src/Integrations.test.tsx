import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import App from './App'
import DevicesPage, { type Device, type Inventory } from './DevicesPage'
import StorePage, { type DownloadJob } from './StorePage'
import { emptyState, type Sample, type State } from './types'
import { defaultTaskGoals } from './taskGoals'

const emulator: Device = { serial: 'emulator-5554', platform: 'android', state: 'online', model: 'Pixel Synthetic', android_version: '15', emulator: true, root_status: 'shell', registered: true }
const inventory = (devices: Device[]): Inventory => ({ adb_available: true, devices, updated_at: '2026-10-19T00:00:00Z' })
const sample: Sample = { id: 'downloaded-sample', name: 'synthetic.apk', platform: 'android', size: 123, sha256: 'synthetic-sha256', source: 'wandoujia', created_at: '2026-10-19T00:00:00Z' }
const job: DownloadJob = { id: 'download-1', ref: 'com.example.synthetic', status: 'queued', bytes_received: 0, total_bytes: 0, created_at: sample.created_at, updated_at: sample.created_at }
const completedJob: DownloadJob = { ...job, status: 'completed', sample_id: sample.id, sample, bytes_received: 123, total_bytes: 123 }
const project = { device_serial:'emulator-5554', id: 'sample-project', name: '样本项目', description: '', scope: ['https://api.example.test'], created_at: sample.created_at }
const json = (body: unknown, status = 200) => ({ ok: status < 400, status, json: async () => body }) as Response
function deviceAPI(devices = [emulator], handler?: (path: string, init?: RequestInit) => Response | undefined) {
  const fetchMock = vi.fn(async (path: string, init?: RequestInit) => handler?.(path, init) ?? (path === '/api/devices' ? json(inventory(devices)) : json({ available: true, emulators: [{ name: 'Pixel_API_35', running: false }] })))
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

async function showDeviceActions(){
 await waitFor(()=>expect(screen.getByRole('button',{name:'修改名称'})).toBeEnabled())
}

describe('real device integration controls with a fake API', () => {
  it.each(['disable','unmount','readOnly'])('aborts pending discovery on %s',async(mode)=>{
    let signal:AbortSignal|undefined
    vi.stubGlobal('fetch',vi.fn(async(path:string,init?:RequestInit)=>{
      if(path==='/api/devices/discover-mumu')return new Promise<Response>((_resolve,reject)=>{
        signal=init?.signal as AbortSignal
        signal.addEventListener('abort',()=>reject(new DOMException('Aborted','AbortError')),{once:true})
      })
      return path==='/api/devices'?json(inventory([])):json({available:true,emulators:[]})
    }))
    const view=render(<DevicesPage/>)
    fireEvent.click(screen.getByRole('switch',{name:'自动探测在线设备'}))
    await waitFor(()=>expect(signal).toBeDefined())
    if(mode==='disable')fireEvent.click(screen.getByRole('switch',{name:'自动探测在线设备'}))
    else if(mode==='unmount')view.unmount()
    else view.rerender(<DevicesPage readOnly/>)
    await act(async()=>{})
    expect(signal?.aborted).toBe(true)
    expect(screen.queryByText(/无法连接 Baiz 后端/)).not.toBeInTheDocument()
  })
  it('connects MuMu only after enabling detection and stops when disabled', async () => {
    vi.useFakeTimers()
    const fetchMock=deviceAPI([],path=>path==='/api/devices/discover-mumu'?json({instances:[]}):undefined)
    render(<DevicesPage/>)
    await act(async()=>{})
    expect(fetchMock.mock.calls.some(([path])=>path==='/api/devices/discover-mumu')).toBe(false)
    fireEvent.click(screen.getByRole('switch',{name:'自动探测在线设备'}))
    await act(async()=>{})
    expect(fetchMock.mock.calls.filter(([path])=>path==='/api/devices/discover-mumu')).toHaveLength(1)
    expect(localStorage.getItem('baiz.autoDetectMuMu')).toBe('true')
    await act(async()=>{await vi.advanceTimersByTimeAsync(15000)})
    expect(fetchMock.mock.calls.filter(([path])=>path==='/api/devices/discover-mumu')).toHaveLength(2)
    fireEvent.click(screen.getByRole('switch',{name:'自动探测在线设备'}))
    await act(async()=>{await vi.advanceTimersByTimeAsync(30000)})
    expect(fetchMock.mock.calls.filter(([path])=>path==='/api/devices/discover-mumu')).toHaveLength(2)
    expect(localStorage.getItem('baiz.autoDetectMuMu')).toBe('false')
  })
  it('only discovers devices on mount and requires confirmation before root', async () => {
    const fetchMock = deviceAPI([emulator], path => path.endsWith('/root') ? json({ ...emulator, root_status: 'root' }) : undefined)
    render(<DevicesPage/>)
    await screen.findByRole('heading',{name:'Pixel Synthetic'})
    expect(fetchMock.mock.calls.every(([, init]) => !init?.method)).toBe(true)
    await showDeviceActions();fireEvent.click(screen.getByRole('button', { name: '一键 Root' }))
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText(/这会重启/)).toHaveTextContent('adbd')
    expect(fetchMock.mock.calls.some(([path]) => path.endsWith('/root'))).toBe(false)
    fireEvent.click(within(dialog).getByRole('button', { name: '确认切换 Root' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith('/api/devices/emulator-5554/root', expect.objectContaining({ method: 'POST', body: '{"unroot":false}' })))
    await showDeviceActions();await screen.findByRole('button', { name: '取消 Root' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('sends unroot only after an explicit confirmation', async () => {
    const rooted: Device = { ...emulator, root_status: 'root' }
    const fetchMock = deviceAPI([rooted], path => path.endsWith('/root') ? json(emulator) : undefined)
    render(<DevicesPage/>)
    await showDeviceActions();fireEvent.click(await screen.findByRole('button', { name: '取消 Root' }))
    fireEvent.click(screen.getByRole('button', { name: '确认取消 Root' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith('/api/devices/emulator-5554/root', expect.objectContaining({ body: '{"unroot":true}' })))
    await showDeviceActions();await screen.findByRole('button', { name: '一键 Root' })
  })

  it('never offers root on physical, offline or unauthorized devices', async () => {
    deviceAPI([{ ...emulator, serial: 'physical-1', model: 'Physical', emulator: false }, { ...emulator, serial: 'emulator-offline', model: 'Offline', state: 'offline' }, { ...emulator, serial: 'unauthorized-1', model: 'Unauthorized', state: 'unauthorized' }])
    render(<DevicesPage/>)
    await screen.findByRole('heading',{name:'Physical'})
    expect(screen.queryByRole('button', { name: /Root/ })).not.toBeInTheDocument()
    expect(screen.getByText('真实手机不提供 Root 切换')).toBeInTheDocument()
  })

  it('registers an online emulator before exposing root controls', async () => {
    const fetchMock = deviceAPI([{ ...emulator, registered: false }], path => path.endsWith('/register') ? json(emulator) : undefined)
    render(<DevicesPage/>)
    await screen.findByRole('heading',{name:'Pixel Synthetic'})
    expect(screen.queryByRole('button', { name: '一键 Root' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: '注册设备' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith('/api/devices/emulator-5554/register', expect.objectContaining({ method: 'POST', body: '{}' })))
    await showDeviceActions();await screen.findByRole('button', { name: '一键 Root' })
  })

  it('surfaces actual adb and SDK errors instead of a fabricated device list', async () => {
    vi.stubGlobal('fetch', vi.fn(async (path: string) => json(path === '/api/devices' ? { adb_available: false, adb_error: '找不到测试 ADB 可执行文件', devices: [], updated_at: '' } : { available: false, error: '测试 SDK 目录不存在', emulators: [] })))
    render(<DevicesPage/>)
    await screen.findByText('找不到测试 ADB 可执行文件')
    expect(screen.getByText('测试 SDK 目录不存在')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Root/ })).not.toBeInTheDocument()
  })

  it('only launches the AVD selected by an explicit click', async () => {
    const fetchMock = deviceAPI([emulator], (path, init) => path === '/api/devices/local-emulators' && init?.method === 'POST' ? json({ name: 'Pixel_API_35', status: 'starting' }, 202) : undefined)
    render(<DevicesPage/>)
    fireEvent.click(await screen.findByRole('button', { name: '启动 AVD' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith('/api/devices/local-emulators', expect.objectContaining({ method: 'POST', body: '{"name":"Pixel_API_35"}' })))
    expect(screen.getByText('启动中')).toBeInTheDocument()
  })

  it('preserves the observed shell identity when root fails', async () => {
    deviceAPI([emulator], path => path.endsWith('/root') ? json({ error: '测试镜像不支持 adb root' }, 409) : undefined)
    render(<DevicesPage/>)
    await showDeviceActions();fireEvent.click(await screen.findByRole('button', { name: '一键 Root' }))
    fireEvent.click(screen.getByRole('button', { name: '确认切换 Root' }))
    await screen.findByText('测试镜像不支持 adb root')
    expect(screen.getByText('Shell')).toBeInTheDocument()
    await showDeviceActions();expect(screen.getByRole('button', { name: '一键 Root' })).toBeEnabled()
  })

  it('stops discovery polling when the device page unmounts', async () => {
    vi.useFakeTimers()
    const fetchMock = deviceAPI()
    let unmount!: () => void
    await act(async () => { unmount = render(<DevicesPage/>).unmount; await Promise.resolve() })
    await act(async () => { await vi.advanceTimersByTimeAsync(6100) })
    const before = fetchMock.mock.calls.length
    expect(fetchMock.mock.calls.filter(([path])=>path==='/api/devices'||path==='/api/devices/local-emulators').length).toBe(4)
    unmount()
    await act(async () => { await vi.advanceTimersByTimeAsync(12000) })
    expect(fetchMock.mock.calls.length).toBe(before)
  })
})

describe('application store with fake network responses', () => {
  it('never searches on entry and uses the icon proxy after an explicit search', async () => {
    const fetchMock = vi.fn(async (path: string) => path.startsWith('/api/appstore/wandoujia/search') ? json({ results: [{ app_id: '123', package: job.ref, name: '合成应用', version_name: '1.0', icon: 'https://icon.example.test/logo.png', detail_url: 'https://www.wandoujia.com/apps/123' }] }) : json({ jobs: [] }))
    vi.stubGlobal('fetch', fetchMock)
    render(<StorePage onCreateTask={vi.fn()}/>)
    await screen.findByText('还没有下载记录')
    expect(fetchMock.mock.calls).toEqual([['/api/appstore/downloads', { cache: 'no-store' }]])
    fireEvent.change(screen.getByLabelText('应用关键词'), { target: { value: '合成应用' } })
    fireEvent.click(screen.getByRole('button', { name: '搜索应用' }))
    await screen.findByText('合成应用')
    expect(fetchMock).toHaveBeenCalledWith(`/api/appstore/wandoujia/search?q=${encodeURIComponent('合成应用')}`, { cache: 'no-store' })
    const image = document.querySelector('.store-app-icon img')!
    expect(image).toHaveAttribute('src', `/api/appstore/wandoujia/icon?url=${encodeURIComponent('https://icon.example.test/logo.png')}`)
    fireEvent.error(image)
    expect(document.querySelector('.store-app-icon img')).not.toBeInTheDocument()
  })

  it('looks up a package, downloads asynchronously and cancels the returned job', async () => {
    const fetchMock = vi.fn(async (path: string) => path.startsWith('/api/appstore/wandoujia/lookup') ? json({ app: { package: job.ref, name: '解析应用', version_code: '42' } }) : path === '/api/appstore/wandoujia/download' ? json({ job }, 202) : path.endsWith('/cancel') ? json({ job: { ...job, status: 'cancelled' } }) : json({ jobs: [] }))
    vi.stubGlobal('fetch', fetchMock)
    render(<StorePage onCreateTask={vi.fn()}/>)
    fireEvent.click(screen.getByRole('button', { name: '包名 / 链接解析' }))
    fireEvent.change(screen.getByLabelText('包名或豌豆荚应用页链接'), { target: { value: job.ref } })
    fireEvent.click(screen.getByRole('button', { name: '解析应用' }))
    await screen.findByRole('heading', { name: '解析应用' })
    fireEvent.click(screen.getByRole('button', { name: '下载入库' }))
    await screen.findByText('等待下载')
    expect(fetchMock).toHaveBeenCalledWith('/api/appstore/wandoujia/download', expect.objectContaining({ method: 'POST', body: JSON.stringify({ ref: job.ref }) }))
    expect(screen.getByRole('progressbar')).not.toHaveAttribute('value')
    fireEvent.click(screen.getByRole('button', { name: `取消下载 ${job.ref}` }))
    await screen.findByText('已取消')
    expect(fetchMock).toHaveBeenCalledWith('/api/appstore/downloads/download-1/cancel', expect.objectContaining({ method: 'POST', body: '{}' }))
  })

  it('polls pending jobs, reports successful sample ingestion, and stops polling on exit', async () => {
    vi.useFakeTimers()
    const onSamplesChanged = vi.fn()
    const onCreateTask = vi.fn()
    let reads = 0
    const fetchMock = vi.fn(async () => json({ jobs: [++reads === 1 ? job : completedJob] }))
    vi.stubGlobal('fetch', fetchMock)
    let unmount!: () => void
    await act(async () => { unmount = render(<StorePage onCreateTask={onCreateTask} onSamplesChanged={onSamplesChanged}/>).unmount; await Promise.resolve() })
    expect(screen.getByText('等待下载')).toBeInTheDocument()
    await act(async () => { await vi.advanceTimersByTimeAsync(1900) })
    expect(screen.getByText('已入样本库')).toBeInTheDocument()
    expect(onSamplesChanged).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: '以此样本创建任务' }))
    expect(onCreateTask).toHaveBeenCalledWith(sample.id, sample.name)
    unmount()
    const before = fetchMock.mock.calls.length
    await act(async () => { await vi.advanceTimersByTimeAsync(4000) })
    expect(fetchMock.mock.calls.length).toBe(before)
  })

  it('shows actual search failures with no invented results', async () => {
    vi.stubGlobal('fetch', vi.fn(async (path: string) => path.startsWith('/api/appstore/wandoujia/search') ? json({ error: '合成网络错误：商店暂不可用' }, 502) : json({ jobs: [] })))
    render(<StorePage onCreateTask={vi.fn()}/>)
    fireEvent.change(screen.getByLabelText('应用关键词'), { target: { value: '失败测试' } })
    fireEvent.click(screen.getByRole('button', { name: '搜索应用' }))
    await screen.findByText('合成网络错误：商店暂不可用')
    expect(screen.queryByRole('button', { name: '下载入库' })).not.toBeInTheDocument()
  })

  it('deletes a finished download record without touching the ingested sample', async () => {
    const failedJob: DownloadJob = { ...job, status: 'failed', error: '下载中断' }
    const fetchMock = vi.fn(async (path: string, init?: RequestInit) => path === '/api/appstore/downloads/download-1' && init?.method === 'DELETE' ? json({ deleted: true }) : json({ jobs: [failedJob] }))
    vi.stubGlobal('fetch', fetchMock)
    render(<StorePage onCreateTask={vi.fn()}/>)
    await screen.findByText('下载失败')
    expect(screen.getByRole('button', { name: `删除下载记录 ${failedJob.ref}` })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: `删除下载记录 ${failedJob.ref}` }))
    await screen.findByText('下载记录已删除。')
    expect(fetchMock).toHaveBeenCalledWith('/api/appstore/downloads/download-1', expect.objectContaining({ method: 'DELETE' }))
    expect(screen.queryByRole('button', { name: `删除下载记录 ${failedJob.ref}` })).not.toBeInTheDocument()
  })
})

describe('download-to-task handoff', () => {
  function appAPI(withProject: boolean) {
    const state: State = { ...emptyState, projects: withProject ? [project] : [], samples: [sample] }
    const fetchMock = vi.fn(async (path: string, init?: RequestInit) => {
      if (path === '/api/devices') return json(inventory([emulator]))
      if (path === '/api/runtime/config') return json({providers:[{id:'provider',name:'合成 Provider',model:'test-model',enabled:true,credential_configured:true}],agents:[],skills:[],mcp:[]})
      if (path.startsWith('/api/state')) return json(state)
      if (path.startsWith('/api/appstore/downloads')) return json({ jobs: [completedJob] })
      if (path === '/api/projects') { if(!init?.method)return json({projects:state.projects});state.projects = [project]; return json(project, 201) }
      if (path === '/api/tasks') return json({ id: 'created-client-task', ...JSON.parse(String(init?.body)) }, 201)
      return json({ error: '未预期的测试请求' }, 500)
    })
    vi.stubGlobal('fetch', fetchMock)
    window.location.hash = '#store'
    return fetchMock
  }

  it('opens a client-only task prefilled with the downloaded sample and a project selector', async () => {
    const fetchMock = appAPI(true)
    render(<App/>)
    fireEvent.click(await screen.findByRole('button', { name: '以此样本创建任务' }))
    const dialog = within(screen.getByRole('dialog'))
    expect(dialog.getByRole('checkbox', { name: '客户端' })).toBeChecked()
    expect(dialog.getByRole('checkbox', { name: '服务端' })).not.toBeChecked()
    expect(dialog.getByRole('group', { name: '测试样本' })).toBeInTheDocument()
    expect(dialog.getByText('synthetic.apk')).toBeInTheDocument()
    expect(dialog.getByLabelText('所属项目')).toHaveValue(project.id)
    expect(dialog.getByLabelText('终点 / 验收目标')).toHaveValue(defaultTaskGoals.reverse)
    fireEvent.change(dialog.getByLabelText('终点 / 验收目标'), { target: { value: '完成合成客户端分析' } })
    await dialog.findByRole('option', {name:'合成 Provider · test-model'})
    fireEvent.change(dialog.getByLabelText('模型 Provider'), {target:{value:'provider'}})
    fireEvent.click(dialog.getByRole('button', { name: '创建 BaizAgent 任务' }))
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith('/api/tasks', expect.objectContaining({ body: expect.stringContaining('"module":"reverse"') })))
    const request = fetchMock.mock.calls.find(([path]) => path === '/api/tasks')!
    expect(JSON.parse(String(request[1]?.body))).toMatchObject({ project_id: project.id, entry: `sample:${sample.id}`, module: 'reverse', mode:'native' })
  })

  it('opens the store globally, then creates a project only when turning a sample into a task',async()=>{
    appAPI(false);render(<App/>);expect(screen.queryByLabelText('当前项目')).not.toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button',{name:'以此样本创建任务'}))
    let dialog=within(screen.getByRole('dialog'));fireEvent.change(dialog.getByLabelText('项目名称'),{target:{value:project.name}});await waitFor(()=>expect(dialog.getByLabelText('项目执行设备 / 模拟器')).toBeEnabled());fireEvent.change(dialog.getByLabelText('项目执行设备 / 模拟器'),{target:{value:'emulator-5554'}});fireEvent.click(dialog.getByRole('button',{name:'创建项目'}))
    await screen.findByRole('heading',{name:'创建安全任务'});dialog=within(screen.getByRole('dialog'))
    expect(dialog.getByRole('group', { name: '测试样本' })).toBeInTheDocument();expect(dialog.getByText('synthetic.apk')).toBeInTheDocument();expect(dialog.getByLabelText('所属项目')).toHaveValue(project.id);expect(dialog.getByRole('checkbox',{name:'客户端'})).toBeChecked()
  })
})

it('separates registered devices and discoveries, and renames an offline registered device',async()=>{
 const known={...emulator,name:'安卓审查 A机',state:'offline' as const}
 const fetch=deviceAPI([known,{...emulator,serial:'emulator-new',model:'New emulator',registered:false}],(path,init)=>path.endsWith('/name')?json({...known,name:JSON.parse(String(init?.body)).name}):undefined)
 render(<DevicesPage/>);await screen.findByRole('heading',{name:'已注册设备'});expect(screen.getByRole('heading',{name:'发现的设备'})).toBeInTheDocument();expect(screen.getByRole('heading',{name:'安卓审查 A机'})).toBeInTheDocument()
 const emulatorPanel=screen.getByRole('heading',{name:'Android 模拟器'}).closest('section')!
 const registered=within(emulatorPanel).getByRole('region',{name:'已注册设备'})
 const local=within(emulatorPanel).getByRole('region',{name:'本机模拟器'})
 expect(registered).toHaveTextContent('安卓审查 A机')
 expect(registered.compareDocumentPosition(local)&Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
 expect(within(emulatorPanel).getByRole('region',{name:'发现的设备'})).toHaveTextContent('New emulator')
 await showDeviceActions();fireEvent.click(screen.getByRole('button',{name:'修改名称'}));const dialog=screen.getByRole('dialog');fireEvent.change(within(dialog).getByRole('textbox',{name:'设备名称'}),{target:{value:'安卓审查 B机'}});fireEvent.click(within(dialog).getByRole('button',{name:'保存名称'}))
 await waitFor(()=>expect(fetch).toHaveBeenCalledWith('/api/devices/emulator-5554/name',expect.objectContaining({method:'POST',body:'{"name":"安卓审查 B机"}'})));await screen.findByRole('heading',{name:'安卓审查 B机'});expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

it('deletes an offline device registration only after confirmation',async()=>{
 let removed=false
 const known={...emulator,name:'旧的注册设备',state:'offline' as const}
 const fetch=deviceAPI([known],(path,init)=>{if(init?.method==='DELETE'){removed=true;return json({deleted:true})};if(path==='/api/devices'&&removed)return json(inventory([]));return undefined})
 render(<DevicesPage/>);await showDeviceActions();fireEvent.click(await screen.findByRole('button',{name:'删除设备 旧的注册设备'}));expect(fetch.mock.calls.some(([,init])=>init?.method==='DELETE')).toBe(false)
 fireEvent.click(within(screen.getByRole('dialog')).getByRole('button',{name:'确认删除注册'}))
 await waitFor(()=>expect(fetch).toHaveBeenCalledWith('/api/devices/emulator-5554',expect.objectContaining({method:'DELETE'})))
 expect(await screen.findByText(/已删除设备注册：旧的注册设备/)).toBeInTheDocument();expect(screen.queryByRole('heading',{name:'旧的注册设备'})).not.toBeInTheDocument();expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})
it('keeps registered device and shows the server reason when deletion is blocked',async()=>{
 deviceAPI([emulator],(_path,init)=>init?.method==='DELETE'?json({error:'设备已被执行队列占用'},409):undefined)
 render(<DevicesPage/>);await showDeviceActions();fireEvent.click(await screen.findByRole('button',{name:'删除设备 Pixel Synthetic'}));const dialog=screen.getByRole('dialog');fireEvent.click(within(dialog).getByRole('button',{name:'确认删除注册'}))
 expect(await within(dialog).findByText('设备已被执行队列占用')).toBeInTheDocument();expect(screen.getByRole('heading',{name:'Pixel Synthetic'})).toBeInTheDocument()
})

it('shows the registered AVD name independently of its custom display name',async()=>{
 deviceAPI([{...emulator,name:'审查设备 A',avd_name:'Baiz_API_35',device_name:'Pixel 8'}])
 render(<DevicesPage/>);await screen.findByRole('heading',{name:'审查设备 A'})
 expect(screen.getByText('镜像名称')).toBeInTheDocument()
 expect(screen.getByText('Baiz_API_35')).toBeInTheDocument()
 await showDeviceActions();fireEvent.click(screen.getByRole('button',{name:'修改名称'}))
 expect(within(screen.getByRole('dialog')).getByRole('textbox',{name:'设备名称'})).toHaveValue('审查设备 A')
})
it('uses the image name as the default registered emulator display name',async()=>{
 deviceAPI([{...emulator,avd_name:'Baiz_API_35'}])
 render(<DevicesPage/>);await screen.findByRole('heading',{name:'Baiz_API_35'})
 expect(screen.getByText('Pixel Synthetic')).toBeInTheDocument()
})
