/**
 * 步骤详情轮询
 *
 * 与任务详情同构：每秒调用一次 step.get，步骤进入终态后停止。
 *
 * 详情比列表项多出 kind / content / env / timeout / retryPolicy，是步骤抽屉里「配置」区域的唯一数据来源。
 */

import { useMemo } from 'react'
import type { StepRes } from '@/types/api'
import { getStep } from '@/api/step'
import { useExecutionPoll } from './useExecutionPoll'

const POLL_INTERVAL = 1_000

export interface StepDetailResult {
  step: StepRes | null
  code: number | null
  message: string
  loading: boolean
  error: string | null
  /** 是否仍在轮询（步骤未进入终态） */
  live: boolean
  refresh: () => void
}

export function useStepDetail(taskName: string | null, stepName: string | null): StepDetailResult {
  const query = useMemo(
    () => taskName && stepName ? (signal: AbortSignal) => getStep(taskName, stepName, signal) : null,
    [taskName, stepName],
  )
  const { data: step, ...state } = useExecutionPoll(query, POLL_INTERVAL, '步骤不存在', 'step not found')
  return { ...state, step }
}
