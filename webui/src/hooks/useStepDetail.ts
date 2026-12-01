/**
 * 步骤详情轮询
 *
 * 与任务详情同构：每秒调用一次 step.get，步骤进入终态后停止。
 *
 * 详情比列表项多出 kind / content / env / timeout / retryPolicy，是步骤抽屉里「配置」区域的唯一数据来源。
 */

import { useEffect, useState } from 'react'
import type { StepRes } from '@/types/api'
import { getStep } from '@/api/step'
import { isSettledCode, startPoll } from '@/api/poll'

const POLL_INTERVAL = 1_000

export interface StepDetailResult {
  step: StepRes | null
  code: number | null
  message: string
  loading: boolean
  error: string | null
  /** 是否仍在轮询（步骤未进入终态） */
  live: boolean
}

export function useStepDetail(
  taskName: string | null,
  stepName: string | null,
): StepDetailResult {
  const [step, setStep] = useState<StepRes | null>(null)
  const [code, setCode] = useState<number | null>(null)
  const [message, setMessage] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [live, setLive] = useState(false)

  useEffect(() => {
    if (!taskName || !stepName) {
      setStep(null)
      setCode(null)
      setMessage('')
      setError(null)
      setLive(false)
      return
    }

    let disposed = false
    setStep(null)
    setCode(null)
    setMessage('')
    setLoading(true)
    setError(null)
    setLive(true)

    const stop = startPoll(async () => {
      try {
        const result = await getStep(taskName, stepName)
        if (disposed) return true
        if (!result.data) {
          setError(result.message || '步骤不存在')
          setLoading(false)
          setLive(false)
          return true
        }
        setStep(result.data)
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
  }, [taskName, stepName])

  return { step, code, message, loading, error, live }
}
