import { type FormEvent, type JSX, useEffect, useState } from 'react'
import { Button, Input } from '@arco-design/web-react'
import { API } from '@/config/endpoints'
import { sessionHeaders, setSessionProof } from '@/api/session'
import { IconLogo } from '@/components/common/icons'
import { LoadingBlock } from '@/components/common/Layout'
import { App } from '@/App'
import './AuthGate.scss'

interface SessionStatus {
  enabled: boolean
  authenticated: boolean
  csrf?: string
}

async function sessionStatus(signal: AbortSignal): Promise<SessionStatus> {
  const response = await fetch(API.session(), { cache: 'no-store', signal })
  if (!response.ok) throw new Error('无法检查登录状态')
  return (await response.json()) as SessionStatus
}

async function logout(): Promise<void> {
  const response = await fetch(API.session(), {
    method: 'DELETE',
    headers: sessionHeaders(),
    signal: AbortSignal.timeout(10_000),
  })
  if (!response.ok) throw new Error('退出登录失败')
  window.location.reload()
}

export function AuthGate(): JSX.Element {
  const [session, setSession] = useState<SessionStatus>()
  const [unreachable, setUnreachable] = useState(false)
  const [error, setError] = useState('')
  const [loggingIn, setLoggingIn] = useState(false)
  const authenticated = session?.enabled && session.authenticated

  useEffect(() => {
    const controller = new AbortController()
    sessionStatus(AbortSignal.any([controller.signal, AbortSignal.timeout(10_000)]))
      .then((status) => {
        if (controller.signal.aborted) return
        setSessionProof(status.csrf ?? '')
        setSession(status)
      })
      .catch(() => { if (!controller.signal.aborted) setUnreachable(true) })
    return () => controller.abort()
  }, [])

  useEffect(() => {
    if (!authenticated) return
    const controller = new AbortController()
    const refresh = (): void => {
      sessionStatus(AbortSignal.any([controller.signal, AbortSignal.timeout(10_000)]))
        .then((status) => {
          if (!controller.signal.aborted && (!status.authenticated || status.csrf !== session?.csrf)) {
            window.location.reload()
          }
        })
        .catch(() => { /* Check again on the next poll after a network error. */ })
    }
    const timer = window.setInterval(refresh, 30_000)
    window.addEventListener('focus', refresh)
    return () => {
      controller.abort()
      window.clearInterval(timer)
      window.removeEventListener('focus', refresh)
    }
  }, [authenticated, session?.csrf])

  async function login(event: FormEvent<HTMLFormElement>): Promise<void> {
    event.preventDefault()
    if (loggingIn) return
    const token = String(new FormData(event.currentTarget).get('token') ?? '').trim()
    if (!token) {
      setError('请输入 API Token')
      return
    }
    setError('')
    setLoggingIn(true)
    try {
      const response = await fetch(API.session(), {
        method: 'POST',
        headers: { Authorization: `Bearer ${token}` },
        redirect: 'error',
        signal: AbortSignal.timeout(10_000),
      })
      if (response.ok) {
        const status = await sessionStatus(AbortSignal.timeout(10_000))
        if (status.authenticated) {
          setSessionProof(status.csrf ?? '')
          setSession(status)
        } else {
          setError('无法建立登录会话，请检查浏览器是否允许 Cookie')
        }
      } else {
        setError(response.status === 401 ? 'API Token 无效' : '登录失败，请重试')
      }
    } catch {
      setError('无法连接服务，请重试')
    } finally {
      setLoggingIn(false)
    }
  }

  if (session?.authenticated) return <App {...(session.enabled ? { onLogout: logout } : {})} />
  if (!session && !unreachable) {
    return <main className="auth-gate"><LoadingBlock tip="检查登录状态" /></main>
  }

  return (
    <main className="auth-gate">
      <section className="auth-gate__panel" aria-labelledby="auth-title">
        <div className="auth-gate__brand">
          <IconLogo size={24} />
          <h1 id="auth-title">TaskFlow</h1>
        </div>
        {unreachable ? (
          <>
            <p role="alert">无法检查登录状态</p>
            <Button type="primary" long onClick={() => window.location.reload()}>重试</Button>
          </>
        ) : (
          <form onSubmit={(event) => { void login(event) }}>
            <label htmlFor="api-token">API Token</label>
            <Input.Password id="api-token" name="token" autoComplete="current-password" required />
            {error && <p className="auth-gate__error" role="alert">{error}</p>}
            <Button type="primary" htmlType="submit" long loading={loggingIn}>登录</Button>
          </form>
        )}
      </section>
    </main>
  )
}
