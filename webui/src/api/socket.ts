import type { ResponseCode } from '@/types/api'
import { WS } from '@/config/endpoints'
import { sessionProtocols } from './session'

const RETRY_BASE = 1_000
const MAX_RETRY_DELAY = 15_000
/** 退避翻倍的上限：再往后只是把延迟钉在 MAX_RETRY_DELAY，不必继续翻 */
const MAX_RETRY_SHIFT = 5
/** 单次调用的兜底超时：服务端不回复时不能让 Promise 永远悬着 */
const CALL_TIMEOUT = 30_000
/** 显式传 0 表示不设超时，用于服务端本身就可能耗时很久的调用 */
const NO_TIMEOUT = 0
/** 探活间隔：空闲时每 20 秒往服务端要一个回包 */
const PING_EVERY = 20_000
/** 多久收不到任何帧就认为连接已经断了 */
const LIFELINE = 45_000
/** 心跳检查的粒度，比 PING_EVERY 细，保证探测及时 */
const HEARTBEAT_EVERY = 5_000

interface RPCMessage {
  jsonrpc: '2.0'
  id?: string
  method?: string
  params?: unknown
  result?: unknown
  error?: { code: number; message: string }
}

type WatchRead =
  | { data: unknown }
  | { idle: true }
  | { done: true }

export class RPCError extends Error {
  constructor(message: string, readonly code: number) { super(message) }
}

/** 订阅回调收到的业务数据。 */
export interface StreamFrame<T = unknown> {
  id?: string
  topic?: string
  event: 'update' | 'done' | 'error' | 'result'
  code?: ResponseCode
  message?: string
  data?: T
}

export interface StreamHandlers<T = unknown> {
  /** 订阅有新值。首帧即当前快照，之后仅在变化时到达 */
  onUpdate?: (frame: StreamFrame<T>) => void
  /** 订阅失败或中途出错，此后不会再有帧 */
  onError?: (message: string) => void
  /** 订阅正常结束（如任务进入终态），此后不会再有帧 */
  onDone?: () => void
  /** 服务端确认订阅成功 */
  onOpen?: () => void
  /** 连接断开或订阅握手超时，即将重订阅 */
  onClose?: () => void
}

export interface StreamSubscription {
  /** 取消订阅 */
  close: () => void
  /** 通过同一连接取消当前订阅，再以新参数发起订阅 */
  update: (params?: unknown) => void
}

interface Subscriber {
  id: string
  topic: string
  params?: unknown
  handlers: StreamHandlers
  /** 当前这条连接上是否已发出 subscribe；断线后复位，重连时补发 */
  request?: { id: string; timer: number }
  watch?: { id: string }
}

interface PendingCall {
  method: string
  params?: unknown
  sent: boolean
  resolve: (value: unknown) => void
  reject: (error: Error) => void
  cleanup: () => void
}

export class StreamClient {
  private socket: WebSocket | null = null
  private retryTimer: number | null = null
  private heartbeatTimer: number | null = null
  private retries = 0
  private seq = 0
  /** 最近一次收到帧的时间戳，探活据此判断链路是否还活着 */
  private lastSeenAt = 0
  /** 最近一次发出应用层 ping 的时间戳 */
  private lastPingAt = 0

  /** 活跃订阅，重连后按此表原样重订阅 */
  private readonly subscribers = new Map<string, Subscriber>()
  /** 等待 result 的调用 */
  private readonly calls = new Map<string, PendingCall>()
  private readonly watchRequests = new Map<string, Subscriber>()
  private readonly connects = new Set<() => void>()
  private readonly disconnects = new Set<() => void>()
  private readonly notifications = new Set<(method: string, params: unknown) => void>()

  get bufferedAmount(): number { return this.socket?.bufferedAmount ?? 0 }

  notify(method: string, params?: object): void {
    this.send({ method, params })
  }

  onNotification(handler: (method: string, params: unknown) => void): () => void {
    this.notifications.add(handler)
    return () => { this.notifications.delete(handler) }
  }

  onConnect(handler: () => void): () => void {
    this.connects.add(handler)
    if (this.isOpen) handler()
    return () => { this.connects.delete(handler) }
  }

  onDisconnect(handler: () => void): () => void {
    this.disconnects.add(handler)
    return () => { this.disconnects.delete(handler) }
  }

  constructor(private readonly url: string) {
    // 网络恢复、或系统休眠唤醒后回到前台时，攒下的退避往往还要等十几秒；
    // 这两种时机直接重连一次，失败再回到正常退避。
    window.addEventListener('online', () => this.wake())
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible') this.wake()
    })
  }

  /** 建立常驻连接：应用启动时调用一次，之后断线交给退避重连接管 */
  open(): void {
    this.ensure()
  }

  /** 订阅一个主题；返回的句柄用于取消订阅或换参数重订 */
  subscribe(topic: string, params?: unknown, handlers: StreamHandlers = {}): StreamSubscription {
    const id = this.nextID('s')
    this.subscribers.set(id, { id, topic, params, handlers })
    this.ensure()
    this.flush()

    return {
      close: () => {
        const sub = this.subscribers.get(id)
        if (!sub) return
        this.subscribers.delete(id)
        this.unwatch(sub)
      },
      update: (next) => {
        const sub = this.subscribers.get(id)
        if (!sub) return
        sub.params = next
        // 交给 flush 发送：连接若已断开，重连时会带着新参数补发
        this.unwatch(sub)
        this.flush()
      },
    }
  }

  /**
   * 发起一次性调用。
   *
   * @param timeout 本地超时毫秒数，传 NO_TIMEOUT 表示不设上限：
   *        像调整工作池这种缩容要等退役 worker 跑完当前任务的调用，
   *        固定 30 秒会在服务端仍在执行时先行失败。
   */
  call<T = unknown>(
    method: string,
    params?: unknown,
    timeout = CALL_TIMEOUT,
    signal?: AbortSignal,
  ): Promise<T> {
    const id = this.nextID('c')
    return new Promise<T>((resolve, reject) => {
      signal?.throwIfAborted()
      // 移除等待发送或等待响应的本地调用，已发出的请求返回后会被忽略。
      const abort = (): void => {
        this.settle(id, call)
        reject(signal?.reason)
      }
      const timer = timeout > NO_TIMEOUT ? window.setTimeout(() => {
        this.settle(id, call)
        reject(new Error('请求超时，请检查网络后重试'))
      }, timeout) : NO_TIMEOUT
      const call: PendingCall = {
        method,
        params,
        sent: false,
        resolve: resolve as (value: unknown) => void,
        reject,
        cleanup: () => {
          window.clearTimeout(timer)
          signal?.removeEventListener('abort', abort)
        },
      }
      this.calls.set(id, call)
      signal?.addEventListener('abort', abort)
      this.ensure()
      this.flush()
    })
  }

  private nextID(prefix: string): string {
    this.seq += 1
    return `${prefix}${this.seq}`
  }

  /** 建立连接；已有连接（含正在连接）时直接返回 */
  private ensure(): void {
    if (this.socket || this.retryTimer !== null) return

    let socket: WebSocket
    try {
      socket = new WebSocket(this.url, sessionProtocols())
    } catch {
      this.scheduleRetry()
      return
    }
    this.socket = socket
    this.lastSeenAt = Date.now()

    socket.onopen = (): void => {
      if (this.socket !== socket) return
      this.retries = 0
      this.lastSeenAt = Date.now()
      this.lastPingAt = 0
      this.startHeartbeat()
      this.flush()
      for (const handler of this.connects) handler()
    }

    socket.onmessage = (event: MessageEvent<unknown>): void => {
      if (this.socket !== socket) return
      this.lastSeenAt = Date.now()
      if (typeof event.data !== 'string') return
      let frame: RPCMessage
      try {
        frame = JSON.parse(event.data) as RPCMessage
      } catch {
        // 服务端只发 JSON，解析失败说明帧有问题，丢弃
        return
      }
      this.receive(frame)
    }

    // error 之后浏览器通常还会补一个 close，但握手中途失败时不一定；
    // 这里直接按断线处理，免得连接卡在半死不活的状态里没人管。
    socket.onerror = (): void => this.drop(socket)

    socket.onclose = (): void => this.drop(socket)
  }

  /**
   * 丢弃当前连接并按断线处理。
   *
   * 只认「当前」这条 socket：旧连接的 close 事件可能在新连接建立之后才到，
   * 那时它不该再把新建的连接一起清掉。
   */
  private drop(socket: WebSocket): void {
    if (this.socket !== socket) return
    this.socket = null
    this.stopHeartbeat()
    // 半开的连接 close() 要等内核超时，不能靠 onclose 来推进，立即重连
    try {
      socket.close()
    } catch {
      // 已经关掉的连接再关一次无所谓
    }
    this.onDown()
  }

  private startHeartbeat(): void {
    this.stopHeartbeat()
    this.heartbeatTimer = window.setInterval(() => this.beat(), HEARTBEAT_EVERY)
  }

  private stopHeartbeat(): void {
    if (this.heartbeatTimer === null) return
    window.clearInterval(this.heartbeatTimer)
    this.heartbeatTimer = null
  }

  /** 定时检查链路：长时间收不到任何帧就重连，空闲时补一次应用层 ping */
  private beat(): void {
    if (!this.isOpen) return
    const now = Date.now()
    if (now - this.lastSeenAt > LIFELINE) {
      // 连着但一帧都不回：多半是半开连接，服务端早就不在了
      if (this.socket) this.drop(this.socket)
      return
    }
    if (now - this.lastPingAt < PING_EVERY) return
    this.lastPingAt = now
    this.send({ id: this.nextID('p'), method: 'rpc.ping' })
  }

  /**
   * 网络或页面恢复：立刻重连一次。
   *
   * 后台标签页的定时器会被浏览器节流，回到前台时这条连接可能早就死了，
   * 所以先检查一次存活，再决定是丢弃还是直接重连。
   */
  private wake(): void {
    const socket = this.socket
    if (socket) {
      if (Date.now() - this.lastSeenAt <= LIFELINE) return
      this.drop(socket)
    }
    if (this.retryTimer !== null) {
      window.clearTimeout(this.retryTimer)
      this.retryTimer = null
    }
    this.retries = 0
    this.ensure()
  }

  /** 连接就绪时补发尚未发出的订阅与调用；已发出的不重复发送 */
  private flush(): void {
    if (!this.isOpen) return
    for (const sub of this.subscribers.values()) {
      if (sub.request || sub.watch) continue
      const id = this.nextID('w')
      // 单个订阅握手超时时只重订这个主题，保留同一连接上的终端与其他调用。
      const timer = window.setTimeout(() => {
        if (sub.request?.id !== id) return
        this.cancelWatchRequest(sub)
        sub.handlers.onClose?.()
        this.flush()
      }, CALL_TIMEOUT)
      sub.request = { id, timer }
      this.watchRequests.set(id, sub)
      this.send({ id, method: sub.topic, params: sub.params })
    }
    for (const [id, call] of this.calls) {
      if (call.sent) continue
      call.sent = true
      this.send({ id, method: call.method, params: call.params })
    }
  }

  private send(payload: { id?: string; method: string; params?: unknown }): void {
    if (!this.isOpen || !this.socket) return
    this.socket.send(JSON.stringify({ jsonrpc: '2.0', ...payload }))
  }

  private get isOpen(): boolean {
    return this.socket?.readyState === WebSocket.OPEN
  }

  private cancelWatchRequest(sub: Subscriber): void {
    if (!sub.request) return
    window.clearTimeout(sub.request.timer)
    this.watchRequests.delete(sub.request.id)
    delete sub.request
  }

  private unwatch(sub: Subscriber): void {
    this.cancelWatchRequest(sub)
    const watch = sub.watch
    delete sub.watch
    if (watch) this.notify('rpc.unsubscribe', { subscription: watch.id })
  }

  private receive(frame: RPCMessage): void {
    if (frame?.jsonrpc !== '2.0') return
    if (frame.id === undefined && typeof frame.method === 'string') {
      for (const handler of this.notifications) handler(frame.method, frame.params)
      return
    }
    if (typeof frame.id !== 'string') return
    if (frame.id.startsWith('w')) {
      const sub = this.watchRequests.get(frame.id)
      const subscription = (frame.result as { subscription?: string } | undefined)?.subscription
      if (!sub) {
        // 超时、取消或换参后的迟到回包仍需释放服务端分配的句柄。
        if (subscription) this.notify('rpc.unsubscribe', { subscription })
        return
      }
      this.cancelWatchRequest(sub)
      if (frame.error || !subscription) {
        this.subscribers.delete(sub.id)
        sub.handlers.onError?.(frame.error?.message || '订阅失败')
        return
      }
      const watch = { id: subscription }
      sub.watch = watch
      sub.handlers.onOpen?.()
      void this.pullWatch(sub, watch)
      return
    }
    const call = this.calls.get(frame.id)
    if (!call) return
    this.settle(frame.id, call)
    if (frame.error) call.reject(new RPCError(frame.error.message, frame.error.code))
    else call.resolve(frame.result)
  }

  private async pullWatch(sub: Subscriber, watch: { id: string }): Promise<void> {
    try {
      while (sub.watch === watch) {
        const result = await this.call<WatchRead>('rpc.next', { subscription: watch.id })
        if (sub.watch !== watch) return
        if ('idle' in result) continue
        if ('done' in result) {
          delete sub.watch
          this.subscribers.delete(sub.id)
          sub.handlers.onDone?.()
          return
        }
        // system.watch 的帧自带 code/message；其余订阅（如事件）只有 data
        const value = sub.topic === 'system.watch'
          ? result.data as StreamFrame
          : { data: result.data }
        sub.handlers.onUpdate?.({ ...value, event: 'update' })
      }
    } catch (error) {
      // 断线、换参或取消后，旧请求的结果不会传给当前订阅。
      if (sub.watch !== watch) return
      this.subscribers.delete(sub.id)
      this.unwatch(sub)
      sub.handlers.onError?.(error instanceof Error ? error.message : '订阅中断')
    }
  }

  private settle(id: string, call: PendingCall): void {
    call.cleanup()
    this.calls.delete(id)
  }

  /** 连接意外断开：拒绝进行中的调用，通知订阅方并重连 */
  private onDown(): void {
    for (const [id, call] of this.calls) {
      this.settle(id, call)
      call.reject(new Error('实时连接中断，请重试'))
    }
    for (const sub of this.subscribers.values()) {
      this.cancelWatchRequest(sub)
      delete sub.watch
      sub.handlers.onClose?.()
    }
    for (const handler of this.disconnects) handler()
    this.scheduleRetry()
  }

  /** 常驻连接没有放弃一说：退避到上限后一直按上限重试，直到服务端回来 */
  private scheduleRetry(): void {
    if (this.retryTimer !== null) return
    this.retries += 1
    const shift = Math.min(this.retries - 1, MAX_RETRY_SHIFT)
    const delay = Math.min(RETRY_BASE * 2 ** shift, MAX_RETRY_DELAY)
    this.retryTimer = window.setTimeout(() => {
      this.retryTimer = null
      this.ensure()
    }, delay)
  }
}

let shared: StreamClient | null = null

/** 编排、事件和终端共用一条 JSON-RPC 连接。 */
export function stream(): StreamClient {
  shared ??= new StreamClient(WS.stream())
  return shared
}
