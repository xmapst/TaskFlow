import { useEffect, useRef, useState } from 'react'
import { Alert, Button, Modal, Space } from '@arco-design/web-react'
import { IconFullscreen, IconFullscreenExit } from '@arco-design/web-react/icon'
import { Terminal } from '@xterm/xterm'
import { EmptyHint, LiveBadge, LoadingBlock, MetaItem, MetaList, Page } from '@/components/common/Layout'
import { ListCard, ListGrid, ListTable, ListToolbar, ListViewSwitch, useListView } from '@/components/common/ListView'
import { startPoll } from '@/api/poll'
import { disconnectSession, listSessions, TerminalHttpError, watchSession, type WebShellSession as Session } from '@/api/terminal'
import { fitTerminalViewport } from '@/utils/terminalViewport'
import '@xterm/xterm/css/xterm.css'
import '../components/common/TermModal.scss'
import './WebShellSessions.scss'

/** 会话列表轮询间隔 */
const POLL_INTERVAL = 2_000

function LiveTerminal({ session }: { session: Session }) {
  const viewport = useRef<HTMLDivElement>(null)
  const host = useRef<HTMLDivElement>(null)
  const [message, setMessage] = useState('正在连接…')
  useEffect(() => {
    if (!viewport.current || !host.current) return
    const term = new Terminal({ disableStdin: true, scrollback: 1000, theme: { background: '#000000' } })
    for (const code of [0, 1, 2, 8, 52]) term.parser.registerOscHandler(code, () => true)
    term.open(host.current)
    const stopFitting = fitTerminalViewport(viewport.current, host.current)
    const resize = (cols: unknown, rows: unknown) => {
      if (typeof cols === 'number' && typeof rows === 'number' && Number.isInteger(cols) && Number.isInteger(rows) &&
          cols > 0 && rows > 0 && cols <= 1000 && rows <= 1000 && cols * rows <= 150_000) term.resize(cols, rows)
    }
    const controller = new AbortController()
    // 写入完成后才能调整尺寸，避免旧输出按新尺寸换行。
    let pending = Promise.resolve()
    const enqueue = (apply: () => void | Promise<void>) => {
      pending = pending.then(() => {
        if (!controller.signal.aborted) return apply()
      })
    }
    // NDJSON 流：首个非空行是录像头，之后每行一个 asciinema v2 事件；空行是保活
    let started = false
    const onLine = (line: string) => {
      if (!line.trim()) return
      let event: unknown
      try { event = JSON.parse(line) } catch { controller.abort(); setMessage('会话数据格式无效。'); return }
      if (!started) {
        const header = event as { version?: unknown; width?: unknown; height?: unknown } | null
        if (header?.version !== 2) {
          controller.abort()
          setMessage('会话数据格式无效。')
          return
        }
        resize(header.width, header.height)
        started = true
        setMessage('实时观看 · 只读')
        return
      }
      if (!Array.isArray(event) || typeof event[2] !== 'string') return
      const value: string = event[2]
      if (event[1] === 'r') {
        const size = /^(\d{1,4})x(\d{1,4})$/.exec(value)
        if (size) enqueue(() => resize(Number(size[1]), Number(size[2])))
      } else if (event[1] === 'o') {
        enqueue(() => new Promise<void>((resolve) => term.write(value, () => resolve())))
      }
    }
    watchSession(session.id, onLine, controller.signal).then(
      () => setMessage('观看连接已结束。'),
      (reason: unknown) => {
        if (controller.signal.aborted) return
        if (reason instanceof TerminalHttpError && reason.status === 404) setMessage('会话已结束或不存在。')
        else if (reason instanceof TerminalHttpError && reason.status === 503) setMessage('会话已结束或观看人数已满。')
        else setMessage(reason instanceof Error ? reason.message : '观看连接中断。')
      },
    )
    return () => { controller.abort(); stopFitting(); term.dispose() }
  }, [session.id])
  return <>
    <div ref={viewport} className="live-terminal__viewport" aria-label="实时终端"><div ref={host} className="live-terminal__screen" /></div>
    <p role="status" className="live-terminal__status">{message}</p>
  </>
}

export function WebShellSessionsPage() {
  const [view, switchView] = useListView('aef-session-view', 'table')
  const [refresh, setRefresh] = useState(0)
  const [connection, setConnection] = useState<'connecting' | 'live' | 'reconnecting' | 'closed'>('connecting')
  const [rows, setRows] = useState<Session[]>([])
  const [watching, setWatching] = useState<Session | null>(null)
  const [expanded, setExpanded] = useState(false)
  const [disconnect, setDisconnect] = useState<Session | null>(null)
  const [disconnecting, setDisconnecting] = useState(false)
  const [actionError, setActionError] = useState('')
  useEffect(() => {
    // 后端不推送会话变化：定时取整份列表。首次失败判定为已断开，
    // 之后偶发失败只提示列表可能过期，恢复后自动回到 live。
    const controller = new AbortController()
    let loaded = false
    const stop = startPoll(async () => {
      try {
        const list = await listSessions(controller.signal)
        if (controller.signal.aborted) return true
        loaded = true
        setRows(Array.isArray(list) ? list : [])
        setConnection('live')
      } catch {
        if (controller.signal.aborted) return true
        setConnection(loaded ? 'reconnecting' : 'closed')
        if (!loaded) return true
      }
      return false
    }, POLL_INTERVAL)
    return () => { controller.abort(); stop() }
  }, [refresh])
  const connectedTime = (row: Session) => new Date(row.connectedAt).toLocaleString()
  const actions = (row: Session) => <Space wrap>
    <Button size="small" onClick={() => setWatching(row)}>观看</Button>
    <Button size="small" status="danger" onClick={() => { setActionError(''); setDisconnect(row) }}>强制断开</Button>
  </Space>
  return <>
    <Page toolbar={<ListToolbar left={<span>{rows.length} 个会话</span>} right={<>
      <LiveBadge live={connection === 'live'} {...(connection === 'closed' ? { label: '已断开' } : {})} />
      <ListViewSwitch value={view} onChange={switchView} />
    </>} />}>
      <div className="webshell-sessions">
        {connection === 'reconnecting' && <Alert type="warning" content="列表刷新失败，正在重试；当前列表可能不是最新。" />}
        {connection === 'closed' && <Alert type="error" content="无法连接在线会话列表。" action={<Button size="small" onClick={() => { setConnection('connecting'); setRefresh((value) => value + 1) }}>重试</Button>} />}
        {actionError && <Alert type="error" content={actionError} />}
        {connection === 'connecting' ? <LoadingBlock tip="加载在线会话" /> : rows.length === 0 ?
          <EmptyHint description={connection === 'live' ? '暂无在线会话' : '等待会话列表'} /> : view === 'table' ?
          <ListTable<Session> rowKey="id" data={rows} scroll={{ x: 680 }} columns={[
            { title: '会话 ID', dataIndex: 'id', ellipsis: true },
            { title: '连接时间', width: 175, render: (_, row) => connectedTime(row) },
            { title: '对端地址', dataIndex: 'remoteAddr', width: 150, ellipsis: true },
            { title: '操作', width: 160, render: (_, row) => actions(row) },
          ]} /> : <ListGrid>{rows.map((row) => <ListCard key={row.id} title={row.id} footer={actions(row)}>
            <MetaList><MetaItem label="连接时间" value={connectedTime(row)} mono /><MetaItem label="对端地址" value={row.remoteAddr} mono /></MetaList>
          </ListCard>)}</ListGrid>}
      </div>
    </Page>
    <Modal
      title={<div className="term-modal__title">
        <span title={watching?.id}>实时观看{watching ? ` · ${watching.id}` : ''}</span>
        <Button type="text" size="small" aria-label={expanded ? '退出最大化' : '最大化'}
          title={expanded ? '退出最大化' : '最大化'} icon={expanded ? <IconFullscreenExit /> : <IconFullscreen />}
          onClick={() => setExpanded((value) => !value)} />
      </div>}
      visible={watching !== null} footer={null}
      className={`term-modal live-terminal${expanded ? ' term-modal--expanded' : ''}`}
      onCancel={() => { setWatching(null); setExpanded(false) }}
    >
      {watching && <LiveTerminal key={watching.id} session={watching} />}
    </Modal>
    <Modal title="强制断开会话" visible={disconnect !== null} okText="断开" cancelText="取消" okButtonProps={{ status: 'danger' }}
      confirmLoading={disconnecting} onCancel={() => { if (!disconnecting) setDisconnect(null) }} onOk={async () => {
        if (!disconnect || disconnecting) return
        const id = disconnect.id
        setDisconnecting(true)
        try {
          await disconnectSession(id)
          setRows((current) => current.filter((row) => row.id !== id))
        } catch (err) {
          setActionError(err instanceof TerminalHttpError && err.status === 404 ? '会话已结束或不存在。' : (err as Error).message)
        }
        finally { setDisconnecting(false); setDisconnect(null) }
      }}>此操作将终止该 WebShell 连接。确认继续？</Modal>
  </>
}
