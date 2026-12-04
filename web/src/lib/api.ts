// 与后端交互的统一入口：错误归一化、401 自动回登录。
export class ApiError extends Error {
  status: number
  constructor(message: string, status: number) {
    super(message)
    this.status = status
  }
}

export async function api<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
  let res: Response
  try {
    res = await fetch(path, {
      method,
      headers: body !== undefined ? { 'Content-Type': 'application/json' } : {},
      body: body !== undefined ? JSON.stringify(body) : undefined,
      credentials: 'same-origin',
    })
  } catch (e) {
    throw new ApiError('无法连接面板后端：' + (e as Error).message, 0)
  }
  let data: unknown = {}
  try { data = await res.json() } catch { /* 空响应 */ }
  if (res.status === 401) {
    // 交给上层处理（store 监听）
    throw new ApiError('未登录或会话已过期', 401)
  }
  if (!res.ok) {
    const msg = (data as { error?: string }).error || `HTTP ${res.status}`
    throw new ApiError(msg, res.status)
  }
  return data as T
}
