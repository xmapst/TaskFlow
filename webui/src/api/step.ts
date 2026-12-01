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
export function listSteps(taskName: string): Promise<RpcValue<StepRes[]>> {
  return stream().call<RpcValue<StepRes[]>>('step.list', { task: taskName })
}

/** 步骤详情；code 是该步骤的状态 */
export function getStep(taskName: string, stepName: string): Promise<RpcValue<StepRes>> {
  return stream().call<RpcValue<StepRes>>('step.get', { task: taskName, step: stepName })
}

/**
 * 读取步骤日志。
 *
 * @param offset 已读到的最后一行行号，-1 表示从头开始；只返回行号更大的增量。
 *        code 是步骤状态：进入终态且没有新行，说明日志已完整。
 */
export function getStepLog(
  taskName: string,
  stepName: string,
  offset: number,
): Promise<RpcValue<StepLogRes[]>> {
  return stream().call<RpcValue<StepLogRes[]>>('step.log', { task: taskName, step: stepName, offset })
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
