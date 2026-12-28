/**
 * 步骤接口
 *
 * 列表、详情与日志都是 /api/v1/ws 上的一次性调用，后端不会主动推送，
 * 由前端按间隔轮询（见 poll.ts）。日志用偏移量取增量。
 */

import type { ManageAction, StepLogRes, StepRes } from '@/types/api'
import type { RpcValue } from './poll'
import { stream } from './socket'

/** 步骤列表；code 是所属任务的状态 */
export function listSteps(taskName: string, signal?: AbortSignal): Promise<RpcValue<StepRes[]>> {
  return stream().call<RpcValue<StepRes[]>>('step.list', { task: taskName }, undefined, signal)
}

/** 步骤详情；code 是该步骤的状态 */
export function getStep(taskName: string, stepName: string, signal?: AbortSignal): Promise<RpcValue<StepRes>> {
  return stream().call<RpcValue<StepRes>>('step.get', { task: taskName, step: stepName }, undefined, signal)
}

interface StepLogPage extends RpcValue<StepLogRes[]> {
  /** 旧版服务只返回日志行和执行状态。 */
  nextOffset?: number
  done?: boolean
}

/** offset 为已读到的最后一行行号，-1 表示从头开始。 */
export function getStepLog(
  taskName: string,
  stepName: string,
  offset: number,
  signal?: AbortSignal,
): Promise<StepLogPage> {
  return stream().call<StepLogPage>('step.log', { task: taskName, step: stepName, offset }, undefined, signal)
}

/**
 * 管理步骤：终止 / 挂起 / 恢复。
 *
 * 走实时连接的 step.manage 调用。后端先校验所属任务处于
 * running/pending/paused，再校验步骤本身，任一不满足即报错，
 * 因此按钮可用性需同时考虑任务与步骤状态。
 */
export function manageStep(
  taskName: string,
  stepName: string,
  action: ManageAction,
  duration?: string,
): Promise<void> {
  return stream().call<void>('step.manage', {
    task: taskName,
    step: stepName,
    action,
    duration: duration ?? '',
  })
}
