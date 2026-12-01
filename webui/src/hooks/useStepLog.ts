/**
 * 步骤日志轮询
 *
 * 后端不主动推送日志：前端带着偏移量（已读到的最后一行行号）调用 step.log，
 * 每次只取行号更大的增量。
 *  - running 状态每 300ms 取一次；
 *  - pending / paused 没有真实日志，按较慢的间隔继续等；
 *  - 步骤进入终态后，再取到一次「没有新行」即说明日志完整，停止轮询；
 *  - 偏移量只随真实日志行推进，不会因重试而重复收录。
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

export function useStepLog(taskName: string | null, stepName: string | null): StepLogResult {
  const [lines, setLines] = useState<StepLogRes[]>([])
  const [live, setLive] = useState(false)
  const [finished, setFinished] = useState(false)
  const [truncated, setTruncated] = useState(false)

  /** 已读到的最后一行行号；清空显示不重置它，否则会把已读日志重新取一遍 */
  const offset = useRef(FROM_START)

  const clear = useCallback(() => {
    setLines([])
    setTruncated(false)
  }, [])

  useEffect(() => {
    if (!taskName || !stepName) {
      setLines([])
      setLive(false)
      setFinished(false)
      return
    }

    // 切换步骤时重置全部累积状态
    offset.current = FROM_START
    setLines([])
    setTruncated(false)
    setFinished(false)
    setLive(true)

    let disposed = false

    const stop = startPoll(async () => {
      try {
        const result = await getStepLog(taskName, stepName, offset.current)
        if (disposed) return true
        const incoming = result.data ?? []
        if (incoming.length > 0) {
          offset.current = incoming.at(-1)?.line ?? offset.current
          setLines((previous) => {
            const merged = previous.concat(incoming)
            if (merged.length <= MAX_LINES) return merged
            setTruncated(true)
            return merged.slice(merged.length - MAX_LINES)
          })
          // 这一批之后可能还有，不能据此判定结束
          return false
        }
        if (isSettledCode(result.code)) {
          // 终态且没有新行：日志已完整
          setLive(false)
          setFinished(true)
          return true
        }
        return false
      } catch {
        // 断线等瞬时错误：保留偏移量，下一轮接着取
        return false
      }
    }, POLL_INTERVAL)

    return () => {
      disposed = true
      stop()
      setLive(false)
    }
  }, [taskName, stepName])

  return { lines, live, finished, truncated, clear }
}

/** 把日志行拼成纯文本，用于复制与导出 */
export function linesToText(lines: readonly StepLogRes[]): string {
  return lines.map((line) => line.content).join('\n')
}
