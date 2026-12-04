import React, { useEffect } from 'react'
import { useApp } from '../store'
import { api } from '../lib/api'
import { Button, Field, Input, Select } from '../components/ui'
import type { Group, User } from '../lib/types'

export function Users() {
  const { users, groups, loadUsers, openModal, confirm, pushToast, me } = useApp()
  useEffect(() => { loadUsers() }, [loadUsers])

  const changeGroup = async (u: User, groupId: string) => {
    try {
      await api('PATCH', `/api/users/${encodeURIComponent(u.id)}`, { groupId })
      pushToast('权限组已更新')
      loadUsers()
    } catch (e) { pushToast((e as Error).message, true) }
  }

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
      {users.length === 0
        ? <div className="empty">暂无用户</div>
        : (
          <div className="rows">
            {users.map((u) => (
              <div className="row-item" key={u.id}>
                <div className="grow">
                  <div className="title">{u.username}</div>
                  <div className="meta">{u.groupName} · {u.perms.join(', ')}</div>
                </div>
                <Select className="select" style={{ width: 160 }} value={u.groupId} onChange={(e) => changeGroup(u, e.target.value)}>
                  {groups.map((g: Group) => <option key={g.id} value={g.id}>{g.name}</option>)}
                </Select>
                {u.id !== me?.id && (
                  <div className="row-actions">
                    <Button variant="sm" onClick={() => openModal('useredit', { id: u.id })}>编辑</Button>
                    <Button variant="sm" onClick={() => remove(u)}>删除</Button>
                  </div>
                )}
              </div>
            ))}
          </div>
        )}
    </>
  )
}

export function UserForm({ editId }: { editId?: string }) {
  const { groups, closeModal, pushToast, loadUsers } = useApp()
  const [name, setName] = React.useState('')
  const [pass, setPass] = React.useState('')
  const [groupId, setGroupId] = React.useState(groups[0]?.id || '')

  const submit = async () => {
    try {
      if (editId) {
        const payload = pass ? { password: pass, groupId } : { groupId }
        await api('PATCH', `/api/users/${encodeURIComponent(editId)}`, payload)
        pushToast('已保存')
      } else {
        await api('POST', '/api/users', { username: name, password: pass, groupId })
        pushToast('用户已创建')
      }
      closeModal(); loadUsers()
    } catch (e) { pushToast((e as Error).message, true) }
  }

  return (
    <div>
      <h2>{editId ? '编辑用户' : '新建用户'}</h2>
      <Field label="用户名"><Input value={name} disabled={!!editId} onChange={(e) => setName(e.target.value)} /></Field>
      <Field label={editId ? '新密码（留空则不修改）' : '密码'}><Input type="password" value={pass} onChange={(e) => setPass(e.target.value)} /></Field>
      <div className="field" style={{ maxWidth: 280 }}>
        <label>权限组</label>
        <Select value={groupId} onChange={(e) => setGroupId(e.target.value)}>
          {groups.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
        </Select>
      </div>
      <div className="modal-foot">
        <Button onClick={closeModal}>取消</Button>
        <Button variant="primary" onClick={submit}>{editId ? '保存' : '创建'}</Button>
      </div>
    </div>
  )
}
