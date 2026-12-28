/**
 * 任务详情轮询
 *
 * 后端不主动推送：每秒调用一次 task.get，任务进入终态（成功 / 失败 / 跳过）
 * 后停止轮询。调用失败（断线等）不会中断轮询，连接恢复后自然续上。
 */

import { useMemo } from 'react'
import type { TaskRes } from '@/types/api'
import { getTask } from '@/api/task'
import { useExecutionPoll } from './useExecutionPoll'

const POLL_INTERVAL = 1_000

export interface TaskDetailResult {
  task: TaskRes | null
  /** 后端返回的状态码，反映当前执行态 */
  code: number | null
  /** 后端聚合消息，含状态计数汇总 */
  message: string
  loading: boolean
  error: string | null
  /** 是否仍在轮询（任务未进入终态） */
  live: boolean
  finished: boolean
  refresh: () => void
}

/**
 * 轮询单个任务的详情。
 * @param taskName 任务名；传 null 表示不轮询（如弹窗未打开）
 */
export function useTaskDetail(taskName: string | null): TaskDetailResult {
  const query = useMemo(
    () => taskName ? (signal: AbortSignal) => getTask(taskName, signal) : null,
    [taskName],
  )
  const { data: task, ...state } = useExecutionPoll(query, POLL_INTERVAL, '任务不存在', 'task not found')
  return { ...state, task }
}
