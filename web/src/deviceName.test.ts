import {expect,it} from 'vitest'
import {deviceDisplayName} from './deviceName'

it('uses the current MuMu instance name before its alias and simulated phone model',()=>{
 expect(deviceDisplayName({serial:'127.0.0.1:31001',provider:'mumu',instance_name:'Android 15 Test',name:'旧别名',device_name:'Synthetic Phone'})).toBe('Android 15 Test')
})
it('keeps normal device aliases and falls back when the instance name is unavailable',()=>{
 expect(deviceDisplayName({serial:'usb',name:'测试手机',device_name:'Phone'})).toBe('测试手机')
 expect(deviceDisplayName({serial:'tcp',provider:'mumu',name:'本地别名'})).toBe('本地别名')
})
