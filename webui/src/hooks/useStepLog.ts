/**
 * 步骤日志轮询
 *
 * 后端不主动推送日志：前端带着偏移量（已读到的最后一行行号）调用 step.log，
 * 每次只取行号更大的增量。
 *  - 离开日志页签时暂停，回来后从上次的游标继续；
 *  - 收到 done 才停止轮询；读取失败时保留游标并重试。
 */

import { useCallback, useEffect, useRef, useState } from 'react'
import type { StepLogRes } from '@/types/api'
import { getStepLog } from '@/api/step'
import { isSettledCode, startPoll } from '@/api/poll'

/** 单个步骤保留的最大行数。超出后丢弃最旧的行，防止长任务耗尽内存 */
const MAX_LINES = 20_000
/** 偏移量取 -1 表示从头开始 */
const FROM_START = -1
const POLL_INTERVAL = 300

export interface StepLogResult {
  lines: StepLogRes[]
  /** 是否仍在轮询（日志未取完） */
  live: boolean
  /** 日志已完整取回 */
  finished: boolean
  /** 是否被截断（达到行数上限） */
  truncated: boolean
  clear: () => void
}

export function useStepLog(
  taskName: string | null,
  stepName: string | null,
  enabled = true,
): StepLogResult {
  const [{ lines, truncated }, setOutput] = useState<{ lines: StepLogRes[]; truncated: boolean }>({
    lines: [],
    truncated: false,
  })
  const [live, setLive] = useState(false)
  const [finished, setFinished] = useState(false)

  /** 已读到的最后一行行号；清空显示不重置它，否则会把已读日志重新取一遍 */
  const offset = useRef(FROM_START)

  const clear = useCallback(() => {
    setOutput({ lines: [], truncated: false })
  }, [])

  useEffect(() => {
    offset.current = FROM_START
    clear()
    setFinished(false)
  }, [taskName, stepName, clear])

  useEffect(() => {
    if (!taskName || !stepName || !enabled || finished) return
    setLive(true)
    const stop = startPoll(async (signal) => {
      const result = await getStepLog(taskName, stepName, offset.current, signal)
      if (signal.aborted) return true
      const incoming = result.data ?? []
      offset.current = result.nextOffset ?? incoming.at(-1)?.line ?? offset.current
      if (incoming.length > 0) {
        setOutput((previous) => {
          const merged = previous.lines.concat(incoming)
          if (merged.length <= MAX_LINES) return { ...previous, lines: merged }
          return { lines: merged.slice(-MAX_LINES), truncated: true }
        })
      }
      // 旧版服务在终态后还需要读取一次空页。
      const done = result.done ?? (incoming.length === 0 && isSettledCode(result.code))
      if (done) setFinished(true)
      return done
    }, POLL_INTERVAL)

    return () => {
      stop()
      setLive(false)
    }
  }, [taskName, stepName, enabled, finished])

  return { lines, live, finished, truncated, clear }
}

/** 把日志行拼成纯文本，用于复制与导出 */
export function linesToText(lines: readonly StepLogRes[]): string {
  return lines.map((line) => line.content).join('\n')
}
