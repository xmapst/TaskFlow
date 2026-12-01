/**
 * 版本与服务健康
 *
 * 每次连接成功后刷新版本与健康状态，连接期间继续定期检查。
 */

import { useEffect, useState } from 'react'
import type { VersionRes } from '@/types/api'
import { fetchHealthyz, fetchVersion } from '@/api/system'
import { stream } from '@/api/socket'

/** 健康检查间隔。30 秒足以反映服务异常，又不会造成额外压力 */
const HEALTH_INTERVAL = 30_000
const INITIAL_HEALTH_TIMEOUT = 10_000

export interface VersionResult {
  version: VersionRes | null
  /** null 表示正在等待首次健康检查 */
  healthy: boolean | null
}

export function useVersion(): VersionResult {
  const [version, setVersion] = useState<VersionRes | null>(null)
  const [healthy, setHealthy] = useState<boolean | null>(null)

  useEffect(() => {
    const rpc = stream()
    let generation = 0
    let reported = false
    let timer: number | undefined
    const initialTimer = window.setTimeout(() => report(false), INITIAL_HEALTH_TIMEOUT)

    function report(reachable: boolean): void {
      reported = true
      window.clearTimeout(initialTimer)
      setHealthy(reachable)
    }

    function stopChecks(): void {
      generation++
      window.clearTimeout(timer)
    }

    const check = async (current: number): Promise<void> => {
      let reachable = false
      try {
        await fetchHealthyz()
        reachable = true
      } catch {
        // 连接中断时，由当前连接的监听器更新状态。
      }
      if (current !== generation) return
      report(reachable)
      timer = window.setTimeout(() => void check(current), HEALTH_INTERVAL)
    }

    const offDisconnect = rpc.onDisconnect(() => {
      stopChecks()
      if (reported) report(false)
    })
    const offConnect = rpc.onConnect(() => {
      stopChecks()
      const current = generation
      void fetchVersion().then((result) => {
        if (current === generation) setVersion(result)
      }, () => { /* 版本查询失败不影响连通状态。 */ })
      void check(current)
    })

    return () => {
      offConnect()
      offDisconnect()
      window.clearTimeout(initialTimer)
      stopChecks()
    }
  }, [])

  return { version, healthy }
}
