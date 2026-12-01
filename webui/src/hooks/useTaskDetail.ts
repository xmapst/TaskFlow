/**
 * 任务详情轮询
 *
 * 后端不主动推送：每秒调用一次 task.get，任务进入终态（成功 / 失败 / 跳过）
 * 后停止轮询。调用失败（断线等）不会中断轮询，连接恢复后自然续上。
 */

import { useEffect, useState } from 'react'
import type { TaskRes } from '@/types/api'
import { getTask } from '@/api/task'
import { isSettledCode, startPoll } from '@/api/poll'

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
}

/**
 * 轮询单个任务的详情。
 * @param taskName 任务名；传 null 表示不轮询（如弹窗未打开）
 */
export function useTaskDetail(taskName: string | null): TaskDetailResult {
  const [task, setTask] = useState<TaskRes | null>(null)
  const [code, setCode] = useState<number | null>(null)
  const [message, setMessage] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [live, setLive] = useState(false)

  useEffect(() => {
    if (!taskName) {
      setTask(null)
      setCode(null)
      setMessage('')
      setError(null)
      setLive(false)
      return
    }

    let disposed = false
    setTask(null)
    setCode(null)
    setMessage('')
    setLoading(true)
    setError(null)
    setLive(true)

    const stop = startPoll(async () => {
      try {
        const result = await getTask(taskName)
        if (disposed) return true
        if (!result.data) {
          // 任务不存在（已被删除）：没有继续轮询的意义
          setError(result.message || '任务不存在')
          setLoading(false)
          setLive(false)
          return true
        }
        setTask(result.data)
        setCode(result.code)
        setMessage(result.message ?? '')
        setLoading(false)
        setError(null)
        if (isSettledCode(result.code)) {
          setLive(false)
          return true
        }
        return false
      } catch (reason) {
        if (!disposed) {
          setError(reason instanceof Error ? reason.message : '请求失败')
          setLoading(false)
        }
        return false
      }
    }, POLL_INTERVAL)

    return () => {
      disposed = true
      stop()
      setLive(false)
    }
  }, [taskName])

  return { task, code, message, loading, error, live }
}
