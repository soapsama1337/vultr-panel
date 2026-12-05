import React, { useState } from 'react'
import { useApp } from '../store'
import { Button, Field, Input } from '../components/ui'
import { Icons } from '../components/icons'

export function Login() {
  const { doLogin, pushToast } = useApp()
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    try { await doLogin(username, password) }
    catch (err) { pushToast((err as Error).message, true) }
    finally { setBusy(false) }
  }

  return (
    <div className="login-wrap">
      <form className="login-card" onSubmit={submit}>
        <div className="login-brand">Vultr 面板</div>
        <h1>登录</h1>
        <Field label="用户名"><Input id="login-user" autoComplete="username" autoFocus value={username} onChange={(e) => setUsername(e.target.value)} disabled={busy} /></Field>
        <Field label="密码"><Input id="login-pass" type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} disabled={busy} /></Field>
        <Button variant="primary" type="submit" disabled={busy}>{busy ? '登录中…' : '登录'}</Button>
      </form>
    </div>
  )
}

export const _icons = Icons
