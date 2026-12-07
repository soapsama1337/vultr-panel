import React, { useEffect, useRef, useState } from 'react'
import { Icons } from './icons'

type ButtonProps = React.ButtonHTMLAttributes<HTMLButtonElement> & {
  variant?: 'default' | 'primary' | 'danger' | 'sm' | 'link'
}

export function Button({ variant = 'default', className = '', children, ...rest }: ButtonProps) {
  const cls = ['btn', variant === 'primary' && 'btn-primary', variant === 'danger' && 'btn-danger',
    variant === 'sm' && 'btn-sm', variant === 'link' && 'btn-link', className].filter(Boolean).join(' ')
  return <button className={cls} {...rest}>{children}</button>
}

export function Input(props: React.InputHTMLAttributes<HTMLInputElement>) {
  return <input className="input" {...props} />
}
export function Select(props: React.SelectHTMLAttributes<HTMLSelectElement>) {
  return <select className="select" {...props} />
}
export function Textarea(props: React.TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return <textarea className="textarea" {...props} />
}

export function Field({ label, children, hint }: { label: string; children: React.ReactNode; hint?: React.ReactNode }) {
  return (
    <div className="field">
      <label>{label}</label>
      {children}
      {hint && <div className="hint">{hint}</div>}
    </div>
  )
}

export function Pill({ ok, warn, bad, accent, children }: { ok?: boolean; warn?: boolean; bad?: boolean; accent?: boolean; children: React.ReactNode }) {
  const cls = ['pill', ok && 'ok', warn && 'warn', bad && 'bad', accent && 'accent'].filter(Boolean).join(' ')
  return <span className={cls}>{children}</span>
}

export function Stat({ num, label }: { num: React.ReactNode; label: React.ReactNode }) {
  return (
    <div className="stat">
      <div className="stat-num">{num}</div>
      <div className="stat-label">{label}</div>
    </div>
  )
}

export function Notice({ danger, children }: { danger?: boolean; children: React.ReactNode }) {
  return <div className={`notice${danger ? ' danger' : ''}`}>{children}</div>
}

export function Empty({ children }: { children: React.ReactNode }) {
  return <div className="empty">{children}</div>
}

export function Loading() {
  return (
    <div className="loading" role="status" aria-live="polite">
      <span className="spinner" />
      <span>加载中…</span>
    </div>
  )
}

// 弹窗外壳：遮罩 + 滚动锁 + Esc 关闭
export function ModalShell({ wide, onClose, children }: { wide?: boolean; onClose: () => void; children: React.ReactNode }) {
  useEffect(() => {
    document.documentElement.classList.add('modal-open')
    document.body.style.overflow = 'hidden'
    document.documentElement.style.overflow = 'hidden'
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') onClose() }
    window.addEventListener('keydown', onKey)
    return () => {
      document.documentElement.classList.remove('modal-open')
      document.body.style.overflow = ''
      document.documentElement.style.overflow = ''
      window.removeEventListener('keydown', onKey)
    }
  }, [onClose])

  return (
    <div className="overlay" onClick={(e) => { if (e.target === e.currentTarget) onClose() }}>
      <div className={`modal${wide ? ' wide' : ''}`} onClick={(e) => e.stopPropagation()}>
        {children}
      </div>
    </div>
  )
}

export function ModalFoot({ children, start }: { children: React.ReactNode; start?: boolean }) {
  return <div className="modal-foot" style={start ? { justifyContent: 'flex-start', flexWrap: 'wrap' } : undefined}>{children}</div>
}

export function ToastHost({ items }: { items: { id: number; msg: string; bad: boolean }[] }) {
  return (
    <div id="toast-root">
      {items.map((t) => <div key={t.id} className={`toast${t.bad ? ' bad' : ''}`}>{t.msg}</div>)}
    </div>
  )
}

export function IconBtn({ icon: Icon, onClick, title, danger }: { icon: keyof typeof Icons; onClick: () => void; title: string; danger?: boolean }) {
  const C = Icons[Icon] as React.ComponentType<Record<string, unknown>>
  return (
    <button className="foot-btn" title={title} onClick={onClick} style={danger ? { color: 'var(--danger)' } : undefined}>
      <C size={24} strokeWidth={1.5} color="currentColor" />
    </button>
  )
}

export interface MenuItem { label: string; danger?: boolean; onSelect: () => void }

// 行内操作下拉菜单：点击触发按钮展开，点击外部 / Esc / 选中项后关闭。
export function Menu({ label = '操作', items }: { label?: string; items: MenuItem[] }) {
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!open) return
    const onDoc = (e: MouseEvent) => { if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false) }
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setOpen(false) }
    document.addEventListener('mousedown', onDoc)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDoc)
      document.removeEventListener('keydown', onKey)
    }
  }, [open])
  return (
    <div className="menu" ref={ref}>
      <button type="button" className={`menu-trigger${open ? ' open' : ''}`} aria-haspopup="menu" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
        {label} <span className="menu-caret">▾</span>
      </button>
      {open && (
        <div className="menu-panel" role="menu">
          {items.map((it) => (
            <button
              key={it.label}
              type="button"
              role="menuitem"
              className={`menu-item${it.danger ? ' danger' : ''}`}
              onClick={() => { setOpen(false); it.onSelect() }}
            >
              {it.label}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}
