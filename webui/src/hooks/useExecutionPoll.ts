import { useCallback, useEffect, useRef, useState } from 'react'
import { isSettledCode, startPoll, type RpcValue } from '@/api/poll'
import { CODE } from '@/constants/state'

type Query<T> = (signal: AbortSignal) => Promise<RpcValue<T>>

interface PollState<T> {
  data: T | null
  code: number | null
  message: string
  loading: boolean
  error: string | null
  live: boolean
  finished: boolean
}

const idle = { data: null, code: null, message: '', loading: false, error: null, live: false, finished: false }
const loading = { ...idle, loading: true, live: true }

/** 查询函数的身份随任务或步骤变化，响应只对发起查询的目标可见。 */
export function useExecutionPoll<T>(
  query: Query<T> | null,
  interval: number,
  missingMessage: string,
  legacyMissingMessage?: string,
) {
  const [snapshot, setSnapshot] = useState<{ query: Query<T>; state: PollState<T> } | null>(null)
  const [revision, setRevision] = useState(0)
  const active = useRef<{ query: Query<T>; stop: () => void } | null>(null)

  const refresh = useCallback(() => {
    if (!active.current || active.current.query !== query) return
    active.current.stop()
    setRevision((value) => value + 1)
  }, [query])

  useEffect(() => {
    if (!query) {
      setSnapshot(null)
      return
    }

    setSnapshot((previous) => {
      const current = previous?.query === query ? previous.state : idle
      return {
        query,
        state: { ...current, loading: current.data === null, error: null, live: true, finished: false },
      }
    })
    const stop = startPoll(async (signal) => {
      try {
        const result = await query(signal)
        if (signal.aborted) return true
        if (result.data == null) {
          const missing = result.code === CODE.NO_DATA
            || (legacyMissingMessage !== undefined && result.message === legacyMissingMessage)
          if (!missing) throw new Error(result.message || '请求失败')
          setSnapshot({ query, state: { ...idle, code: result.code, error: result.message || missingMessage } })
          return true
        }

        const finished = isSettledCode(result.code)
        setSnapshot({
          query,
          state: { ...idle, data: result.data, code: result.code, message: result.message ?? '', live: !finished, finished },
        })
        return finished
      } catch (reason) {
        if (signal.aborted) return true
        const error = reason instanceof Error ? reason.message : '请求失败'
        setSnapshot((previous) => {
          const current = previous?.query === query ? previous.state : idle
          return { query, state: { ...current, loading: false, live: false, error } }
        })
        return false
      }
    }, interval)
    active.current = { query, stop }

    return () => {
      active.current = null
      stop()
    }
  }, [query, interval, missingMessage, legacyMissingMessage, revision])

  const state = snapshot?.query === query ? snapshot.state : query ? loading : idle
  return { ...state, refresh }
}
