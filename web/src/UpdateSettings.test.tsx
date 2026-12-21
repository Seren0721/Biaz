import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import UpdateSettings from './UpdateSettings'

afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('UpdateSettings', () => {
  it('shows available release, confirms when tasks are running, and triggers apply', async () => {
    const fetcher = vi.fn(async (url: string, init?: RequestInit) => {
      if (url === '/api/system/update') {
        return new Response(JSON.stringify({
          current_version: 'v0.2.0',
          latest_version: 'v0.2.1',
          update_available: true,
          release_url: 'https://github.com/Seren0721/Biaz/releases/tag/v0.2.1',
          release_notes: '- 新增脱壳实时日志\n- 新增工具路径自动扫描',
          asset_name: 'baiz-darwin-arm64.tar.gz',
          asset_size: 17000000,
          install_mode: 'release',
          can_apply: true,
          running_tasks: 2,
          job: { phase: 'idle' },
        }), { status: 200 })
      }
      if (url === '/api/system/update/apply' && init?.method === 'POST') {
        return new Response(JSON.stringify({
          current_version: 'v0.2.0',
          latest_version: 'v0.2.1',
          update_available: true,
          install_mode: 'release',
          can_apply: true,
          running_tasks: 2,
          job: { phase: 'downloading', message: '正在下载 v0.2.1 安装包…', downloaded_bytes: 2000000, total_bytes: 17000000 },
        }), { status: 200 })
      }
      return new Response('{}', { status: 200 })
    })
    vi.stubGlobal('fetch', fetcher)

    const onStatus = vi.fn()
    render(<UpdateSettings onStatusChange={onStatus} />)
    expect(await screen.findByText('v0.2.1')).toBeVisible()
    expect(screen.getByText(/baiz-darwin-arm64\.tar\.gz/)).toBeVisible()

    // Clicking apply with running tasks prompts for explicit confirmation first.
    fireEvent.click(screen.getByRole('button', { name: '一键更新并重启' }))
    expect(screen.getByText(/当前有/)).toBeVisible()
    expect(fetcher.mock.calls.some(([url]) => url === '/api/system/update/apply')).toBe(false)

    fireEvent.click(screen.getByRole('button', { name: '仍要更新并重启' }))
    await waitFor(() => {
      expect(fetcher).toHaveBeenCalledWith(
        '/api/system/update/apply',
        expect.objectContaining({ method: 'POST', body: JSON.stringify({ allow_with_running_tasks: true }) }),
      )
    })
    expect(await screen.findByText('正在下载 v0.2.1 安装包…')).toBeVisible()
    expect(onStatus).toHaveBeenCalled()
  })

  it('shows git pull guidance instead of apply button in source mode', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({
      current_version: 'v0.2.0',
      latest_version: 'v0.2.1',
      update_available: true,
      install_mode: 'source',
      can_apply: false,
      cannot_apply_reason: '当前为源码仓库模式，为保护本地代码不会自动覆盖；请执行 git pull 后重新启动。',
      running_tasks: 0,
      job: { phase: 'idle' },
    }), { status: 200 })))

    render(<UpdateSettings />)
    expect(await screen.findByText('源码仓库')).toBeVisible()
    expect(screen.getByText(/git pull/)).toBeVisible()
    expect(screen.queryByRole('button', { name: '一键更新并重启' })).not.toBeInTheDocument()
  })
})
