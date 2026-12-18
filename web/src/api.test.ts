import {expect,it,vi} from 'vitest'
import {api} from './api'
it('forwards cancellation without converting it to a backend error',async()=>{
 const controller=new AbortController()
 const aborted=new DOMException('Aborted','AbortError')
 const fetcher=vi.fn(async(_path:string,init?:RequestInit)=>{
  expect(init?.signal).toBe(controller.signal)
  controller.abort()
  throw aborted
 })
 vi.stubGlobal('fetch',fetcher)
 await expect(api('/api/devices/discover-mumu',{},'POST',controller.signal)).rejects.toBe(aborted)
})
it('distinguishes an unavailable Baiz backend from provider authentication errors',async()=>{
 vi.stubGlobal('fetch',vi.fn(async()=>{throw new TypeError('Failed to fetch')}))
 await expect(api('/api/runtime/providers/models',{})).rejects.toMatchObject({status:0,message:expect.stringContaining('无法连接 Baiz 后端')})
})
