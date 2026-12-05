import React, { useEffect, useState } from 'react'
import { useApp } from '../store'
import { api } from '../lib/api'
import { Button } from '../components/ui'
import type { Task } from '../lib/types'

function statePill(state: string) {
  if (state === 'done') return <span className="pill ok">已完成</span>
  if (state === 'running') return <span className="pill accent">进行中</span>
  if (state === 'failed') return <span className="pill bad">失败</span>
  return <span className="pill">{state}</span>
}

export function Tasks() {
  const { tasks, loadTasks, openModal, tasksLoading } = useApp()
  useEffect(() => { loadTasks() }, [loadTasks])

  return (
    <>
      <div className="page-head">
        <h1>任务</h1>
        <div className="page-actions"><Button onClick={() => loadTasks()} disabled={tasksLoading}>刷新</Button></div>
      </div>
      {tasksLoading
        ? (
          <div className="rows">
            {[0, 1, 2].map((i) => (
              <div className="sk-row" key={i}>
                <div className="grow">
                  <div className="sk sk-title" />
                  <div className="sk sk-sub" />
                </div>
                <div className="sk sk-pill" />
                <div className="sk sk-float" />
              </div>
            ))}
          </div>
        )
        : tasks.length === 0
          ? <div className="empty">暂无任务</div>
          : (
            <div className="rows">
              {tasks.map((t) => (
                <div className="row-item" key={t.id}>
                  <div className="grow">
                    <div className="title">{t.label}</div>
                    <div className="meta">{new Date(t.createdAt).toLocaleString()}{t.error ? ` · ${t.error}` : ''}</div>
                  </div>
                  {statePill(t.state)}
                  <div className="row-actions">
                    <Button variant="sm" onClick={() => openModal('task', { taskId: t.id })}>详情</Button>
                  </div>
                </div>
              ))}
            </div>
          )}
    </>
  )
}

export function TaskDetail({ taskId }: { taskId: string }) {
  const { closeModal, pushToast } = useApp()
  const [task, setTask] = useState<Task | null>(null)

  useEffect(() => {
    let stop = false
    const poll = async () => {
      try {
        const t = await api<Task>('GET', `/api/tasks/${encodeURIComponent(taskId)}`)
        if (!stop) setTask(t)
        if (stop) return
        if (t.state === 'done' || t.state === 'failed') return
      } catch { /* 忽略 */ }
    }
    poll()
    const timer = setInterval(poll, 2000)
    return () => { stop = true; clearInterval(timer) }
  }, [taskId])

  const copyIp = async () => {
    if (!task?.ip) return
    try { await navigator.clipboard.writeText(task.ip); pushToast('已复制') }
    catch { pushToast('复制失败，请手动选择', true) }
  }

  return (
    <div>
      <h2>{task?.label || '任务详情'}</h2>
      {task && (
        <>
          {task.ip && (
            <div className="notice">
              实例公网 IP：<span className="mono">{task.ip}</span>
              <button className="btn btn-sm" style={{ marginLeft: 12 }} onClick={copyIp}>复制</button>
            </div>
          )}
          {task.sshCommand && (
            <div className="notice mono" style={{ fontSize: 12 }}>{task.sshCommand}</div>
          )}
          {task.error && <div className="notice danger">失败原因：{task.error}</div>}
          <ol className="steps">
            {(task.steps || []).map((s, idx) => (
              <li key={idx}>
                <span className={`step-dot ${s.status === 'ok' ? 'ok' : s.status === 'running' ? 'running' : s.status === 'fail' ? 'fail' : ''}`} />
                <div>
                  <div>{s.label}</div>
                  {s.detail && <div className="step-detail">{s.detail}</div>}
                </div>
              </li>
            ))}
          </ol>
        </>
      )}
      <div className="modal-foot">
        <Button onClick={closeModal}>关闭</Button>
      </div>
    </div>
  )
}
