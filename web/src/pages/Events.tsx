import React, { useEffect } from 'react'
import { useApp } from '../store'
import { Button, Pill } from '../components/ui'

export function Events() {
  const { events, loadEvents } = useApp()
  useEffect(() => { loadEvents() }, [loadEvents])

  return (
    <>
      <div className="page-head">
        <h1>事件</h1>
        <div className="page-actions"><Button onClick={() => loadEvents()}>刷新</Button></div>
      </div>
      {events.length === 0
        ? <div className="empty">暂无事件</div>
        : (
          <div className="rows">
            {events.map((e, idx) => (
              <div className="row-item" key={e.id || idx}>
                <div className="grow">
                  <div className="title">{e.message}</div>
                  <div className="meta">{new Date(e.at).toLocaleString()} · {e.type}</div>
                </div>
                <Pill ok={e.level !== 'error'} warn={e.level === 'warn'} bad={e.level === 'error'}>{e.level}</Pill>
              </div>
            ))}
          </div>
        )}
    </>
  )
}
