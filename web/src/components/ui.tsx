import React, { useEffect } from 'react'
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
