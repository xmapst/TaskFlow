/**
 * 事件中心状态
 *
 * 走实时连接 /api/v1/ws 的 event 主题，帧里的 data 形如
 *   { "seq": 42, "kind": "failed", "task": "t1", "step": "s1",
 *     "reason": "step has been canceled", "at": 1735000000000000000 }
 * kind 是事件类型（见 EventKind），task/step 指明对象（任务级事件 step 为空），
 * reason 是原因（错误或结果消息，kind 本身足够说明时为空），at 是后端发生时间（纳秒）。
 * seq 是服务端的事件序号，用于断线后从断点续传：
 * 重连时带上 { since: 上一次看到的 seq, epoch: 服务进程标识 }，服务端先把断线期间的事件补发过来。
 * 序号出现跳跃说明中间的事件已经过期或被丢弃。
 *
 * 该 store 全局常驻：事件流是应用级信息，切换页面不应中断，
 * 否则会漏掉期间发生的事件。
 */

import { create } from 'zustand'
import { stream, type StreamSubscription } from '@/api/socket'

/** 事件语义分类，决定展示配色 */
export type EventLevel = 'info' | 'success' | 'error' | 'progress'

/** 后端事件类型，与 internal/event 的 Kind 一一对应 */
export type EventKind =
  | 'queued'
  | 'pre_execution'
  | 'execute'
  | 'succeeded'
  | 'failed'
  | 'killed'
  | 'timeout'
  | 'retry'
  | 'paused'
  | 'resumed'
  | 'skipped'
  | 'waiting_approval'
  | 'approved'
  | 'rejected'
  | 'error'
  | 'post_execution'

/** 事件类型的展示名与语义分类 */
export const EVENT_KIND_META: Record<EventKind, { label: string; level: EventLevel }> = {
  queued: { label: '已入队', level: 'info' },
  pre_execution: { label: '准备执行', level: 'progress' },
  execute: { label: '开始执行', level: 'progress' },
  succeeded: { label: '执行成功', level: 'success' },
  failed: { label: '执行失败', level: 'error' },
  killed: { label: '已终止', level: 'error' },
  timeout: { label: '执行超时', level: 'error' },
  retry: { label: '等待重试', level: 'info' },
  paused: { label: '已暂停', level: 'info' },
  resumed: { label: '已恢复', level: 'progress' },
  skipped: { label: '已跳过', level: 'info' },
  waiting_approval: { label: '等待审批', level: 'progress' },
  approved: { label: '审批通过', level: 'success' },
  rejected: { label: '审批拒绝', level: 'error' },
  error: { label: '内部错误', level: 'error' },
  post_execution: { label: '执行收尾', level: 'progress' },
}

export interface AppEvent {
  /** 服务端事件序号，作为列表 key */
  id: number
  /** 事件发生时间（毫秒） */
  at: number
  /** 事件类型；后端新增而前端未知的类型原样保留 */
  kind: string
  /** 涉及的任务名 */
  task: string
  /** 涉及的步骤名；任务级事件为空 */
  step: string
  /** 事件类型的展示名 */
  action: string
  /** 原因：错误或结果消息，可能为空 */
  reason: string
  /** 原始文本，用于复制与排查 */
  raw: string
  level: EventLevel
}

/** 保留的事件条数上限，超出丢弃最旧的 */
const MAX_EVENTS = 500

/** 服务端事件帧 */
interface EventFrame {
  seq?: unknown
  epoch?: unknown
  gap?: unknown
  kind?: unknown
  task?: unknown
  step?: unknown
  reason?: unknown
  at?: unknown
}

/** 把后端事件帧转成界面事件；缺少 kind 或 task 的帧无效 */
export function toEvent(frame: EventFrame, fallbackId: number): AppEvent | null {
  if (typeof frame.kind !== 'string' || typeof frame.task !== 'string' || !frame.kind || !frame.task) {
    return null
  }
  const step = typeof frame.step === 'string' ? frame.step : ''
  const reason = typeof frame.reason === 'string' ? frame.reason : ''
  const meta = EVENT_KIND_META[frame.kind as EventKind]
  const action = meta?.label ?? frame.kind
  const at = typeof frame.at === 'number' && frame.at > 0 ? Math.floor(frame.at / 1e6) : Date.now()
  const subject = step ? `${frame.task} ${step}` : frame.task
  return {
    id: typeof frame.seq === 'number' ? frame.seq : fallbackId,
    at,
    kind: frame.kind,
    task: frame.task,
    step,
    action,
    reason,
    raw: reason ? `${subject} ${frame.kind}: ${reason}` : `${subject} ${frame.kind}`,
    level: meta?.level ?? 'info',
  }
}

let localId = 0

interface EventState {
  events: AppEvent[]
  live: boolean
  hasGap: boolean
  /** 是否暂停接收（便于用户静态查看列表） */
  paused: boolean
  /** 未读计数，用于侧栏角标 */
  unread: number

  connect: () => void
  disconnect: () => void
  setPaused: (paused: boolean) => void
  clear: () => void
  markRead: () => void
}

/** 模块级持有订阅：store 只存可序列化状态，连接实例不进 state */
let subscription: StreamSubscription | null = null

let lastSeq = 0
let epoch: string | undefined
let retry: number | undefined
let delay = 1000

function cursor() {
  return lastSeq > 0 ? { since: lastSeq, epoch } : undefined
}

export const useEventStore = create<EventState>((set, get) => ({
  events: [],
  live: false,
  hasGap: false,
  paused: false,
  unread: 0,

  connect: () => {
    if (subscription || retry !== undefined) return
    // 连接仍然可用时，单个订阅也可能因为长轮询超时而结束。
    const retryWatch = () => {
      subscription = null
      set({ live: false })
      retry = window.setTimeout(() => {
        retry = undefined
        get().connect()
      }, delay)
      delay = Math.min(delay * 2, 30_000)
    }
    subscription = stream().subscribe('event.watch', cursor(), {
      onOpen: () => set({ live: true }),
      onUpdate: (frame) => {
        const payload = frame.data as EventFrame | null | undefined
        if (!payload) return
        delay = 1000
        const nextEpoch = typeof payload.epoch === 'string' ? payload.epoch : undefined
        const restart = epoch !== undefined && nextEpoch !== epoch
        if (restart) {
          lastSeq = 0
          set({ events: [], unread: 0, hasGap: true })
        }
        epoch = nextEpoch
        // 暂停只影响列表，仍然要更新续传位置。
        if (typeof payload.seq === 'number') {
          if (payload.seq <= lastSeq && epoch) return
          if (payload.gap || (lastSeq > 0 && payload.seq !== lastSeq + 1)) set({ hasGap: true })
          lastSeq = payload.seq
        }
        if (get().paused) return
        localId -= 1
        const event = toEvent(payload, localId)
        if (!event) return
        set((state) => {
          const next = [event, ...state.events]
          return {
            events: next.length > MAX_EVENTS ? next.slice(0, MAX_EVENTS) : next,
            unread: state.unread + 1,
          }
        })
      },
      // 事件流按设计会持续推送，中断只代表连接掉了：重连时 onOpen 会把它点亮。
      // 顺手把游标写回订阅参数，重连补发时才能从断点续上。
      onClose: () => {
        subscription?.update(cursor())
        set({ live: false })
      },
      onError: retryWatch,
      onDone: retryWatch,
    })
  },

  disconnect: () => {
    window.clearTimeout(retry)
    retry = undefined
    delay = 1000
    subscription?.close()
    subscription = null
    set({ live: false })
  },

  setPaused: (paused) => set({ paused }),
  clear: () => set({ events: [], unread: 0, hasGap: false }),
  markRead: () => set({ unread: 0 }),
}))
