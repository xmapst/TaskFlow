/**
 * 终端会话与录像的 HTTP 接口。
 *
 * 这些接口不使用统一响应包络：列表直接返回 JSON，观看与回放返回 NDJSON 流，
 * 失败时只有 HTTP 状态码和纯文本，因此不走 api/http.ts 的 request()。
 */

import { API } from '@/config/endpoints'
import { sessionHeaders } from './session'

export interface WebShellSession {
  id: string
  connectedAt: string
  remoteAddr?: string
}

export interface Recording {
  date: string
  id: string
  size: number
}

export interface ReplayList {
  items: Recording[]
  total: number
  hasMore?: boolean
}

/** 带 HTTP 状态码的错误，调用方据此区分「不存在」与其他失败 */
export class TerminalHttpError extends Error {
  constructor(message: string, readonly status: number) {
    super(message)
    this.name = 'TerminalHttpError'
  }
}

async function failure(response: Response): Promise<TerminalHttpError> {
  const text = (await response.text().catch(() => '')).trim()
  return new TerminalHttpError(text || `服务异常（HTTP ${response.status}）`, response.status)
}

async function getJSON<T>(url: string, signal?: AbortSignal): Promise<T> {
  const response = await fetch(url, { headers: { Accept: 'application/json' }, cache: 'no-store', ...(signal ? { signal } : {}) })
  if (!response.ok) throw await failure(response)
  return (await response.json()) as T
}

export function listSessions(signal?: AbortSignal): Promise<WebShellSession[]> {
  return getJSON<WebShellSession[]>(API.terminalSessions(), signal)
}

/** 强制断开会话；会话已经不存在时抛出 status 为 404 的 TerminalHttpError */
export async function disconnectSession(id: string): Promise<void> {
  const response = await fetch(API.terminalSession(id), { method: 'DELETE', headers: sessionHeaders() })
  if (!response.ok) throw await failure(response)
}

export function listReplays(limit: number, offset: number, signal?: AbortSignal): Promise<ReplayList> {
  return getJSON<ReplayList>(`${API.terminalReplays()}?limit=${limit}&offset=${offset}`, signal)
}

/**
 * 按行读取 NDJSON 流。块边界与换行无关，这里重新拼行；空行（保活）原样交给 onLine，
 * 由调用方决定是否忽略。流正常结束时返回，被 signal 中止时抛出 AbortError。
 */
export async function readLines(
  url: string,
  onLine: (line: string) => void,
  options: { signal?: AbortSignal; maxBytes?: number; maxLine?: number } = {},
): Promise<void> {
  const { signal, maxBytes = Infinity, maxLine = 1 << 20 } = options
  const response = await fetch(url, { headers: { Accept: 'application/x-ndjson' }, cache: 'no-store', ...(signal ? { signal } : {}) })
  if (!response.ok) throw await failure(response)
  if (!response.body) throw new TerminalHttpError('浏览器不支持流式读取', response.status)

  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let pending = ''
  let bytes = 0
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      bytes += value.length
      if (bytes > maxBytes) throw new Error('数据量超过浏览器可处理的上限。')
      pending += decoder.decode(value, { stream: true })
      let start = 0
      for (let end = pending.indexOf('\n'); end !== -1; end = pending.indexOf('\n', start)) {
        onLine(pending.slice(start, end))
        start = end + 1
      }
      pending = pending.slice(start)
      if (pending.length > maxLine) throw new Error('单行过长。')
    }
    pending += decoder.decode()
    if (pending) onLine(pending)
  } finally {
    void reader.cancel().catch(() => undefined)
  }
}

/** 观看在线会话：首个非空行是录像头，之后每行一个事件 */
export function watchSession(id: string, onLine: (line: string) => void, signal?: AbortSignal): Promise<void> {
  return readLines(API.terminalWatch(id), onLine, signal ? { signal } : {})
}

/** 读取录像：整份 NDJSON，逐行回调 */
export function fetchReplay(id: string, onLine: (line: string) => void, options: { signal?: AbortSignal; maxBytes?: number } = {}): Promise<void> {
  return readLines(API.terminalReplay(id), onLine, options)
}
