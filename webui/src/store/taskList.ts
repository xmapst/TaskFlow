/**
 * 任务列表状态
 *
 * 后端不主动推送：每 1s 调用一次 task.list 取当前页。翻页、改页大小和
 * 改过滤条件都会立刻重启轮询并马上取一份新数据。调用失败不会停止轮询，
 * 连接状态切到 retrying，恢复后自动回到 live。
 * params 的字段名与后端 SPageReq 一致：page/size/prefix。
 */

import { create } from 'zustand'
import type { TaskRes } from '@/types/api'
import { listTasks, normalizeTaskList } from '@/api/task'
import { startPoll } from '@/api/poll'

const POLL_INTERVAL = 1_000

export type ConnectionState = 'idle' | 'connecting' | 'live' | 'retrying' | 'offline'

interface TaskListState {
  tasks: TaskRes[]
  /** 当前页码 */
  page: number
  /** 每页条数 */
  size: number
  /** 总页数（后端语义） */
  totalPages: number
  /** 名称前缀过滤 */
  prefix: string
  loading: boolean
  error: string | null
  connection: ConnectionState

  connect: () => void
  disconnect: () => void
  setPage: (page: number) => void
  setSize: (size: number) => void
  setPrefix: (prefix: string) => void
  /** 立刻重新取一次数据 */
  refetch: () => void
}

/** 模块级持有轮询的取消函数：store 只存可序列化状态 */
let stopPolling: (() => void) | null = null

export const useTaskListStore = create<TaskListState>((set, get) => {
  /** 按当前分页条件重启轮询，并立刻取一次 */
  const restart = (): void => {
    stopPolling?.()
    const { page, size, prefix } = get()
    stopPolling = startPoll(async () => {
      try {
        const list = await listTasks({ page, size, prefix })
        const current = get()
        // 条件已变（翻页等）：这一轮的结果作废，新的轮询会接手
        if (current.page !== page || current.size !== size || current.prefix !== prefix) return true
        const data = normalizeTaskList(list, { page, size })
        set({
          tasks: data.tasks,
          totalPages: data.totalPages,
          loading: false,
          error: null,
          connection: 'live',
        })
      } catch (reason) {
        set({
          loading: false,
          error: reason instanceof Error ? reason.message : '请求失败',
          connection: 'retrying',
        })
      }
      return false
    }, POLL_INTERVAL)
  }

  /** 翻页 / 改过滤条件后重启；尚未 connect 时不该由翻页动作去启动轮询 */
  const pushQuery = (): void => {
    if (!stopPolling) return
    set({ loading: true })
    restart()
  }

  return {
    tasks: [],
    page: 1,
    size: 20,
    totalPages: 0,
    prefix: '',
    loading: true,
    error: null,
    connection: 'idle',

    connect: () => {
      if (stopPolling) return
      set({ connection: 'connecting', loading: true })
      restart()
    },

    disconnect: () => {
      stopPolling?.()
      stopPolling = null
      set({ connection: 'idle' })
    },

    setPage: (page) => {
      set({ page })
      pushQuery()
    },

    setSize: (size) => {
      // 改变每页条数后回到首页，避免停留在不存在的页码
      set({ size, page: 1 })
      pushQuery()
    },

    setPrefix: (prefix) => {
      set({ prefix, page: 1 })
      pushQuery()
    },

    refetch: () => {
      set({ loading: true, error: null })
      restart()
    },
  }
})

/**
 * 派生统计。
 * 只统计当前页：后端未提供全局状态计数接口，跨页统计会误导用户，
 * 因此展示时需明确标注「当前页」。
 */
export interface TaskStats {
  total: number
  running: number
  pending: number
  paused: number
  failed: number
  stopped: number
  skipped: number
}

export function computeTaskStats(tasks: readonly TaskRes[]): TaskStats {
  const stats: TaskStats = {
    total: tasks.length,
    running: 0,
    pending: 0,
    paused: 0,
    failed: 0,
    stopped: 0,
    skipped: 0,
  }
  for (const task of tasks) {
    switch (task.state) {
      case 'running':
        stats.running += 1
        break
      case 'pending':
        stats.pending += 1
        break
      case 'paused':
        stats.paused += 1
        break
      case 'failed':
        stats.failed += 1
        break
      case 'stopped':
        stats.stopped += 1
        break
      case 'skipped':
        stats.skipped += 1
        break
      default:
        break
    }
  }
  return stats
}
