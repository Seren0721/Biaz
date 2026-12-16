import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import EmulatorManager from './EmulatorManager'

const environment={root:'/synthetic/android-sdk',host:'darwin/arm64',abi:'arm64-v8a',supported:true,command_tools:true,platform_tools:true,emulator:true,java:true,ready:true}
const image={id:'system-images;android-35;google_apis;arm64-v8a',name:'ARM image',version:'2',api:35,variant:'google_apis',abi:'arm64-v8a',installed:true,compatible:true}
const response=(value:unknown,status=200)=>({ok:status<400,status,json:async()=>value}) as Response
function setup(options:{installed?:boolean;ready?:boolean;running?:boolean}={}){
 const fetch=vi.fn(async(path:string,init?:RequestInit)=>{
  if(path==='/api/devices/android-sdk')return response({environment:{...environment,ready:options.ready??true},jobs:[]})
  if(path.startsWith('/api/devices/android-sdk/images'))return response({images:[{...image,installed:options.installed??true},{...image,id:'system-images;android-35;google_apis;x86_64',abi:'x86_64',compatible:false,installed:false}]})
  if(path==='/api/devices/android-sdk/jobs')return response({id:'job-1',operation:JSON.parse(String(init?.body)),status:'running',progress:{stage:'执行中',bytes:0,total:0},created_at:'2026-10-21T00:00:00Z'},202)
  return response({})
 });vi.stubGlobal('fetch',fetch)
 const onLaunch=vi.fn()
 render(<EmulatorManager emulators={{available:true,emulators:[{name:'Baiz_Test',running:options.running??false}]}} loading={false} error="" readOnly={false} busy={false} onLaunch={onLaunch} onRefresh={vi.fn()}/>);return {fetch,onLaunch}
}
describe('Android emulator management',()=>{
 it('reads environment without installing and requires license consent',async()=>{
  const {fetch}=setup({ready:false});fireEvent.click(await screen.findByRole('button',{name:'一键安装环境'}));const dialog=screen.getByRole('dialog');expect(within(dialog).getByRole('button',{name:'同意并安装'})).toBeDisabled();expect(fetch.mock.calls.every(([,init])=>!init?.method)).toBe(true)
  fireEvent.click(within(dialog).getByRole('checkbox'));fireEvent.click(within(dialog).getByRole('button',{name:'同意并安装'}))
  await waitFor(()=>expect(fetch).toHaveBeenCalledWith('/api/devices/android-sdk/jobs',expect.objectContaining({body:'{"action":"install_tools","accept_licenses":true}'})))
 })
 it('creates an AVD from an installed compatible image without launching',async()=>{
  const {fetch,onLaunch}=setup();fireEvent.click(await screen.findByRole('button',{name:'新建模拟器'}));fireEvent.change(screen.getByRole('textbox',{name:'模拟器名称'}),{target:{value:'Baiz_New'}});await screen.findByRole('option',{name:'API 35 · Google APIs · arm64-v8a'});fireEvent.click(screen.getByRole('button',{name:'创建模拟器'}))
  await waitFor(()=>expect(fetch).toHaveBeenCalledWith('/api/devices/android-sdk/jobs',expect.objectContaining({body:JSON.stringify({action:'create',name:'Baiz_New',image:image.id})})));expect(onLaunch).not.toHaveBeenCalled()
 })
 it('requires the exact AVD name before permanent deletion',async()=>{
  const {fetch}=setup();await screen.findByText('Android 运行环境');await waitFor(()=>expect(screen.getByRole('button',{name:'删除 Baiz_Test'})).toBeEnabled());fireEvent.click(screen.getByRole('button',{name:'删除 Baiz_Test'}));expect(screen.getByRole('button',{name:'永久删除'})).toBeDisabled();fireEvent.change(screen.getByRole('textbox',{name:'输入名称以确认'}),{target:{value:'Baiz_Test'}});fireEvent.click(screen.getByRole('button',{name:'永久删除'}));await waitFor(()=>expect(fetch).toHaveBeenCalledWith('/api/devices/android-sdk/jobs',expect.objectContaining({body:'{"action":"delete","name":"Baiz_Test"}'})))
 })
 it('blocks rename and delete while the AVD is running',async()=>{
  setup({running:true});expect(await screen.findByRole('button',{name:'重命名 Baiz_Test'})).toBeDisabled();expect(screen.getByRole('button',{name:'删除 Baiz_Test'})).toBeDisabled()
 })
 it('loads the remote catalog explicitly and gates image downloads on consent',async()=>{
  const {fetch}=setup({installed:false});fireEvent.click(await screen.findByRole('button',{name:'系统镜像'}));await screen.findByText('Android API 35');expect(screen.queryByText('system-images;android-35;google_apis;x86_64')).not.toBeInTheDocument();expect(screen.getByRole('button',{name:'下载安装'})).toBeDisabled();fireEvent.click(screen.getByRole('button',{name:'获取可下载镜像'}));await waitFor(()=>expect(fetch).toHaveBeenCalledWith('/api/devices/android-sdk/images?remote=true',expect.anything()));fireEvent.click(screen.getByRole('checkbox'));fireEvent.click(screen.getByRole('button',{name:'下载安装'}));await waitFor(()=>expect(fetch).toHaveBeenCalledWith('/api/devices/android-sdk/jobs',expect.objectContaining({body:JSON.stringify({action:'install_image',image:image.id,accept_licenses:true})})))
 })
})

it('offers registration for a running local emulator and identifies registered serials',async()=>{
 vi.stubGlobal('fetch',vi.fn(async()=>response({environment,jobs:[]})));const register=vi.fn()
 render(<EmulatorManager emulators={{available:true,emulators:[{name:'Local_A',running:true,serial:'emulator-5554'},{name:'Local_B',running:true,serial:'emulator-5556'}]}} loading={false} error="" readOnly={false} busy={false} onLaunch={vi.fn()} onRefresh={vi.fn()} registeredSerials={['emulator-5554']} onRegister={register}/>);
 expect(await screen.findByText('已注册')).toBeInTheDocument();fireEvent.click(screen.getByRole('button',{name:'注册设备'}));expect(register).toHaveBeenCalledWith(expect.objectContaining({name:'Local_B',serial:'emulator-5556'}))
})

it('shows the Windows catalog diagnostic instead of silently claiming no matching images',async()=>{
 const windows={...environment,host:'windows/amd64',abi:'x86_64',root:'C:\\Baiz\\Android SDK'}
 vi.stubGlobal('fetch',vi.fn(async(path:string)=>{
  if(path==='/api/devices/android-sdk')return response({environment:windows,jobs:[]})
  if(path.endsWith('?remote=true'))return response({error:'未能取得适配 windows/amd64（x86_64）的官方系统镜像。Warning: Failed to download repository manifests'},502)
  return response({images:[]})
 }))
 render(<EmulatorManager emulators={{available:true,emulators:[]}} loading={false} error="" readOnly={false} busy={false} onLaunch={vi.fn()} onRefresh={vi.fn()}/>)
 fireEvent.click(await screen.findByRole('button',{name:'系统镜像'}))
 fireEvent.click(await screen.findByRole('button',{name:'获取可下载镜像'}))
 expect(await screen.findByRole('alert')).toHaveTextContent('Failed to download repository manifests')
 expect(screen.queryByText('没有匹配的系统镜像。')).not.toBeInTheDocument()
 expect(screen.queryByText(/已加载官方稳定版目录/)).not.toBeInTheDocument()
})

it('renders newer official Windows image variants with a useful name',async()=>{
 const modern={...image,id:'system-images;android-37.2;google_apis_ps16k;x86_64',api:37,api_version:'37.2',variant:'google_apis_ps16k',abi:'x86_64',compatible:true,installed:false}
 vi.stubGlobal('fetch',vi.fn(async(path:string)=>path==='/api/devices/android-sdk'?response({environment:{...environment,host:'windows/amd64',abi:'x86_64'},jobs:[]}):response({images:[modern]})))
 render(<EmulatorManager emulators={{available:true,emulators:[]}} loading={false} error="" readOnly={false} busy={false} onLaunch={vi.fn()} onRefresh={vi.fn()}/>)
 fireEvent.click(await screen.findByRole('button',{name:'系统镜像'}))
 expect(await screen.findByText('Google APIs · 16KB')).toBeInTheDocument()
 expect(screen.getByText('Android API 37.2')).toBeInTheDocument()
 expect(screen.getByText(/16KB 页大小实验内核/)).toBeInTheDocument()
 expect(screen.getByText(/Android 14\+ 暂需手动配置证书/)).toBeInTheDocument()
})

it('highlights recommended API 33 images that support root and automatic system CA',async()=>{
 const recommended={...image,id:'system-images;android-33;google_apis;arm64-v8a',api:33,variant:'google_apis',abi:'arm64-v8a',compatible:true,installed:true}
 vi.stubGlobal('fetch',vi.fn(async(path:string)=>path==='/api/devices/android-sdk'?response({environment,jobs:[]}):response({images:[recommended]})))
 render(<EmulatorManager emulators={{available:true,emulators:[]}} loading={false} error="" readOnly={false} busy={false} onLaunch={vi.fn()} onRefresh={vi.fn()}/>)
 fireEvent.click(await screen.findByRole('button',{name:'系统镜像'}))
 expect(await screen.findByText(/推荐（支持 Root 与自动系统 CA）/)).toBeInTheDocument()
})
