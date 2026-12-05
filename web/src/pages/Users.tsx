import React, { useEffect, useState } from 'react'
import { useApp } from '../store'
import { api } from '../lib/api'
import { Button, Field, Input, ModalShell, Select } from '../components/ui'
import type { Group, User } from '../lib/types'

// 权限项中文名（后端 Perms 固定为 view/power/create/script/admin）
const PERM_ZH: Record<string, string> = {
  view: '查看', power: '开关机', create: '创建', script: '脚本', admin: '管理',
}

export function Users() {
  const { users, groups, loadUsers, openModal, confirm, pushToast, me, usersLoading } = useApp()
  useEffect(() => { loadUsers() }, [loadUsers])

  // 行内改权限组：选中先本地暂存，点「应用」才提交，避免下拉误触立即改权限
  const [pending, setPending] = useState<Record<string, string>>({})
  const [busyId, setBusyId] = useState<string | null>(null)

  const applyGroup = async (u: User, groupId: string) => {
    if (busyId || groupId === u.groupId) return
    setBusyId(u.id)
    try {
      await api('PATCH', `/api/users/${encodeURIComponent(u.id)}`, { groupId })
      pushToast('权限组已更新')
      setPending((p) => { const n = { ...p }; delete n[u.id]; return n })
      loadUsers()
    } catch (e) { pushToast((e as Error).message, true) }
    finally { setBusyId(null) }
  }

  const discard = (id: string) => setPending((p) => { const n = { ...p }; delete n[id]; return n })

  const remove = (u: User) => confirm({
    title: '删除用户',
    danger: true,
    confirmText: '删除',
    message: '该用户及其绑定的 API Key 会一并从面板移除。',
    onConfirm: async () => {
      try {
        await api('DELETE', `/api/users/${encodeURIComponent(u.id)}`)
        pushToast('已删除'); loadUsers()
      } catch (e) { pushToast((e as Error).message, true) }
    },
  })

  return (
    <>
      <div className="page-head">
        <h1>用户</h1>
        <div className="page-actions"><Button variant="primary" onClick={() => openModal('user')}>新建用户</Button></div>
      </div>
      {usersLoading
        ? (
          <div className="rows">
            {[0, 1, 2].map((i) => (
              <div className="sk-row" key={i}>
                <div className="grow">
                  <div className="sk sk-title" />
                  <div className="sk sk-sub" />
                </div>
                <div className="sk sk-float" />
              </div>
            ))}
          </div>
        )
        : users.length === 0
          ? <div className="empty">暂无用户</div>
          : (
          <div className="rows">
            {users.map((u) => {
              const sel = pending[u.id] ?? u.groupId
              const dirty = pending[u.id] !== undefined && pending[u.id] !== u.groupId
              return (
                <div className="row-item" key={u.id}>
                  <div className="grow">
                    <div className="title">{u.username}</div>
                    <div className="meta">{u.groupName} · {u.perms.map((p) => PERM_ZH[p] || p).join('、')}</div>
                  </div>
                  <Select className="select" style={{ width: 160 }} value={sel}
                    onChange={(e) => setPending((p) => ({ ...p, [u.id]: e.target.value }))}>
                    {groups.map((g: Group) => <option key={g.id} value={g.id}>{g.name}</option>)}
                  </Select>
                  <div className="row-actions">
                    {dirty
                      ? (<>
                          <Button variant="sm" disabled={!!busyId} onClick={() => applyGroup(u, pending[u.id]!)}>应用</Button>
                          <Button variant="sm" onClick={() => discard(u.id)}>取消</Button>
                        </>)
                      : (u.id !== me?.id && (<>
                          <Button variant="sm" onClick={() => openModal('useredit', { id: u.id })}>编辑</Button>
                          <Button variant="sm" onClick={() => remove(u)}>删除</Button>
                        </>))}
                  </div>
                </div>
              )
            })}
          </div>
        )}
    </>
  )
}

export function UserForm({ editId }: { editId?: string }) {
  const { users, groups, closeModal, pushToast, loadUsers, usersLoading } = useApp()
  // 编辑时预填当前用户信息：组默认保持原组，避免「只想改密码却把组改成第一个」
  const editing = editId ? users.find((u) => u.id === editId) : undefined
  const [name, setName] = React.useState(editing?.username || '')
  const [pass, setPass] = React.useState('')
  const [groupId, setGroupId] = React.useState(editing?.groupId || groups[0]?.id || '')

  const submit = async () => {
    if (editId && !editing) { pushToast('找不到该用户', true); return }
    try {
      if (editing) {
        // 只提交真正变更的字段：密码留空 = 不改；组未动 = 不发
        const payload: Record<string, unknown> = {}
        if (pass) payload.password = pass
        if (groupId && groupId !== editing.groupId) payload.groupId = groupId
        if (payload.password === undefined && payload.groupId === undefined) {
          pushToast('没有需要保存的修改'); return
        }
        await api('PATCH', `/api/users/${encodeURIComponent(editing.id)}`, payload)
        pushToast('已保存')
      } else {
        if (!name.trim()) { pushToast('请填写用户名', true); return }
        if (!pass) { pushToast('请填写密码', true); return }
        await api('POST', '/api/users', { username: name.trim(), password: pass, groupId })
        pushToast('用户已创建')
      }
      closeModal(); loadUsers()
    } catch (e) { pushToast((e as Error).message, true) }
  }

  return (
    <ModalShell onClose={closeModal}>
      <h2>{editing ? `编辑用户 · ${editing.username}` : '新建用户'}</h2>
      <Field label="用户名"><Input value={name} disabled={!!editing} onChange={(e) => setName(e.target.value)} /></Field>
      <Field label={editing ? '新密码（留空则不修改）' : '密码'}><Input type="password" value={pass} onChange={(e) => setPass(e.target.value)} /></Field>
      <div className="field" style={{ maxWidth: 280 }}>
        <label>权限组</label>
        <Select value={groupId} onChange={(e) => setGroupId(e.target.value)} disabled={usersLoading}>
          {groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
        </Select>
      </div>
      <div className="modal-foot">
        <Button onClick={closeModal}>取消</Button>
        <Button variant="primary" onClick={submit} disabled={usersLoading && !!editId}>{editing ? '保存' : '创建'}</Button>
      </div>
    </ModalShell>
  )
}
