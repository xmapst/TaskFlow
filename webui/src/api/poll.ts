/**
 * 轮询工具
 *
 * 后端不主动推送任务、步骤与日志：这些数据都由前端按间隔主动拉取。
 * 调用串行执行，上一次未返回不会发起下一次，慢请求不会堆积。
 */

import { CODE } from '@/constants/state'
import type { ResponseCode } from '@/types/api'

/** 查询类调用的返回值：code 是执行状态，data 是查询结果 */
export interface RpcValue<T> {
  code: ResponseCode
  message?: string
  data: T | null
}

/** 任务 / 步骤已进入终态（成功、失败、跳过），状态不会再变化 */
export function isSettledCode(code: number | undefined): boolean {
  return code === CODE.SUCCESS || code === CODE.FAILED || code === CODE.SKIPPED
}

/**
 * 开始轮询。
 *
 * @param tick 每轮执行一次；取消本次轮询时 signal 会中止，返回 true 表示数据已稳定
 * @param interval 两轮之间的间隔毫秒数
 * @returns 取消函数；取消后不会再有新的一轮
 */
export function startPoll(tick: (signal: AbortSignal) => Promise<boolean>, interval: number): () => void {
  const controller = new AbortController()
  let timer: number | undefined

  const run = async (): Promise<void> => {
    let stop = false
    try {
      stop = await tick(controller.signal)
    } catch {
      // tick 自己负责记录错误；这里只保证轮询不因异常中断
    }
    if (controller.signal.aborted || stop) return
    timer = window.setTimeout(() => void run(), interval)
  }

  void run()
  return () => {
    controller.abort()
    window.clearTimeout(timer)
  }
}
