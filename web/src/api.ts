export async function api<T>(path: string, body?: unknown, method = 'POST', signal?: AbortSignal): Promise<T> {
  let response:Response
  try{response = await fetch(path, body === undefined ? { cache: 'no-store', ...(signal ? {signal} : {}) } : {
    ...(signal ? {signal} : {}),
    method, headers: body instanceof FormData ? undefined : { 'Content-Type': 'application/json' },
    body: body instanceof FormData ? body : JSON.stringify(body),
  })}catch(error){if(signal?.aborted)throw error;throw Object.assign(new Error('无法连接 Baiz 后端，请确认服务已启动并检查访问地址。'),{status:0})}
  if (!response.ok) {
    let reason = `请求失败（${response.status}）`
    try { const data = await response.json(); reason = data.error || reason } catch { /* Non-JSON proxy error. */ }
    throw Object.assign(new Error(reason), { status: response.status })
  }
  return response.json() as Promise<T>
}
